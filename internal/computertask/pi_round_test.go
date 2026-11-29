package computertask

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/felinics/memoh/internal/computertarget"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/toolcontext"
	"github.com/google/uuid"
)

func TestSessionNumberIsStablePerPiSession(t *testing.T) {
	const piSessionID = "fixture-pi-session"
	first := computertarget.BatchProgress{PiSessionID: piSessionID, Attempt: "11111111111111111111111111111111"}
	second := computertarget.BatchProgress{PiSessionID: piSessionID, Attempt: "22222222222222222222222222222222"}
	want := uuid.NewSHA1(uuid.NameSpaceURL, []byte("memoh-pi-session:"+piSessionID)).String()
	if a, b := first.SessionNumber(), second.SessionNumber(); a != b || a != want {
		t.Fatalf("SessionNumber() = %q and %q, want both %q", a, b, want)
	}
}

func TestHerdrAlignRoundRequiresCompleteMatchingRecordAndParent(t *testing.T) {
	const first = `{"type":"message","id":"u","message":{"role":"user","content":[{"type":"text","text":"first prompt"}]}}` + "\n"
	const terminal = `{"type":"message","id":"a","parentId":"u","message":{"role":"assistant","stopReason":"stop","thinkingLevel":"high"}}`
	signal := computertarget.RoundSignal{File: "fixture.jsonl", Line: 2, StopReason: "stop"}
	for _, tc := range []struct {
		name, jsonl string
		valid       bool
	}{
		{"matching", first + terminal + "\n", true},
		{"half-line", first + terminal, false},
		{"wrong-parent", first + strings.Replace(terminal, `"parentId":"u"`, `"parentId":"other"`, 1) + "\n", false},
		{"wrong-round", strings.Replace(first, "first prompt", "another prompt", 1) + terminal + "\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			end, err := collectRoundEvidence(strings.NewReader(tc.jsonl), "first prompt", signal)
			if tc.valid {
				if err != nil || end == nil || end.StopReason != "stop" || end.Thinking != "high" {
					t.Fatalf("evidence=%+v err=%v", end, err)
				}
			} else if err == nil || end != nil {
				t.Fatalf("accepted invalid evidence: %+v", end)
			}
		})
	}
}

