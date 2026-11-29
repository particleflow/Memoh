package computertask

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/toolcontext"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type observationTransport struct {
	t       *testing.T
	refs    computertarget.BatchProgress
	methods []string
	fault   string
	after   func()
}

func (f *observationTransport) call(_ context.Context, _ computertarget.Scope, _ computertarget.Target, method string, params map[string]any) (computertarget.Receipt, error) {
	f.t.Helper()

	f.methods = append(f.methods, method)
	if params["session"] != "synthetic" {
		f.t.Fatal("wrong native session")
	}
	if f.after != nil {
		f.after()
	}
	if f.fault == "authentication" {
		return computertarget.Receipt{}, errors.Join(computertarget.ErrAuthenticationUnavailable, errors.New("PRIVATE token"))
	}
	if f.fault == "connection" {
		return computertarget.Receipt{}, errors.New("PRIVATE 401 device_offline")
	}
	if f.fault == "offline" || f.fault == "runtime_unavailable" {
		code := f.fault
		if code == "offline" {
			code = "device_offline"
		}
		v, _ := json.Marshal(map[string]any{"execution": "not_started", "error": map[string]any{"code": code, "private": "SECRET"}})
		var receipt computertarget.Receipt
		_ = json.Unmarshal(v, &receipt)
		err := computertarget.ErrNativeUnavailable
		if code == "device_offline" {
			err = computertarget.ErrDeviceOffline
		}
		return receipt, errors.Join(computertarget.ErrRejected, err)
	}
	var body any
	switch method {
	case "workspace.list":
		items := []any{map[string]any{"workspace_id": f.refs.WorkspaceID, "label": "Synthetic workspace", "pane_count": 2, "agent_status": "done", "tokens": "SECRET", "worktree": map[string]string{"path": "PRIVATE"}}}
		if f.fault == "workspace_missing" {
			items = []any{}
		}
		body = map[string]any{"workspaces": items}
	case "pane.get":
		pane, terminal := f.refs.PaneID, f.refs.TerminalID
		if params["paneId"] == f.refs.ControlPane {
			pane, terminal = f.refs.ControlPane, f.refs.ControlTerminal
		}
		if params["paneId"] != pane {
			f.t.Fatal("caller-supplied pane")
		}
		if f.fault == "pane_missing" || f.fault == "control_missing" && pane == f.refs.ControlPane {
			return envelope(map[string]any{"nativeError": map[string]any{"execution": "rejected", "error": map[string]any{"code": "native_error", "native": map[string]string{"code": "pane_not_found", "message": "SECRET"}}}}), nil
		}
		if f.fault == "mismatch" {
			terminal = "other-invocation"
		}
		body = map[string]any{"pane": map[string]any{"pane_id": pane, "terminal_id": terminal, "workspace_id": f.refs.WorkspaceID, "cwd": "PRIVATE", "tokens": "SECRET"}}
	case "agent.get":
		if params["name"] != f.refs.PaneID {
			f.t.Fatal("recovery relied on volatile agent alias")
		}
		body = map[string]any{"agent": map[string]any{"pane_id": f.refs.PaneID, "terminal_id": f.refs.TerminalID, "workspace_id": f.refs.WorkspaceID, "agent_status": "done", "agent_session": map[string]string{"value": "PRIVATE"}}}
	default:
		f.t.Fatalf("observation dispatched non-read method %s", method)
	}
	session := "synthetic"
	if f.fault == "wrong_session" {
		session = "foreign"
	}
	return envelope(map[string]any{"session": session, "result": body}), nil
}

func recoveryFixture(t *testing.T) (*Source, *fixtureStore, *observationTransport, string) {
	t.Helper()
	return recoveryFixtureWithResult(t, func(t *testing.T, c *mcp.ClientSession, _ *fixtureStore, id string) Result {
		return batchResultUntilReady(t, c, id)
	})
}

func recoveryFixtureFromRecord(t *testing.T, historical bool) (*Source, *fixtureStore, *observationTransport, string) {
	t.Helper()
	return recoveryFixtureWithResult(t, func(t *testing.T, c *mcp.ClientSession, store *fixtureStore, id string) Result {
		if historical {
			persistLegacyBatchResult(t, store, id)
		} else {
			persistAcceptedRound(t, store, id)
		}
		return parseResult(t, invoke(t, c, "computer_task_result", map[string]any{"operation_id": id}, false))
	})
}

