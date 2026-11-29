package computertask

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"testing"

	"github.com/felinics/memoh/internal/computertarget"
)

const orphanWorkspaceLabel = "memoh-00112233445566778899aabbccddeeff"

func reconcileWorkspaceList(present bool) computertarget.Receipt {
	rows := []map[string]string{}
	if present {
		rows = append(rows, map[string]string{"workspace_id": "orphan", "label": orphanWorkspaceLabel})
	}
	return envelope(map[string]any{"result": map[string]any{"workspaces": rows}})
}

func TestReconcileReadFailurePreservesLayoutAndDispatches(t *testing.T) {
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	const submitKind = "herdr_pi_task"
	for _, tc := range []struct {
		step string
		want []string
	}{
		{"workspace.list", []string{"workspace.list", "status.server", "workspace.create"}},
		{"agent.list", []string{"workspace.list", "agent.list", "status.server", "workspace.create"}},
		{"claims", []string{"workspace.list", "agent.list", "claims", "status.server", "workspace.create"}},
		{"workspace.close", []string{"workspace.list", "agent.list", "claims", "workspace.list", "agent.list", "workspace.close", "status.server", "workspace.create"}},
	} {
		t.Run(tc.step, func(t *testing.T) {
			output.Reset()
			f, service, ctx := newNativeTaskFixture(t)
			var calls []string
			service.WithWorkspaceClaims(func(context.Context, string) (map[string]bool, error) {
				calls = append(calls, "claims")
				if tc.step == "claims" {
					return nil, computertarget.ErrUnavailable
				}
				return nil, nil
			})
			service.relay.SetNativeCaller(func(_ context.Context, _ computertarget.Scope, _ computertarget.Target, method string, _ map[string]any) (computertarget.Receipt, error) {
				calls = append(calls, method)
				if method == tc.step {
					return computertarget.Receipt{}, computertarget.ErrUnavailable
				}
				switch method {
				case "workspace.list":
					return reconcileWorkspaceList(true), nil
				case "agent.list":
					return envelope(map[string]any{"result": map[string]any{"agents": []any{}}}), nil
				case "status.server":
					return envelope(map[string]any{"running": true}), nil
				case "workspace.create":
					return computertarget.Receipt{}, computertarget.ErrRejected
				default:
					t.Fatalf("unexpected native call: %s", method)
					return computertarget.Receipt{}, nil
				}
			})
			_, err := service.submit(ctx, f.binding, Submit{Kind: submitKind, Model: "synthetic-model", Task: "synthetic dispatch"})
			if !errors.Is(err, computertarget.ErrRejected) || !slices.Equal(calls, tc.want) {
				t.Errorf("dispatch did not reach workspace.create after the read failure: calls=%v err=%v", calls, err)
			}
			step := tc.step
			switch tc.step {
			case "workspace.list", "agent.list":
				step = "lists"
			case "workspace.close":
				step = "close"
			}
			var fields map[string]any
			err = json.Unmarshal(output.Bytes(), &fields)
			if err != nil || len(fields) != 6 || fields["msg"] != "workspace reconciliation stopped" || fields["target"] != f.binding.TargetID || fields["step"] != step || fields["error_class"] != "unavailable" {
				t.Errorf("expected one structured reconciliation log: %s (decode: %v)", output.Bytes(), err)
			}
		})
	}
}

func TestReconcileCloseChecksBothLists(t *testing.T) {
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	for _, tc := range []struct {
		name    string
		remains bool
		claimed bool
	}{
		{name: "gone"},
		{name: "still_present", remains: true},
		{name: "claimed", claimed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output.Reset()
			f, service, ctx := newNativeTaskFixture(t)
			service.WithWorkspaceClaims(func(context.Context, string) (map[string]bool, error) {
				return map[string]bool{orphanWorkspaceLabel: tc.claimed}, nil
			})
			present := true
			var calls []string
			service.relay.SetNativeCaller(func(_ context.Context, _ computertarget.Scope, _ computertarget.Target, method string, params map[string]any) (computertarget.Receipt, error) {
				calls = append(calls, method)
				switch method {
				case "workspace.list":
					return reconcileWorkspaceList(present), nil
				case "agent.list":
					return envelope(map[string]any{"result": map[string]any{"agents": []any{map[string]string{"workspace_id": "another-workspace"}}}}), nil
				case "workspace.close":
					if params["workspaceId"] != "orphan" {
						t.Fatalf("wrong workspace: %v", params["workspaceId"])
					}
					present = tc.remains
					return envelope(map[string]any{"result": map[string]string{"type": "workspace_closed"}}), nil
				default:
					t.Fatalf("unexpected native call: %s", method)
					return computertarget.Receipt{}, nil
				}
			})
			service.ReconcileTarget(ctx, f.binding)
			want := []string{"workspace.list", "agent.list"}
			if !tc.claimed {
				want = append(want, "workspace.list", "agent.list", "workspace.close", "workspace.list", "agent.list")
			}
			if tc.name == "gone" {
				want = append(want, "workspace.list", "agent.list")
			}
			if !slices.Equal(calls, want) {
				t.Fatalf("close verification: calls=%v, want %v", calls, want)
			}
			if tc.claimed {
				if output.Len() != 0 {
					t.Fatalf("unexpected log without a close: %s", &output)
				}
				return
			}
			var fields map[string]any
			if err := json.Unmarshal(output.Bytes(), &fields); err != nil {
				t.Fatalf("expected one reconciliation log: %s (decode: %v)", &output, err)
			}
			delete(fields, "time")
			delete(fields, "level")
			if tc.remains {
				if fields["msg"] != "workspace reconciliation stopped" {
					t.Fatalf("unexpected close failure log: %s", &output)
				}
				return
			}
			wantFields := map[string]any{
				"msg": "workspace reconciliation", "target": f.binding.TargetID, "closed": float64(1),
				"workspaces_before": float64(1), "agents_before": float64(1),
				"workspaces_after": float64(0), "agents_after": float64(1),
			}
			if !maps.Equal(fields, wantFields) {
				t.Fatalf("reconciliation counts: %v, want %v", fields, wantFields)
			}
		})
	}
}
