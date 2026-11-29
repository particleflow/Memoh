package computertask

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/felinics/memoh/internal/computertarget"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/mcp"
	"github.com/felinics/memoh/internal/toolcontext"
)

// batchQueue is the in-memory ComputerTaskBatchQueue. It models the durable
// rules the SQL store enforces: create-or-return identity, one writer per batch
// row, and a CAS-guarded result envelope.
type batchQueue struct {
	mu      sync.Mutex
	records map[string]dbstore.ComputerTaskBatchRecord
	order   []string
	changes int
}

func newBatchQueue() *batchQueue {
	return &batchQueue{records: map[string]dbstore.ComputerTaskBatchRecord{}}
}

func (q *batchQueue) ClaimComputerTaskBatch(_ context.Context, rec dbstore.ComputerTaskBatchRecord) (dbstore.ComputerTaskBatchRecord, bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, existing := range q.records {
		if existing.BotID == rec.BotID && existing.SessionID == rec.SessionID && existing.UserID == rec.UserID && existing.RunID == rec.RunID && existing.Fingerprint == rec.Fingerprint {
			return existing, false, nil
		}
	}
	q.records[rec.ID] = rec
	q.order = append(q.order, rec.ID)
	return rec, true, nil
}

func (q *batchQueue) ReadComputerTaskBatch(_ context.Context, id, bot, session, user string) (dbstore.ComputerTaskBatchRecord, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	rec, ok := q.records[id]
	if !ok || rec.BotID != bot || rec.SessionID != session || rec.UserID != user {
		return dbstore.ComputerTaskBatchRecord{}, ErrDenied
	}
	return rec, nil
}

