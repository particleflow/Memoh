package nativeherdr

import (
	"context"
	"testing"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/workspace/bridge"
	pb "github.com/felinics/memoh/internal/workspace/bridgepb"
)

func TestHerdrAlignWrapperRunsFromHandshakeRoot(t *testing.T) {
	for _, tc := range []struct{ name, root string }{
		{"handshake-root", `D:\Endpoint\data\tasks`},
		{"missing-handshake-root", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := syntheticTarget()
			runtime := &recordingRuntime{respond: func(stream pb.ContainerService_ExecServer) error {
				if err := stream.Send(out(pb.ExecOutput_STDOUT, `{"running":true,"status":"running"}`)); err != nil {
					return err
				}
				return stream.Send(exited(0))
			}}
			client := runtimeClient(t, runtime)
			executor := NewExecutor(func(context.Context, computertarget.Scope, computertarget.Target) (*bridge.Client, bridge.WorkspaceInfo, error) {
				return client, bridge.WorkspaceInfo{Backend: bridge.WorkspaceBackendRemote, OS: "win32", DefaultWorkDir: tc.root}, nil
			})
			scope := computertarget.Scope{BotID: "bot", TargetID: "mount", UserID: "user"}
			_, err := executor.Invoke(t.Context(), scope, target, "status.server", map[string]any{"session": target.Session})
			if tc.root == "" {
				if err == nil || runtime.calls.Load() != 0 {
					t.Fatalf("missing handshake root allowed CLI call: err=%v calls=%d", err, runtime.calls.Load())
				}
				return
			}
			runtime.mu.Lock()
			defer runtime.mu.Unlock()
			if err != nil || runtime.config.GetWorkDir() != tc.root {
				t.Fatalf("wrapper cwd=%q, want handshake root %q, err=%v", runtime.config.GetWorkDir(), tc.root, err)
			}
		})
	}
}
