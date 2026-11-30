package computertarget

import (
	"context"
	"testing"
)

func TestHerdrAlignForegroundStopsBeforeCreatingWhenServerIsDown(t *testing.T) {
	f, _ := newFixture(t)
	client := NewClient(func(context.Context, Scope) (Target, error) {
		return f.target, nil
	}, func(ctx context.Context, scope Scope, target Target, method string, params map[string]any) (Receipt, error) {
		if method == "status.server" {
			f.calls = append(f.calls, method)
			return fixtureReceipt(map[string]any{"execution": "accepted", "result": map[string]any{"running": false, "status": "not_running", "session": target.Session}}), nil
		}
		return f.call(ctx, scope, target, method, params)
	})
	result, err := NewExecutor(client).Execute(t.Context(), request())
	if err == nil || result.State != "not_started" || len(f.labels) != 0 || f.runs != 0 {
		t.Fatalf("stopped server allowed dispatch: state=%s err=%v layouts=%d commands=%d calls=%v", result.State, err, len(f.labels), f.runs, f.calls)
	}
	if len(f.calls) != 1 || f.calls[0] != "status.server" {
		t.Fatalf("stopped server calls=%v", f.calls)
	}
}

func TestHerdrAlignForegroundCarriesTaskDirectory(t *testing.T) {
	for _, tc := range []struct {
		name, workDir, want string
	}{
		{"relative", `job dir\雪`, `job dir\雪`},
		{"external-volume", `D:\job dir\雪`, `D:\job dir\雪`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := newFixture(t)
			var cwd any
			client := NewClient(func(context.Context, Scope) (Target, error) {
				return f.target, nil
			}, func(ctx context.Context, scope Scope, target Target, method string, params map[string]any) (Receipt, error) {
				if method == "status.server" {
					return fixtureReceipt(map[string]any{"execution": "accepted", "result": map[string]any{"running": true, "status": "running", "session": target.Session}}), nil
				}
				if method == "bash.run" {
					cwd = params["cwd"]
				}
				return f.call(ctx, scope, target, method, params)
			})
			req := request()
			req.WorkDir = tc.workDir
			result, err := NewExecutor(client).Execute(t.Context(), req)
			if err != nil || result.State != "completed" || cwd != tc.want {
				t.Fatalf("state=%s err=%v workspace cwd=%v want=%q", result.State, err, cwd, tc.want)
			}
		})
	}
}
