package application

import (
	"context"
	"strings"
	"testing"

	sdk "github.com/felinics/twilight/sdk"
	"github.com/google/uuid"

	"github.com/felinics/memoh/internal/agent/context/compaction"
	contextfrag "github.com/felinics/memoh/internal/agent/context/fragment"
	"github.com/felinics/memoh/internal/agent/runtime/native"
	tools "github.com/felinics/memoh/internal/agent/tool"
	"github.com/felinics/memoh/internal/agent/turn"
	"github.com/felinics/memoh/internal/apperror"
)

type contract6Provider struct {
	abortAlignmentProvider
	requests []sdk.Request
}

func (p *contract6Provider) DoGenerate(_ context.Context, r sdk.Request) (sdk.ModelResult, error) {
	p.requests = append(p.requests, r)
	return sdk.ModelResult{Text: "done", FinishReason: sdk.FinishReasonStop}, nil
}

func contract6History() []sdk.Message {
	return []sdk.Message{sdk.UserMessage(strings.Repeat("old ", 4000)), sdk.AssistantMessage(strings.Repeat("answer ", 4000))}
}

func contract6Main(t *testing.T, armed bool) {
	t.Helper()
	service, _ := newControllerPolicyService(t)
	store := &recordingContextLifecycleStore{}
	service.contextLifecycles = store
	provider := &contract6Provider{}
	cfg := lifecycleTestRunConfig()
	cfg.RunID = uuid.NewString()
	cfg.Model = &sdk.Model{ID: "contract6", Provider: provider}
	cfg.Messages = append(contract6History(), sdk.UserMessage("current"))
	index := 2
	cfg.ContextCurrentUserMessageIndex = &index
	cfg.ContextBudgetMaxTokens = 1200
	cfg.ModelMaxOutputTokens = 100
	cfg.ContextMutations = contextfrag.NewMutationLedger()
	for i, msg := range cfg.Messages {
		cfg.ContextProvenance = append(cfg.ContextProvenance, native.MessageProvenance{Message: msg, Sources: []turn.ContextMessageSource{{Kind: "history", ID: uuid.NewString()}}, Anchor: i == index})
	}
	req := ChatRequest{UserMessagePersisted: true, PersistedUserMessageID: cfg.ContextProvenance[2].Sources[0].ID, BotID: cfg.Identity.BotID, ThreadID: cfg.Identity.SessionID, RunID: cfg.RunID}
	runner := &switchRunner{passes: []compaction.Pass{{SummaryID: uuid.NewString(), Summary: "contract summary", Order: []int{-1, 2}}}}
	service.compactionService = nil
	if armed {
		service.compactionService = runner
	}
	service.messageService = &recordingStepPersister{recordingMessageService: &recordingMessageService{}}
	ctx := subagentRunContext(req.BotID, req.ThreadID, 1)
	if service.bindNativeRun(ctx, req, resolvedContext{}, &cfg, nil) == nil {
		t.Fatal("expected fenced run binding")
	}
	terminal := service.contextLifecycleTerminal(ctx, cfg)
	result, err := native.New(native.Deps{}).Generate(ctx, cfg)
	terminal(err)
	state := "completed"
	if err != nil {
		state = "failed"
	}
	notice := lifecycleTerminalRun(1, state, "")
	notice.RunID = cfg.RunID
	service.reconcileTerminalContextLifecycle(ctx, notice)
	if len(store.terminalUpserts) != 1 {
		t.Fatalf("lifecycle writes=%d", len(store.terminalUpserts))
	}
	row := store.terminalUpserts[0]
	t.Logf("lifecycle=%s code=%s fold_input=%d provider_calls=%d", row.Status, row.ErrorCode.String, len(runner.event.Request.Messages), len(provider.requests))
	if armed {
		if err != nil || row.Status != "completed" || result.Text != "done" || len(runner.event.Request.Messages) != 3 || len(provider.requests) != 1 || len(provider.requests[0].Messages) != 2 {
			t.Fatalf("folded run result=%v error=%v", result, err)
		}
	} else if err == nil || row.Status != "failed_budget" || row.ErrorCode.String != "context.budget_unsatisfied" || len(provider.requests) != 0 {
		t.Fatalf("unarmed terminal error=%v status=%s code=%s", err, row.Status, row.ErrorCode.String)
	}
}

// Contract 6.1, J-4. Green: the native preflight folds the over-window request through the service before dispatch.
func TestContract6_MainFoldCompletes(t *testing.T) { t.Parallel(); contract6Main(t, true) }

// Contract 6.2, J-4. Green: an unarmed preflight persists failed_budget and the public budget code.
func TestContract6_NilCompactionLifecycle(t *testing.T) { t.Parallel(); contract6Main(t, false) }

// Contract 6.3, J-4. A spawned run folds oversized child history before dispatch.
func TestContract6_SubagentFoldCompletes(t *testing.T) {
	t.Parallel()
	s, _ := newControllerPolicyService(t)
	runner := &switchRunner{passes: []compaction.Pass{{SummaryID: uuid.NewString(), Summary: "child summary", Order: []int{-1, 2}}}}
	s.compactionService = runner
	adapter := native.NewSpawnAdapter(native.New(native.Deps{}))
	s.messageService = &recordingStepPersister{recordingMessageService: &recordingMessageService{}}
	botID, sessionID := uuid.NewString(), uuid.NewString()
	ctx := subagentRunContext(botID, sessionID, 1)
	handle, _ := SubagentRunHandleFromContext(ctx)
	adapter.SetRunBinder(s.BindSubagentRun)
	adapter.SetRunObserverFactory(s.SubagentRunObserver)
	adapter.SetFailureTranslator(s.SubagentFailure)
	ids := []string{uuid.NewString(), uuid.NewString()}
	cfg := tools.SpawnRunConfig{RunID: handle.RunID, TurnRequestMessageID: uuid.NewString(), Model: &sdk.Model{ID: "child", Provider: abortAlignmentProvider{complete: true}}, Messages: contract6History(), HistorySources: childTestSources(ids), Query: "current", ContextBudgetMaxTokens: 1200, ModelMaxOutputTokens: 100, Identity: tools.SpawnIdentity{IsSubagent: true, BotID: botID, SessionID: sessionID}}
	result, err := adapter.GenerateWithWatchdog(ctx, cfg, func() {})
	text := ""
	if result != nil {
		text = result.Text
	}
	t.Logf("spawn code=%s text=%q fold_input=%d", apperror.CodeOf(err), text, len(runner.event.Request.Messages))
	if err != nil || text != "done" || len(runner.event.Request.Messages) == 0 {
		t.Fatalf("expected folded and completed child, got error=%v text=%q", err, text)
	}
	for i, id := range append(ids, cfg.TurnRequestMessageID) {
		source := runner.event.Sources[i]
		if len(source.Sources) != 1 || source.Sources[0].ID != id || source.Anchor != (i == len(ids)) {
			t.Fatalf("fold source %d = %+v", i, source)
		}
	}
	t.Run("without_compaction", func(t *testing.T) {
		s.compactionService = nil
		result, err := adapter.GenerateWithWatchdog(ctx, cfg, func() {})
		if apperror.CodeOf(err) != apperror.CodeContextBudgetUnsatisfied || result == nil || result.Text != "" {
			t.Fatalf("unarmed child result=%v error=%v", result, err)
		}
	})
}
