package computertarget

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The fixture models the native outcome envelopes. It does
// not claim to run Herdr or PowerShell; real Windows acceptance is separate.
type fixture struct {
	t              *testing.T
	target         Target
	grants         map[Scope]bool
	labels         map[string]string
	calls          []string
	runs           int
	params         map[string]any
	output         string
	exit           int
	truncated      bool
	submitErr      bool
	nativeRejected bool
	afterSubmit    func()
}

func newFixture(t *testing.T) (*fixture, *Executor) {
	f := &fixture{t: t, target: Target{NativeRuntimeID: "runtime", ConnectionID: "runtime", DeviceID: "device", InstanceID: "windows", Session: "default", WorkDir: `C:\synthetic`, BashPath: `C:\Synthetic\Git\bin\bash.exe`}, grants: map[Scope]bool{{"bot-a", "mount-a", "user"}: true, {"bot-b", "mount-b", "user"}: true}, output: "synthetic result"}
	c := NewClient(func(_ context.Context, scope Scope) (Target, error) {
		if !f.grants[scope] {
			return Target{}, errors.New("permission denied")
		}
		return f.target, nil
	}, f.call)
	return f, NewExecutor(c)
}

func (f *fixture) call(ctx context.Context, _ Scope, target Target, method string, params map[string]any) (Receipt, error) {
	f.t.Helper()
	if target != f.target || target.NativeRuntimeID == "" {
		f.t.Fatal("native target changed")
	}
	f.calls = append(f.calls, method)
	switch method {
	case "status.server":
		if params["session"] != target.Session {
			f.t.Fatal("native session changed")
		}
		return fixtureReceipt(map[string]any{"execution": "accepted", "result": map[string]any{"running": true, "status": "running", "session": target.Session}}), nil
	case "bash.run":
		f.runs++
		f.params = params
		if f.afterSubmit != nil {
			f.afterSubmit()
		}
		if ctx.Err() != nil || f.submitErr {
			return Receipt{}, ErrUnknown
		}
		if f.nativeRejected {
			return Receipt{Execution: "rejected"}, nil
		}
		payload, _ := json.Marshal(map[string]any{"output_base64": base64.StdEncoding.EncodeToString([]byte(f.output)), "exit_code": f.exit, "truncated": f.truncated})
		return fixtureReceipt(map[string]any{"execution": "accepted", "requestId": "synthetic-request", "result": map[string]any{"stdout": string(payload) + "\n"}}), nil
	default:
		f.t.Fatalf("unexpected native method %s", method)
		return Receipt{}, ErrUnknown
	}
}

func fixtureReceipt(value any) Receipt {
	raw, _ := json.Marshal(value)
	var receipt Receipt
	_ = json.Unmarshal(raw, &receipt)
	return receipt
}

func request() Request {
	return Request{Scope: Scope{"bot-a", "mount-a", "user"}, Command: "printf 'synthetic\\n'", Timeout: time.Second}
}

func TestExecuteReturnsTheWrapperResultAndKeepsExitCode(t *testing.T) {
	f, e := newFixture(t)
	f.exit, f.truncated = 7, true
	req := request()
	req.WorkDir = `C:\synthetic\child`
	r, err := e.Execute(t.Context(), req)
	if err != nil || r.State != "completed" || r.ExitCode == nil || *r.ExitCode != 7 || !r.Truncated || r.Output != "synthetic result" || r.CleanupRequired {
		t.Fatalf("result=%+v err=%v", r, err)
	}
	want := map[string]any{"bash": f.target.BashPath, "script": bashScript(req.Command), "cwd": req.WorkDir}
	if f.runs != 1 || !reflect.DeepEqual(f.calls, []string{"status.server", "bash.run"}) || !reflect.DeepEqual(f.params, want) {
		t.Fatalf("calls=%v submissions=%d params=%v", f.calls, f.runs, f.params)
	}
}

func TestExecuteRejectsCrossBotMountBeforeAnyRemoteCall(t *testing.T) {
	f, e := newFixture(t)
	req := request()
	req.Scope = Scope{"bot-b", "mount-a", "user"}
	r, err := e.Execute(t.Context(), req)
	if err == nil || r.State != "not_started" || len(f.calls) != 0 {
		t.Fatalf("result=%+v err=%v calls=%v", r, err, f.calls)
	}
}

func TestExecuteLostSubmissionResponseNeverRetriesOrReportsSuccess(t *testing.T) {
	f, e := newFixture(t)
	f.submitErr = true
	r, err := e.Execute(t.Context(), request())
	if !errors.Is(err, ErrUnknown) || r.State != "unknown" || r.ExitCode != nil || f.runs != 1 || len(f.calls) != 2 || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatalf("result=%+v err=%v calls=%v", r, err, f.calls)
	}
}

func TestExecuteNativeRejectionRetainsUnknownOutcome(t *testing.T) {
	f, e := newFixture(t)
	f.nativeRejected = true
	r, err := e.Execute(t.Context(), request())
	if !errors.Is(err, ErrUnknown) || r.State != "unknown" || r.ExitCode != nil || f.runs != 1 || len(f.calls) != 2 {
		t.Fatalf("result=%+v err=%v calls=%v", r, err, f.calls)
	}
}

func TestUnsupportedExecOptionsNeverReachRelay(t *testing.T) {
	for _, change := range []func(*Request){func(r *Request) { r.Stdin = []byte("x") }, func(r *Request) { r.Env = []string{"X=Y"} }, func(r *Request) { r.PTY = true }, func(r *Request) { r.Background = true }} {
		f, e := newFixture(t)
		req := request()
		change(&req)
		r, err := e.Execute(t.Context(), req)
		if !errors.Is(err, ErrUnsupported) || r.State != "not_started" || len(f.calls) != 0 {
			t.Fatalf("result=%+v err=%v calls=%v", r, err, f.calls)
		}
	}
}

func TestUnavailableTargetHasNoNativeFallback(t *testing.T) {
	f, e := newFixture(t)
	e.client.callNative = func(context.Context, Scope, Target, string, map[string]any) (Receipt, error) {
		return Receipt{}, errors.Join(ErrUnknown, errors.New("offline PRIVATE"))
	}
	r, err := e.Execute(t.Context(), request())
	if !errors.Is(err, ErrUnknown) || r.State != "not_started" || f.runs != 0 {
		t.Fatalf("result=%+v err=%v", r, err)
	}
}

func TestCompletionRejectsMalformedOrAmbiguousEvidence(t *testing.T) {
	for _, stdout := range []string{"%%%", `{"output_base64":"b2s="}`, "MEMOH_other:ignored:END_other"} {
		if _, err := parseCompletion(stdout); !errors.Is(err, ErrUnknown) {
			t.Fatalf("accepted ambiguous evidence: %v", err)
		}
	}
}
