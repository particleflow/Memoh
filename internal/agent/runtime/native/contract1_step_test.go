package native

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/felinics/twilight/sdk"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/google/uuid"

	"github.com/felinics/memoh/internal/agent/background"
	contextfrag "github.com/felinics/memoh/internal/agent/context/fragment"
	"github.com/felinics/memoh/internal/agent/step"
	agenttools "github.com/felinics/memoh/internal/agent/tool"
	"github.com/felinics/memoh/internal/agent/toolexec"
)

const contractSummary = "[Compressed conversation section]\nfixture summary"

type contractTrace struct {
	requests  [][]string
	folds     []int
	committed []string
}

// Snapshot at dispatch time: ToolOutput and ToolArguments carry private bytes.
func contractRows(messages []sdk.Message) []string {
	rows := make([]string, len(messages))
	for i, m := range messages {
		parts := make([]any, 0, len(m.Content))
		for _, p := range m.Content {
			switch v := p.(type) {
			case sdk.ToolResultPart:
				parts = append(parts, []any{v, v.Result.String()})
			case sdk.ToolCallPart:
				parts = append(parts, []any{v, v.Input.String()})
			default:
				parts = append(parts, p)
			}
		}
		m.Content = nil
		raw, err := json.Marshal([]any{m, parts})
		if err != nil {
			panic(err)
		}
		rows[i] = string(raw)
	}
	return rows
}

func contractHash(rows []string) [32]byte { data, _ := json.Marshal(rows); return sha256.Sum256(data) }

func contractModes(t *testing.T, fn func(*testing.T, string)) {
	t.Helper()
	for _, mode := range []string{"Generate", "Stream"} {
		t.Run(mode, func(t *testing.T) { t.Parallel(); fn(t, mode) })
	}
}