func TestRoundWaitHasNoDeadline(t *testing.T) {
	source, _, _, _ := setupBatch(t)
	s := source.service
	binding := toolcontext.ComputerBinding{BotID: "bot-a", UserID: "user-a", SessionID: "thread-a", TargetID: "pc-a", RunID: "run-a"}
	ctx, err := toolcontext.WithComputerBinding(t.Context(), binding)
	if err != nil {
		t.Fatal(err)
	}
	dispatch, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	first, err := s.submit(dispatch, binding, Submit{Kind: "herdr_pi_task", Model: "synthetic-model", Task: "observe the first round"})
	if err != nil || first.State != "submitted" {
		t.Fatalf("dispatch state = %q, err = %v", first.State, err)
	}
	r, d, err := s.load(ctx, binding, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	progress := d.Batch.Progress
	name := "synthetic_" + progress.SessionNumber() + ".jsonl"
	prompt, _ := json.Marshal(computertarget.TaskFilePrompt(d.Batch.Rounds[0].TaskFile))
	contents := `{"type":"message","id":"u","message":{"role":"user","content":[{"type":"text","text":` + string(prompt) + `}]}}` + "\n" +
		`{"type":"message","id":"a","parentId":"u","message":{"role":"assistant","stopReason":"stop"}}` + "\n"
	resolve := s.inputFiles
	s.WithInputFiles(func(ctx context.Context, b toolcontext.ComputerBinding, id string, target computertarget.Target) (InputFileSystem, error) {
		files, err := resolve(ctx, b, id, target)
		return batchRoundFiles{InputFileSystem: files, sessionFiles: map[string]string{progress.SessionDirectory(target.WorkDir) + `\` + name: contents}}, err
	})
	var waited, hasDeadline bool
	s.relay.SetNativeCaller(func(ctx context.Context, _ computertarget.Scope, _ computertarget.Target, method string, _ map[string]any) (computertarget.Receipt, error) {
		if method != "pi.round.wait" {
			t.Fatalf("unexpected call %s", method)
		}
		waited = true
		_, hasDeadline = ctx.Deadline()
		return envelope(map[string]any{"event": "round_end", "file": name, "line": 2, "stopReason": "stop"}), nil
	})
	s.monitorRound(ctx, binding, r, 1)
	if !waited || hasDeadline {
		t.Errorf("pi.round.wait called = %t, context deadline = %t, want true/false", waited, hasDeadline)
	}
	_, saved, err := s.load(ctx, binding, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	round := saved.Batch.Rounds[0]
	if saved.Phase != "pi_round_1_end" || round.End == nil || len(round.Events) != 1 || round.Events[0].Kind != "end" {
		t.Fatalf("round outcome: phase=%q end=%+v events=%+v", saved.Phase, round.End, round.Events)
	}
}

func TestHerdrAlignRoundMonitorRecordsNonzeroWait(t *testing.T) {
	source, store, _, _ := setupBatch(t)
	s := source.service
	binding := toolcontext.ComputerBinding{BotID: "bot-a", UserID: "user-a", SessionID: "thread-a", TargetID: "pc-a", RunID: "run-a"}
	ctx, err := toolcontext.WithComputerBinding(t.Context(), binding)
	if err != nil {
		t.Fatal(err)
	}
	target := fixtureTarget(store.mounts[binding.TargetID])
	progress := computertarget.BatchProgress{Attempt: "11111111111141118111111111111111", PiSessionID: strings.Repeat("a", 64)}
	r := dbstore.ComputerOperationRecord{ID: "round-operation", BotID: binding.BotID, UserID: binding.UserID, SessionID: binding.SessionID, RunID: binding.RunID, TargetID: binding.TargetID, State: "submitted", TargetFingerprint: computertarget.TargetFingerprint(target)}
	details := Details{Kind: "herdr_pi_task", Batch: &BatchDetails{Progress: progress, Rounds: []PiRound{{Number: 1, TaskFile: target.WorkDir + `\attempts\task.json`, StartedAt: time.Now(), PromptState: "accepted"}}}}
	r.Details, _ = json.Marshal(details)
	store.records[r.ID] = r
	s.relay.SetNativeCaller(func(_ context.Context, _ computertarget.Scope, _ computertarget.Target, method string, _ map[string]any) (computertarget.Receipt, error) {
		if method != "pi.round.wait" {
			t.Fatalf("unexpected call %s", method)
		}
		return computertarget.Receipt{Execution: "rejected", Result: json.RawMessage(`{"exit_code":2,"evidence":{"event":"error","reason":"session_dir_not_found"}}`)}, computertarget.ErrRejected
	})
	s.WithTerminalObservation(func(context.Context, dbstore.ComputerOperationRecord, Details) {
		t.Fatal("a failed wait does not prove completion")
	})
	s.monitorRound(ctx, binding, r, 1)
	row, saved, err := s.load(ctx, binding, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != "submitted" || saved.Batch.Rounds[0].End != nil {
		t.Fatalf("invalid terminal outcome: %s %+v", row.State, saved.Batch.Rounds[0])
	}
	if !strings.Contains(string(row.Details), `"exit_code":2`) || !strings.Contains(string(row.Details), `"reason":"session_dir_not_found"`) {
		t.Fatalf("wait failure was not recorded: %s", row.Details)
	}
	if saved.Phase != "pi_round_wait_failed" {
		t.Fatalf("phase=%q, want pi_round_wait_failed", saved.Phase)
	}
}

func TestHerdrAlignRoundMonitorAbandonsUndeliveredPrompt(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		promptSeen     bool
	}{
		{"undelivered", `{"event":"idle","promptSeen":false}`, false},
		{"delivered", `{"event":"idle","promptSeen":true}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source, store, _, _ := setupBatch(t)
			s := source.service
			binding := toolcontext.ComputerBinding{BotID: "bot-a", UserID: "user-a", SessionID: "thread-a", TargetID: "pc-a", RunID: "run-a"}
			ctx, err := toolcontext.WithComputerBinding(t.Context(), binding)
			if err != nil {
				t.Fatal(err)
			}
			target := fixtureTarget(store.mounts[binding.TargetID])
			progress := computertarget.BatchProgress{Attempt: "11111111111141118111111111111111", PiSessionID: strings.Repeat("a", 64), WorkspaceID: "w-test"}
			r := dbstore.ComputerOperationRecord{ID: "round-operation", BotID: binding.BotID, UserID: binding.UserID, SessionID: binding.SessionID, RunID: binding.RunID, TargetID: binding.TargetID, State: "submitted", TargetFingerprint: computertarget.TargetFingerprint(target)}
			details := Details{Kind: "herdr_pi_task", Phase: "batch_submitted", Batch: &BatchDetails{Progress: progress, Rounds: []PiRound{{Number: 1, TaskFile: target.WorkDir + `\attempts\task.json`, StartedAt: time.Now(), PromptState: "accepted"}}}}
			r.Details, _ = json.Marshal(details)
			store.records[r.ID] = r
			name := "synthetic_" + progress.SessionNumber() + ".jsonl"
			prompt, _ := json.Marshal(computertarget.TaskFilePrompt(details.Batch.Rounds[0].TaskFile))
			contents := `{"type":"message","id":"u","message":{"role":"user","content":[{"type":"text","text":` + string(prompt) + `}]}}` + "\n" +
				`{"type":"message","id":"a","parentId":"u","message":{"role":"assistant","stopReason":"stop"}}` + "\n"
			resolve := s.inputFiles
			s.WithInputFiles(func(ctx context.Context, b toolcontext.ComputerBinding, id string, target computertarget.Target) (InputFileSystem, error) {
				files, err := resolve(ctx, b, id, target)
				return batchRoundFiles{InputFileSystem: files, sessionFiles: map[string]string{progress.SessionDirectory(target.WorkDir) + `\` + name: contents}}, err
			})
			var waitCalls, closeCalls int
			var secondIdleAlready any
			s.relay.SetNativeCaller(func(_ context.Context, _ computertarget.Scope, _ computertarget.Target, method string, params map[string]any) (computertarget.Receipt, error) {
				var body any
				switch method {
				case "pi.round.wait":
					waitCalls++
					if waitCalls == 1 {
						return computertarget.Receipt{Execution: "accepted", Result: json.RawMessage(tc.response)}, nil
					}
					secondIdleAlready = params["idleAlready"]
					return envelope(map[string]any{"event": "round_end", "file": name, "line": 2, "stopReason": "stop"}), nil
				case "workspace.list":
					rows := []map[string]string{}
					if closeCalls == 0 {
						rows = append(rows, map[string]string{"workspace_id": progress.WorkspaceID, "label": "memoh-batch-" + progress.Attempt})
					}
					body = map[string]any{"workspaces": rows}
				case "agent.list":
					body = map[string]any{"agents": []any{}}
				case "workspace.close":
					closeCalls++
					body = map[string]string{"type": "workspace_closed"}
				default:
					t.Fatalf("unexpected call %s", method)
				}
				return envelope(map[string]any{"result": body}), nil
			})
			var phases []string
			s.WithTerminalObservation(func(_ context.Context, _ dbstore.ComputerOperationRecord, d Details) {
				phases = append(phases, d.Phase)
			})
			s.monitorRound(ctx, binding, r, 1)
			row, saved, err := s.load(ctx, binding, r.ID)
			if err != nil {
				t.Fatal(err)
			}
			round := saved.Batch.Rounds[0]
			if tc.promptSeen {
				if round.IdleAt.IsZero() || round.WaitFailure != nil || closeCalls != 0 || waitCalls != 2 || secondIdleAlready != true {
					t.Fatalf("delivered idle: idle_at=%v wait_failure=%+v closes=%d waits=%d second idleAlready=%v", round.IdleAt, round.WaitFailure, closeCalls, waitCalls, secondIdleAlready)
				}
				return
			}
			if row.State != "not_started" || saved.Phase != "pi_prompt_not_delivered" || round.Cleanup != "abandoned" || round.End != nil {
				t.Errorf("undelivered outcome: state=%q phase=%q cleanup=%q end=%+v", row.State, saved.Phase, round.Cleanup, round.End)
			}
			if round.WaitFailure == nil || string(round.WaitFailure.Evidence) != `{"reason":"prompt_not_delivered"}` {
				t.Errorf("undelivered wait failure: %+v", round.WaitFailure)
			}
			if closeCalls != 1 || waitCalls != 1 {
				t.Errorf("undelivered calls: closes=%d waits=%d, want 1 each", closeCalls, waitCalls)
			}
			if len(phases) != 1 || phases[0] != "pi_prompt_not_delivered" {
				t.Errorf("undelivered terminal phases = %q, want [pi_prompt_not_delivered]", phases)
			}
		})
	}
}

func TestHerdrAlignRoundMonitorRecordsWhyItStopped(t *testing.T) {
	for _, tc := range []struct {
		name   string
		event  string
		reason string
	}{
		{"wait_error", "", "wait_unavailable"},
		{"target_resolution", "round_end", "target_unresolved"},
		{"unreadable_evidence", "round_end", "evidence_unreadable"},
		{"unsupported_event", "something_else", "event_unsupported"},
		{"unreadable_operation", "", "operation_unreadable"},
		{"cancelled", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source, store, _, _ := setupBatch(t)
			s := source.service
			binding := toolcontext.ComputerBinding{BotID: "bot-a", UserID: "user-a", SessionID: "thread-a", TargetID: "pc-a", RunID: "run-a"}
			ctx, err := toolcontext.WithComputerBinding(t.Context(), binding)
			if err != nil {
				t.Fatal(err)
			}
			target := fixtureTarget(store.mounts[binding.TargetID])
			progress := computertarget.BatchProgress{Attempt: "11111111111141118111111111111111", PiSessionID: strings.Repeat("a", 64)}
			r := dbstore.ComputerOperationRecord{ID: "round-operation", BotID: binding.BotID, UserID: binding.UserID, SessionID: binding.SessionID, RunID: binding.RunID, TargetID: binding.TargetID, State: "submitted", TargetFingerprint: computertarget.TargetFingerprint(target), CancelRequested: tc.name == "cancelled"}
			details := Details{Kind: "herdr_pi_task", Phase: "batch_submitted", Batch: &BatchDetails{Progress: progress, Rounds: []PiRound{{Number: 1, TaskFile: target.WorkDir + `\attempts\task.json`, StartedAt: time.Now(), PromptState: "accepted"}}}}
			r.Details, _ = json.Marshal(details)
			if tc.name != "unreadable_operation" {
				store.records[r.ID] = r
			}
			if tc.name == "unreadable_evidence" {
				s.WithInputFiles(func(context.Context, toolcontext.ComputerBinding, string, computertarget.Target) (InputFileSystem, error) {
					return nil, computertarget.ErrUnavailable
				})
			}
			s.relay.SetNativeCaller(func(_ context.Context, _ computertarget.Scope, _ computertarget.Target, method string, _ map[string]any) (computertarget.Receipt, error) {
				if method != "pi.round.wait" || tc.name == "unreadable_operation" || tc.name == "cancelled" {
					t.Fatalf("unexpected call %s", method)
				}
				if tc.event == "" {
					return computertarget.Receipt{}, computertarget.ErrUnavailable
				}
				if tc.name == "target_resolution" {
					// The post-signal ledger load resolves the pinned root first.
					// The next resolution, in the round-end branch, fails.
					resolved := false
					s.relay.SetTaskRoot(func(string) (string, error) {
						if resolved {
							return "", computertarget.ErrTargetChanged
						}
						resolved = true
						return target.WorkDir, nil
					})
				}
				return computertarget.Receipt{Execution: "accepted", Result: json.RawMessage(`{"event":"` + tc.event + `"}`)}, nil
			})
			s.WithTerminalObservation(func(context.Context, dbstore.ComputerOperationRecord, Details) {
				t.Fatal("a stopped monitor does not prove completion")
			})
			s.monitorRound(ctx, binding, r, 1)
			s.relay.SetTaskRoot(func(string) (string, error) { return target.WorkDir, nil })
			row, saved, err := s.load(ctx, binding, r.ID)
			if err != nil {
				t.Fatalf("operation=%v", err)
			}
			round := saved.Batch.Rounds[0]
			if round.End != nil || row.State != "submitted" {
				t.Fatalf("invalid terminal outcome: %s %+v", row.State, round.End)
			}
			if tc.reason == "" {
				if round.WaitFailure != nil || saved.Phase != details.Phase || row.Revision != r.Revision {
					t.Fatalf("cancelled monitor wrote to ledger: phase=%q failure=%+v revision=%d", saved.Phase, round.WaitFailure, row.Revision)
				}
				return
			}
			want := `{"reason":"` + tc.reason + `"}`
			if round.WaitFailure == nil || round.WaitFailure.ExitCode != -1 || string(round.WaitFailure.Evidence) != want || saved.Phase != "pi_round_wait_failed" {
				t.Fatalf("phase=%q failure=%+v, want pi_round_wait_failed and %s", saved.Phase, round.WaitFailure, want)
			}
		})
	}
}

func TestStartupRecoversRunningRoundAssertionOnce(t *testing.T) {
	source, store, transport := setup(t)
	s := source.service
	b := toolcontext.ComputerBinding{BotID: "bot-a", UserID: "user-a", SessionID: "thread-a", TargetID: "pc-a", RunID: "run-a"}
	ctx, err := toolcontext.WithComputerBinding(t.Context(), b)
	if err != nil {
		t.Fatal(err)
	}
	target := fixtureTarget(store.mounts[b.TargetID])
	r := dbstore.ComputerOperationRecord{ID: "assertion-recovery", BotID: b.BotID, UserID: b.UserID, SessionID: b.SessionID, RunID: b.RunID, TargetID: b.TargetID, State: "submitted", TargetFingerprint: computertarget.TargetFingerprint(target)}
	d := Details{Kind: "herdr_pi_task", DefaultWorkDir: target.WorkDir, Batch: &BatchDetails{Rounds: []PiRound{{Number: 1, End: &PiRoundEnd{StopReason: "stop"}, ExpectedAssertions: 1, Assertion: &PiAssertion{Command: `printf '%s\n' '{"actual":1}'`, WorkDir: target.WorkDir, State: "running", Expected: 1}}}}}
	r.Details, _ = json.Marshal(d)
	store.records[r.ID] = r
	s.relay.SetNativeCaller(func(ctx context.Context, scope computertarget.Scope, target computertarget.Target, method string, params map[string]any) (computertarget.Receipt, error) {
		out, err := transport.call(ctx, scope, target, method, params)
		if method == "bash.run" {
			_, saved, err := s.load(ctx, b, r.ID)
			if err != nil {
				t.Fatal(err)
			}
			a := saved.Batch.Rounds[0].Assertion
			if a == nil || a.State != "running" || a.Result != nil {
				t.Fatalf("saved assertion at dispatch=%+v", a)
			}
			return bashResult(`{"actual":1}`), nil
		}
		return out, err
	})
	recovery, ok := any(s).(interface {
		ResumeRoundAssertion(context.Context, toolcontext.ComputerBinding, string) error
	})
	if !ok {
		t.Fatal("startup has no round assertion recovery entry")
	}
	for range 2 {
		if err := recovery.ResumeRoundAssertion(ctx, b, r.ID); err != nil {
			t.Fatal(err)
		}
	}
	saved, details, err := s.load(ctx, b, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	a := details.Batch.Rounds[0].Assertion
	if transport.runs != 1 || saved.Revision != r.Revision+1 || a.State != "passed" || a.Result == nil || a.Actual != 1 {
		t.Fatalf("runs=%d revision=%d assertion=%+v", transport.runs, saved.Revision, a)
	}
}

func TestRoundAssertionRecoveryLiveness(t *testing.T) {
	for _, name := range []string{"retry_after_unavailable_target", "skip_live_tool_assertion"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				source, store, transport := setup(t)
				s := source.service
				b := toolcontext.ComputerBinding{BotID: "bot-a", UserID: "user-a", SessionID: "thread-a", TargetID: "pc-a", RunID: "run-a"}
				ctx, err := toolcontext.WithComputerBinding(t.Context(), b)
				if err != nil {
					t.Fatal(err)
				}
				target := fixtureTarget(store.mounts[b.TargetID])
				r := dbstore.ComputerOperationRecord{ID: "round-assertion", BotID: b.BotID, UserID: b.UserID, SessionID: b.SessionID, RunID: b.RunID, TargetID: b.TargetID, State: "submitted", TargetFingerprint: computertarget.TargetFingerprint(target)}
				const command = `printf '%s\n' '{"actual":1}'`
				round := PiRound{Number: 1, End: &PiRoundEnd{StopReason: "stop"}, ExpectedAssertions: 1}
				retry := name == "retry_after_unavailable_target"
				if retry {
					round.Assertion = &PiAssertion{Command: command, WorkDir: target.WorkDir, State: "running", Expected: 1}
				}
				d := Details{Kind: "herdr_pi_task", DefaultWorkDir: target.WorkDir, Batch: &BatchDetails{Rounds: []PiRound{round}}}
				r.Details, err = json.Marshal(d)
				if err != nil {
					t.Fatal(err)
				}
				store.records[r.ID] = r

				started, release := make(chan struct{}), make(chan struct{})
				s.relay.SetNativeCaller(func(ctx context.Context, scope computertarget.Scope, target computertarget.Target, method string, params map[string]any) (computertarget.Receipt, error) {
					out, err := transport.call(ctx, scope, target, method, params)
					if method == "bash.run" {
						if !retry && transport.runs == 1 {
							close(started)
							<-release
						}
						return bashResult(`{"actual":1}`), nil
					}
					return out, err
				})

				wantRevision := r.Revision + 1
				if retry {
					online := false
					s.authorize = func(context.Context, toolcontext.ComputerBinding, string, string, string) error {
						if !online {
							return computertarget.ErrUnavailable
						}
						return nil
					}
					if err := s.ResumeRoundAssertion(ctx, b, r.ID); err != computertarget.ErrUnavailable {
						t.Fatalf("startup recovery with target unavailable: %v", err)
					}
					if got := store.records[r.ID]; transport.runs != 0 || got.Revision != r.Revision {
						t.Fatalf("startup changed assertion: runs=%d revision=%d", transport.runs, got.Revision)
					}
					online = true
				} else {
					wantRevision++
					toolDone := make(chan error, 1)
					go func() {
						_, err := s.assertRound(ctx, b, Submit{AssertionFor: r.ID, Kind: "foreground_bash", Task: command})
						toolDone <- err
					}()
					synctest.Wait()
					select {
					case <-started:
					case err := <-toolDone:
						t.Fatalf("tool stopped before executing the command: %v", err)
					default:
						t.Fatal("tool did not begin executing the command")
					}
					resumeErr := s.ResumeRoundAssertion(ctx, b, r.ID)
					close(release)
					toolErr := <-toolDone
					if resumeErr != nil || toolErr != nil || transport.runs != 1 {
						t.Fatalf("overlapping recovery: runs=%d resume=%v tool=%v", transport.runs, resumeErr, toolErr)
					}
				}
				for range 2 {
					if err := s.ResumeRoundAssertion(ctx, b, r.ID); err != nil {
						t.Fatal(err)
					}
				}
				saved, details, err := s.load(ctx, b, r.ID)
				if err != nil {
					t.Fatal(err)
				}
				a := details.Batch.Rounds[0].Assertion
				if transport.runs != 1 || saved.Revision != wantRevision || a.State != "passed" || a.Result == nil || a.Actual != 1 {
					t.Fatalf("runs=%d revision=%d want=%d assertion=%+v", transport.runs, saved.Revision, wantRevision, a)
				}
			})
		})
	}
}

func concurrentRoundScanWrite(t *testing.T, ctx context.Context, store *fixtureStore, id, during string) func(string) {
	t.Helper()
	return func(method string) {
		t.Helper()
		if method != during {
			return
		}
		row := store.records[id]
		var d Details
		if err := json.Unmarshal(row.Details, &d); err != nil {
			t.Fatal(err)
		}
		round := &d.Batch.Rounds[0]
		if len(round.Events) == 0 {
			round.event(id, "end", time.Now().UTC())
		}
		round.Events[0].State = "woken"
		var err error
		row.Details, err = json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.SaveComputerOperation(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRoundAcceptSurvivesConcurrentScanWrite(t *testing.T) {
	f, s, ctx := newNativeTaskFixture(t)
	first, err := s.submit(ctx, f.binding, Submit{Kind: "herdr_pi_task", Model: "synthetic-model", Task: "accept round"})
	if err != nil {
		t.Fatal(err)
	}
	onRemote := concurrentRoundScanWrite(t, ctx, f.store.fixtureStore, first.ID, "workspace.close")
	recordTestRound(t, ctx, s, f.binding, first.ID, f.invoke, "stop", onRemote)
	got, err := s.acceptRound(ctx, f.binding, first.ID, 1)
	if err != nil || got.State != "completed" {
		t.Fatalf("accept state=%q, err=%v, want completed", got.State, err)
	}
	row, d, err := s.load(ctx, f.binding, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	round := d.Batch.Rounds[0]
	if row.State != "completed" || round.Cleanup != "closed" || len(round.Events) == 0 || round.Events[0].State != "woken" {
		t.Fatalf("saved state=%q cleanup=%q events=%+v", row.State, round.Cleanup, round.Events)
	}
}

func TestRoundAssertionSurvivesConcurrentScanWrite(t *testing.T) {
	source, store, transport := setup(t)
	s := source.service
	b := toolcontext.ComputerBinding{BotID: "bot-a", UserID: "user-a", SessionID: "thread-a", TargetID: "pc-a", RunID: "run-a"}
	ctx, err := toolcontext.WithComputerBinding(t.Context(), b)
	if err != nil {
		t.Fatal(err)
	}
	target := fixtureTarget(store.mounts[b.TargetID])
	row := dbstore.ComputerOperationRecord{ID: "round-assertion", BotID: b.BotID, UserID: b.UserID, SessionID: b.SessionID, RunID: b.RunID, TargetID: b.TargetID, State: "submitted", TargetFingerprint: computertarget.TargetFingerprint(target)}
	d := Details{Kind: "herdr_pi_task", DefaultWorkDir: target.WorkDir, Batch: &BatchDetails{Rounds: []PiRound{{Number: 1, End: &PiRoundEnd{StopReason: "stop"}, ExpectedAssertions: 1}}}}
	row.Details, err = json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	store.records[row.ID] = row
	transport.onRemote = concurrentRoundScanWrite(t, ctx, store, row.ID, "bash.run")
	s.relay.SetNativeCaller(func(ctx context.Context, scope computertarget.Scope, target computertarget.Target, method string, params map[string]any) (computertarget.Receipt, error) {
		out, err := transport.call(ctx, scope, target, method, params)
		if method == "bash.run" && err == nil {
			return bashResult(`{"actual":1}`), nil
		}
		return out, err
	})
	_, runErr := s.assertRound(ctx, b, Submit{AssertionFor: row.ID, Kind: "foreground_bash", Task: `printf '%s\n' '{"actual":1}'`})
	_, d, err = s.load(ctx, b, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	round := d.Batch.Rounds[0]
	if runErr != nil || round.Assertion == nil || round.Assertion.State != "passed" || len(round.Events) == 0 || round.Events[0].State != "woken" || transport.runs != 1 {
		t.Fatalf("saved assertion=%+v events=%+v bash runs=%d err=%v", round.Assertion, round.Events, transport.runs, runErr)
	}
}

func TestRoundCancelSurvivesConcurrentScanWrite(t *testing.T) {
	f, s, ctx := newNativeTaskFixture(t)
	first, err := s.submit(ctx, f.binding, Submit{Kind: "herdr_pi_task", Model: "synthetic-model", Task: "cancel dispatched round"})
	if err != nil || first.Round == nil || first.Round.PromptState != "accepted" || first.WorkspaceID == "" {
		t.Fatalf("expected a dispatched round, got %+v, err=%v", first.Round, err)
	}
	_, d, err := s.load(ctx, f.binding, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	label := "memoh-batch-" + d.Batch.Progress.Attempt
	present := true
	onRemote := concurrentRoundScanWrite(t, ctx, f.store.fixtureStore, first.ID, "workspace.close")
	s.relay.SetNativeCaller(func(ctx context.Context, scope computertarget.Scope, target computertarget.Target, method string, params map[string]any) (computertarget.Receipt, error) {
		var body any
		switch method {
		case "workspace.list":
			rows := []map[string]string{}
			if present {
				rows = append(rows, map[string]string{"workspace_id": first.WorkspaceID, "label": label})
			}
			body = map[string]any{"workspaces": rows}
		case "agent.list":
			body = map[string]any{"agents": []any{}}
		case "workspace.close":
			onRemote(method)
			present = false
			body = map[string]string{"type": "workspace_closed"}
		default:
			return f.invoke(ctx, scope, target, method, params)
		}
		return envelope(map[string]any{"result": body}), nil
	})
	got, err := s.cancel(ctx, f.binding, first.ID)
	if err != nil || !got.CancelRequested || got.State != "not_started" {
		t.Fatalf("cancel state=%q requested=%v err=%v, want not_started", got.State, got.CancelRequested, err)
	}
	row, d, err := s.load(ctx, f.binding, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	round := d.Batch.Rounds[0]
	if row.State != "not_started" || round.Cleanup != "abandoned" || len(round.Events) == 0 || round.Events[0].State != "woken" {
		t.Fatalf("saved state=%q cleanup=%q events=%+v", row.State, round.Cleanup, round.Events)
	}
}

func TestRefreshRecordsAlreadyClosedAcceptedRound(t *testing.T) {
	f, s, ctx := newNativeTaskFixture(t)
	first, err := s.submit(ctx, f.binding, Submit{Kind: "herdr_pi_task", Model: "synthetic-model", Task: "check saved cleanup"})
	if err != nil {
		t.Fatal(err)
	}
	recordTestRound(t, ctx, s, f.binding, first.ID, f.invoke, "stop")
	r, d, err := s.load(ctx, f.binding, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	round := &d.Batch.Rounds[0]
	end := *round.End
	accepted := time.Now().UTC()
	round.AcceptedAt, round.Cleanup, round.Assertion = accepted, "pending", &PiAssertion{State: "none"}
	if _, err := s.saveRoundDetails(ctx, r, d); err != nil {
		t.Fatal(err)
	}
	var workspaces, agents, notifications int
	s.WithTerminalObservation(func(context.Context, dbstore.ComputerOperationRecord, Details) { notifications++ })
	s.relay.SetNativeCaller(func(_ context.Context, _ computertarget.Scope, _ computertarget.Target, method string, _ map[string]any) (computertarget.Receipt, error) {
		switch method {
		case "workspace.list":
			workspaces++
			return envelope(map[string]any{"result": map[string]any{"workspaces": []any{}}}), nil
		case "agent.list":
			agents++
			return envelope(map[string]any{"result": map[string]any{"agents": []any{}}}), nil
		default:
			t.Fatalf("refresh issued %s", method)
			return computertarget.Receipt{}, nil
		}
	})
	for range 2 {
		got, err := s.observe(ctx, f.binding, r.ID, true)
		if err != nil || got.State != "completed" || got.Round == nil || got.Round.Cleanup != "closed" || got.PiResult == nil || got.PiResult.Outcome != "succeeded" {
			t.Fatalf("refresh did not reconcile accepted round: %+v, %v", got, err)
		}
	}
	_, d, err = s.load(ctx, f.binding, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	round = &d.Batch.Rounds[0]
	if !round.AcceptedAt.Equal(accepted) || *round.End != end || round.Assertion.State != "none" || workspaces != 1 || agents != 1 || notifications != 0 {
		t.Fatalf("round=%+v lists=%d/%d notifications=%d", round, workspaces, agents, notifications)
	}
}

type monitorEvidenceFiles struct {
	InputFileSystem
	contents string
}

func (f monitorEvidenceFiles) ReadRaw(context.Context, string) (io.ReadCloser, error) {
	if f.contents == "" {
		return nil, computertarget.ErrUnknown
	}
	return io.NopCloser(strings.NewReader(f.contents)), nil
}

func TestRoundMonitorTakeover(t *testing.T) {
	for _, failFirst := range []bool{true, false} {
		name := "deduplicates_live_monitor"
		if failFirst {
			name = "resumes_after_evidence_read_failure"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				source, store, _ := setup(t)
				s := source.service
				b := toolcontext.ComputerBinding{BotID: "bot-a", UserID: "user-a", SessionID: "thread-a", TargetID: "pc-a", RunID: "run-a"}
				ctx, err := toolcontext.WithComputerBinding(t.Context(), b)
				if err != nil {
					t.Fatal(err)
				}
				lifecycle, stop := context.WithCancel(ctx)
				defer stop()
				s.WithRoundContext(lifecycle)
				target := fixtureTarget(store.mounts[b.TargetID])
				progress := computertarget.BatchProgress{Attempt: "11111111111141118111111111111111", PiSessionID: strings.Repeat("a", 64)}
				filename := "synthetic_" + progress.SessionNumber() + ".jsonl"
				r := dbstore.ComputerOperationRecord{ID: "monitor-takeover", BotID: b.BotID, UserID: b.UserID, SessionID: b.SessionID, TargetID: b.TargetID, RunID: b.RunID, State: "submitted", TargetFingerprint: computertarget.TargetFingerprint(target)}
				round := PiRound{Number: 1, TaskFile: `C:\Synthetic\task.json`, PromptState: "accepted"}
				d := Details{Kind: "herdr_pi_task", Batch: &BatchDetails{Progress: progress, Rounds: []PiRound{round}}}
				r.Details, _ = json.Marshal(d)
				store.records[r.ID] = r
				prompt, _ := json.Marshal(computertarget.TaskFilePrompt(round.TaskFile))
				contents := `{"type":"message","id":"u","message":{"role":"user","content":[{"type":"text","text":` + string(prompt) + `}]}}` + "\n" + `{"type":"message","id":"a","parentId":"u","message":{"role":"assistant","stopReason":"stop"}}` + "\n"
				files := monitorEvidenceFiles{contents: contents}
				if failFirst {
					files.contents = ""
				}
				s.WithInputFiles(func(context.Context, toolcontext.ComputerBinding, string, computertarget.Target) (InputFileSystem, error) {
					return files, nil
				})
				release := make(chan struct{})
				waits := make(chan struct{}, 4)
				s.relay.SetNativeCaller(func(_ context.Context, _ computertarget.Scope, _ computertarget.Target, method string, _ map[string]any) (computertarget.Receipt, error) {
					if method != "pi.round.wait" {
						t.Errorf("unexpected call %s", method)
						return computertarget.Receipt{}, computertarget.ErrUnknown
					}
					waits <- struct{}{}
					if !failFirst {
						select {
						case <-release:
						case <-lifecycle.Done():
							return computertarget.Receipt{}, lifecycle.Err()
						}
					}
					return envelope(map[string]any{"event": "round_end", "file": filename, "line": 2, "stopReason": "stop"}), nil
				})
				notifications := make(chan struct{}, 4)
				s.WithTerminalObservation(func(context.Context, dbstore.ComputerOperationRecord, Details) { notifications <- struct{}{} })
				s.startRoundMonitor(ctx, b, r, 1)
				synctest.Wait()
				if len(waits) != 1 || len(notifications) != 0 {
					t.Fatalf("first monitor: waits=%d notifications=%d", len(waits), len(notifications))
				}
				files.contents = contents
				s.ResumeRounds(ctx, b, r, d)
				if !failFirst {
					s.startRoundMonitor(ctx, b, r, 1)
					synctest.Wait()
					if len(waits) != 1 {
						t.Errorf("started %d waits for one live round", len(waits))
					}
					close(release)
				}
				synctest.Wait()
				_, saved, err := s.load(ctx, b, r.ID)
				if err != nil {
					t.Fatal(err)
				}
				got := saved.Batch.Rounds[0]
				if got.End == nil || len(got.Events) != 1 || got.Events[0].ID != "computer-round:v1:"+r.ID+":1:end" || got.Events[0].State != "pending" || len(notifications) != 1 {
					t.Fatalf("round=%+v notifications=%d", got, len(notifications))
				}
			})
		})
	}
}

func TestRoundCancellationWithoutDispatch(t *testing.T) {
	for _, tc := range []struct {
		name, rejectMethod string
		wantCloses         int
	}{
		{"no_layout", "workspace.create", 0},
		{"layout_created", "tab.create", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, service, ctx := newNativeTaskFixture(t)
			var label string
			var closes int
			service.relay.SetNativeCaller(func(ctx context.Context, scope computertarget.Scope, target computertarget.Target, method string, params map[string]any) (computertarget.Receipt, error) {
				if method == tc.rejectMethod {
					return computertarget.Receipt{}, computertarget.ErrRejected
				}
				var body any
				switch method {
				case "workspace.create":
					label, _ = params["label"].(string)
					return f.invoke(ctx, scope, target, method, params)
				case "workspace.list":
					rows := []map[string]string{}
					if label != "" {
						rows = append(rows, map[string]string{"workspace_id": "w-test", "label": label})
					}
					body = map[string]any{"workspaces": rows}
				case "agent.list":
					body = map[string]any{"agents": []any{}}
				case "workspace.close":
					closes++
					label = ""
					body = map[string]string{"type": "workspace_closed"}
				default:
					return f.invoke(ctx, scope, target, method, params)
				}
				return envelope(map[string]any{"result": body}), nil
			})
			first, err := service.submit(ctx, f.binding, Submit{Kind: "herdr_pi_task", Model: "synthetic-model", Task: "synthetic cancellation boundary"})
			if err != computertarget.ErrRejected || first.Round == nil || (first.WorkspaceID != "") != (tc.wantCloses != 0) || f.batch.runs != 0 {
				t.Fatalf("expected a recorded round before dispatch: %+v, err=%v, runs=%d", first, err, f.batch.runs)
			}
			notifications := 0
			service.WithTerminalObservation(func(_ context.Context, record dbstore.ComputerOperationRecord, d Details) {
				notifications++
				if record.ID != first.ID || !record.CancelRequested || record.State != "not_started" || d.Batch.Rounds[0].Cleanup != "abandoned" {
					t.Fatalf("unexpected terminal event: state=%s canceled=%v", record.State, record.CancelRequested)
				}
			})
			assertCanceled := func(got Result, err error) {
				t.Helper()
				if err != nil || !got.CancelRequested || got.State != "not_started" || !got.ProcessStopped || got.Round == nil || got.Round.Cleanup != "abandoned" || notifications != 1 || f.batch.runs != 0 || closes != tc.wantCloses {
					t.Fatalf("cancel did not finish: canceled=%v state=%s stopped=%v round=%+v notifications=%d runs=%d closes=%d err=%v", got.CancelRequested, got.State, got.ProcessStopped, got.Round, notifications, f.batch.runs, closes, err)
				}
			}
			assertCanceled(service.cancel(ctx, f.binding, first.ID))
			revision := f.store.records[first.ID].Revision
			assertCanceled(service.cancel(ctx, f.binding, first.ID))
			if f.store.records[first.ID].Revision != revision {
				t.Fatal("repeated cancel changed the saved operation")
			}
		})
	}
}

func TestRoundCancellationResumesWithoutWorkspace(t *testing.T) {
	f, service, ctx := newNativeTaskFixture(t)
	service.relay.SetNativeCaller(func(ctx context.Context, scope computertarget.Scope, target computertarget.Target, method string, params map[string]any) (computertarget.Receipt, error) {
		if method == "workspace.create" {
			return computertarget.Receipt{}, computertarget.ErrRejected
		}
		return f.invoke(ctx, scope, target, method, params)
	})
	first, err := service.submit(ctx, f.binding, Submit{Kind: "herdr_pi_task", Model: "synthetic-model", Task: "synthetic cancellation recovery"})
	if err != computertarget.ErrRejected || first.Round == nil || first.WorkspaceID != "" || f.batch.runs != 0 {
		t.Fatalf("expected a recorded round without a layout: %+v, err=%v, runs=%d", first, err, f.batch.runs)
	}
	row, d, err := service.load(ctx, f.binding, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d.Batch.Progress.WorkspaceID != "" {
		t.Fatalf("unexpected saved layout: %q", d.Batch.Progress.WorkspaceID)
	}
	row.CancelRequested = true
	d.Batch.Rounds[0].Cleanup = "abandon_pending"
	d.Phase = "pi_round_abandoned"
	if _, err = service.saveRoundDetails(ctx, row, d); err != nil {
		t.Fatal(err)
	}

	service.relay.SetNativeCaller(func(_ context.Context, _ computertarget.Scope, _ computertarget.Target, method string, _ map[string]any) (computertarget.Receipt, error) {
		t.Fatalf("unexpected relay call during recovery: %s", method)
		return computertarget.Receipt{}, nil
	})
	notifications := 0
	service.WithTerminalObservation(func(_ context.Context, record dbstore.ComputerOperationRecord, d Details) {
		notifications++
		if record.ID != first.ID || !record.CancelRequested || record.State != "not_started" || d.Batch.Rounds[0].Cleanup != "abandoned" {
			t.Fatalf("unexpected terminal event: state=%s canceled=%v", record.State, record.CancelRequested)
		}
	})
	assertCanceled := func(got Result, err error) {
		t.Helper()
		if err != nil || !got.CancelRequested || got.State != "not_started" || !got.ProcessStopped || got.Round == nil || got.Round.Cleanup != "abandoned" || notifications != 1 {
			t.Fatalf("cancel recovery did not finish: canceled=%v state=%s stopped=%v round=%+v notifications=%d err=%v", got.CancelRequested, got.State, got.ProcessStopped, got.Round, notifications, err)
		}
	}
	assertCanceled(service.observe(ctx, f.binding, first.ID, true))
	revision := f.store.records[first.ID].Revision
	assertCanceled(service.observe(ctx, f.binding, first.ID, true))
	assertCanceled(service.cancel(ctx, f.binding, first.ID))
	if f.store.records[first.ID].Revision != revision {
		t.Fatal("repeated observe or cancel changed the saved operation")
	}
}

func TestRoundCancellationDispatched(t *testing.T) {
	for _, promptState := range []string{"accepted", "unknown"} {
		t.Run(promptState, func(t *testing.T) {
			f, service, ctx := newNativeTaskFixture(t)
			f.batch.lost = promptState == "unknown"
			var label string
			var closes int
			service.relay.SetNativeCaller(func(ctx context.Context, scope computertarget.Scope, target computertarget.Target, method string, params map[string]any) (computertarget.Receipt, error) {
				var body any
				switch method {
				case "workspace.create":
					label, _ = params["label"].(string)
					return f.invoke(ctx, scope, target, method, params)
				case "workspace.list":
					rows := []map[string]string{}
					if label != "" {
						rows = append(rows, map[string]string{"workspace_id": "w-test", "label": label})
					}
					body = map[string]any{"workspaces": rows}
				case "agent.list":
					body = map[string]any{"agents": []any{}}
				case "workspace.close":
					closes++
					label = ""
					body = map[string]string{"type": "workspace_closed"}
				default:
					return f.invoke(ctx, scope, target, method, params)
				}
				return envelope(map[string]any{"result": body}), nil
			})
			var wantSubmitErr error
			if f.batch.lost {
				wantSubmitErr = computertarget.ErrUnknown
			}
			first, err := service.submit(ctx, f.binding, Submit{Kind: "herdr_pi_task", Model: "synthetic-model", Task: "synthetic cancellation after dispatch"})
			if err != wantSubmitErr || first.Round == nil || first.Round.PromptState != promptState || first.WorkspaceID == "" || f.batch.runs != 1 {
				t.Fatalf("expected one dispatched prompt in state %s: %+v, err=%v, runs=%d", promptState, first, err, f.batch.runs)
			}
			_, d, err := service.load(ctx, f.binding, first.ID)
			if err != nil || d.Batch.Rounds[0].End != nil || !d.Batch.Rounds[0].AcceptedAt.IsZero() {
				t.Fatalf("expected a round without terminal evidence or acceptance: err=%v", err)
			}

			notifications := 0
			service.WithTerminalObservation(func(_ context.Context, record dbstore.ComputerOperationRecord, d Details) {
				notifications++
				if record.ID != first.ID || !record.CancelRequested || record.State != "not_started" || d.Batch.Rounds[0].Cleanup != "abandoned" {
					t.Fatalf("unexpected terminal event: state=%s canceled=%v cleanup=%s", record.State, record.CancelRequested, d.Batch.Rounds[0].Cleanup)
				}
			})
			assertCanceled := func(got Result, err error) {
				t.Helper()
				if err != nil || got.State != "not_started" || !got.CancelRequested || !got.ProcessStopped || got.Round == nil || got.Round.Cleanup != "abandoned" || notifications != 1 || closes != 1 {
					t.Fatalf("dispatched cancellation did not finish: state=%s canceled=%v stopped=%v round=%+v notifications=%d closes=%d err=%v", got.State, got.CancelRequested, got.ProcessStopped, got.Round, notifications, closes, err)
				}
			}
			assertCanceled(service.cancel(ctx, f.binding, first.ID))
			assertCanceled(service.observe(ctx, f.binding, first.ID, true))
			assertCanceled(service.cancel(ctx, f.binding, first.ID))
		})
	}
}

func TestHerdrAlignRoundMonitorPersistsEvidenceBeforeWaking(t *testing.T) {
	source, store, _, _ := setupBatch(t)
	s := source.service
	binding := toolcontext.ComputerBinding{BotID: "bot-a", UserID: "user-a", SessionID: "thread-a", TargetID: "pc-a", RunID: "run-a"}
	ctx, err := toolcontext.WithComputerBinding(t.Context(), binding)
	if err != nil {
		t.Fatal(err)
	}
	target := fixtureTarget(store.mounts[binding.TargetID])
	progress := computertarget.BatchProgress{Attempt: "11111111111141118111111111111111", PiSessionID: strings.Repeat("a", 64)}
	r := dbstore.ComputerOperationRecord{ID: "round-operation", BotID: binding.BotID, UserID: binding.UserID, SessionID: binding.SessionID, RunID: binding.RunID, TargetID: binding.TargetID, State: "submitted", TargetFingerprint: computertarget.TargetFingerprint(target)}
	file := target.WorkDir + `\attempts\task.json`
	details := Details{Kind: "herdr_pi_task", Batch: &BatchDetails{Progress: progress, Rounds: []PiRound{{Number: 1, TaskFile: file, StartedAt: time.Now(), PromptState: "unknown"}}}}
	r.Details, _ = json.Marshal(details)
	store.records[r.ID] = r
	files, err := s.inputFiles(ctx, binding, binding.TargetID, target)
	if err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{target.WorkDir + `\sessions`, progress.SessionDirectory(target.WorkDir)} {
		if err := files.Mkdir(ctx, directory); err != nil {
			t.Fatal(err)
		}
	}
	name := "synthetic_" + progress.SessionNumber() + ".jsonl"
	prompt, _ := json.Marshal(computertarget.TaskFilePrompt(file))
	contents := `{"type":"message","id":"u","message":{"role":"user","content":[{"type":"text","text":` + string(prompt) + `}]}}` + "\n" +
		`{"type":"message","id":"a","parentId":"u","message":{"role":"assistant","stopReason":"stop"}}` + "\n"
	if _, err := files.WriteRaw(ctx, progress.SessionDirectory(target.WorkDir)+`\`+name, strings.NewReader(contents)); err != nil {
		t.Fatal(err)
	}
	var waits int
	s.relay.SetNativeCaller(func(_ context.Context, _ computertarget.Scope, _ computertarget.Target, method string, params map[string]any) (computertarget.Receipt, error) {
		if method != "pi.round.wait" {
			t.Fatalf("unexpected call %s", method)
		}
		waits++
		if waits == 1 {
			return envelope(map[string]any{"event": "idle", "promptSeen": true}), nil
		}
		if params["idleAlready"] != true {
			t.Fatal("second wait still allowed idle")
		}
		return envelope(map[string]any{"event": "round_end", "file": name, "line": 2, "stopReason": "stop"}), nil
	})
	var notifications int
	s.WithTerminalObservation(func(ctx context.Context, got dbstore.ComputerOperationRecord, _ Details) {
		notifications++
		_, saved, err := s.load(ctx, binding, got.ID)
		if err != nil || len(saved.Batch.Rounds[0].Events) != notifications {
			t.Fatalf("callback preceded persistence: %+v %v", saved.Batch, err)
		}
		if notifications == 2 && (saved.Batch.Rounds[0].End == nil || saved.Batch.Rounds[0].PromptState != "accepted") {
			t.Fatal("matching record did not settle uncertain prompt")
		}
	})
	s.monitorRound(ctx, binding, r, 1)
	if waits != 2 || notifications != 2 {
		t.Fatalf("waits=%d notifications=%d", waits, notifications)
	}
}
