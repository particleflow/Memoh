package computertask

import (
	"context"
	"errors"
	"testing"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/deliverymeta"
)

// The shared-source adapter does not turn a flat source_ref into a path relative
// to an explicitly requested child CWD.
func TestWorkspaceSourceCombinationKeepsArtifactRoot(t *testing.T) {
	const root = `\\synthetic-nas\workspace\computer`
	for _, test := range []struct {
		name, requested string
	}{
		{name: "configured-root", requested: root},
		{name: "explicit-child", requested: root + `\project`},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, service, ctx := newNativeTaskFixture(t)
			f.taskRoot = root
			creates := 0
			service.relay.SetNativeCaller(func(ctx context.Context, scope computertarget.Scope, target computertarget.Target, method string, args map[string]any) (computertarget.Receipt, error) {
				if method != "workspace.create" {
					return f.invoke(ctx, scope, target, method, args)
				}
				if args["cwd"] != test.requested || target.WorkDir != root || target.Producer != f.profile.Producer {
					t.Fatal("unexpected dispatch or changed task/producer root")
				}
				creates++
				return computertarget.Receipt{}, computertarget.ErrUnknown
			})
			result, err := service.submit(ctx, f.binding, Submit{
				Kind: "herdr_pi_task", Model: "synthetic-model", Task: "synthetic root-bound artifact", WorkDir: test.requested,
				Artifact: &deliverymeta.Artifact{SourceRef: "result", Mime: "text/plain"},
			})
			if !errors.Is(err, computertarget.ErrUnknown) || result.ID == "" || creates != 1 {
				t.Fatal("expected one uncertain root workspace creation", err)
			}
			_, details, err := service.load(ctx, f.binding, result.ID)
			if err != nil || details.TargetSnapshot == nil || details.TargetSnapshot.WorkDir != root || details.TargetSnapshot.Producer != f.profile.Producer || details.Batch.Progress.Producer.Task.RootHash != deliverymeta.RootHash(root) || details.Batch.Progress.Producer.Artifact.SourceRef != "result" || f.batch.runs != 0 {
				t.Fatal("original root, source reference or producer snapshot changed", err)
			}
		})
	}
}
