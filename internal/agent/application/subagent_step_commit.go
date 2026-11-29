package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"

	sdk "github.com/felinics/twilight/sdk"

	contextfrag "github.com/felinics/memoh/internal/agent/context/fragment"
	historyfrag "github.com/felinics/memoh/internal/agent/context/history"
	"github.com/felinics/memoh/internal/agent/runtime/native"
	sessionruntime "github.com/felinics/memoh/internal/agent/runtime/session"
	"github.com/felinics/memoh/internal/agent/step"
	tools "github.com/felinics/memoh/internal/agent/tool"
	"github.com/felinics/memoh/internal/agent/turn"
	messagepkg "github.com/felinics/memoh/internal/chat/message"
	"github.com/felinics/memoh/internal/inputsource"
	"github.com/felinics/memoh/internal/runtimefence"
)

// SubagentStepCommit returns the per-step persistence callback for one spawned
// agent run, or nil when incremental persistence is unavailable — no admitted
// handle on the context, no fence, no persisted request row to bind steps to,
// or a message service that cannot write fenced steps. A nil return means the
// spawn path keeps its terminal-snapshot persistence, so this is a capability
// probe as much as a constructor.
//
// The callbacks persist exactly what the legacy terminal path persists — every
// non-user message of the step, marshalled whole — only earlier: each complete
// step or safe interrupted checkpoint lands in one fenced transaction instead
// of the whole run landing at the end. onPersisted fires after either kind of
// durable write; the spawn provider uses it to stop retrying an attempt whose
// output is already part of history.
func (s *Service) SubagentStepCommit(
	ctx context.Context,
	botID, sessionID, modelID, turnRequestMessageID string,
	contextLifecycle *contextfrag.LifecycleHolder,
	onPersisted func(),
) (
	func(context.Context, int, *step.Record) error,
	func(context.Context, int, *step.Record) error,
) {
	c := s.newSubagentStepCommitter(ctx, botID, sessionID, modelID, turnRequestMessageID, contextLifecycle, onPersisted)
	if c == nil {
		return nil, nil
	}
	return c.commit, c.interrupt
}

// LoadSubagentHistory renders the active checkpoint and its tail before an
// in-run fold. A partial tail cannot be dispatched as complete history.
func (s *Service) LoadSubagentHistory(ctx context.Context, sessionID, currentID string) ([]tools.SpawnHistoryMessage, error) {
	records, truncated, err := s.loadHistoryRecords(ctx, historyfrag.ScopeFallback{}, contextfrag.Scope{SessionID: sessionID}, 0, historyCut{})
	if err != nil {
		return nil, err
	}
	if truncated {
		return nil, fmt.Errorf("subagent history exceeds admission cap: %w", contextfrag.ErrBudgetUnsatisfied)
	}
	rows := make([]tools.SpawnHistoryMessage, 0, len(records))
	for _, record := range records {
		if currentID != "" && record.DBMessageID == currentID {
			continue
		}
		msg := historyfrag.StoredModelMessageToSDKMessage(record.ModelMessage)
		if len(msg.Content) == 0 {
			continue
		}
		source := turn.ContextMessageSource{Kind: "history", ID: record.DBMessageID}
		if record.SourceKind == historyfrag.SourceCompactionLog {
			source = turn.ContextMessageSource{Kind: "summary", ID: record.Ref.ID}
		}
		rows = append(rows, tools.SpawnHistoryMessage{Message: msg, Source: source})
	}
	return rows, nil
}

// 产品：子任务与主对话同样折叠（用户 2026-11-24 裁定）.
func (s *Service) BindSubagentRun(ctx context.Context, spawn tools.SpawnRunConfig, cfg *native.RunConfig) bool {
	c := s.newSubagentStepCommitter(ctx, spawn.Identity.BotID, spawn.Identity.SessionID, spawn.ModelUUID, spawn.TurnRequestMessageID, cfg.ContextLifecycle, spawn.OnStepPersisted)
	if c == nil {
		return false
	}
	cfg.OnStepInterrupted = c.interrupt
	cfg.OnStepCommitted = func(ctx context.Context, index int, record *step.Record) (native.StepDirective, error) {
		return c.persist(ctx, index, record, false)
	}
	if s.compactionService != nil {
		req := ChatRequest{BotID: c.botID, ThreadID: c.sessionID, RunID: c.runID}
		cfg.SwitchContext = s.switchContext(req, nil, c.modelID)
		if start := spawn.KeepFoldAlive; start != nil {
			fold := cfg.SwitchContext
			cfg.SwitchContext = func(ctx context.Context, sw native.ContextSwitch) (string, error) {
				stop := start(ctx)
				defer stop()
				return fold(ctx, sw)
			}
		}
		cfg.ContextDensity = s.contextDensity(ctx, c.sessionID, c.modelID)
		for i, msg := range spawn.Messages {
			p := native.MessageProvenance{Message: msg}
			if i < len(spawn.HistorySources) && spawn.HistorySources[i].ID != "" {
				p.Sources = []turn.ContextMessageSource{spawn.HistorySources[i]}
			}
			cfg.ContextProvenance = append(cfg.ContextProvenance, p)
		}
		if i := cfg.ContextCurrentUserMessageIndex; i != nil {
			cfg.ContextProvenance = append(cfg.ContextProvenance, native.MessageProvenance{Message: cfg.Messages[*i], Sources: []turn.ContextMessageSource{{Kind: "history", ID: c.turnRequestMessageID}}, Anchor: true})
		}
	}
	return true
}