func contractRun(t *testing.T, mode, scene string) contractTrace {
	t.Helper()
	var trace contractTrace
	input := sdk.UserMessage("start")
	id := SessionContext{BotID: uuid.NewString(), SessionID: uuid.NewString()}
	cfg := RunConfig{Messages: []sdk.Message{input}, Identity: id, SupportsToolCall: true}
	a := New(Deps{})
	payload := strings.Repeat("finding ", 150)
	name := "lookup"
	a.SetToolProviders([]agenttools.ToolProvider{staticToolProvider{tools: []toolexec.Tool{{Name: name, Parameters: &jsonschema.Schema{Type: "object"}, Execute: func(*toolexec.ToolExecContext, sdk.ToolArguments) (sdk.ToolOutput, error) {
		return toolexec.OutputFromValue(payload), nil
	}}}}})
	var finishFirst func()
	if strings.HasPrefix(scene, "background") {
		mgr := background.New(nil)
		description := "R0 task"
		if scene == "background-budget" {
			description = strings.Repeat("background task ", 4000)
			cfg.ContextManifest.BudgetPlan = &contextfrag.ContextBudgetPlan{Window: 2000}
		}
		first, release := spawnBlockedBackgroundTask(t, mgr, id.BotID, id.SessionID, description)
		defer func() {
			if release != nil {
				close(release)
			}
		}()
		finishFirst = func() {
			close(release)
			release = nil
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, _, err := mgr.WaitForSessionTask(ctx, id.BotID, id.SessionID, first, 0); err != nil {
				t.Fatal(err)
			}
		}
		cfg.BackgroundManager = mgr
	}
	if scene == "exec" {
		name = "exec"
		svc := newMockExecContainerService()
		svc.setBehavior("cat build.log", execBehavior{stdout: "HEAD\n" + strings.Repeat("log line\n", 12000) + "TAIL"})
		bp, cleanup := setupExecTestInfra(t, svc)
		defer cleanup()
		a.SetToolProviders([]agenttools.ToolProvider{agenttools.NewContainerProvider(nil, bp, background.New(nil), "/data")})
	}
	if scene == "fold" || scene == "background-fold" {
		old := sdk.UserMessage(strings.Repeat("old finding ", 4000))
		cfg.Messages = []sdk.Message{old, input}
		cfg.ContextProvenance = []MessageProvenance{{Message: old, Sources: rowSources("older")}, {Message: input, Sources: rowSources("input"), Anchor: true}}
		cfg.ContextMutations = contextfrag.NewMutationLedger()
		cfg.ContextManifest = contextfrag.Manifest{BudgetPlan: &contextfrag.ContextBudgetPlan{Window: contextfrag.ProviderEnvelopeTokens("", cfg.Messages, nil) + 1000}}
		cfg.SwitchContext = func(_ context.Context, sw ContextSwitch) (string, error) {
			if scene == "background-fold" && (backgroundSummaryCount(sw.Request.Messages) != 1 || sw.UsageTokens != contextfrag.ProviderEnvelopeTokens(sw.Request.System, sw.Request.Messages, sw.Request.Tools)) {
				t.Fatal("fold did not price the background update in the request")
			}
			trace.folds = append(trace.folds, len(trace.requests))
			sw.Fold(foldCovering(sw, "r0", sdk.UserMessage(contractSummary), rowSources("older")...))
			return "trigger=in_run passes=1", nil
		}
	}
	cfg.OnStepCommitted = func(_ context.Context, _ int, r *step.Record) (StepDirective, error) {
		if part, ok := findToolResult(r.Messages, name); ok {
			trace.committed = append(trace.committed, part.Result.String())
		}
		return StepDirective{}, nil
	}
	cfg.Model = &sdk.Model{ID: "mock", Provider: &atomicMockProvider{handler: func(call int, req sdk.Request) (sdk.ModelResult, error) {
		trace.requests = append(trace.requests, contractRows(req.Messages))
		if scene == "background-changes" {
			switch call {
			case 2:
				_, release := spawnBlockedBackgroundTask(t, cfg.BackgroundManager, id.BotID, id.SessionID, "second task")
				t.Cleanup(func() { close(release) })
			case 4:
				finishFirst()
			}
		}
		if scene == "background-end" && call == 3 {
			finishFirst()
		}
		if call == 8 {
			return sdk.ModelResult{Text: "done", FinishReason: sdk.FinishReasonStop}, nil
		}
		args := map[string]any{"n": call}
		if name == "exec" {
			cmd := fmt.Sprintf("echo %d", call)
			if call == 1 {
				cmd = "cat build.log"
			}
			args = map[string]any{"command": cmd}
		}
		return sdk.ModelResult{FinishReason: sdk.FinishReasonToolCalls, ToolCalls: []sdk.ToolCall{{ToolCallID: fmt.Sprintf("call-%d", call), ToolName: name, Input: toolexec.ArgumentsFromValue(args)}}}, nil
	}}}
	var runErr error
	if mode == "Generate" {
		_, runErr = a.Generate(context.Background(), cfg)
	} else {
		for ev := range a.Stream(context.Background(), cfg) {
			if ev.Type == EventError {
				runErr = ev.Cause
				if runErr == nil {
					t.Fatalf("stream: %s", ev.Error)
				}
			}
		}
	}
	if scene == "background-budget" {
		if !errors.Is(runErr, contextfrag.ErrBudgetUnsatisfied) || len(trace.requests) != 0 {
			t.Fatalf("budget err=%v provider calls=%d", runErr, len(trace.requests))
		}
		return trace
	}
	if runErr != nil {
		t.Fatal(runErr)
	}
	if len(trace.requests) != 8 || len(trace.committed) != 7 {
		t.Fatalf("requests=%d results=%d", len(trace.requests), len(trace.committed))
	}
	return trace
}

func contractPrefix(t *testing.T, prev, next []string, at int) {
	t.Helper()
	if len(next) <= len(prev) || contractHash(prev) != contractHash(next[:len(prev)]) {
		t.Fatalf("step %d changed dispatched prefix: previous_sha256=%x next_rows=%d", at+1, contractHash(prev), len(next))
	}
}

// Contract 1.1; FINAL-ROOT-CAUSE, T2. Ordinary and background steps append between folds.
func TestContract1_PrefixSHA256(t *testing.T) {
	for _, scene := range []string{"ordinary", "background"} {
		t.Run(scene, func(t *testing.T) {
			contractModes(t, func(t *testing.T, mode string) {
				tr := contractRun(t, mode, scene)
				for i := 1; i < len(tr.requests); i++ {
					contractPrefix(t, tr.requests[i-1], tr.requests[i], i)
				}
			})
		})
	}
}

