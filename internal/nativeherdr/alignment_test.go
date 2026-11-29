package nativeherdr

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/workspace/bridge"
	pb "github.com/felinics/memoh/internal/workspace/bridgepb"
)

func TestAlignedCommands(t *testing.T) {
	target := syntheticTarget()
	native := []any{"--model", `雪 "a"`, "--thinking", "high", "--no-mcp", "--session-dir", `C:\some dir\`, "--session-id", "id", "/hotkeys"}
	for _, tc := range []struct {
		method string
		params map[string]any
		want   []string
	}{
		{"status.server", map[string]any{}, []string{"status", "server", "--json"}},
		{"agent.start", map[string]any{"name": "p1", "paneId": "w1:p1", "argv": native}, []string{"agent", "start", "p1", "--kind", "pi", "--pane", "w1:p1", "--", "--model", `雪 "a"`, "--thinking", "high", "--no-mcp", "--session-dir", `C:\some dir\`, "--session-id", "id", "/hotkeys"}},
		{"pane.wait-output", map[string]any{"paneId": "p1", "regex": "^PS>$", "lines": 1, "source": "recent-unwrapped"}, []string{"pane", "wait-output", "p1", "--lines", "1", "--regex", "^PS>$", "--source", "recent-unwrapped"}},
		{"pane.wait-output", map[string]any{"paneId": "p1", "match": "ready", "lines": json.Number("600")}, []string{"pane", "wait-output", "p1", "--lines", "600", "--match", "ready"}},
	} {
		t.Run(tc.method, func(t *testing.T) {
			tc.params["session"] = target.Session
			got, err := buildCommand(tc.method, tc.params, target)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("argv=%q err=%v", got, err)
			}
			if tc.method == "agent.start" {
				raw, err := cliInput(target, got)
				var p cliPayload
				if err != nil || json.Unmarshal(raw, &p) != nil || !strings.Contains(p.Arguments, `"雪 \"a\""`) || !strings.Contains(p.Arguments, `"C:\some dir\\"`) {
					t.Fatalf("arguments=%q err=%v", p.Arguments, err)
				}
			}
		})
	}
}

func TestAlignedInvalid(t *testing.T) {
	target := syntheticTarget()
	for _, tc := range []struct {
		method string
		base   map[string]any
		bad    map[string][]any
	}{
		{"status.server", map[string]any{}, map[string][]any{"name": {"override"}, "session": {"", strings.Repeat("s", 65), "bad\n"}}},
		{"agent.start", map[string]any{"name": "p1", "paneId": "p1", "argv": []string{}}, map[string][]any{"name": {"", "bad name", strings.Repeat("a", 33)}, "paneId": {"", "p\n", strings.Repeat("p", 129)}, "argv": {[]any{1}, []string{"--session", "other"}, []string{"--session=other"}}}},
		{"pane.wait-output", map[string]any{"paneId": "p1", "regex": "ok", "lines": 1}, map[string][]any{"paneId": {"", "--flag", strings.Repeat("p", 129)}, "regex": {"", "x\x00"}, "match": {"both"}, "lines": {0, 1.5}, "source": {"detection"}}},
	} {
		for key, values := range tc.bad {
			for _, v := range values {
				p := maps.Clone(tc.base)
				p["session"] = target.Session
				p[key] = v
				if _, err := buildCommand(tc.method, p, target); err == nil {
					t.Errorf("accepted %s %s=%v", tc.method, key, v)
				}
			}
		}
		for _, key := range []string{"name", "paneId"} {
			if _, ok := tc.base[key]; ok {
				p := maps.Clone(tc.base)
				p["session"] = target.Session
				delete(p, key)
				if _, err := buildCommand(tc.method, p, target); err == nil {
					t.Errorf("accepted missing %s", key)
				}
			}
		}
	}
}

func TestAlignedNativeInput(t *testing.T) {
	target := syntheticTarget()
	for _, arg := range []string{"nul\x00", "invalid\xff"} {
		params := map[string]any{"session": target.Session, "name": "p1", "paneId": "p1", "argv": []string{arg}}
		argv, err := buildCommand("agent.start", params, target)
		if err != nil {
			t.Errorf("buildCommand(%q): %v", arg, err)
			continue
		}
		if _, err := cliInput(target, argv); !errors.Is(err, computertarget.ErrUnsupported) {
			t.Errorf("cliInput(%q): %v", arg, err)
		}
	}
}

func TestAlignedFinalInputBeforeResolve(t *testing.T) {
	target := syntheticTarget()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	// The prefix and native arguments fit the 64-argument limit until --timeout is added.
	params := map[string]any{"session": target.Session, "name": "p1", "paneId": "p1", "argv": make([]string, 56)}
	e := NewExecutor(func(context.Context, computertarget.Scope, computertarget.Target) (*bridge.Client, bridge.WorkspaceInfo, error) {
		t.Error("resolved runtime before validating final arguments")
		return nil, bridge.WorkspaceInfo{}, nil
	})
	_, err := e.Invoke(ctx, computertarget.Scope{BotID: "bot", TargetID: "mount"}, target, "agent.start", params)
	if !errors.Is(err, computertarget.ErrUnsupported) {
		t.Fatal(err)
	}
}

func TestAlignedReceipts(t *testing.T) {
	target := syntheticTarget()
	for _, tc := range []struct{ method, id, body string }{
		{"status.server", "", `{"running":false,"status":"not_running"}`}, {"status.server", "", `{"running":true,"status":"running"}`},
		{"agent.start", "cli:agent:start", `{"type":"agent_started","agent":{"pane_id":"p1","agent_status":"idle","interactive_ready":true},"argv":["pi"]}`},
		{"pane.wait-output", "cli:pane:wait-output", `{"type":"output_matched","matched_line":"ready","read":{"text":"ready"}}`},
	} {
		t.Run(tc.method, func(t *testing.T) {
			raw := tc.body
			if tc.id != "" {
				raw = `{"id":"` + tc.id + `","result":` + raw + `}`
			}
			r, err := parseReceipt(tc.method, target, 0, []byte(raw), nil)
			var got, want map[string]any
			if err != nil || json.Unmarshal(r.Result, &got) != nil {
				t.Fatalf("receipt=%+v err=%v", r, err)
			}
			if err := json.Unmarshal([]byte(tc.body), &want); err != nil {
				t.Fatal(err)
			}
			if tc.id == "" {
				delete(got, "session")
			} else {
				got, _ = got["result"].(map[string]any)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("result=%v want=%v", got, want)
			}
			for _, bad := range []string{"not JSON", `{}`} {
				if _, err := parseReceipt(tc.method, target, 0, []byte(bad), nil); !errors.Is(err, computertarget.ErrUnknown) {
					t.Errorf("invalid output: %v", err)
				}
			}
			if _, err := parseReceipt(tc.method, target, 1, nil, nil); !errors.Is(err, computertarget.ErrUnknown) {
				t.Errorf("empty error: %v", err)
			}
			if tc.id != "" {
				for code, wantErr := range map[string]error{"timeout": computertarget.ErrUnknown, "agent_not_ready": computertarget.ErrRejected} {
					r, err := parseReceipt(tc.method, target, 1, nil, []byte(`{"id":"`+tc.id+`","error":{"code":"`+code+`"}}`))
					if !errors.Is(err, wantErr) || r.Error == nil || string(r.Error.Native) != `{"code":"`+code+`"}` {
						t.Errorf("%s receipt=%+v err=%v", code, r, err)
					}
				}
			}
		})
	}
}

func TestAlignedStatusUnknown(t *testing.T) {
	for _, tc := range []struct {
		name string
		rc   int
		body string
	}{
		{"missing-running", 0, `{"status":"running"}`},
		{"wrong-session", 0, `{"running":true,"status":"running","session":"other"}`},
		{"nonzero-exit", 1, `{"running":false,"status":"not_running"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := parseReceipt("status.server", syntheticTarget(), tc.rc, []byte(tc.body), nil)
			if !errors.Is(err, computertarget.ErrUnknown) || r.Execution != "unknown" {
				t.Fatalf("receipt=%+v err=%v", r, err)
			}
		})
	}
}

