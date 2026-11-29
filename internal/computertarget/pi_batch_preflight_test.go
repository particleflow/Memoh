package computertarget

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func preflightBatchFile(name string, raw []byte) BatchFile {
	sum := sha256.Sum256(raw)
	return BatchFile{Name: name, Hash: hex.EncodeToString(sum[:]), Size: int64(len(raw))}
}

// TestBatchReceiptPreflightValidation pins the receipt contract for the
// never-started reason code, including receipts written before the field
// existed.
func TestBatchReceiptPreflightValidation(t *testing.T) {
	p := batchFixtureProgress()
	base := BatchReceipt{
		Version: 1, Attempt: p.Attempt, Generation: p.Generation, RequestHash: p.RequestHash,
		PiSessionID: p.PiSessionID, WorkspaceID: p.WorkspaceID, PaneID: p.PaneID, TerminalID: p.TerminalID,
		Exited: true, Started: false, ExitCode: 125,
		Stdout: preflightBatchFile("stdout.jsonl", nil), Stderr: preflightBatchFile("stderr.txt", nil),
	}
	for _, tc := range []struct {
		name      string
		preflight string
		started   bool
		valid     bool
	}{
		{"legacy_empty", "", false, true},
		{"ok_not_started", batchPreflightOK, false, true},
		{"pi_missing", batchPreflightPi, false, true},
		{"node_missing", batchPreflightNode, false, true},
		{"cwd_failed", batchPreflightCwd, false, true},
		{"lock_failed", batchPreflightLock, false, true},
		{"started_with_ok", batchPreflightOK, true, true},
		{"started_with_failure", batchPreflightPi, true, false},
		{"unknown_code", "preflight_nonsense", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := base
			r.Preflight, r.Started = tc.preflight, tc.started
			err := r.Validate(p)
			if tc.valid && err != nil {
				t.Fatalf("rejected valid receipt: %v", err)
			}
			if !tc.valid && err == nil {
				t.Fatal("accepted invalid receipt")
			}
		})
	}
}