// Contract 1.2; FINAL-ROOT-CAUSE. Green: no retrospective pruning at the fifth or later batch.
func TestContract1_NoPrunedStub(t *testing.T) {
	contractModes(t, func(t *testing.T, m string) {
		tr := contractRun(t, m, "ordinary")
		for i, req := range tr.requests {
			if strings.Contains(strings.Join(req, ""), "[tool result pruned") {
				t.Fatalf("step %d contains retrospective stub", i+1)
			}
		}
		for _, v := range tr.committed[4:] {
			if len(v) <= 512 {
				t.Fatal("fixture did not cross accident threshold")
			}
		}
	})
}

// Contract 1.3; BL-029 (limit context), contract 1.3 (32 KiB). Green: bounded exec output reaches commit and first dispatch identically.
func TestContract1_ExecFirstEnqueue(t *testing.T) {
	contractModes(t, func(t *testing.T, m string) {
		tr := contractRun(t, m, "exec")
		v := tr.committed[0]
		if len(v) > 32*1024 || strings.Count(v, "[memoh pruned]") != 1 || !strings.Contains(v, "HEAD") || !strings.Contains(v, "TAIL") {
			t.Fatalf("first commit size=%d markers=%d", len(v), strings.Count(v, "[memoh pruned]"))
		}
		quoted, _ := json.Marshal(v)
		for i, req := range tr.requests[1:] {
			if !strings.Contains(strings.Join(req, ""), string(quoted)) {
				t.Fatalf("call %d missing byte-identical first committed exec output", i+2)
			}
		}
	})
}

// Contract 1.4; T2 and FINAL-ROOT-CAUSE. Green: only the recorded fold may replace the prefix and the following steps append.
func TestContract1_ExplicitFold(t *testing.T) {
	contractModes(t, func(t *testing.T, m string) {
		tr := contractRun(t, m, "fold")
		if len(tr.folds) != 1 || tr.folds[0] < 1 || tr.folds[0] >= len(tr.requests)-1 {
			t.Fatalf("interior fold boundaries=%v", tr.folds)
		}
		for i := 1; i < len(tr.requests); i++ {
			if i == tr.folds[0] {
				if !strings.Contains(strings.Join(tr.requests[i], ""), "[Compressed conversation section]") || strings.Contains(strings.Join(tr.requests[i], ""), "old finding") {
					t.Fatal("fold did not replace covered history with summary")
				}
				continue
			}
			contractPrefix(t, tr.requests[i-1], tr.requests[i], i)
		}
	})
}

func TestBackgroundSummaryBoundaries(t *testing.T) {
	for _, scene := range []string{"background-end", "background-changes", "background-fold", "background-budget"} {
		t.Run(scene, func(t *testing.T) {
			contractModes(t, func(t *testing.T, mode string) {
				tr := contractRun(t, mode, scene)
				if scene == "background-budget" {
					return
				}
				if scene == "background-fold" && len(tr.folds) != 1 {
					t.Fatalf("folds=%v", tr.folds)
				}
				for i, req := range tr.requests {
					if i > 0 && !slices.Contains(tr.folds, i) {
						contractPrefix(t, tr.requests[i-1], req, i)
					}
					want := 1
					if scene == "background-end" && i >= 3 {
						want = 2
						if !strings.Contains(strings.Join(req, ""), "No background tasks are running.") {
							t.Fatal("missing end update")
						}
					}
					if scene == "background-changes" && i >= 2 {
						want = 2
						if i >= 4 {
							want = 3
						}
						if i == 4 && (strings.Contains(req[len(req)-1], "R0 task") || !strings.Contains(req[len(req)-1], "second task")) {
							t.Fatal("wrong remaining task")
						}
					}
					if got := strings.Count(strings.Join(req, ""), `[Background tasks]\n`); got != want {
						t.Fatalf("call %d has %d snapshots, want %d", i+1, got, want)
					}
				}
			})
		})
	}
}
