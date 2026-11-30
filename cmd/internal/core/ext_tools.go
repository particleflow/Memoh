package core

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	sdk "github.com/felinics/twilight/sdk"
	"go.uber.org/fx"

	"github.com/felinics/memoh/internal/accounts"
	"github.com/felinics/memoh/internal/agent/application"
	"github.com/felinics/memoh/internal/agent/background"
	"github.com/felinics/memoh/internal/agent/runtime/native"
	agenttools "github.com/felinics/memoh/internal/agent/tool"
	audiopkg "github.com/felinics/memoh/internal/audio"
	"github.com/felinics/memoh/internal/botdelegation"
	"github.com/felinics/memoh/internal/bots"
	"github.com/felinics/memoh/internal/chat/message"
	sessionpkg "github.com/felinics/memoh/internal/chat/thread"
	"github.com/felinics/memoh/internal/computertask"
	"github.com/felinics/memoh/internal/config"
	"github.com/felinics/memoh/internal/connectors"
	dbstore "github.com/felinics/memoh/internal/db/store"
	hookspkg "github.com/felinics/memoh/internal/hooks"
	"github.com/felinics/memoh/internal/imagecapability"
	"github.com/felinics/memoh/internal/mcp"
	mcpfederation "github.com/felinics/memoh/internal/mcp/sources/federation"
	"github.com/felinics/memoh/internal/media"
	"github.com/felinics/memoh/internal/models"
	"github.com/felinics/memoh/internal/schedule"
	"github.com/felinics/memoh/internal/settings"
)

// readTranscriberAdapter projects the existing settings and audio services
// onto the tool package's narrow ReadTranscriber seam, so the read tool's
// audio branch shares the same transcription entry as transcribe_audio.
type readTranscriberAdapter struct {
	settings *settings.Service
	audio    *audiopkg.Service
}

func (a readTranscriberAdapter) TranscriptionModelID(ctx context.Context, botID string) string {
	botSettings, err := a.settings.GetBot(ctx, botID)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(botSettings.TranscriptionModelID)
}

func (a readTranscriberAdapter) Transcribe(ctx context.Context, modelID string, audio []byte, filename string, contentType string) (*sdk.TranscriptionResult, error) {
	return a.audio.Transcribe(ctx, modelID, audio, filename, contentType, nil)
}

// applicationBotPermissionChecker adapts bot permissions to the application port.
type applicationBotPermissionChecker struct {
	bots     *bots.Service
	accounts *accounts.Service
}

func (a *applicationBotPermissionChecker) HasBotPermission(ctx context.Context, botID, accountID, permission string) (bool, error) {
	if a == nil || a.bots == nil || a.accounts == nil {
		return false, errors.New("bot permission services not configured")
	}
	isAdmin, err := a.accounts.IsAdmin(ctx, accountID)
	if err != nil {
		return false, err
	}
	perms, err := a.bots.ResolveUserPermissions(ctx, botID, accountID, isAdmin)
	if err != nil {
		return false, err
	}
	return bots.HasPermission(perms, permission), nil
}

func bindSpawnProvider(a *native.Agent, msgService *message.DBService, hookService *hookspkg.Service, agentService *application.Service, sp *agenttools.SpawnProvider, delegations *botdelegation.Service, bgManager *background.Manager, log *slog.Logger) fx.Hook {
	adapter := native.NewSpawnAdapter(a)
	// Incremental step persistence and live runtime publishing both key
	// off the admitted run handle AdmitSubagentRun leaves on the run
	// context; when either is unavailable the adapter degrades to the
	// terminal-snapshot behavior on its own.
	adapter.SetRunBinder(agentService.BindSubagentRun)
	adapter.SetRunObserverFactory(agentService.SubagentRunObserver)
	// The parent model reads a spawned run's failure by the code the
	// run itself failed with.
	adapter.SetFailureTranslator(agentService.SubagentFailure)
	sp.SetAgent(sourceSpawnAgent{adapter})
	sp.SetMessageService(sourceSpawnMessages{msgService})
	sp.SetHistoryLoader(agentService.LoadSubagentHistory)
	sp.SetSystemPromptFunc(native.SpawnSystemPrompt)
	sp.SetHookService(hookService)
	// A spawned turn takes its thread's single run slot like any other,
	// so without admission this provider starts nothing.
	queue := &nativeTaskQueueHost{host: delegations.Host.(*delegationHost)}
	sp.SetSubagentAdmitter(sourceSubagentAdmitter{agentService, queue})
	sp.SetNativeTaskQueue(queue)
	bgManager.SetBeforeAgentCancel(queue.Cancel)
	return fx.Hook{OnStart: func(ctx context.Context) error {
		// Reconstruct only never-claimed work into the existing provider's
		// serial queues. Unknown work is retained without executing it.
		if err := sp.RecoverNativeTasks(ctx); err != nil {
			log.Warn("restore queued native tasks", slog.Any("error", err))
		}
		return nil
	}}
}

func newImageTool(log *slog.Logger, settingsService *settings.Service, modelsService *models.Service, queries dbstore.Queries, mediaService *media.Service, botService *bots.Service, accountService *accounts.Service, sessionService *sessionpkg.Service, delegations *botdelegation.Service) agenttools.ToolProvider {
	imageProvider := imagecapability.New(agenttools.NewImageGenProvider(log, settingsService, modelsService, queries, mediaService), settingsService, modelsService, queries, mediaService,
		imageCapabilityAuthorizer(&applicationBotPermissionChecker{bots: botService, accounts: accountService}, sessionService.Get))
	imageProvider.SetLogger(log)
	bindImageCapabilityReferences(imageProvider, mediaService, delegations)
	return imageProvider
}

func configureContainer(container *agenttools.ContainerProvider, settingsService *settings.Service, audioService *audiopkg.Service) agenttools.ToolProvider {
	container.SetTranscriber(readTranscriberAdapter{settings: settingsService, audio: audioService})
	return container
}

func configureSpawner(spawner *agenttools.SpawnProvider, cfg config.Config) agenttools.ToolProvider {
	spawnTieringMode, _ := cfg.Agent.EffectiveEffortTieringMode()
	spawner.SetEffortTiering(spawnTieringMode != config.EffortTieringModeOff)
	return spawner
}

func gatewayToolSources(nativeSource *agenttools.NativeToolSource, computerSource *computertask.Source, connectorSource *connectors.Source, fedSource *mcpfederation.Source) []mcp.ToolSource {
	return []mcp.ToolSource{nativeSource, computerSource, computerScopedConnectorSource{connectorSource}, fedSource}
}

func computerConnectionOption() mcpfederation.SourceOption {
	return mcpfederation.WithConnectionCheck(computerConnectionCheck())
}

func newScheduleContactTool(log *slog.Logger, scheduleService *schedule.Service, delegations *botdelegation.Service) agenttools.ToolProvider {
	return &scheduleContactProvider{base: agenttools.NewScheduleProvider(log, scheduleService), host: delegations.Host.(*delegationHost)}
}
