package computertask

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/deliverymeta"
	"github.com/felinics/memoh/internal/nativeherdr"
	"github.com/felinics/memoh/internal/toolcontext"
	"github.com/felinics/memoh/internal/workspace/bridge"
)

func TestNativeComplexProducerSubmitFitsCLIAndPreservesUnknown(t *testing.T) {
	f, service, ctx := newNativeTaskFixture(t)
	probeOnly := errors.New("synthetic Runtime preflight reached")
	probes := 0
	cli := nativeherdr.NewExecutor(func(context.Context, computertarget.Scope, computertarget.Target) (*bridge.Client, bridge.WorkspaceInfo, error) {
		probes++
		return nil, bridge.WorkspaceInfo{}, probeOnly
	})
	service.relay.SetNativeCaller(func(ctx context.Context, scope computertarget.Scope, target computertarget.Target, method string, params map[string]any) (computertarget.Receipt, error) {
		if method == "agent.prompt" {
			// Invoke the actual production CLI argument encoder, stopping at its
			// injected Runtime resolver. No Exec or real device is contacted.
			if _, err := cli.Invoke(ctx, scope, target, method, params); !errors.Is(err, probeOnly) {
				t.Fatalf("native launch rejected by actual CLI preflight: %v", err)
			}
		}
		if method == "workspace.create" && params["cwd"] != f.taskRoot+`\synthetic_child` {
			t.Fatalf("workspace cwd was not resolved under the task root: %v", params["cwd"])
		}
		return f.invoke(ctx, scope, target, method, params)
	})
	in := Submit{Kind: "herdr_pi_task", Model: "synthetic-model", WorkDir: "synthetic_child", Task: strings.Repeat("雪", 1145), Artifact: &deliverymeta.Artifact{SourceRef: strings.Repeat("r", 23), Mime: "text/plain"}}
	invalid := in
	invalid.WorkDir = "synthetic_child\x00invalid"
	if _, err := service.submit(ctx, f.binding, invalid); !errors.Is(err, computertarget.ErrUnsupported) || len(f.store.records) != 0 || len(f.batch.calls) != 0 {
		t.Fatal("invalid workdir bypassed pre-claim validation", err)
	}
	f.batch.lost, f.batch.missing = true, true
	first, err := service.submit(ctx, f.binding, in)
	if !errors.Is(err, computertarget.ErrUnknown) || first.ID == "" || first.State != "unknown" || probes != 1 || f.batch.runs != 1 {
		t.Fatalf("complex native request did not reach one bounded dispatch: %+v %v probes=%d runs=%d", first, err, probes, f.batch.runs)
	}
	original := f.store.records[first.ID]
	_, details, err := service.load(ctx, f.binding, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	plan := details.Batch.Progress.Producer
	if plan == nil || plan.Task.OperationID != first.ID || plan.Task.RunID != f.binding.RunID || plan.Task.TargetID != f.binding.TargetID || plan.Task.RootHash != deliverymeta.RootHash(f.taskRoot) {
		t.Fatal("producer lost the original native operation authority")
	}
	service = f.restart()
	later := f.binding
	later.RunID = "synthetic-reconnected-run"
	ctx, err = toolcontext.WithComputerBinding(t.Context(), later)
	if err != nil {
		t.Fatal(err)
	}
	again, err := service.submit(ctx, later, in)
	if err != nil || again.ID != first.ID || again.State != "unknown" || len(f.store.records) != 1 || f.batch.runs != 1 {
		t.Fatal("restart replayed the complex request or replaced its operation", err)
	}
	f.batch.missing, f.batch.lost = false, false
	acceptRecordedTestRound(t, ctx, service, later, first.ID, f.invoke)
	got, err := service.observe(ctx, later, first.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	saved := f.store.records[first.ID]
	if got.State != "completed" || got.PiResult == nil || got.PiResult.Outcome != "succeeded" || got.Delivery == nil || got.Delivery.State != "pending" || got.Delivery.Reference != nil || saved.RunID != original.RunID || saved.TargetFingerprint != original.TargetFingerprint || f.batch.runs != 1 {
		t.Fatalf("original receipt recovery changed identity or fabricated NAS delivery: %+v", got)
	}
}
