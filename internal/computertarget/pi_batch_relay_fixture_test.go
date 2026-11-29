package computertarget

import (
	"context"
	"encoding/json"
	"testing"
)

// All receipts below are synthetic official CLI envelopes. This fixture has
// no Runtime connection, Herdr process, OAuth credentials, or model provider.
type batchResumeRelayFixture struct {
	t        *testing.T
	service  *Service
	progress BatchProgress
	target   Target
	calls    []string
	counts   map[string]int
	writes   []string
	tweak    func(string, int, map[string]any)
}

func newBatchResumeRelayFixture(t *testing.T) *batchResumeRelayFixture {
	t.Helper()
	s, store, mcp := serviceFixture(t)
	profile := syntheticNativeProfile()
	const taskRoot = `C:\Synthetic`
	s.SetTaskRoot(func(string) (string, error) { return taskRoot, nil })
	store.record.RuntimeID, store.record.RuntimeProvider = syntheticNativeID, "memoh"
	store.record.RuntimeProviderConfig, _ = json.Marshal(map[string]any{"herdr": profile})
	target, err := profile.target(syntheticNativeID)
	if err != nil {
		t.Fatal(err)
	}
	target.WorkDir = taskRoot
	p := batchFixtureProgress()
	p.WorkspaceID, p.PaneID, p.TerminalID = "", "", ""
	p.Phase = "batch_creating_workspace"
	f := &batchResumeRelayFixture{t: t, service: s, target: target, progress: p, counts: map[string]int{}}
	s.SetNativeCaller(f.call)
	t.Cleanup(func() {
		if len(mcp.calls) != 0 {
			t.Fatal("recovery used MCP/OAuth")
		}
	})
	return f
}

func (f *batchResumeRelayFixture) pane(pi bool) map[string]any {
	id, terminal, tab := "control", "control-terminal", "control-tab"
	if pi {
		id, terminal, tab = "job", "job-terminal", "job-tab"
	}
	return map[string]any{"pane_id": id, "workspace_id": "w-synthetic", "terminal_id": terminal, "tab_id": tab, "cwd": f.target.WorkDir}
}

func (f *batchResumeRelayFixture) call(_ context.Context, _ Scope, target Target, method string, params map[string]any) (Receipt, error) {
	f.calls = append(f.calls, method)
	f.counts[method]++
	if target != f.target || params["session"] != f.target.Session {
		f.t.Fatal("target or session changed")
	}
	count := 1
	ws := map[string]any{"workspace_id": "w-synthetic", "label": "memoh-batch-" + f.progress.Attempt, "active_tab_id": "control-tab", "tab_count": count, "pane_count": count}
	var body map[string]any
	switch method {
	case "workspace.list":
		body = map[string]any{"type": "workspace_list", "workspaces": []any{ws}}
	case "workspace.get":
		if params["workspaceId"] != "w-synthetic" {
			f.t.Fatal("guessed workspace reference")
		}
		body = map[string]any{"type": "workspace_info", "workspace": ws}
	case "pane.list":
		body = map[string]any{"type": "pane_list", "panes": []any{f.pane(false)}}
	case "agent.list":
		body = map[string]any{"type": "agent_list", "agents": []any{}}
	case "pane.get":
		id := params["paneId"]
		if id != "control" && id != "job" {
			f.t.Fatal("guessed pane reference")
		}
		body = map[string]any{"type": "pane_info", "pane": f.pane(id == "job")}
	default:
		f.t.Fatalf("unexpected operation: %s", method)
	}
	envelope := map[string]any{"session": target.Session, "result": body}
	if f.tweak != nil {
		f.tweak(method, f.counts[method], envelope)
	}
	raw, _ := json.Marshal(envelope)
	return Receipt{Execution: "accepted", RequestID: "synthetic-cli-receipt", Result: raw}, nil
}
