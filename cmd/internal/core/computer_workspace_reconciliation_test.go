package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"testing"

	"github.com/felinics/memoh/internal/computertask"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/toolcontext"
)

func TestWorkspaceClaimsOnlyBatchWorkspaces(t *testing.T) {
	var operations []computertask.Details
	err := json.Unmarshal([]byte(`[
		{"foreground":{"workspace_label":"foreground-label","workspace_id":"foreground-id"}},
		{"batch":{"progress":{"attempt":"active"},"rounds":[
			{"assertion":{"state":"running","workspace_label":"old-round"}},
			{"assertion":{"state":"running","workspace_label":"active-assertion"}}
		]}},
		{"batch":{"progress":{"attempt":"finished"},"rounds":[
			{"assertion":{"state":"passed","workspace_label":"finished-assertion"}}
		]}},
		{"batch":{"progress":{"attempt":"no-label"},"rounds":[{"assertion":{"state":"running"}}]}}
	]`), &operations)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"memoh-batch-active":   true,
		"memoh-batch-finished": true,
		"memoh-batch-no-label": true,
	}
	if got := workspaceClaims(operations); !maps.Equal(got, want) {
		t.Fatalf("claims=%v, want %v", got, want)
	}
}

func TestReconcileConnectedUsesRuntimeOwnerMounts(t *testing.T) {
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	const runtimeID, ownerID = "runtime-a", "owner-a"
	for _, name := range []string{"matching_mount", "unreadable_mounts"} {
		t.Run(name, func(t *testing.T) {
			output.Reset()
			var readCalls int
			var calls []toolcontext.ComputerBinding
			host := &delegationHost{
				listRuntimeOwnerGrants: func(_ context.Context, owner string) ([]dbstore.BotRemoteRuntimeBindingRecord, error) {
					readCalls++
					if owner != ownerID {
						t.Fatalf("read grants for owner %q, want %q", owner, ownerID)
					}
					if name == "unreadable_mounts" {
						return nil, errors.New("mount lookup failed")
					}
					return []dbstore.BotRemoteRuntimeBindingRecord{
						{RuntimeID: "runtime-b", BotID: "bot-b", ID: "mount-b"},
						{RuntimeID: runtimeID, BotID: "bot-a", ID: "mount-a"},
					}, nil
				},
				reconcileTarget: func(_ context.Context, binding toolcontext.ComputerBinding) { calls = append(calls, binding) },
			}
			host.reconcileConnected(t.Context(), runtimeID, ownerID)
			if readCalls != 1 {
				t.Fatalf("mount lookups=%d, want 1", readCalls)
			}
			if name == "matching_mount" {
				want := toolcontext.ComputerBinding{BotID: "bot-a", UserID: ownerID, TargetID: "mount-a"}
				if len(calls) != 1 || calls[0] != want || output.Len() != 0 {
					t.Fatalf("reconciliations=%+v log=%s", calls, &output)
				}
				return
			}
			var fields map[string]any
			err := json.Unmarshal(output.Bytes(), &fields)
			if len(calls) != 0 || err != nil || len(fields) != 4 || fields["msg"] != "workspace reconciliation mounts unreadable" || fields["runtime"] != runtimeID {
				t.Fatalf("reconciliations=%+v log=%s decode=%v", calls, &output, err)
			}
		})
	}
}
