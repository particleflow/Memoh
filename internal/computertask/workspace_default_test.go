package computertask

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/felinics/memoh/internal/computertarget"
)

func TestWorkspaceKeepsOriginalIdentity(t *testing.T) {
	f, service, ctx := newNativeTaskFixture(t)
	const selected = `C:\Synthetic\first`
	creates := 0
	service.relay.SetNativeCaller(func(ctx context.Context, scope computertarget.Scope, target computertarget.Target, method string, args map[string]any) (computertarget.Receipt, error) {
		if method != "workspace.create" {
			return f.invoke(ctx, scope, target, method, args)
		}
		if args["cwd"] != selected {
			t.Fatal("unexpected native cwd", args["cwd"])
		}
		creates++
		return computertarget.Receipt{}, computertarget.ErrUnknown
	})
	in := Submit{Kind: "herdr_pi_task", Model: "synthetic-model", Task: "synthetic resume identity", WorkDir: selected}
	first, err := service.submit(ctx, f.binding, in)
	if !errors.Is(err, computertarget.ErrUnknown) || first.ID == "" || creates != 1 {
		t.Fatalf("expected one uncertain create: %+v %v", first, err)
	}
	before, details, err := service.load(ctx, f.binding, first.ID)
	if err != nil || details.DefaultWorkDir != selected || details.Batch.Progress.RequestHash != before.Fingerprint || details.TargetSnapshot == nil || computertarget.TargetFingerprint(*details.TargetSnapshot) != before.TargetFingerprint || details.TargetSnapshot.Producer != f.profile.Producer {
		t.Fatal("resolved directory was not retained with original request identity", err)
	}
	details.TargetSnapshot.WorkDir = `C:\Synthetic\different-root`
	before.Details, err = json.Marshal(details)
	if err != nil {
		t.Fatal(err)
	}
	f.store.records[before.ID] = before // controlled corruption, never a real row
	if _, _, err = service.load(ctx, f.binding, before.ID); !errors.Is(err, computertarget.ErrUnknown) {
		t.Fatal("changed root snapshot was accepted against original target fingerprint", err)
	}
}