func TestAlignedTimeoutValues(t *testing.T) {
	for _, tc := range []struct {
		method string
		ms     int64
		want   string
	}{
		{"agent.start", 1000, "3001"},
		{"agent.start", 600000, "300000"},
		{"pane.wait-output", 1079, "1079"},
	} {
		if got := timeoutArgument(tc.method, tc.ms); got != tc.want {
			t.Errorf("%s remaining=%d: got %s, want %s", tc.method, tc.ms, got, tc.want)
		}
	}
}

func TestAlignedDeadlines(t *testing.T) {
	for _, method := range []string{"agent.start", "pane.wait-output"} {
		for _, mode := range []string{"deadline", "cancel", "expired"} {
			t.Run(method+"/"+mode, func(t *testing.T) {
				target := syntheticTarget()
				p := map[string]any{"session": target.Session, "paneId": "p1"}
				if method == "agent.start" {
					p["name"] = "p1"
					p["argv"] = []string{"/hotkeys"}
				} else {
					p["regex"] = "ok"
					p["lines"] = 1
					p["source"] = "visible"
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				start := time.Now()
				duration := 120 * time.Millisecond
				if mode == "expired" {
					duration = -time.Millisecond
				}
				if mode != "cancel" {
					var stop context.CancelFunc
					ctx, stop = context.WithDeadline(ctx, start.Add(duration))
					defer stop()
				}
				runtime := &recordingRuntime{respond: func(s pb.ContainerService_ExecServer) error {
					if mode == "cancel" {
						cancel()
					}
					<-s.Context().Done()
					return s.Context().Err()
				}}
				client := runtimeClient(t, runtime)
				e := NewExecutor(func(context.Context, computertarget.Scope, computertarget.Target) (*bridge.Client, bridge.WorkspaceInfo, error) {
					return client, bridge.WorkspaceInfo{Backend: bridge.WorkspaceBackendRemote, OS: "win32", DefaultWorkDir: target.WorkDir}, nil
				})
				e.timeout = time.Nanosecond
				_, err := e.Invoke(ctx, computertarget.Scope{BotID: "bot", TargetID: "mount"}, target, method, p)
				if mode == "expired" {
					if !errors.Is(err, computertarget.ErrUnavailable) || runtime.calls.Load() != 0 {
						t.Fatalf("expired: %v calls=%d", err, runtime.calls.Load())
					}
					return
				}
				if !errors.Is(err, computertarget.ErrUnknown) || ctx.Err() == nil || runtime.calls.Load() != 1 {
					t.Fatalf("err=%v ctx=%v calls=%d", err, ctx.Err(), runtime.calls.Load())
				}
				runtime.mu.Lock()
				defer runtime.mu.Unlock()
				var payload cliPayload
				if runtime.config.GetTimeoutSeconds() != -1 || json.Unmarshal(runtime.input, &payload) != nil {
					t.Fatal("runtime deadline or input")
				}
				args := strings.Split(strings.Trim(payload.Arguments, `"`), `" "`)
				for i, a := range args {
					if a == "--timeout" {
						if mode == "cancel" || i+1 >= len(args) {
							t.Fatal(args)
						}
						ms, err := strconv.Atoi(args[i+1])
						if err != nil {
							t.Fatal(args)
						}
						if method == "agent.start" {
							if ms != 3001 || i+2 >= len(args) || args[i+2] != "--" {
								t.Fatal(args)
							}
						} else if ms < 1 || ms > int(duration.Milliseconds()) || !strings.HasSuffix(payload.Arguments, `"--source" "visible" "--timeout" "`+args[i+1]+`"`) {
							t.Fatal(args)
						}
						return
					}
				}
				if mode == "deadline" {
					t.Fatalf("missing deadline in %v", args)
				}
			})
		}
	}
}
