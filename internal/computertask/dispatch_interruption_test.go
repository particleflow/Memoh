package computertask

import (
	"context"
	"errors"
	"testing"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/toolcontext"
)

func TestSubmitReportsUnreachableComputerAsPreflight(t *testing.T) {
	f := newBatchFixture(t)
	s := f.source.service
	binding := toolcontext.ComputerBinding{BotID: "bot-a", UserID: "user-a", SessionID: "thread-a", TargetID: "pc-a", RunID: "run-a"}
	ctx, err := toolcontext.WithComputerBinding(t.Context(), binding)
	if err != nil {
		t.Fatal(err)
	}
	input := Submit{Kind: "herdr_pi_task", Task: "first", Model: "synthetic-model"}
	s.relay.SetTaskRoot(func(string) (string, error) { return "", computertarget.ErrUnavailable })
	if _, err := s.submit(ctx, binding, input); !errors.Is(err, ErrPreflightUnavailable) || errors.Is(err, ErrDenied) {
		t.Errorf("offline submit = %v, want ErrPreflightUnavailable without ErrDenied", err)
	}

	s.relay.SetTaskRoot(func(string) (string, error) { return fixtureTaskRoot, nil })
	f.store.revoked = true
	if _, err := s.submit(ctx, binding, input); !errors.Is(err, ErrDenied) {
		t.Errorf("forbidden submit = %v, want ErrDenied", err)
	}
}

func TestBatchWaitsForTheComputerToConnect(t *testing.T) {
	f := newBatchFixture(t)
	batch := f.submit(batchItem("first"), batchItem("second"))
	root := func(string) (string, error) { return fixtureTaskRoot, nil }
	relay := f.source.service.relay
	relay.SetTaskRoot(root)
	relay.SetTaskRoot(func(string) (string, error) { return "", computertarget.ErrUnavailable })
	f.scan()
	requireBatchStillQueued(t, f, batch.ID)
	f.scan()
	requireBatchStillQueued(t, f, batch.ID)
	relay.SetTaskRoot(root)
	requireBatchResumesInOrder(t, f, batch.ID)
}

func TestBatchKeepsQueuedItemsWhenTheScanIsStopped(t *testing.T) {
	f := newBatchFixture(t)
	batch := f.submit(batchItem("first"), batchItem("second"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := f.source.service
	authorize := s.authorize
	s.authorize = func(context.Context, toolcontext.ComputerBinding, string, string, string) error {
		cancel()
		return ErrDenied
	}
	if err := f.source.ScanBatches(ctx); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != context.Canceled {
		t.Fatal("scan did not reach the authorization hook")
	}
	requireBatchStillQueued(t, f, batch.ID)
	s.authorize = authorize
	requireBatchResumesInOrder(t, f, batch.ID)
}

func TestBatchCarriesOutAnInterruptedDispatchOnTheSameOperation(t *testing.T) {
	f := newBatchFixture(t)
	batch := f.submit(batchItem("first"), batchItem("second"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	relay := f.source.service.relay
	relay.SetNativeCaller(func(ctx context.Context, scope computertarget.Scope, target computertarget.Target, method string, params map[string]any) (computertarget.Receipt, error) {
		if method == "tab.create" {
			cancel()
			return computertarget.Receipt{}, ctx.Err()
		}
		return f.remote.call(ctx, scope, target, method, params)
	})
	if err := f.source.ScanBatches(ctx); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != context.Canceled {
		t.Fatal("scan did not reach tab.create")
	}
	f.store.mu.Lock()
	var oldID, oldState string
	for id, row := range f.store.records {
		oldID, oldState = id, row.State
	}
	count := len(f.store.records)
	f.store.mu.Unlock()
	if count != 1 || oldID == "" || oldState != "not_started" {
		t.Fatalf("interrupted dispatch recorded %d operations, id=%q state=%q, want one not_started", count, oldID, oldState)
	}
	state := f.record(batch.ID).State
	items := f.items(batch.ID)
	if state != BatchRunning || items[0].State != BatchItemQueued || items[0].OperationID != "" || items[1].State != BatchItemQueued {
		t.Fatalf("batch=%s first=%s (operation recorded on item=%t) second=%s, want running/queued (no operation)/queued", state, items[0].State, items[0].OperationID != "", items[1].State)
	}
	relay.SetNativeCaller(f.remote.call)
	if err := f.source.ScanBatches(t.Context()); err != nil {
		t.Fatal(err)
	}
	first := f.items(batch.ID)[0]
	if first.State != BatchItemInFlight || first.OperationID != oldID {
		t.Fatalf("resumed first item state=%q id=%q previous id=%q, want in_flight with the same operation", first.State, first.OperationID, oldID)
	}
	f.store.mu.Lock()
	resumed := f.store.records[oldID]
	count = len(f.store.records)
	f.store.mu.Unlock()
	if count != 1 || resumed.State != "submitted" {
		t.Fatalf("resumed dispatch recorded %d operations, previous operation state=%q, want one submitted", count, resumed.State)
	}
}

func requireBatchResumesInOrder(t *testing.T, f *batchFixture, id string) {
	t.Helper()
	f.scan()
	items := f.items(id)
	if items[0].State != BatchItemInFlight || items[0].OperationID == "" || items[1].State != BatchItemQueued || items[1].OperationID != "" {
		t.Fatalf("first resumed scan: first=%s id=%q, second=%s id=%q", items[0].State, items[0].OperationID, items[1].State, items[1].OperationID)
	}

	s := f.source.service
	resolve := s.inputFiles
	sessionFiles := map[string]string{}
	s.WithInputFiles(func(ctx context.Context, b toolcontext.ComputerBinding, targetID string, target computertarget.Target) (InputFileSystem, error) {
		files, err := resolve(ctx, b, targetID, target)
		return batchRoundFiles{InputFileSystem: files, sessionFiles: sessionFiles}, err
	})
	defer s.WithInputFiles(resolve)
	f.store.mu.Lock()
	first := f.store.records[items[0].OperationID]
	f.store.mu.Unlock()
	f.acceptObservedRound(first, "stop")
	f.scan()
	f.scan()
	items = f.items(id)
	if items[0].State != BatchItemSucceeded || items[1].State != BatchItemInFlight || items[1].OperationID == "" || items[0].OperationID == items[1].OperationID {
		t.Fatalf("after first item settled: first=%s id=%q, second=%s id=%q", items[0].State, items[0].OperationID, items[1].State, items[1].OperationID)
	}
}

func requireBatchStillQueued(t *testing.T, f *batchFixture, id string) {
	t.Helper()
	state := f.record(id).State
	items := f.items(id)
	if len(items) != 2 {
		t.Fatalf("batch has %d items, want 2", len(items))
	}
	if state != BatchRunning || items[0].State != BatchItemQueued || items[1].State != BatchItemQueued || len(f.remote.calls) != 0 {
		t.Fatalf("want running/queued/queued and no calls, got %s/%s(%s)/%s(%s), %d calls",
			state, items[0].State, items[0].Error, items[1].State, items[1].Error, len(f.remote.calls))
	}
}
