package computertask

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/mcp"
)

// Exercise both merged routes through the standard client, rather than merely
// checking that the two result fields survived a textual merge.
func TestIntegratedNativeFollowupAndBatchHistoryRemainSeparate(t *testing.T) {
	t.Run("batch", func(t *testing.T) {
		source, store, transport, _ := setupBatch(t)
		client := standardClient(t, source, "pc-a", false)
		initial := parseResult(t, invoke(t, client, "computer_task_submit", map[string]any{"kind": "herdr_pi_task", "model": "synthetic-model", "task": "synthetic combined history check"}, false))
		row := store.records[initial.ID]
		var details Details
		if err := json.Unmarshal(row.Details, &details); err != nil {
			t.Fatal(err)
		}
		p := &details.Batch.Progress
		details.Batch.Rounds = nil
		details.Batch.Receipt = &computertarget.BatchReceipt{Version: 1, Attempt: p.Attempt, Generation: p.Generation, RequestHash: p.RequestHash, PiSessionID: p.PiSessionID, WorkspaceID: p.WorkspaceID, PaneID: p.PaneID, TerminalID: p.TerminalID, Started: true, Exited: true, Stdout: batchFile("stdout.jsonl", nil), Stderr: batchFile("stderr.txt", nil)}
		details.Batch.Result = &computertarget.PiJSONResult{Outcome: "succeeded"}
		row.State = "completed"
		row.Details, _ = json.Marshal(details)
		store.records[row.ID] = row
		got := batchResultUntilReady(t, client, initial.ID)
		if got.NativeAgentName != "" || got.SessionBinding != "" || got.Followup != nil || len(got.Followups) != 0 {
			t.Fatal("batch operation advertised native follow-up identity")
		}
		before := observationSnapshot(t, store)
		calls, runs := slices.Clone(transport.calls), transport.runs
		invoke(t, client, "computer_task_followup", followupArgs(initial.ID, "current_agent"), true)
		if !bytes.Equal(before, observationSnapshot(t, store)) || !slices.Equal(calls, transport.calls) || runs != transport.runs {
			t.Fatal("unsupported native follow-up mutated or dispatched a batch operation")
		}
	})
}

func TestIntegratedComputerToolCatalogPreservesBothBoundaries(t *testing.T) {
	source, _, _ := setup(t)
	tools, err := source.ListTools(t.Context(), mcp.ToolSessionContext{})
	if err != nil {
		t.Fatal(err)
	}
	descriptions := map[string]string{}
	for _, tool := range tools {
		if _, duplicate := descriptions[tool.Name]; duplicate {
			t.Fatalf("duplicate tool after merge: %s", tool.Name)
		}
		descriptions[tool.Name] = tool.Description
	}
	for name, fragment := range map[string]string{
		"computer_task_followup": "followup.state=accepted indicates prompt delivery; followup.business_outcome is separate",
		"computer_task_get":      "followups contains saved instruction receipts",
		"computer_task_result":   "execution outcome, separate from acceptance of the task objective",
	} {
		if !strings.Contains(descriptions[name], fragment) {
			t.Fatalf("merged tool %s lost its boundary description", name)
		}
	}
}
