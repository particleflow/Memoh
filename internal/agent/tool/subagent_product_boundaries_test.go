package tools

import (
	"context"
	"errors"
	"testing"

	sdk "github.com/felinics/twilight/sdk"

	messagepkg "github.com/felinics/memoh/internal/chat/message"
	sessionpkg "github.com/felinics/memoh/internal/chat/thread"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/reasoning"
)

func TestSubagentReceiptSubmissionBoundaries(t *testing.T) {
	for _, state := range []string{"existing", "resolve failure", "claim lost", "completed"} {
		t.Run(state, func(t *testing.T) {
			agent := &fakeSpawnAgent{}
			p, _, _, _ := newAgentControlProvider(t, agent)
			f := &nativeQueueFixture{rows: map[string]dbstore.NativeTaskReceipt{}}
			p.SetNativeTaskQueue(f)
			s := SessionContext{BotID: "bot1", SessionID: "parent1"}
			cfg := sessionpkg.SubagentConfig{ModelID: "test-model", ProviderName: "test-provider"}
			ctx := withNativeTaskCall(t.Context(), "call", "spawn_agent", "work")
			rec := agentRecord{AgentID: "worker", SessionID: "child"}
			var receipt *dbstore.NativeTaskReceipt
			if state == "existing" || state == "claim lost" {
				r, _, err := f.Enqueue(ctx, s, "call", "worker", "child", cfg, "work", "original")
				if err != nil {
					t.Fatal(err)
				}
				if state == "claim lost" {
					receipt = &r
					if _, won, err := f.Claim(ctx, r); !won || err != nil {
						t.Fatalf("first claim = %v, %v", won, err)
					}
				}
			}
			modelErr := errors.New("model resolution failed")
			if state == "resolve failure" || state == "existing" {
				p.modelResolver = func(context.Context, SessionContext, string, string, string) (resolvedSubagentModel, error) {
					return resolvedSubagentModel{}, modelErr
				}
			}
			out, err := p.submitAgentTaskWithReceipt(ctx, s, rec, cfg, "work", false, receipt)
			row := f.rows["call"]
			if state == "resolve failure" {
				if !errors.Is(err, modelErr) || out != nil || row.State != "failed" || len(agent.queries()) != 0 {
					t.Fatalf("rejection = %v, %v, receipt state %q", out, err, row.State)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			result := asMap(t, out)
			switch state {
			case "existing":
				if result["task_id"] != row.TaskID || result["description"] != "original" || result["status"] != "queued" || len(agent.queries()) != 0 {
					t.Fatalf("existing receipt = %v", result)
				}
			case "claim lost":
				if result["status"] != "unknown" || row.State != "claimed" || len(agent.queries()) != 0 {
					t.Fatalf("lost claim = %v, receipt state %q", result, row.State)
				}
			case "completed":
				if row.State != "completed" || row.RunID == "" || result["status"] != "completed" || len(agent.queries()) != 1 {
					t.Fatalf("completion = %v, receipt %+v", result, row)
				}
			}
		})
	}
}

func TestSubagentHistorySourcePairs(t *testing.T) {
	agent := &fakeSpawnAgent{}
	p, _, _, messages := newAgentControlProvider(t, agent)
	s := SessionContext{BotID: "bot1", SessionID: "parent1", ForkContext: NewMessageSnapshot([]sdk.Message{sdk.UserMessage("parent")})}
	first := asMap(t, mustExecuteAgentTool(t, p, s, "spawn_agent", map[string]any{"id": "worker", "task": "first", "fork": true}))
	child := first["session_id"].(string)
	rows, err := messages.ListBySession(t.Context(), child)
	if err != nil || len(rows) != 2 {
		t.Fatalf("first turn rows = %v, %v", rows, err)
	}
	messages.mu.Lock()
	messages.messages[child] = append(messages.messages[child], messagepkg.Message{ID: "empty", Role: "assistant"})
	messages.mu.Unlock()
	mustExecuteAgentTool(t, p, s, "send_message", map[string]any{"id": "worker", "message": "second"})
	call, ok := agent.callAt(1)
	if !ok || len(call.HistorySources) != 3 || len(call.Messages) != 3 {
		t.Fatalf("messages = %v, sources = %v", call.Messages, call.HistorySources)
	}
	for i, text := range []string{"parent", "first", "report for first"} {
		source := call.HistorySources[i]
		if messageContentTextForTest(call.Messages[i]) != text || (i == 0 && (source.ID != "" || source.Kind != "")) || (i > 0 && (source.ID != rows[i-1].ID || source.Kind != "history")) {
			t.Fatalf("pair %d = %v, %+v", i, call.Messages[i], source)
		}
	}
}

func TestSubagentTieringHonorsResolvedCeiling(t *testing.T) {
	for _, tc := range []struct {
		ceiling string
		levels  []string
		want    string
	}{
		{"minimal", []string{"minimal", "low"}, "minimal"},
		{"low", []string{"high"}, "low"},
		{"high", []string{"medium", "high"}, "medium"},
	} {
		cfg := reasoning.Config{Active: true, Effort: tc.ceiling}
		applyEffortTieringForSubagent(&cfg, tc.levels)
		if cfg.Effort != tc.want {
			t.Errorf("ceiling %q levels %v: got %q, want %q", tc.ceiling, tc.levels, cfg.Effort, tc.want)
		}
	}
}