func (s *Service) newSubagentStepCommitter(ctx context.Context, botID, sessionID, modelID, turnRequestMessageID string, contextLifecycle *contextfrag.LifecycleHolder, onPersisted func()) *subagentStepCommitter {
	if s == nil || s.messageService == nil {
		return nil
	}
	persister, ok := s.messageService.(messagepkg.AgentStepPersister)
	if !ok {
		return nil
	}
	handle, ok := SubagentRunHandleFromContext(ctx)
	if !ok || strings.TrimSpace(handle.RunID) == "" || handle.FencingToken <= 0 {
		return nil
	}
	if _, ok := runtimefence.FromContext(ctx); !ok {
		return nil
	}
	if strings.TrimSpace(botID) == "" || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	// No request row means the pre-run user message write failed. Committing
	// steps anyway would file them under no turn and — because the spawn path
	// then reports the run as persisted — permanently drop the task prompt.
	// Decline instead: terminal persistence still writes the user message and
	// the whole run behind it.
	if strings.TrimSpace(turnRequestMessageID) == "" {
		return nil
	}
	source, _ := inputsource.FromContext(ctx, botID, sessionID)
	return &subagentStepCommitter{
		inputSource:          source,
		persister:            persister,
		ownerContext:         ctx,
		runID:                handle.RunID,
		botID:                botID,
		sessionID:            sessionID,
		modelID:              modelID,
		turnRequestMessageID: strings.TrimSpace(turnRequestMessageID),
		contextLifecycle:     contextLifecycle,
		onPersisted:          onPersisted,
	}
}

// subagentStepCommitter appends a spawned agent's complete steps and safe
// interrupted checkpoint to its thread's history. Unlike agentStepCommitter it
// carries no ChatRequest: the subagent path has no resolved chat context, and
// its user message is persisted by the spawn provider before execution starts.
type subagentStepCommitter struct {
	inputSource  inputsource.Source
	ownerContext context.Context
	persister    messagepkg.AgentStepPersister
	runID        string
	botID        string
	sessionID    string
	modelID      string
	// turnRequestMessageID binds every step row to the task's persisted user
	// message, so the whole run files under the turn admission allocated
	// instead of splitting into history-minted turns.
	turnRequestMessageID string
	contextLifecycle     *contextfrag.LifecycleHolder
	onPersisted          func()

	mu       sync.Mutex
	nextStep int // In-process ordering guard, not a durable replay cursor.
}

func (c *subagentStepCommitter) commit(ctx context.Context, stepIndex int, record *step.Record) error {
	_, err := c.persist(ctx, stepIndex, record, false)
	return err
}

func (c *subagentStepCommitter) interrupt(ctx context.Context, stepIndex int, record *step.Record) error {
	_, err := c.persist(ctx, stepIndex, record, true)
	return err
}

