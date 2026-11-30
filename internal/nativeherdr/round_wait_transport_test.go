package nativeherdr

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/workspace/bridge"
	pb "github.com/felinics/memoh/internal/workspace/bridgepb"
)

func roundWaitTransportFixture(t *testing.T, respond func(pb.ContainerService_ExecServer) error) (*Executor, *recordingRuntime) {
	t.Helper()
	runtime := &recordingRuntime{respond: respond}
	client := runtimeClient(t, runtime)
	executor := NewExecutor(func(context.Context, computertarget.Scope, computertarget.Target) (*bridge.Client, bridge.WorkspaceInfo, error) {
		return client, bridge.WorkspaceInfo{Backend: bridge.WorkspaceBackendRemote, OS: "win32", DefaultWorkDir: syntheticTarget().WorkDir}, nil
	})
	return executor, runtime
}

func captureRoundWaitCommand(t *testing.T, method string, params map[string]any) (*pb.ExecInput, []byte) {
	t.Helper()
	executor, runtime := roundWaitTransportFixture(t, func(s pb.ContainerService_ExecServer) error {
		if err := s.Send(out(pb.ExecOutput_STDOUT, `{"event":"round_end"}`)); err != nil {
			return err
		}
		return s.Send(exited(0))
	})
	scope := computertarget.Scope{BotID: "bot", TargetID: "mount", UserID: "user"}
	target := syntheticTarget()
	target.BashPath = `C:\Synthetic\Git\usr\bin\bash.exe`
	receipt, err := executor.Invoke(t.Context(), scope, target, method, params)
	if err != nil || receipt.Execution != "accepted" || runtime.calls.Load() != 1 {
		t.Fatalf("%s: receipt=%+v err=%v calls=%d", method, receipt, err, runtime.calls.Load())
	}
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	return runtime.config, runtime.input
}

func TestCommandsFitTheInterpreterLineLimit(t *testing.T) {
	date, _ := captureRoundWaitCommand(t, "pi.task.date", nil)
	wait, _ := captureRoundWaitCommand(t, "pi.round.wait", nil)
	registration, _ := captureRoundWaitCommand(t, "pi.round.enqueue-result", map[string]any{"script": "exec >/dev/null 2>&1\n"})
	// The connector starts commands via cmd.exe /d /s /c. The measured limit
	// is 8,191 characters, so leave room by enforcing an 8,000-character limit.
	for _, tc := range []struct{ name, command string }{
		{"cli", encodedPowerShell()},
		{"registration", registration.GetCommand()},
		{"bash", bashRunCommand},
		{"date", date.GetCommand()},
		{"wait", wait.GetCommand()},
	} {
		t.Logf("%s command length = %d", tc.name, len(tc.command))
		if len(tc.command) > 8000 {
			t.Errorf("%s command length %d exceeds 8000", tc.name, len(tc.command))
		}
	}
}

func TestRoundWaitTravelsOnStandardInput(t *testing.T) {
	t.Run("script_and_params", func(t *testing.T) {
		const promptIdleMS, idleMS = computertarget.PromptIdleMS, computertarget.RoundIdleMS
		args := map[string]any{"directory": `C:\Synthetic\sessions`, "sessionId": "fixture-id", "prompt": "fixture prompt", "afterLine": 3, "idleAlready": true, "promptIdleMs": promptIdleMS, "idleMs": idleMS}
		config, input := captureRoundWaitCommand(t, "pi.round.wait", args)
		if strings.Contains(config.GetCommand(), "round_created") || config.GetTimeoutSeconds() != -1 {
			t.Error("bridge command contains the watcher script or has a timeout")
		}
		var payload struct {
			Script string         `json:"script"`
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal(input, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Script != roundWaitPowerShell || !strings.Contains(payload.Script, "round_created") {
			t.Error("stdin does not carry the watcher script")
		}
		want := map[string]any{"directory": args["directory"], "session_id": args["sessionId"], "prompt": args["prompt"], "after_line": float64(3), "idle_already": args["idleAlready"], "prompt_idle_ms": float64(promptIdleMS), "idle_ms": float64(idleMS)}
		if !reflect.DeepEqual(payload.Params, want) {
			t.Errorf("stdin params = %#v, want %#v", payload.Params, want)
		}
	})
	for _, tc := range []struct {
		name, stdout, evidence string
		code                   int32
		wantErr                error
	}{
		{"nonzero_empty_output", "", "null", 1, computertarget.ErrRejected},
		{"nonzero_json_output", `{"event":"error"}`, `{"event":"error"}`, 2, computertarget.ErrRejected},
		{"zero_invalid_output", "not json", "", 0, computertarget.ErrUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const stderr = `C:\Synthetic\diagnostic`
			executor, _ := roundWaitTransportFixture(t, func(s pb.ContainerService_ExecServer) error {
				if tc.stdout != "" {
					if err := s.Send(out(pb.ExecOutput_STDOUT, tc.stdout)); err != nil {
						return err
					}
				}
				if err := s.Send(out(pb.ExecOutput_STDERR, stderr)); err != nil {
					return err
				}
				return s.Send(exited(tc.code))
			})
			scope := computertarget.Scope{BotID: "bot", TargetID: "mount", UserID: "user"}
			receipt, err := executor.Invoke(t.Context(), scope, syntheticTarget(), "pi.round.wait", nil)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("wait error = %v, want %v", err, tc.wantErr)
			}
			if tc.code == 0 {
				if receipt.Execution != "" || len(receipt.Result) != 0 {
					t.Fatalf("invalid output returned a receipt: %+v", receipt)
				}
				return
			}
			var result map[string]json.RawMessage
			want, _ := json.Marshal(map[string]any{"exit_code": tc.code, "evidence": json.RawMessage(tc.evidence), "stderr_bytes": len(stderr)})
			if receipt.Execution != "rejected" || json.Unmarshal(receipt.Result, &result) != nil || string(receipt.Result) != string(want) {
				t.Fatalf("wait receipt = %q %s, want rejected %s", receipt.Execution, receipt.Result, want)
			}
		})
	}
}
