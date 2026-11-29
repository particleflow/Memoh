package native

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	sdk "github.com/felinics/twilight/sdk"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/google/uuid"

	"github.com/felinics/memoh/internal/agent/background"
	contextfrag "github.com/felinics/memoh/internal/agent/context/fragment"
	agenttools "github.com/felinics/memoh/internal/agent/tool"
	"github.com/felinics/memoh/internal/agent/toolexec"
	"github.com/felinics/memoh/internal/hooks"
)

// The task's elapsed time changes between two steps: no new update, the sent
// carrier stays byte for byte where it was.
func TestBackgroundElapsedChangeDoesNotAppend(t *testing.T) {
	contractModes(t, func(t *testing.T, mode string) {
		mgr := background.New(nil)
		first, release := spawnBlockedBackgroundTask(t, mgr, "bot-1", "sess-1", "Long build task")
		defer close(release)
		var calls [][]string
		var counts []int
		provider := &atomicMockProvider{handler: func(call int, req sdk.Request) (sdk.ModelResult, error) {
			calls = append(calls, contractRows(req.Messages))
			counts = append(counts, backgroundSummaryCount(req.Messages))
			if call == 3 {
				// Two hours pass for the task while the third call is answered.
				mgr.Get(first).StartedAt = time.Now().Add(-2 * time.Hour)
			}
			if call == 6 {
				return sdk.ModelResult{Text: "done", FinishReason: sdk.FinishReasonStop}, nil
			}
			return sdk.ModelResult{FinishReason: sdk.FinishReasonToolCalls, ToolCalls: []sdk.ToolCall{{ToolCallID: fmt.Sprintf("call-%d", call), ToolName: "lookup", Input: toolexec.ArgumentsFromValue(map[string]any{"n": call})}}}, nil
		}}
		a := New(Deps{})
		a.SetToolProviders([]agenttools.ToolProvider{staticToolProvider{tools: []toolexec.Tool{{Name: "lookup", Parameters: &jsonschema.Schema{Type: "object"}, Execute: func(*toolexec.ToolExecContext, sdk.ToolArguments) (sdk.ToolOutput, error) {
			return toolexec.OutputFromValue("ok"), nil
		}}}}})
		cfg := RunConfig{Model: &sdk.Model{ID: "mock", Provider: provider}, Messages: []sdk.Message{sdk.UserMessage("start")}, SupportsToolCall: true, Identity: SessionContext{BotID: "bot-1", SessionID: "sess-1"}, BackgroundManager: mgr}
		var runErr error
		if mode == "Generate" {
			_, runErr = a.Generate(context.Background(), cfg)
		} else {
			for ev := range a.Stream(context.Background(), cfg) {
				if ev.Type == EventError {
					runErr = ev.Cause
				}
			}
		}
		if runErr != nil {
			t.Fatal(runErr)
		}
		if len(calls) != 6 {
			t.Fatalf("calls=%d want 6", len(calls))
		}
		for i, rows := range calls {
			if i > 0 {
				contractPrefix(t, calls[i-1], rows, i)
			}
		}
		for i, want := range []int{1, 1, 1, 1, 1, 1} {
			if counts[i] != want {
				t.Fatalf("call %d carriers=%d want %d", i+1, counts[i], want)
			}
		}
	})
}

// A BeforeModelCall hook refuses the second call while a background task is
// running: nothing about the task is recorded or sent for the refused call.
func TestHookDenyPrecedesBackgroundUpdate(t *testing.T) {
	for _, mode := range []string{"generate", "stream"} {
		t.Run(mode, func(t *testing.T) {
			svc := &laterModelCallHookService{mockExecContainerService: newMockExecContainerService(), later: execBehavior{stdout: `{"decision":"deny","reason":"no further provider requests"}`}}
			svc.written[hooks.DefaultConfigPath] = fmt.Appendf(nil, `{
				"version": 1,
				"enabled": true,
				"hooks": [{
					"name": "later model call",
					"event": "BeforeModelCall",
					"actions": [{"type": "command", "command": "later-model-call", "on_error": %q}]
				}]
			}`, hooks.OnErrorFail)
			bridgeProvider, cleanup := setupExecTestInfra(t, svc)
			t.Cleanup(cleanup)
			mgr := background.New(nil)
			_, release := spawnBlockedBackgroundTask(t, mgr, "bot-1", "session-1", "Long build task")
			defer close(release)
			ledger := contextfrag.NewMutationLedger()
			var secondRelease chan struct{}
			t.Cleanup(func() {
				if secondRelease != nil {
					close(secondRelease)
				}
			})
			model := &atomicMockProvider{handler: func(call int, _ sdk.Request) (sdk.ModelResult, error) {
				if call == 1 {
					// A second job starts during the first call, so the second
					// call's prepare has a state change to report.
					_, secondRelease = spawnBlockedBackgroundTask(t, mgr, "bot-1", "session-1", "second job")
					return sdk.ModelResult{FinishReason: sdk.FinishReasonToolCalls, ToolCalls: []sdk.ToolCall{{ToolCallID: "call-1", ToolName: "lookup", Input: toolexec.ArgumentsFromValue(map[string]any{})}}}, nil
				}
				return sdk.ModelResult{Text: "done", FinishReason: sdk.FinishReasonStop}, nil
			}}
			a := New(Deps{BridgeProvider: bridgeProvider, HookService: hooks.NewService(nil, bridgeProvider)})
			a.SetToolProviders([]agenttools.ToolProvider{staticToolProvider{tools: []toolexec.Tool{{Name: "lookup", Execute: func(*toolexec.ToolExecContext, sdk.ToolArguments) (sdk.ToolOutput, error) {
				return toolexec.OutputFromValue("result"), nil
			}}}}})
			cfg := RunConfig{Model: &sdk.Model{ID: "hook-model", Provider: model}, Messages: []sdk.Message{sdk.UserMessage("start")}, SupportsToolCall: true, Identity: SessionContext{BotID: "bot-1", SessionID: "session-1"}, BackgroundManager: mgr, ContextMutations: ledger}
			var runErr error
			if mode == "stream" {
				for event := range a.Stream(context.Background(), cfg) {
					if event.Type == EventError {
						runErr = event.Cause
					}
				}
			} else {
				_, runErr = a.Generate(context.Background(), cfg)
			}
			records := 0
			for _, record := range ledger.Records() {
				if record.Kind == contextfrag.MutationBackgroundSummary {
					records++
				}
			}
			t.Logf("%s: provider calls=%d run error denied=%v background_summary mutations=%d", mode, model.calls.Load(), errors.Is(runErr, hooks.ErrDenied), records)
			if model.calls.Load() != 1 || !errors.Is(runErr, hooks.ErrDenied) {
				t.Fatalf("provider calls=%d err=%v", model.calls.Load(), runErr)
			}
			if records != 1 {
				t.Fatalf("background summary updates recorded=%d, want only the first dispatch's 1 (nothing for the refused call)", records)
			}
		})
	}
}

