package computertask

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/toolcontext"
	"github.com/felinics/memoh/internal/workspace/bridge"
	pb "github.com/felinics/memoh/internal/workspace/bridgepb"
)

type dispatchWorkDirFiles struct {
	InputFileSystem
	outside map[string]bool
	events  *[]string
}

func (f dispatchWorkDirFiles) Stat(ctx context.Context, path string) (*pb.FileEntry, error) {
	if strings.HasPrefix(path, `D:\`) {
		if isDir, ok := f.outside[path]; ok {
			return &pb.FileEntry{IsDir: isDir}, nil
		}
		return nil, bridge.ErrNotFound
	}
	return f.InputFileSystem.Stat(ctx, path)
}

func (f dispatchWorkDirFiles) Mkdir(ctx context.Context, path string) error {
	relative := strings.TrimPrefix(path, `C:\Synthetic\`)
	first, _, _ := strings.Cut(relative, `\`)
	switch first {
	case "attempts", "sessions", "inputs":
	default:
		*f.events = append(*f.events, "mkdir "+path)
	}
	return f.InputFileSystem.Mkdir(ctx, path)
}

func watchDispatchWorkDir(s *Service, call computertarget.NativeCaller, events *[]string) {
	resolve := s.inputFiles
	s.WithInputFiles(func(ctx context.Context, b toolcontext.ComputerBinding, id string, target computertarget.Target) (InputFileSystem, error) {
		files, err := resolve(ctx, b, id, target)
		return dispatchWorkDirFiles{files, map[string]bool{`D:\Existing`: true, `D:\File`: false}, events}, err
	})
	s.relay.SetNativeCaller(func(ctx context.Context, scope computertarget.Scope, target computertarget.Target, method string, args map[string]any) (computertarget.Receipt, error) {
		switch method {
		case "workspace.create", "tab.create":
			cwd, _ := args["cwd"].(string)
			*events = append(*events, method+" "+cwd)
		case "agent.start":
			*events = append(*events, method)
		case "bash.run":
			cwd, _ := args["cwd"].(string)
			*events = append(*events, method+" "+cwd)
		}
		return call(ctx, scope, target, method, args)
	})
}

func checkDispatchWorkDirEvents(t *testing.T, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("dispatch events = %q, want %q", got, want)
	}
}

func TestDispatchWorkDirExistingAbsolute(t *testing.T) {
	const root = `C:\Synthetic`
	for _, tc := range []struct {
		name, cwd, want string
		mkdir           []string
	}{
		{name: "omitted", want: root},
		{name: "dot", cwd: ".", want: root},
		{name: "child", cwd: "child", want: root + `\child`, mkdir: []string{root + `\child`}},
		{name: "nested", cwd: `a\b`, want: root + `\a\b`, mkdir: []string{root + `\a`, root + `\a\b`}},
		{name: "outside_existing", cwd: `D:\Existing`, want: `D:\Existing`},
		{name: "inside_missing", cwd: root + `\child`, want: root + `\child`, mkdir: []string{root + `\child`}},
		{name: "outside_missing", cwd: `D:\Missing`},
		{name: "outside_file", cwd: `D:\File`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, s, ctx := newNativeTaskFixture(t)
			var events []string
			watchDispatchWorkDir(s, f.invoke, &events)
			result, err := s.submit(ctx, f.binding, Submit{Kind: "herdr_pi_task", Model: "synthetic-model", Task: "synthetic task", WorkDir: tc.cwd})
			if tc.want == "" {
				if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "work_dir") || result.ID != "" {
					t.Errorf("submit result ID = %q, error = %v, want work_dir rejection before dispatch", result.ID, err)
				}
				checkDispatchWorkDirEvents(t, events, nil)
				return
			}
			if err != nil || result.ID == "" {
				t.Fatalf("submit failed: ID = %q, error = %v", result.ID, err)
			}
			var want []string
			for _, path := range tc.mkdir {
				want = append(want, "mkdir "+path)
			}
			checkDispatchWorkDirEvents(t, events, append(want, "workspace.create "+tc.want, "tab.create "+tc.want, "agent.start"))
		})
	}
}

func TestDispatchWorkDirSharedByExecutionPaths(t *testing.T) {
	const cwd = `C:\Synthetic\child`
	for _, kind := range []string{"foreground_bash", "reopen", "batch_item"} {
		t.Run(kind, func(t *testing.T) {
			var events []string
			if kind == "batch_item" {
				f := newBatchFixture(t)
				watchDispatchWorkDir(f.source.service, f.remote.call, &events)
				item := batchItem("synthetic batch item")
				item["work_dir"] = "child"
				batch := f.submit(item)
				f.scan()
				if items := f.items(batch.ID); len(items) != 1 || items[0].OperationID == "" {
					t.Fatalf("batch item did not dispatch: %+v", items)
				}
				checkDispatchWorkDirEvents(t, events, []string{"mkdir " + cwd, "workspace.create " + cwd, "tab.create " + cwd, "agent.start"})
				return
			}
			f, s, ctx := newNativeTaskFixture(t)
			if kind == "foreground_bash" {
				watchDispatchWorkDir(s, func(ctx context.Context, scope computertarget.Scope, target computertarget.Target, method string, args map[string]any) (computertarget.Receipt, error) {
					if method == "bash.run" {
						return computertarget.Receipt{}, computertarget.ErrUnknown
					}
					return f.invoke(ctx, scope, target, method, args)
				}, &events)
				first, err := s.submit(ctx, f.binding, Submit{Kind: kind, Task: "printf 42", WorkDir: "child"})
				if err != nil || first.ID == "" || first.State != "unknown" {
					t.Fatalf("foreground submit: %+v %v", first, err)
				}
				checkDispatchWorkDirEvents(t, events, []string{"mkdir " + cwd, "bash.run " + cwd})
				return
			}
			s.store = &resumeOperationStore{nativeTaskStore: f.store}
			first, err := s.submit(ctx, f.binding, Submit{Kind: "herdr_pi_task", Model: "synthetic-model", Task: "synthetic round", WorkDir: "child"})
			if err != nil || first.ID == "" {
				t.Fatalf("original submit: %+v %v", first, err)
			}
			acceptRecordedTestRound(t, ctx, s, f.binding, first.ID, f.invoke)
			r, d, err := s.load(ctx, f.binding, first.ID)
			if err != nil || d.DefaultWorkDir != "child" {
				t.Fatalf("original work_dir = %q, error = %v", d.DefaultWorkDir, err)
			}
			d.Batch.Progress.SelectedModel = "synthetic-model"
			if _, err := s.saveRoundDetails(ctx, r, d); err != nil {
				t.Fatal(err)
			}
			watchDispatchWorkDir(s, f.invoke, &events)
			if _, err := s.followup(ctx, f.binding, Followup{OperationID: first.ID, RequestID: uuid.NewString(), Mode: "current_agent", Task: "synthetic followup"}); err != nil {
				t.Fatal(err)
			}
			checkDispatchWorkDirEvents(t, events, []string{"workspace.create " + cwd, "tab.create " + cwd, "agent.start"})
		})
	}
}
