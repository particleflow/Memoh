package computertarget

import (
	"context"
	"regexp"
	"strings"
	"testing"
)

func TestHerdrAlignPiWaitsForItsEditorBeforePrompt(t *testing.T) {
	for _, ready := range []bool{false, true} {
		name := "unready"
		if ready {
			name = "ready"
		}
		t.Run(name, func(t *testing.T) {
			f := newBatchResumeRelayFixture(t)
			f.progress.Phase = ""
			const taskFile = `C:\Synthetic\attempts\sample\task.txt`
			const pane = "root-pane"
			var waited, started, prompted int
			var agent, cwd string
			f.service.SetNativeCaller(func(_ context.Context, _ Scope, target Target, method string, args map[string]any) (Receipt, error) {
				if method == "status.server" {
					return fixtureReceipt(map[string]any{"execution": "accepted", "result": map[string]any{"running": true, "status": "running", "session": target.Session}}), nil
				}
				var body map[string]any
				switch method {
				case "workspace.list":
					body = map[string]any{"workspaces": []any{}}
				case "agent.list":
					body = map[string]any{"agents": []any{}}
				case "workspace.create":
					cwd, _ = args["cwd"].(string)
					body = map[string]any{"workspace": map[string]any{"workspace_id": "w1", "label": args["label"]}, "root_pane": map[string]any{"pane_id": pane, "workspace_id": "w1", "terminal_id": "t1", "cwd": target.WorkDir + "\\"}}
				case "tab.create":
					body = map[string]any{"root_pane": map[string]any{"pane_id": "control", "workspace_id": "w1", "terminal_id": "t2"}}
				case "pane.wait-output":
					waited++
					pattern, _ := args["regex"].(string)
					if args["paneId"] != pane || args["lines"] != 1 || pattern != "^PS "+regexp.QuoteMeta(cwd)+">$" {
						t.Fatalf("incorrect shell readiness check: %v", args)
					}
					body = map[string]any{"type": "output_matched", "matched_line": "PS " + target.WorkDir + ">"}
				case "agent.start":
					started++
					agent, _ = args["name"].(string)
					if waited != 1 || agent == "" || args["paneId"] != pane {
						t.Fatalf("start before shell readiness or on wrong pane: %v", args)
					}
					body = map[string]any{"agent": map[string]any{"name": agent, "pane_id": pane, "agent_status": "idle", "interactive_ready": ready}}
				case "agent.prompt":
					prompted++
					if !ready || started != 1 || args["name"] != agent {
						t.Fatalf("input before editor readiness or to wrong agent: %v", args)
					}
					matches := 0
					for _, value := range args {
						if text, ok := value.(string); ok && strings.Contains(text, taskFile) && !strings.ContainsAny(text, "\r\n") {
							matches++
						}
					}
					if matches != 1 {
						t.Fatal("expected one line that references the task file")
					}
					body = map[string]any{"type": "agent_prompted"}
				default:
					return Receipt{}, ErrUnknown
				}
				return fixtureReceipt(map[string]any{"execution": "accepted", "result": map[string]any{"result": body, "session": target.Session}}), nil
			})
			_, err := f.service.SubmitBatch(t.Context(), request().Scope, taskFile, ".", "fixture", f.progress, func(BatchProgress) error { return nil })
			if waited != 1 || started != 1 || (ready && (prompted != 1 || err != nil)) || (!ready && prompted != 0) {
				t.Fatalf("ready=%v wait=%d start=%d prompts=%d err=%v", ready, waited, started, prompted, err)
			}
		})
	}
}