// contractBackgroundFoldTrace runs the contract's explicit-fold scene with a running
// background task. When finishAtCall is positive the task ends while that
// provider call (1-based) is answered, so the run carries two carriers (a
// snapshot and the end notice) before it needs the fold.
func contractBackgroundFoldTrace(t *testing.T, mode string, finishAtCall int) (contractTrace, contractBridge) {
	t.Helper()
	var trace contractTrace
	input := sdk.UserMessage("start")
	id := SessionContext{BotID: uuid.NewString(), SessionID: uuid.NewString()}
	mgr := background.New(nil)
	first, release := spawnBlockedBackgroundTask(t, mgr, id.BotID, id.SessionID, "R0 task")
	finished := false
	cfg := RunConfig{Messages: []sdk.Message{sdk.UserMessage("x"), input}, Identity: id, SupportsToolCall: true, BackgroundManager: mgr}
	a := New(Deps{})
	payload := strings.Repeat("finding ", 150)
	a.SetToolProviders([]agenttools.ToolProvider{staticToolProvider{tools: []toolexec.Tool{{Name: "lookup", Parameters: &jsonschema.Schema{Type: "object"}, Execute: func(*toolexec.ToolExecContext, sdk.ToolArguments) (sdk.ToolOutput, error) {
		return toolexec.OutputFromValue(payload), nil
	}}}}})
	old := sdk.UserMessage(strings.Repeat("old finding ", 4000))
	cfg.Messages = []sdk.Message{old, input}
	cfg.ContextProvenance = []MessageProvenance{{Message: old, Sources: rowSources("older")}, {Message: input, Sources: rowSources("input"), Anchor: true}}
	cfg.ContextMutations = contextfrag.NewMutationLedger()
	cfg.ContextManifest = contextfrag.Manifest{BudgetPlan: &contextfrag.ContextBudgetPlan{Window: contextfrag.ProviderEnvelopeTokens("", cfg.Messages, nil) + 1000}}
	cfg.SwitchContext = func(_ context.Context, sw ContextSwitch) (string, error) {
		trace.folds = append(trace.folds, len(trace.requests))
		sw.Fold(foldCovering(sw, "r0", sdk.UserMessage(contractSummary), rowSources("older")...))
		return "trigger=in_run passes=1", nil
	}
	cfg.Model = &sdk.Model{ID: "mock", Provider: &atomicMockProvider{handler: func(call int, req sdk.Request) (sdk.ModelResult, error) {
		trace.requests = append(trace.requests, contractRows(req.Messages))
		if finishAtCall > 0 && call == finishAtCall && !finished {
			finished = true
			close(release)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, _, err := mgr.WaitForSessionTask(ctx, id.BotID, id.SessionID, first, 0); err != nil {
				t.Fatal(err)
			}
		}
		if call == 12 {
			return sdk.ModelResult{Text: "done", FinishReason: sdk.FinishReasonStop}, nil
		}
		return sdk.ModelResult{FinishReason: sdk.FinishReasonToolCalls, ToolCalls: []sdk.ToolCall{{ToolCallID: fmt.Sprintf("call-%d", call), ToolName: "lookup", Input: toolexec.ArgumentsFromValue(map[string]any{"n": call})}}}, nil
	}}}
	var runErr error
	if mode == "Generate" {
		_, runErr = a.Generate(context.Background(), cfg)
	} else {
		for ev := range a.Stream(context.Background(), cfg) {
			if ev.Type == EventError {
				runErr = ev.Cause
			}
		}
	}
	if release != nil && !finished {
		close(release)
	}
	if runErr != nil {
		t.Fatalf("run: %v", runErr)
	}
	return trace, contractBridgeRun(trace)
}

func TestContract5_BackgroundEndsBeforeFold(t *testing.T) {
	contractModes(t, func(t *testing.T, mode string) {
		tr, b := contractBackgroundFoldTrace(t, mode, 2)
		t.Logf("history_mismatch=%d drop_live=%d session_new_after_first=%d recognized_folds=%d", b.mismatch, b.drop, b.sessions-1, b.folds)
		if len(tr.folds) != 1 || b.folds != 1 || b.sessions != 1 || b.mismatch != 0 || b.drop != 0 {
			t.Fatal("bridge did not preserve the live session across the fold")
		}
	})
}