func recoveryFixtureWithResult(t *testing.T, complete func(*testing.T, *mcp.ClientSession, *fixtureStore, string) Result) (*Source, *fixtureStore, *observationTransport, string) {
	t.Helper()
	source, store, _, _ := setupBatch(t)
	c := standardClient(t, source, "pc-a", false)
	r := parseResult(t, invoke(t, c, "computer_task_submit", map[string]any{"kind": "herdr_pi_task", "model": "synthetic-model", "task": "synthetic 42"}, false))
	got := complete(t, c, store, r.ID)
	if got.PiResult == nil || got.PiResult.Outcome != "succeeded" {
		t.Fatal("missing fixture result")
	}
	var d Details
	if err := json.Unmarshal(store.records[r.ID].Details, &d); err != nil {
		t.Fatal(err)
	}
	f := &observationTransport{t: t, refs: d.Batch.Progress}
	source.service.relay = newFixtureRelay(store, permissionChecker{}, f.call)
	return source, store, f, r.ID
}

func persistAcceptedRound(t *testing.T, store *fixtureStore, id string) {
	t.Helper()
	r := store.records[id]
	var d Details
	if err := json.Unmarshal(r.Details, &d); err != nil || d.Batch == nil || len(d.Batch.Rounds) != 1 {
		t.Fatalf("missing dispatched round: %v", err)
	}
	round := &d.Batch.Rounds[0]
	if round.Number != 1 || round.PromptState != "accepted" || round.TaskFile == "" {
		t.Fatalf("invalid dispatched round: %+v", round)
	}
	round.End = &PiRoundEnd{File: "synthetic.jsonl", Line: 3, StopReason: "stop"}
	round.AcceptedAt = time.Now().UTC()
	round.Assertion = &PiAssertion{State: "none"}
	round.Cleanup = "closed"
	d.Phase, r.State = "pi_round_accepted", "completed"
	var err error
	r.Details, err = json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	store.records[id] = r
}