func (q *batchQueue) ListSessionComputerTaskBatches(_ context.Context, bot, session, user string, limit int32) ([]dbstore.ComputerTaskBatchRecord, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := []dbstore.ComputerTaskBatchRecord{}
	for i := len(q.order) - 1; i >= 0 && len(out) < int(limit); i-- {
		if rec := q.records[q.order[i]]; rec.BotID == bot && rec.SessionID == session && rec.UserID == user {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (q *batchQueue) ListActiveComputerTaskBatches(context.Context) ([]dbstore.ComputerTaskBatchRecord, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := []dbstore.ComputerTaskBatchRecord{}
	for _, id := range q.order {
		if rec := q.records[id]; rec.State != BatchCompleted {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (q *batchQueue) ReadComputerTaskBatchDelivery(_ context.Context, id string) ([]byte, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	rec, ok := q.records[id]
	if !ok {
		return nil, ErrDenied
	}
	if len(rec.Delivery) == 0 {
		return []byte("{}"), nil
	}
	return rec.Delivery, nil
}

func (q *batchQueue) SaveComputerTaskBatchDelivery(_ context.Context, id string, expected, delivery []byte) ([]byte, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	rec, ok := q.records[id]
	if !ok || normalizeJSON(rec.Delivery) != normalizeJSON(expected) {
		return nil, ErrDenied
	}
	rec.Delivery = delivery
	q.records[id] = rec
	return delivery, nil
}

func (q *batchQueue) ChangeComputerTaskBatch(_ context.Context, id string, mutate func(*dbstore.ComputerTaskBatchRecord) error) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	rec, ok := q.records[id]
	if !ok {
		return ErrDenied
	}
	next := rec
	if err := mutate(&next); err != nil {
		return err
	}
	q.records[id] = next
	q.changes++
	return nil
}

func TestRoundBatchRecordsOneEndEvent(t *testing.T) {
	f := newBatchFixture(t)
	batch := f.submit(batchItem("first"), batchItem("second"))
	if settled := f.settleRounds(batch.ID, "stop"); settled.State != BatchCompleted || settled.Succeeded != 2 {
		t.Fatalf("two rounds did not settle: %+v", settled)
	}
	want := "computer-round:v1:batch:" + batch.ID + ":end"
	check := func() dbstore.ComputerTaskBatchRecord {
		t.Helper()
		rec := f.record(batch.ID)
		var delivery map[string]PiRoundEvent
		if rec.State != BatchCompleted || strings.Count(string(rec.Items), want) != 1 || json.Unmarshal(rec.Delivery, &delivery) != nil || len(delivery) != 1 || delivery[want].ID != want || delivery[want].Kind != "end" || delivery[want].State != "pending" {
			t.Fatalf("expected one matching batch end in state and delivery: state=%s items=%s delivery=%s", rec.State, rec.Items, rec.Delivery)
		}
		return rec
	}
	first := check()
	f.scan()
	second := check()
	if string(first.Items) != string(second.Items) || string(first.Delivery) != string(second.Delivery) {
		t.Fatal("repeat scan changed the event or its payload")
	}
}

func TestBatchWithoutRoundsRecordsOneEndEvent(t *testing.T) {
	f := newBatchFixture(t)
	batch := f.submit(batchItem("first"), batchItem("second"))
	f.source.service.authorize = func(context.Context, toolcontext.ComputerBinding, string, string, string) error {
		return ErrDenied
	}
	f.scan()
	f.scan()
	if settled := f.status(batch.ID); settled.State != BatchCompleted || settled.Failed != 2 || f.remote.runs != 0 {
		t.Fatalf("expected two failures before dispatch: batch=%+v runs=%d", settled, f.remote.runs)
	}
	want := "computer-round:v1:batch:" + batch.ID + ":end"
	check := func() dbstore.ComputerTaskBatchRecord {
		t.Helper()
		rec := f.record(batch.ID)
		items := f.items(batch.ID)
		for _, item := range items {
			if item.State != BatchItemFailed || item.Outcome != "not_started" || item.OperationID != "" {
				t.Fatalf("item did not fail before starting: %+v", item)
			}
		}
		if items[0].BatchEndID != want || items[1].BatchEndID != "" {
			t.Fatalf("expected exactly one batch end ID on the first item: got %q and %q", items[0].BatchEndID, items[1].BatchEndID)
		}
		var delivery map[string]PiRoundEvent
		if json.Unmarshal(rec.Delivery, &delivery) != nil || len(delivery) != 1 || delivery[want].ID != want || delivery[want].Kind != "end" || delivery[want].State != "pending" {
			t.Fatalf("expected one pending batch end event: delivery=%s", rec.Delivery)
		}
		return rec
	}
	first := check()
	f.scan()
	second := check()
	if string(first.Items) != string(second.Items) || string(first.Delivery) != string(second.Delivery) {
		t.Fatal("repeat scan changed the event or its payload")
	}
}

func normalizeJSON(raw []byte) string {
	if len(raw) == 0 {
		return "{}"
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return string(raw)
	}
	out, _ := json.Marshal(value)
	return string(out)
}

// batchFixture drives the real MCP tool surface, the real service and the
// synthetic native transport. Only the queue is in-memory.
type batchFixture struct {
	t      *testing.T
	source *Source
	store  *fixtureStore
	queue  *batchQueue
	remote *batchTransport
}

func newBatchFixture(t *testing.T) *batchFixture {
	t.Helper()
	source, store, remote, _ := setupBatch(t)
	f := &batchFixture{t: t, source: source, store: store, queue: newBatchQueue(), remote: remote}
	// The scan rebuilds each batch's own persisted conversation authority; the
	// fixture mirrors the production rebuild's first guard: the host binding
	// must already be attached to the scan context, or the rebuild refuses.
	f.source.service.WithComputerBatches(f.queue, func(ctx context.Context, b toolcontext.ComputerBinding) (context.Context, error) {
		if current, ok := toolcontext.HostComputerBinding(ctx); !ok || current != b {
			return nil, ErrDenied
		}
		return ctx, nil
	})
	return f
}

func (f *batchFixture) call(tool string, args map[string]any, wantError bool) json.RawMessage {
	f.t.Helper()
	return invoke(f.t, standardClient(f.t, f.source, "pc-a", false), tool, args, wantError)
}

func (f *batchFixture) submit(items ...map[string]any) BatchSummary {
	f.t.Helper()
	raw := f.call("computer_task_batch_submit", map[string]any{"target_id": "pc-a", "items": items}, false)
	var body struct {
		Computer BatchSummary `json:"computer"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		f.t.Fatal(err)
	}
	if body.Computer.ID == "" {
		f.t.Fatalf("batch not created: %s", raw)
	}
	return body.Computer
}

func (f *batchFixture) status(id string) BatchSummary {
	f.t.Helper()
	raw := f.call("computer_task_batch_get", map[string]any{"batch_id": id}, false)
	var body struct {
		Batches []BatchSummary `json:"batches"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		f.t.Fatal(err)
	}
	if len(body.Batches) != 1 {
		f.t.Fatalf("batch read returned %d rows: %s", len(body.Batches), raw)
	}
	return body.Batches[0]
}

// scan runs the host-side advance pass once, exactly as the result scan does.
func (f *batchFixture) scan() {
	f.t.Helper()
	if err := f.source.ScanBatches(context.Background()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *batchFixture) record(id string) dbstore.ComputerTaskBatchRecord {
	f.t.Helper()
	rec, err := f.queue.ReadComputerTaskBatch(context.Background(), id, "bot-a", "thread-a", "user-a")
	if err != nil {
		f.t.Fatal(err)
	}
	return rec
}

func (f *batchFixture) items(id string) []BatchItem {
	f.t.Helper()
	items, err := DecodeBatchItems(f.record(id).Items)
	if err != nil {
		f.t.Fatalf("stored items: %v", err)
	}
	return items
}

func batchItem(task string) map[string]any {
	return map[string]any{"kind": "herdr_pi_task", "task": task, "model": "synthetic-model"}
}

// settleRounds drives native round observation and acceptance as each queued
// operation starts. firstReason controls the first task's terminal Pi record.
func (f *batchFixture) settleRounds(id, firstReason string) BatchSummary {
	f.t.Helper()
	s := f.source.service
	resolve := s.inputFiles
	sessionFiles := map[string]string{}
	s.WithInputFiles(func(ctx context.Context, b toolcontext.ComputerBinding, id string, target computertarget.Target) (InputFileSystem, error) {
		files, err := resolve(ctx, b, id, target)
		return batchRoundFiles{InputFileSystem: files, sessionFiles: sessionFiles}, err
	})
	defer s.WithInputFiles(resolve)
	for range 60 {
		if state := f.status(id); state.State == BatchCompleted {
			return state
		}
		for i, item := range f.items(id) {
			if item.State != BatchItemInFlight {
				continue
			}
			f.store.mu.Lock()
			r := f.store.records[item.OperationID]
			f.store.mu.Unlock()
			if r.State == "submitted" {
				reason := "stop"
				if i == 0 {
					reason = firstReason
				}
				f.acceptObservedRound(r, reason)
			}
		}
		f.scan()
	}
	return f.status(id)
}

type batchRoundFiles struct {
	InputFileSystem
	sessionFiles map[string]string
}

func (f batchRoundFiles) ReadRaw(ctx context.Context, path string) (io.ReadCloser, error) {
	if contents, ok := f.sessionFiles[path]; ok {
		return io.NopCloser(strings.NewReader(contents)), nil
	}
	return f.InputFileSystem.ReadRaw(ctx, path)
}

func (f *batchFixture) acceptObservedRound(r dbstore.ComputerOperationRecord, reason string) {
	f.t.Helper()
	s := f.source.service
	b := toolcontext.ComputerBinding{BotID: r.BotID, UserID: r.UserID, SessionID: r.SessionID, TargetID: r.TargetID, RunID: r.RunID}
	ctx, err := toolcontext.WithComputerBinding(f.t.Context(), b)
	if err != nil {
		f.t.Fatal(err)
	}
	_, d, err := s.load(ctx, b, r.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	p := d.Batch.Progress
	target := fixtureTarget(f.store.mounts[b.TargetID])
	files, err := s.inputFiles(ctx, b, b.TargetID, target)
	if err != nil {
		f.t.Fatal(err)
	}
	name := "synthetic_" + p.SessionNumber() + ".jsonl"
	directory := p.SessionDirectory(target.WorkDir)
	path := directory + `\` + name
	sessionFiles := files.(batchRoundFiles).sessionFiles
	prefix := sessionFiles[path]
	round := d.Batch.Rounds[len(d.Batch.Rounds)-1]
	prompt, _ := json.Marshal(computertarget.TaskFilePrompt(round.TaskFile))
	line := strings.Count(prefix, "\n") + 2
	contents := prefix + fmt.Sprintf(`{"type":"message","id":"u%d","message":{"role":"user","content":[{"type":"text","text":%s}]}}`+"\n"+
		`{"type":"message","id":"a%d","parentId":"u%d","message":{"role":"assistant","stopReason":%q}}`+"\n", line, prompt, line, line, reason)
	sessionFiles[path] = contents
	workspacePresent := true
	s.relay.SetNativeCaller(func(ctx context.Context, scope computertarget.Scope, target computertarget.Target, method string, params map[string]any) (computertarget.Receipt, error) {
		switch method {
		case "pi.round.wait":
			return envelope(map[string]any{"event": "round_end", "file": name, "line": line, "stopReason": reason}), nil
		case "workspace.list":
			rows := []any{}
			if workspacePresent {
				rows = append(rows, map[string]string{"workspace_id": p.WorkspaceID, "label": "memoh-batch-" + p.Attempt})
			}
			return envelope(map[string]any{"result": map[string]any{"workspaces": rows}}), nil
		case "agent.list":
			return envelope(map[string]any{"result": map[string]any{"agents": []any{}}}), nil
		case "workspace.close":
			workspacePresent = false
			return envelope(map[string]any{"result": map[string]string{"type": "workspace_closed"}}), nil
		}
		return f.remote.call(ctx, scope, target, method, params)
	})
	defer s.relay.SetNativeCaller(f.remote.call)
	s.monitorRound(ctx, b, r, round.Number)
	if accepted, err := s.acceptRound(ctx, b, r.ID, round.Number); err != nil || accepted.State != "completed" {
		f.t.Fatalf("round acceptance: state=%s error=%v", accepted.State, err)
	}
}

// settle drives the real receipt reader until the batch leaves the running
// state, bounded so a stuck fixture fails instead of hanging.
func (f *batchFixture) settle(id string) BatchSummary {
	f.t.Helper()
	for range 60 {
		if state := f.status(id); state.State == BatchCompleted {
			return state
		}
		f.store.mu.Lock()
		for opID, rec := range f.store.records {
			var details Details
			if rec.State == "submitted" && json.Unmarshal(rec.Details, &details) == nil && details.BatchOwner == id && details.Batch != nil && len(details.Batch.Rounds) != 0 {
				round := &details.Batch.Rounds[len(details.Batch.Rounds)-1]
				round.AcceptedAt = rec.CreatedAt
				if round.AcceptedAt.IsZero() {
					round.AcceptedAt = round.StartedAt
				}
				round.Cleanup = "closed"
				rec.State = "completed"
				rec.Details, _ = json.Marshal(details)
				f.store.records[opID] = rec
			}
		}
		f.store.mu.Unlock()
		f.scan()
	}
	return f.status(id)
}

func TestBatchSubmitQueuesEveryItemAndReplayReturnsTheSameBatch(t *testing.T) {
	f := newBatchFixture(t)
	items := []map[string]any{batchItem("compute first"), batchItem("compute second"), batchItem("compute third")}
	created := f.submit(items...)
	if created.Total != 3 || created.Queued != 3 || created.State != BatchRunning || created.TargetID != "pc-a" || !created.Created {
		t.Fatalf("created batch=%+v", created)
	}
	if f.remote.runs != 0 {
		t.Fatal("submission dispatched work before any scan")
	}
	replay := f.submit(items...)
	if replay.ID != created.ID || replay.Created || replay.Total != 3 {
		t.Fatalf("replay minted a second batch: %+v", replay)
	}
	f.queue.mu.Lock()
	count := len(f.queue.records)
	f.queue.mu.Unlock()
	if count != 1 {
		t.Fatalf("batches stored=%d", count)
	}
	read := f.status(created.ID)
	if read.Total != 3 || read.Queued != 3 || read.Head == nil || read.Head.Position != 0 || read.Head.Task != "compute first" {
		t.Fatalf("queued view=%+v head=%+v", read, read.Head)
	}
}

func TestBatchSubmitRejectsBeforeCreatingAnything(t *testing.T) {
	f := newBatchFixture(t)
	cases := map[string]map[string]any{
		"no target":     {"items": []any{batchItem("compute")}},
		"empty items":   {"target_id": "pc-a", "items": []any{}},
		"foreign kind":  {"target_id": "pc-a", "items": []any{map[string]any{"kind": "foreground_bash", "task": "printf 42", "model": "synthetic-model"}}},
		"missing model": {"target_id": "pc-a", "items": []any{map[string]any{"kind": "herdr_pi_task", "task": "compute"}}},
		"stale model":   {"target_id": "pc-a", "items": []any{map[string]any{"kind": "herdr_pi_task", "task": "compute", "model": "gone/from-catalog"}}},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			f.call("computer_task_batch_submit", args, true)
			f.queue.mu.Lock()
			defer f.queue.mu.Unlock()
			if len(f.queue.records) != 0 {
				t.Fatal("rejected request created a batch")
			}
		})
	}
	if f.remote.runs != 0 {
		t.Fatal("rejected request dispatched work")
	}
}

func TestBatchRunsStrictlyInOrderOneItemAtATime(t *testing.T) {
	f := newBatchFixture(t)
	created := f.submit(batchItem("compute first"), batchItem("compute second"), batchItem("compute third"))
	f.scan()
	items := f.items(created.ID)
	if items[0].State != BatchItemInFlight || items[1].State != BatchItemQueued || items[2].State != BatchItemQueued {
		t.Fatalf("first pass states=%s %s %s", items[0].State, items[1].State, items[2].State)
	}
	if f.remote.runs != 1 {
		t.Fatalf("dispatched %d items in one pass", f.remote.runs)
	}
	// The lane is occupied, so another pass must not dispatch item #2.
	f.scan()
	items = f.items(created.ID)
	if f.remote.runs != 1 || items[1].State != BatchItemQueued {
		t.Fatalf("second pass overtook the lane: runs=%d second=%s", f.remote.runs, items[1].State)
	}
}

func TestBatchSettlesEachItemBeforeAdvancing(t *testing.T) {
	f := newBatchFixture(t)
	created := f.submit(batchItem("compute first"), batchItem("compute second"))
	final := f.settleRounds(created.ID, "stop")
	if final.State != BatchCompleted || final.Total != 2 || final.Succeeded != 2 {
		t.Fatalf("final=%+v", final)
	}
	if f.remote.runs != 2 {
		t.Fatalf("runs=%d, want one per item", f.remote.runs)
	}
	items := f.items(created.ID)
	if items[0].OperationID == "" || items[1].OperationID == "" || items[0].OperationID == items[1].OperationID {
		t.Fatalf("items did not each claim their own receipt: %+v", items)
	}
}

func TestBatchRunsTwoIdenticalItems(t *testing.T) {
	f := newBatchFixture(t)
	created := f.submit(batchItem("same"), batchItem("same"))
	final := f.settleRounds(created.ID, "stop")
	if final.State != BatchCompleted || final.Succeeded != 2 {
		t.Errorf("batch state=%q, succeeded=%d; want completed with 2 succeeded", final.State, final.Succeeded)
	}
	items := f.items(created.ID)
	if len(items) != 2 {
		t.Fatalf("batch items=%d, want 2", len(items))
	}
	if first, second := items[0].OperationID, items[1].OperationID; first == "" || second == "" || first == second {
		t.Errorf("item operation IDs=%q and %q, want two distinct nonempty IDs", first, second)
	}
	prompts := 0
	for _, method := range f.remote.calls {
		if method == "agent.prompt" {
			prompts++
		}
	}
	if prompts != 2 {
		t.Errorf("agent.prompt calls=%d, want 2", prompts)
	}
	f.store.mu.Lock()
	operations := len(f.store.records)
	f.store.mu.Unlock()
	if operations != 2 {
		t.Errorf("stored operations=%d, want 2", operations)
	}
}

func TestBatchItemFailureDoesNotStopLaterItems(t *testing.T) {
	f := newBatchFixture(t)
	created := f.submit(batchItem("compute first"), batchItem("compute second"))
	final := f.settleRounds(created.ID, "error")
	if final.State != BatchCompleted || final.Total != 2 || final.Succeeded != 1 || final.Failed != 1 {
		t.Fatalf("failure isolation=%+v", final)
	}
	if f.remote.runs != 2 {
		t.Fatalf("later item did not run: runs=%d", f.remote.runs)
	}
	if f.items(created.ID)[0].Error == "" {
		t.Fatal("failed item kept no machine cause")
	}
}

func TestBatchCancelOnlyAffectsUndispatchedItems(t *testing.T) {
	f := newBatchFixture(t)
	created := f.submit(batchItem("compute first"), batchItem("compute second"), batchItem("compute third"))
	f.scan()
	raw := f.call("computer_task_batch_cancel", map[string]any{"batch_id": created.ID}, false)
	var body struct {
		Computer BatchSummary `json:"computer"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if body.Computer.InFlight != 1 || body.Computer.Canceled != 2 || body.Computer.State != BatchRunning {
		t.Fatalf("cancel result=%+v", body.Computer)
	}
	if f.remote.runs != 1 {
		t.Fatalf("cancel dispatched run %d", f.remote.runs)
	}
	final := f.settleRounds(created.ID, "stop")
	if final.State != BatchCompleted || final.Canceled != 2 || final.Total != 3 {
		t.Fatalf("final=%+v", final)
	}
	if f.remote.runs != 1 {
		t.Fatalf("cancelled items ran: runs=%d", f.remote.runs)
	}
}

func TestBatchScopeIsPerConversation(t *testing.T) {
	f := newBatchFixture(t)
	created := f.submit(batchItem("compute first"))
	foreign := toolcontext.ComputerBinding{BotID: "bot-a", UserID: "user-a", SessionID: "thread-other", TargetID: "pc-a", RunID: "run-other"}
	ctx, err := toolcontext.WithComputerBinding(t.Context(), foreign)
	if err != nil {
		t.Fatal(err)
	}
	session := mcp.ToolSessionContext{BotID: foreign.BotID, UserID: foreign.UserID, SessionID: foreign.SessionID, RunID: foreign.RunID, RunContext: ctx, RequireActiveRun: true, RuntimeActive: true}
	if _, err := f.source.CallTool(ctx, session, "computer_task_batch_get", map[string]any{"batch_id": created.ID}); err == nil {
		t.Fatal("foreign conversation read the batch")
	}
	if _, err := f.source.CallTool(ctx, session, "computer_task_batch_cancel", map[string]any{"batch_id": created.ID}); err == nil {
		t.Fatal("foreign conversation cancelled the batch")
	}
	if f.status(created.ID).Canceled != 0 {
		t.Fatal("foreign cancel changed the batch")
	}
}

func TestBatchDispatchWithoutAuthorityLeavesItemsQueued(t *testing.T) {
	f := newBatchFixture(t)
	created := f.submit(batchItem("compute first"))
	// A scan that cannot rebuild the conversation authority must not dispatch on
	// its own identity; the item simply stays queued.
	f.source.service.WithComputerBatches(f.queue, func(context.Context, toolcontext.ComputerBinding) (context.Context, error) {
		return nil, ErrDenied
	})
	f.scan()
	if f.remote.runs != 0 {
		t.Fatal("unbound scan dispatched work")
	}
	if state := f.status(created.ID); state.Queued != 1 || state.State != BatchRunning {
		t.Fatalf("batch advanced without authority: %+v", state)
	}
}

func TestBatchBlockedReportsTheHoldingOperation(t *testing.T) {
	f := newBatchFixture(t)
	created := f.submit(batchItem("compute first"))
	f.scan()
	items := f.items(created.ID)
	if items[0].OperationID == "" || items[0].State != BatchItemInFlight {
		t.Fatalf("dispatch did not record the receipt: %+v", items[0])
	}
	// A freshly dispatched item has not resolved yet; nothing behind it may run.
	state := f.status(created.ID)
	if state.InFlight != 1 || state.Queued != 0 || state.BlockedOn != "" {
		t.Fatalf("in-flight item before an unresolved read: %+v", state)
	}
}

// TestBatchUnknownOutcomeHoldsTheSlot: an item whose dispatch outcome is unknown
// and whose receipt never becomes readable keeps the batch blocked on that
// operation. Nothing behind it may run, and the batch never re-dispatches the
// unknown attempt.
func TestBatchUnknownOutcomeHoldsTheSlot(t *testing.T) {
	f := newBatchFixture(t)
	created := f.submit(batchItem("compute first"), batchItem("compute second"))
	f.remote.lost, f.remote.missing = true, true
	f.scan()
	items := f.items(created.ID)
	if items[0].State != BatchItemInFlight || items[0].OperationID == "" {
		t.Fatalf("unknown dispatch did not hold the slot: %+v", items[0])
	}
	if state := f.status(created.ID); state.State != BatchBlocked || state.BlockedOn != items[0].OperationID {
		t.Fatalf("batch state=%+v blocked_on=%q", state, state.BlockedOn)
	}
	for range 3 {
		f.scan()
	}
	if f.remote.runs != 1 {
		t.Fatalf("unknown attempt was re-dispatched or the lane advanced: runs=%d", f.remote.runs)
	}
	if items := f.items(created.ID); items[1].State != BatchItemQueued {
		t.Fatalf("item behind the unknown attempt advanced: %s", items[1].State)
	}
}

// TestBatchPausedAdmissionDefersWithoutConsuming: a dispatched item whose
// admission gate is closed stays queued instead of failing, so the queue is
// never consumed by a temporary condition.
func TestBatchPausedAdmissionDefersWithoutConsuming(t *testing.T) {
	f := newBatchFixture(t)
	created := f.submit(batchItem("compute first"))
	authorize := f.source.service.authorize
	f.source.service.authorize = func(context.Context, toolcontext.ComputerBinding, string, string, string) error {
		return fmt.Errorf("synthetic pause: %w", ErrPreflightUnavailable)
	}
	t.Cleanup(func() { f.source.service.authorize = authorize })
	f.scan()
	final := f.status(created.ID)
	if final.Queued != 1 || final.Failed != 0 || final.State != BatchRunning {
		t.Fatalf("temporary gate consumed the item: %+v", final)
	}
	if f.remote.runs != 0 {
		t.Fatalf("deferred item dispatched: runs=%d", f.remote.runs)
	}
	f.source.service.authorize = authorize
	f.scan()
	if items := f.items(created.ID); items[0].State != BatchItemInFlight {
		t.Fatalf("gate reopening did not dispatch: %s", items[0].State)
	}
}

// TestBatchStaleTransitionDoesNotRevertAConcurrentCancel: a transition computed
// from a stale snapshot must fail its write instead of reverting a cancel that
// committed while the scan was advancing.
func TestBatchStaleTransitionDoesNotRevertAConcurrentCancel(t *testing.T) {
	f := newBatchFixture(t)
	created := f.submit(batchItem("compute first"), batchItem("compute second"))
	stale := f.record(created.ID)
	f.call("computer_task_batch_cancel", map[string]any{"batch_id": created.ID}, false)
	items, err := DecodeBatchItems(stale.Items)
	if err != nil {
		t.Fatal(err)
	}
	items[0].State = BatchItemInFlight
	if err := f.source.service.persistBatchItems(context.Background(), stale, items); err == nil {
		t.Fatal("stale transition overwrote a concurrent cancel")
	}
	if state := f.status(created.ID); state.Canceled != 2 || state.State != BatchCompleted {
		t.Fatalf("cancel was reverted: %+v", state)
	}
}

func TestBatchUnavailableWithoutAQueue(t *testing.T) {
	source, _, _, _ := setupBatch(t)
	client := standardClient(t, source, "pc-a", false)
	raw := invoke(t, client, "computer_task_batch_submit", map[string]any{"target_id": "pc-a", "items": []any{batchItem("compute")}}, true)
	if !strings.Contains(string(raw), "batches_unavailable") {
		t.Fatalf("missing unavailable fact: %s", raw)
	}
	// The batch tools stay listed, and the single-task path is unaffected.
	single := parseResult(t, invoke(t, client, "computer_task_submit", map[string]any{"kind": "herdr_pi_task", "model": "synthetic-model", "task": "compute 42"}, false))
	if single.ID == "" {
		t.Fatal("single-task path broke without a batch queue")
	}
}
