package computertask

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/felinics/memoh/internal/computertarget"
)

func TestRoundDispatchUsesOriginalWorkDir(t *testing.T) {
	for _, action := range []string{"assert", "reopen"} {
		for _, cwd := range []string{"", "child"} {
			name := "omitted"
			if cwd != "" {
				name = "explicit"
			}
			t.Run(action+"/"+name, func(t *testing.T) {
				f, s, ctx := newNativeTaskFixture(t)
				s.store = &resumeOperationStore{nativeTaskStore: f.store}
				in := Submit{Kind: "herdr_pi_task", Model: "synthetic-model", Task: "synthetic round", WorkDir: cwd}
				if action == "assert" {
					in.ExpectedAssertions = 1
				}
				first, err := s.submit(ctx, f.binding, in)
				if err != nil || first.ID == "" {
					t.Fatalf("submit original round: %+v %v", first, err)
				}
				if action == "assert" {
					recordTestRound(t, ctx, s, f.binding, first.ID, f.invoke, "stop")
				} else {
					acceptRecordedTestRound(t, ctx, s, f.binding, first.ID, f.invoke)
				}
				r, d, err := s.load(ctx, f.binding, first.ID)
				if err != nil || d.DefaultWorkDir != cwd || d.Batch.Rounds[0].End == nil {
					t.Fatalf("original directory/round missing from ledger: cwd=%q err=%v", d.DefaultWorkDir, err)
				}
				if action == "reopen" {
					// The synthetic closed-round fixture does not retain the selected model.
					d.Batch.Progress.SelectedModel = in.Model
					if _, err := s.saveRoundDetails(ctx, r, d); err != nil {
						t.Fatal(err)
					}
				}
				want := f.taskRoot
				if cwd != "" {
					want += `\` + cwd
				}
				creates := 0
				s.relay.SetNativeCaller(func(ctx context.Context, scope computertarget.Scope, target computertarget.Target, method string, args map[string]any) (computertarget.Receipt, error) {
					if action == "assert" && method == "bash.run" || action == "reopen" && method == "workspace.create" {
						creates++
						if args["cwd"] != want {
							t.Errorf("connector cwd = %q, want %q", args["cwd"], want)
						}
						return computertarget.Receipt{}, computertarget.ErrUnknown
					}
					return f.invoke(ctx, scope, target, method, args)
				})
				var next Result
				if action == "assert" {
					next, err = s.submit(ctx, f.binding, Submit{Kind: "foreground_bash", Task: "synthetic assertion", AssertionFor: first.ID})
				} else {
					next, err = s.followup(ctx, f.binding, Followup{OperationID: first.ID, RequestID: uuid.NewString(), Mode: "current_agent", Task: "synthetic followup"})
				}
				if !errors.Is(err, computertarget.ErrUnknown) || creates != 1 {
					t.Fatalf("workspace creates = %d, want 1; err=%v state=%s followup=%+v model=%q cleanup=%q canceled=%v", creates, err, next.State, next.Followup, d.Batch.Progress.SelectedModel, d.Batch.Rounds[0].Cleanup, next.CancelRequested)
				}
			})
		}
	}
}

func TestTaskDispatchDefaultsOmittedWorkDirToTaskRoot(t *testing.T) {
	for _, kind := range []string{"foreground_bash", "herdr_pi_task", "batch_item"} {
		t.Run(kind, func(t *testing.T) {
			checkCWD := func(args map[string]any, want string) {
				t.Helper()
				if args["cwd"] != want {
					t.Errorf("connector cwd = %q, want task root %q", args["cwd"], want)
				}
			}
			creates := 0
			if kind == "batch_item" {
				f := newBatchFixture(t)
				f.source.service.relay.SetNativeCaller(func(ctx context.Context, scope computertarget.Scope, target computertarget.Target, method string, args map[string]any) (computertarget.Receipt, error) {
					if method == "workspace.create" {
						creates++
						checkCWD(args, target.WorkDir)
						return computertarget.Receipt{}, computertarget.ErrUnknown
					}
					return f.remote.call(ctx, scope, target, method, args)
				})
				batch := f.submit(batchItem("synthetic batch item"))
				f.scan()
				if items := f.items(batch.ID); len(items) != 1 || items[0].OperationID == "" {
					t.Fatalf("batch item did not dispatch: %+v", items)
				}
			} else {
				f, s, ctx := newNativeTaskFixture(t)
				s.relay.SetNativeCaller(func(ctx context.Context, scope computertarget.Scope, target computertarget.Target, method string, args map[string]any) (computertarget.Receipt, error) {
					if kind == "foreground_bash" && method == "bash.run" || kind == "herdr_pi_task" && method == "workspace.create" {
						creates++
						checkCWD(args, target.WorkDir)
						return computertarget.Receipt{}, computertarget.ErrUnknown
					}
					return f.invoke(ctx, scope, target, method, args)
				})
				in := Submit{Kind: kind, Task: "synthetic task"}
				if kind == "herdr_pi_task" {
					in.Model = "synthetic-model"
				}
				result, err := s.submit(ctx, f.binding, in)
				if result.ID == "" || kind == "foreground_bash" && (err != nil || result.State != "unknown") || kind == "herdr_pi_task" && !errors.Is(err, computertarget.ErrUnknown) {
					t.Fatalf("task did not dispatch: state=%s err=%v", result.State, err)
				}
			}
			if creates != 1 {
				t.Fatalf("workspace creates = %d, want 1", creates)
			}
		})
	}
}

func TestTaskDispatchRejectsInvalidWorkDir(t *testing.T) {
	for name, cwd := range map[string]string{"NUL": "child\x00dir", "too_long": strings.Repeat("x", 4097), "blank": " \t "} {
		t.Run(name, func(t *testing.T) {
			f, s, ctx := newNativeTaskFixture(t)
			s.relay.SetNativeCaller(func(context.Context, computertarget.Scope, computertarget.Target, string, map[string]any) (computertarget.Receipt, error) {
				t.Fatal("invalid cwd reached connector")
				return computertarget.Receipt{}, computertarget.ErrUnknown
			})
			if _, err := s.submit(ctx, f.binding, Submit{Kind: "foreground_bash", Task: "synthetic assertion", WorkDir: cwd}); !errors.Is(err, computertarget.ErrUnsupported) {
				t.Fatalf("invalid cwd was not rejected: %v", err)
			}
		})
	}
}