func observationSnapshot(t *testing.T, store *fixtureStore) []byte {
	t.Helper()
	store.mu.Lock()
	defer store.mu.Unlock()
	raw, err := json.Marshal(store.records)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestReadOnlyRecoveryPreservesVerifiedResultsAndOriginalRecords(t *testing.T) {
	for _, fault := range []string{"", "authentication", "connection", "offline", "runtime_unavailable", "workspace_missing", "pane_missing", "control_missing", "mismatch", "wrong_session"} {
		t.Run(fault, func(t *testing.T) {
			source, store, f, id := recoveryFixtureFromRecord(t, true)
			f.fault = fault
			before := observationSnapshot(t, store)
			c := standardClient(t, source, "pc-a", false)
			raw := invoke(t, c, "computer_task_recover", map[string]any{"operation_id": id}, false)
			var wire struct {
				Computer Recovery `json:"computer"`
			}
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			got := wire.Computer
			if got.PiResult != "succeeded" || got.ProcessState != "exited" || got.BusinessOutcome != "unknown" || got.ResultReason != "verified_persisted_result" || got.ResultSummary == nil {
				t.Fatalf("lost verified facts: %+v", got)
			}
			if !bytes.Equal(before, observationSnapshot(t, store)) || strings.Contains(string(raw), "SECRET") || strings.Contains(string(raw), "PRIVATE") {
				t.Fatal("read mutated operation or exposed unprojected data")
			}
			availability := map[string]string{"authentication": "authentication_unavailable", "connection": "connection_unavailable", "offline": "offline", "runtime_unavailable": "runtime_unavailable"}[fault]
			if availability != "" && got.Native.Availability != availability {
				t.Fatalf("availability=%s", got.Native.Availability)
			}
			reason := map[string]string{"workspace_missing": "workspace_missing", "pane_missing": "execution_pane_missing", "control_missing": "control_pane_missing", "mismatch": "execution_pane_mismatch"}[fault]
			if reason != "" && got.Native.Reason != reason {
				t.Fatalf("reason=%s", got.Native.Reason)
			}
			if fault == "" && (got.Native.Match != "observed" || got.Native.AgentStatus != "done") {
				t.Fatalf("original references not observed: %+v", got.Native)
			}
		})
	}
}

func TestReadOnlyRecoveryNeverInfersCompletionOrRewritesLegacyReceipt(t *testing.T) {
	for _, mode := range []string{"missing", "legacy", "mismatch", "cancel", "invalid_identity"} {
		t.Run(mode, func(t *testing.T) {
			source, store, f, id := recoveryFixtureFromRecord(t, mode == "legacy" || mode == "mismatch")
			r := store.records[id]
			var d Details
			_ = json.Unmarshal(r.Details, &d)
			switch mode {
			case "legacy":
				d.Batch.Progress.CompletionVersion = 0
				d.Batch.Receipt.Completion = nil
				d.Batch.Result = nil
			case "mismatch":
				d.Batch.Receipt.Attempt = strings.Repeat("b", 32)
			case "invalid_identity":
				d.Batch.Progress.Attempt = "SECRET"
				d.Batch.Progress.PiSessionID = `C:\PRIVATE\session.jsonl`
			default:
				d.Batch.Receipt = nil
				r.State = "unknown"
			}
			if mode == "cancel" {
				r.CancelRequested = true
			}
			r.Details, _ = json.Marshal(d)
			store.records[id] = r
			before := observationSnapshot(t, store)
			raw := invoke(t, standardClient(t, source, "pc-a", false), "computer_task_recover", map[string]any{"operation_id": id}, false)
			var wire struct {
				Computer Recovery `json:"computer"`
			}
			_ = json.Unmarshal(raw, &wire)
			got := wire.Computer
			if mode == "invalid_identity" && (got.Attempt != "" || got.PiSessionID != "" || strings.Contains(string(raw), "PRIVATE") || strings.Contains(string(raw), "SECRET")) {
				t.Fatal("malformed identity reflected private text")
			}
			if got.PiResult != "unknown" || got.BusinessOutcome != "unknown" || got.ResultSummary != nil || got.Native.AgentStatus != "done" || !bytes.Equal(before, observationSnapshot(t, store)) {
				t.Fatalf("fabricated new receipt from native done: %+v", got)
			}
			if mode == "cancel" && (!got.CancelRequested || got.ProcessState != "unknown") {
				t.Fatal("cancel intent became termination")
			}
			if mode == "legacy" && (got.ProcessState != "exited" || got.ResultReason != "legacy_result_protocol") {
				t.Fatal("legacy process fact lost")
			}
			if len(f.methods) != 4 {
				t.Fatal("unexpected observation calls")
			}
		})
	}
}

func TestWorkspaceDiscoveryAndRecoveryRejectScopeAndLateRevocation(t *testing.T) {
	source, store, f, id := recoveryFixtureFromRecord(t, false)
	b := toolcontext.ComputerBinding{BotID: "bot-a", UserID: "user-a", SessionID: "thread-a", TargetID: "pc-a", RunID: "run-a"}
	for _, field := range []string{"bot", "user", "session", "target", "revoked", "fingerprint"} {
		t.Run(field, func(t *testing.T) {
			bad := b
			mount := store.mounts["pc-a"]
			switch field {
			case "bot":
				bad.BotID = "bot-b"
			case "user":
				bad.UserID = "user-b"
			case "session":
				bad.SessionID = "thread-b"
			case "target":
				bad.TargetID = "pc-b"
			case "revoked":
				store.revoked = true
			case "fingerprint":
				target := fixtureTarget(mount)
				target.Session = "other"
				m := mount
				m.RuntimeProviderConfig = fixtureConfig(target)
				store.mounts["pc-a"] = m
			}
			before := len(f.methods)
			_, err := source.service.Recover(t.Context(), bad, id)
			store.revoked = false
			store.mounts["pc-a"] = mount
			if err == nil || len(f.methods) != before {
				t.Fatal("foreign observation reached PC")
			}
		})
	}
	c := standardClient(t, source, "pc-a", false)
	before := observationSnapshot(t, store)
	invoke(t, c, "computer_workspaces", map[string]any{"target_id": "pc-b"}, true)
	plain := invoke(t, c, "computer_task_recover", map[string]any{"operation_id": id}, false)
	withExtra := invoke(t, c, "computer_task_recover", map[string]any{"operation_id": id, "pane_id": "forged"}, false)
	if !bytes.Equal(plain, withExtra) {
		t.Fatal("an unknown pane_id changed the authorized recovery")
	}
	listing := invoke(t, c, "computer_workspaces", map[string]any{}, false)
	if !strings.Contains(string(listing), "Synthetic workspace") || strings.Contains(string(listing), "PRIVATE") || strings.Contains(string(listing), "SECRET") || !bytes.Equal(before, observationSnapshot(t, store)) {
		t.Fatal("bad workspace projection")
	}
	for _, tool := range []string{"computer_workspaces", "computer_task_recover"} {
		store.revoked = false
		f.after = func() { store.revoked = true }
		args := map[string]any{}
		if tool == "computer_task_recover" {
			args["operation_id"] = id
		}
		invoke(t, c, tool, args, true)
	}
	store.revoked = false
	f.after = nil
	// NAS may choose an explicitly authorized PC, never an ungranted one.
	nas := standardClient(t, source, "native", false)
	invoke(t, nas, "computer_workspaces", map[string]any{"target_id": "pc-a"}, false)
	invoke(t, nas, "computer_workspaces", map[string]any{"target_id": "missing"}, true)
}