func (c *subagentStepCommitter) persist(ctx context.Context, stepIndex int, record *step.Record, interrupted bool) (native.StepDirective, error) {
	if c == nil || record == nil {
		return native.StepDirective{}, errors.New("agent step is missing")
	}
	persistCtx, ownershipErr := stepPersistenceContext(ctx, c.ownerContext)
	if ownershipErr != nil {
		return native.StepDirective{}, ownershipErr
	}
	ctx = persistCtx
	c.mu.Lock()
	defer c.mu.Unlock()
	if stepIndex != c.nextStep {
		return native.StepDirective{}, fmt.Errorf("unexpected agent step %d, want %d", stepIndex, c.nextStep)
	}
	inputs := make([]messagepkg.PersistInput, 0, len(record.Messages))
	for _, msg := range record.Messages {
		if msg.Role == sdk.MessageRoleUser {
			continue
		}
		msg, toolCallDiffs := historyfrag.ExtractToolCallDiffsFromSDK(msg)
		content, err := historyfrag.MarshalStoredSDKMessage(msg)
		if err != nil {
			continue
		}
		var usage json.RawMessage
		if msg.Usage != nil {
			usage, _ = json.Marshal(msg.Usage)
		}
		metadata := map[string]any{inputsource.MetadataKey: c.inputSource.Scoped(c.botID, c.sessionID)}
		if interrupted && msg.Role == sdk.MessageRoleAssistant {
			metadata[messagepkg.AgentStepInterruptedMetadataKey] = true
		}
		if len(toolCallDiffs) > 0 {
			metadata[messagepkg.ToolCallDiffsMetadataKey] = toolCallDiffs
		}
		inputs = append(inputs, messagepkg.PersistInput{
			BotID:                c.botID,
			SessionID:            c.sessionID,
			Role:                 string(msg.Role),
			Content:              content,
			Metadata:             metadata,
			Usage:                usage,
			ModelID:              c.modelID,
			RunID:                c.runID,
			TurnRequestMessageID: c.turnRequestMessageID,
		})
	}
	if len(inputs) == 0 {
		c.nextStep++
		return native.StepDirective{}, nil
	}
	if snapshot, ok := c.contextLifecycle.Snapshot(); ok {
		for i := len(inputs) - 1; i >= 0; i-- {
			if !strings.EqualFold(strings.TrimSpace(inputs[i].Role), string(sdk.MessageRoleAssistant)) {
				continue
			}
			if inputs[i].Metadata == nil {
				inputs[i].Metadata = make(map[string]any, 1)
			}
			inputs[i].Metadata[contextfrag.MetadataContextLifecycleKey] = snapshot.Summary()
			break
		}
	}
	persisted, err := c.persister.PersistAgentStep(context.WithoutCancel(ctx), messagepkg.AgentStep{
		RunID: c.runID, Messages: inputs, Interrupted: interrupted,
	})
	if err != nil {
		return native.StepDirective{}, err
	}
	c.contextLifecycle.SetAssistantMessageID(lastPersistedAssistantMessageID(persisted))
	c.nextStep++
	if c.onPersisted != nil {
		c.onPersisted()
	}
	return native.StepDirective{Provenance: stepProvenance(persisted, nil)}, nil
}

// SubagentFailure is the error a spawned attempt that ended with event reports
// to the spawn provider: the run's public failure, named as for any native run,
// with the event's cause in its chain.
func (*Service) SubagentFailure(event native.StreamEvent) error {
	return agentStreamFailure(event)
}

// SubagentRunObserver returns a per-event publisher that feeds one spawned
// agent run's stream into the session runtime, or nil when there is nothing to
// publish to — no runtime configured, or a context without an admitted handle.
//
// The returned function mirrors forwardWSStreamEvents' publishing discipline:
// events leave as publicAgentStreamEvent makes them, so a failed spawned run
// is named like any other native run; they are published on a context that
// survives the run's cancellation (an aborted run's final events are exactly
// the ones a subscriber must see); and a lost ownership stops publishing
// outright because every later event would fail identically.
func (s *Service) SubagentRunObserver(ctx context.Context) native.SpawnRunObserver {
	if s == nil || s.decisionRuntime == nil {
		return nil
	}
	handle, ok := SubagentRunHandleFromContext(ctx)
	if !ok || strings.TrimSpace(handle.RunID) == "" || handle.FencingToken <= 0 {
		return nil
	}
	publishCtx := context.WithoutCancel(ctx)
	var lost atomic.Bool
	return func(event native.StreamEvent) native.SpawnRunObservation {
		if lost.Load() {
			return native.SpawnRunObservation{}
		}
		_, status, err := s.decisionRuntime.HandleAgentEventWithStatus(publishCtx, handle, publicAgentStreamEvent(event))
		if err != nil {
			if errors.Is(err, sessionruntime.ErrRunOwnershipLost) {
				lost.Store(true)
			}
			if s.logger != nil {
				s.logger.WarnContext(ctx, "publish subagent runtime event failed",
					slog.Any("error", err),
					slog.String("bot_id", handle.BotID),
					slog.String("session_id", handle.SessionID),
					slog.String("run_id", handle.RunID),
				)
			}
			return native.SpawnRunObservation{}
		}
		if event.Type != native.EventAgentEnd && event.Type != native.EventAgentAbort {
			return native.SpawnRunObservation{}
		}
		observation := native.SpawnRunObservation{TerminalResolved: true}
		switch status {
		case sessionruntime.RunStatusCompleted:
			observation.TerminalOutcome = tools.SpawnAttemptCompleted
		case sessionruntime.RunStatusAborted:
			observation.TerminalOutcome = tools.SpawnAttemptAbort
		case sessionruntime.RunStatusErrored:
			observation.TerminalOutcome = tools.SpawnAttemptFailure
		default:
			return native.SpawnRunObservation{}
		}
		return observation
	}
}
