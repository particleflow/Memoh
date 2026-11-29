package computertask

import (
	"bytes"
	"encoding/json"
	"testing"
)

// The standard MCP/service/relay path is real; Herdr metadata and completed
// Pi files use a synthetic transport. The prior ed4a checkpoint records the
// failing boundary. No vendor binary or Windows restart is claimed here.
func TestBatchCompletedControlRestartRecoveryBoundary(t *testing.T) {
	t.Run("all_cached", func(t *testing.T) {
		source, store, remote, assets := setupBatch(t)
		original := submitRestartPageFixture(t, source, remote)
		client := standardClient(t, source, "pc-a", false)
		if remote.receipt.Validate(remote.progress) != nil || !remote.receipt.Exited || remote.receipt.ExitCode != 0 {
			t.Fatal("fixture must have an already-exited, correlated invocation")
		}
		remote.seedLegacySummary(t, original.ID)
		ready := parseResult(t, invoke(t, client, "computer_task_result", map[string]any{"operation_id": original.ID}, false))
		if ready.State != "completed" || !ready.ProcessStopped || ready.PiResult == nil {
			t.Fatal("summary setup did not finish")
		}
		batchLogsUntilReady(t, client, original.ID)
		store.mu.Lock()
		before, _ := json.Marshal(store.records[original.ID])
		var beforeDetails Details
		if err := json.Unmarshal(store.records[original.ID].Details, &beforeDetails); err != nil {
			t.Fatal(err)
		}
		store.mu.Unlock()
		filesBefore, _ := json.Marshal([]any{remote.progress, remote.receipt, remote.stdout, remote.stderr, remote.completion})
		assetsBefore, _ := json.Marshal(assets.data)
		readsBefore, callsBefore := remote.reads, len(remote.calls)
		// After Herdr restart the pane/workspace IDs can remain, while
		// the terminal incarnation changes and its old scrollback is gone.
		remote.changedPane, remote.hiddenFrame = true, true
		remote.control, remote.pending = "", ""
		restarted := NewSource(NewService(store, store, source.service.relay, assets, source.service.authorize).WithPiModelList(testPiModelList))
		resumed := standardClient(t, restarted, "pc-a", false)
		got := parseResult(t, invoke(t, resumed, "computer_task_result", map[string]any{"operation_id": original.ID}, false))
		if got.ID != original.ID || got.PiResult == nil || *got.PiResult != *ready.PiResult {
			t.Fatal("same completed invocation was not recovered")
		}
		if len(remote.calls) != callsBefore {
			t.Fatal("cached summary contacted Herdr")
		}
		logs := batchLogsUntilReady(t, resumed, original.ID)
		if logs.StdoutHash != remote.receipt.Stdout.Hash || logs.StderrHash != remote.receipt.Stderr.Hash {
			t.Fatal("diagnostics were not recovered to the original hashes")
		}
		if len(remote.calls) != callsBefore || remote.reads != readsBefore {
			t.Fatal("already cached diagnostics contacted the restarted peer")
		}
		if remote.runs != 1 {
			t.Fatal("recovery dispatched Pi again")
		}
		store.mu.Lock()
		savedRecord := store.records[original.ID]
		after, _ := json.Marshal(savedRecord)
		store.mu.Unlock()
		filesAfter, _ := json.Marshal([]any{remote.progress, remote.receipt, remote.stdout, remote.stderr, remote.completion})
		assetsAfter, _ := json.Marshal(assets.data)
		if !bytes.Equal(filesBefore, filesAfter) {
			t.Fatal("recovery changed original execution identity, receipt or source files")
		}
		if !bytes.Equal(before, after) || !bytes.Equal(assetsBefore, assetsAfter) {
			t.Fatal("already cached results changed on reread")
		}
		var saved Details
		if err := json.Unmarshal(savedRecord.Details, &saved); err != nil {
			t.Fatal(err)
		}
		progress, _ := json.Marshal(saved.Batch.Progress)
		originalProgress, _ := json.Marshal(beforeDetails.Batch.Progress)
		if !bytes.Equal(progress, originalProgress) || saved.Batch.Receipt.Validate(saved.Batch.Progress) != nil {
			t.Fatal("cached read changed original persisted execution identity")
		}
	})
}
