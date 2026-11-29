package nativeherdr

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/felinics/memoh/internal/computertarget"
	pb "github.com/felinics/memoh/internal/workspace/bridgepb"
)

func TestBashRunTravelsOnStandardInput(t *testing.T) {
	const stdout = "{\"exit_code\":0}\n"
	executor, recorded := roundWaitTransportFixture(t, func(s pb.ContainerService_ExecServer) error {
		if err := s.Send(out(pb.ExecOutput_STDOUT, stdout)); err != nil {
			return err
		}
		return s.Send(exited(0))
	})
	target := syntheticTarget()
	scope := computertarget.Scope{BotID: "bot", TargetID: "mount", UserID: "user"}
	const bash, script, cwd = `C:\Synthetic\Git\usr\bin\bash.exe`, "printf '%s\\n' 'fixture & value'\n", `D:\Synthetic\project`
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	receipt, err := executor.Invoke(ctx, scope, target, "bash.run", map[string]any{"bash": bash, "script": script, "cwd": cwd})
	if err != nil || receipt.Execution != "accepted" || recorded.calls.Load() != 1 {
		t.Fatalf("receipt=%+v err=%v calls=%d", receipt, err, recorded.calls.Load())
	}
	var result struct {
		Stdout string `json:"stdout"`
	}
	if err := json.Unmarshal(receipt.Result, &result); err != nil || result.Stdout != stdout {
		t.Fatalf("result=%s err=%v, want stdout %q", receipt.Result, err, stdout)
	}
	recorded.mu.Lock()
	defer recorded.mu.Unlock()
	if recorded.config.GetCommand() != bashRunCommand || recorded.config.GetWorkDir() != target.WorkDir {
		t.Fatal("unexpected Runtime exec command or working directory")
	}
	if timeout := recorded.config.GetTimeoutSeconds(); timeout != 30 && timeout != 31 {
		t.Fatalf("timeout=%d, want 30 or 31", timeout)
	}
	var payload map[string]string
	want := map[string]string{"executable": bash, "script": script, "cwd": cwd}
	if err := json.Unmarshal(recorded.input, &payload); err != nil || !reflect.DeepEqual(payload, want) {
		t.Fatalf("payload=%v err=%v, want %v", payload, err, want)
	}
}

func TestBashRunRejectsNonZeroExit(t *testing.T) {
	const stderr = "Bash transport failed\n"
	params := map[string]any{"bash": `C:\Synthetic\bash.exe`, "script": "exit 125\n"}
	scope := computertarget.Scope{BotID: "bot", TargetID: "mount"}
	t.Run("exit_125", func(t *testing.T) {
		executor, _ := roundWaitTransportFixture(t, func(s pb.ContainerService_ExecServer) error {
			if err := s.Send(out(pb.ExecOutput_STDERR, stderr)); err != nil {
				return err
			}
			return s.Send(exited(125))
		})
		receipt, err := executor.Invoke(t.Context(), scope, syntheticTarget(), "bash.run", params)
		if !errors.Is(err, computertarget.ErrRejected) || receipt.Execution != "rejected" {
			t.Fatalf("receipt=%+v err=%v, want rejected", receipt, err)
		}
		var result map[string]int
		want := map[string]int{"exit_code": 125, "stderr_bytes": len(stderr)}
		if err := json.Unmarshal(receipt.Result, &result); err != nil || !reflect.DeepEqual(result, want) {
			t.Fatalf("result=%s err=%v, want %v", receipt.Result, err, want)
		}
	})
	t.Run("stream_error", func(t *testing.T) {
		executor, _ := roundWaitTransportFixture(t, func(pb.ContainerService_ExecServer) error {
			return errors.New("fixture stream failed before EXIT")
		})
		receipt, err := executor.Invoke(t.Context(), scope, syntheticTarget(), "bash.run", params)
		if !errors.Is(err, computertarget.ErrUnknown) || !reflect.DeepEqual(receipt, computertarget.Receipt{}) {
			t.Fatalf("receipt=%+v err=%v, want unknown with zero receipt", receipt, err)
		}
	})
}

func TestBashRunValidatesInput(t *testing.T) {
	executor, recorded := roundWaitTransportFixture(t, func(s pb.ContainerService_ExecServer) error { return s.Send(exited(0)) })
	scope := computertarget.Scope{BotID: "bot", TargetID: "mount"}
	for _, tc := range []struct{ name, bash, script, cwd string }{
		{"invalid_bash", "bash.exe", "exit 0\n", ""},
		{"empty_script", `C:\Synthetic\bash.exe`, "", ""},
		{"invalid_cwd", `C:\Synthetic\bash.exe`, "exit 0\n", "relative"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := executor.Invoke(t.Context(), scope, syntheticTarget(), "bash.run", map[string]any{"bash": tc.bash, "script": tc.script, "cwd": tc.cwd})
			if !errors.Is(err, computertarget.ErrUnsupported) || recorded.calls.Load() != 0 {
				t.Fatalf("err=%v calls=%d, want unsupported without exec", err, recorded.calls.Load())
			}
		})
	}
}

func TestBashRunLauncherThroughCmd(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires Windows cmd.exe")
	}
	bash, err := exec.LookPath("bash.exe")
	if errors.Is(err, exec.ErrNotFound) {
		t.Skip("bash.exe not found")
	}
	if err != nil {
		t.Fatal(err)
	}
	input, err := json.Marshal(map[string]string{"executable": bash, "script": "printf '{\"ok\":1}\\n'\n", "cwd": ""})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{}
	// CmdLine exists only on Windows. Set it verbatim to preserve cmd.exe quoting.
	reflect.ValueOf(cmd.SysProcAttr).Elem().FieldByName("CmdLine").SetString(`cmd.exe /d /s /c "` + bashRunCommand + `"`)
	cmd.Stdin = strings.NewReader(string(input))
	stdout, err := cmd.Output()
	if err != nil || string(stdout) != "{\"ok\":1}\n" {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("stdout=%q err=%v stderr=%q", stdout, err, exit.Stderr)
		}
		t.Fatalf("stdout=%q err=%v", stdout, err)
	}
}
