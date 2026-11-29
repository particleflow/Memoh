package computertask

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/db"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/media"
	"github.com/felinics/memoh/internal/storage/providers/localfs"
	"github.com/felinics/memoh/internal/toolcontext"
)

// Synthetic transaction fixture; real PostgreSQL contracts are integration tests.
type deliveryFixture struct {
	dbstore.ComputerOperationStore
	mu                  sync.Mutex
	record              dbstore.ComputerOperationRecord
	id                  DeliveryIdentity
	target              computertarget.Target
	asset               media.Asset
	revoked             bool
	authorizations      int
	conflicts           int
	writeError          error
	loseResponse        error
	revokeAfterConflict bool
	revokeDuringVerify  bool
	verifications       int
}

func newDeliveryFixture(t testing.TB) (*deliveryFixture, *DeliveryService, context.Context, DeliveryRequest) {
	t.Helper()
	f := &deliveryFixture{}
	f.id = DeliveryIdentity{Binding: toolcontext.ComputerBinding{BotID: uuid.NewString(), UserID: uuid.NewString(), SessionID: uuid.NewString(), TargetID: uuid.NewString(), RunID: "synthetic-run"}, OperationID: uuid.NewString(), DeviceID: "fixture-device", InstanceID: "fixture-instance", Attempt: strings.Repeat("a", 32), Generation: strings.Repeat("b", 32)}
	f.target = computertarget.Target{DeviceID: f.id.DeviceID, InstanceID: f.id.InstanceID, Agent: computertarget.AgentProfile{ExecutionMode: "pi-json-v1"}}
	details, _ := json.Marshal(Details{Kind: "herdr_pi_task", Batch: &BatchDetails{Progress: computertarget.BatchProgress{Attempt: f.id.Attempt, Generation: f.id.Generation}}, Phase: "execution-completed"})
	b := f.id.Binding
	f.record = dbstore.ComputerOperationRecord{ID: f.id.OperationID, BotID: b.BotID, UserID: b.UserID, SessionID: b.SessionID, TargetID: b.TargetID, RunID: b.RunID, TargetFingerprint: computertarget.TargetFingerprint(f.target), State: "completed", Details: details, Revision: 3}
	ref := DeliveryRequest{Version: 1, Direction: "upload", ContentHash: strings.Repeat("c", 64), SizeBytes: 42, Mime: "application/octet-stream"}
	f.asset = media.Asset{BotID: b.BotID, ContentHash: ref.ContentHash, SizeBytes: ref.SizeBytes, Mime: ref.Mime}
	ctx, err := toolcontext.WithComputerBinding(context.Background(), b)
	if err != nil {
		t.Fatal(err)
	}
	ctx, err = WithDeliveryIdentity(ctx, f.id)
	if err != nil {
		t.Fatal(err)
	}
	return f, NewDeliveryService(f.transact, f), ctx, ref
}

func (f *deliveryFixture) transact(ctx context.Context, fn func(DeliveryTransaction) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	before := f.record
	err := fn(DeliveryTransaction{Store: f, Authorize: func(context.Context, DeliveryIdentity) (computertarget.Target, error) {
		f.authorizations++
		if f.revoked {
			return computertarget.Target{}, ErrDenied
		}
		return f.target, nil
	}})
	if err != nil {
		f.record = before
		return err
	}
	if f.loseResponse != nil {
		err, f.loseResponse = f.loseResponse, nil
		return err // Committed, but the acknowledgement was lost.
	}
	return ctx.Err()
}

func (f *deliveryFixture) ReadComputerOperation(context.Context, dbstore.ComputerOperationRecord) (dbstore.ComputerOperationRecord, error) {
	return f.record, nil
}

func (f *deliveryFixture) ReadComputerDeliveryEntry(_ context.Context, _ dbstore.ComputerOperationRecord, id string) (dbstore.ComputerDeliveryEntry, error) {
	entry, ok := f.record.DeliveryEntries[id]
	if !ok {
		return entry, db.ErrNotFound
	}
	return entry, nil
}

func (f *deliveryFixture) SaveComputerDeliveryEntry(_ context.Context, r dbstore.ComputerOperationRecord, entry dbstore.ComputerDeliveryEntry) (dbstore.ComputerOperationRecord, error) {
	if f.writeError != nil {
		return r, f.writeError
	}
	if f.conflicts > 0 {
		f.conflicts--
		f.revoked = f.revokeAfterConflict
		return r, deliveryTransactionError(&pgconn.PgError{Code: "40001"}, false)
	}
	if r.Revision != f.record.Revision {
		return r, db.ErrNotFound
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(r.Details, &fields)
	fields["delivery_ledger"] = json.RawMessage(`{"version":5,"storage":"rows"}`)
	r.Details, _ = json.Marshal(fields)
	entry.Ordinal = r.DeliveryEntries[entry.DeliveryID].Ordinal
	if entry.Ordinal == 0 {
		entry.Ordinal = int64(len(r.DeliveryEntries) + 1)
	}
	r.DeliveryEntries = maps.Clone(r.DeliveryEntries)
	if r.DeliveryEntries == nil {
		r.DeliveryEntries = make(map[string]dbstore.ComputerDeliveryEntry)
	}
	r.DeliveryEntries[entry.DeliveryID] = entry
	r.Revision++
	f.record = r
	return r, nil
}

func (f *deliveryFixture) ListComputerDeliveryEntries(_ context.Context, _ dbstore.ComputerOperationRecord, after string, limit int) ([]dbstore.ComputerDeliveryEntry, error) {
	cursor, _ := strconv.ParseInt(after, 10, 64)
	var entries []dbstore.ComputerDeliveryEntry
	for _, entry := range f.record.DeliveryEntries {
		if entry.Ordinal > cursor {
			entries = append(entries, entry)
		}
	}
	slices.SortFunc(entries, func(a, b dbstore.ComputerDeliveryEntry) int { return cmp.Compare(a.Ordinal, b.Ordinal) })
	return entries[:min(len(entries), limit)], nil
}

func TestDeliveryPreservesMissingWriteCause(t *testing.T) {
	for _, cause := range []error{db.ErrNotFound, errors.Join(db.ErrNotFound, io.ErrUnexpectedEOF)} {
		t.Run(cause.Error(), func(t *testing.T) {
			f, s, ctx, ref := newDeliveryFixture(t)
			f.writeError = cause
			if _, err := s.Resolve(ctx, f.id.OperationID, "result", ref, true); err != cause || f.authorizations != 1 || f.record.Revision != 3 {
				t.Fatalf("missing write: err=%v checks=%d revision=%d", err, f.authorizations, f.record.Revision)
			}
		})
	}
}

func TestDeliveryReadsHistoricalRows(t *testing.T) {
	f, s, ctx, ref := newDeliveryFixture(t)
	ref.Direction = "download"
	rawScope, _ := json.Marshal(f.id)
	scope := sha256.Sum256(rawScope)
	entry := deliveryEntry{Reference: ref, Scope: hex.EncodeToString(scope[:]), Outcome: "committed", At: time.Now()}
	data, _ := json.Marshal(entry)
	if _, err := f.SaveComputerDeliveryEntry(ctx, f.record, dbstore.ComputerDeliveryEntry{DeliveryID: "historical", Version: 1, Ordinal: 1, Data: data}); err != nil {
		t.Fatal(err)
	}
	page, err := s.Page(ctx, f.id.OperationID, "")
	if err != nil || len(page.Files) != 1 || page.Files[0].DeliveryID != "historical" || page.Files[0].State != "committed" || page.Files[0].Reference == nil || *page.Files[0].Reference != ref {
		t.Fatalf("historical page: %+v %v", page, err)
	}
	if err := f.transact(ctx, func(tx DeliveryTransaction) error {
		out, err := mutateDeliveryTransaction(ctx, tx, f.id, "historical", ref, 2, func(*deliveryEntry, bool) (bool, error) { return false, nil })
		if err == nil && (out.Outcome != "committed" || out.Revision != "4") {
			t.Fatalf("historical result: %+v", out)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

type fixtureMedia struct{ *bytes.Reader }

func (fixtureMedia) Close() error { return nil }

func (f *deliveryFixture) OpenSeekable(context.Context, string, string) (media.ReadSeekCloser, media.Asset, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.verifications++
	if f.revokeDuringVerify {
		f.revoked = true
	}
	return fixtureMedia{bytes.NewReader(make([]byte, f.asset.SizeBytes))}, f.asset, nil
}

func TestDeliveryCommitResolveAndExecutionSeparation(t *testing.T) {
	f, s, ctx, ref := newDeliveryFixture(t)
	out, err := s.Resolve(ctx, f.id.OperationID, "result-1", ref, false)
	if err != nil || out.Outcome != "absent" || f.record.Revision != 3 {
		t.Fatalf("absent: %+v %v", out, err)
	}
	out, err = s.Commit(ctx, f.id.OperationID, "result-1", ref)
	if err != nil || out.Outcome != "committed" || out.Revision != "4" {
		t.Fatalf("commit: %+v %v", out, err)
	}
	f.asset = media.Asset{} // Ledger truth survives media removal.
	for _, cancel := range []bool{false, true} {
		out, err = s.Resolve(ctx, f.id.OperationID, "result-1", ref, cancel)
		if err != nil || out.Outcome != "committed" {
			t.Fatalf("resolve cancel=%v: %+v %v", cancel, out, err)
		}
	}
	out, err = s.Commit(ctx, f.id.OperationID, "result-1", ref)
	if err != nil || out.Revision != "4" || f.authorizations != 6 || f.verifications != 1 {
		t.Fatalf("idempotency must reauthorize: %+v %v checks=%d", out, err, f.authorizations)
	}
	var details Details
	_ = json.Unmarshal(f.record.Details, &details)
	if f.record.State != "completed" || f.record.CancelRequested || details.Phase != "execution-completed" || details.Batch.Progress.Attempt != f.id.Attempt {
		t.Fatal("delivery changed execution facts")
	}
}

func TestDeliveryUnknownCommitReconcilesBeforeCancel(t *testing.T) {
	for _, cause := range []error{context.DeadlineExceeded, context.Canceled, db.ErrCommitOutcomeUnknown} {
		t.Run(cause.Error(), func(t *testing.T) {
			f, s, ctx, ref := newDeliveryFixture(t)
			f.loseResponse = cause
			if out, err := s.Commit(ctx, f.id.OperationID, "result", ref); !errors.Is(err, cause) || out.Outcome != "" || f.authorizations != 2 {
				t.Fatalf("unknown commit must not retry or acknowledge: %+v %v", out, err)
			}
			out, err := s.Resolve(ctx, f.id.OperationID, "result", ref, true)
			if err != nil || out.Outcome != "committed" {
				t.Fatalf("cancel cannot retract committed association: %+v %v", out, err)
			}
		})
	}
}

func TestDeliveryFenceRaceAndLateCommit(t *testing.T) {
	f, s, ctx, ref := newDeliveryFixture(t)
	out, err := s.Resolve(ctx, f.id.OperationID, "fenced", ref, true)
	if err != nil || out.Outcome != "canceled" {
		t.Fatalf("fence: %+v %v", out, err)
	}
	if _, err := s.Commit(ctx, f.id.OperationID, "fenced", ref); !errors.Is(err, ErrDeliveryConflict) {
		t.Fatalf("late commit crossed fence: %v", err)
	}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if i%2 == 0 {
				_, err := s.Commit(ctx, f.id.OperationID, "race", ref)
				if err != nil && !errors.Is(err, ErrDeliveryConflict) {
					t.Error(err)
				}
			} else if _, err := s.Resolve(ctx, f.id.OperationID, "race", ref, true); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	out, err = s.Resolve(ctx, f.id.OperationID, "race", ref, false)
	if err != nil || (out.Outcome != "committed" && out.Outcome != "canceled") || f.record.Revision != 5 {
		t.Fatalf("one durable winner: %+v %v revision=%d", out, err, f.record.Revision)
	}
}

func TestDeliveryRejectsCrossScopeAndForgedIdentity(t *testing.T) {
	mutations := map[string]func(*DeliveryIdentity){
		"bot":        func(i *DeliveryIdentity) { i.Binding.BotID = uuid.NewString() },
		"user":       func(i *DeliveryIdentity) { i.Binding.UserID = uuid.NewString() },
		"session":    func(i *DeliveryIdentity) { i.Binding.SessionID = uuid.NewString() },
		"target":     func(i *DeliveryIdentity) { i.Binding.TargetID = uuid.NewString() },
		"run":        func(i *DeliveryIdentity) { i.Binding.RunID = "another-run" },
		"operation":  func(i *DeliveryIdentity) { i.OperationID = uuid.NewString() },
		"device":     func(i *DeliveryIdentity) { i.DeviceID = "another-device" },
		"instance":   func(i *DeliveryIdentity) { i.InstanceID = "another-instance" },
		"attempt":    func(i *DeliveryIdentity) { i.Attempt = strings.Repeat("d", 32) },
		"generation": func(i *DeliveryIdentity) { i.Generation = strings.Repeat("e", 32) },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			f, s, ctx, ref := newDeliveryFixture(t)
			id := f.id
			mutate(&id)
			if _, err := WithDeliveryIdentity(ctx, id); !errors.Is(err, ErrDeliveryBinding) {
				t.Fatalf("identity replacement accepted: %v", err)
			}
			forged, _ := toolcontext.WithComputerBinding(context.Background(), id.Binding)
			forged, err := WithDeliveryIdentity(forged, id)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Commit(forged, id.OperationID, "result", ref); !errors.Is(err, ErrDeliveryBinding) || f.record.Revision != 3 {
				t.Fatalf("cross scope accepted: %v", err)
			}
		})
	}
	f, s, _, ref := newDeliveryFixture(t)
	if _, err := s.Commit(context.Background(), f.id.OperationID, "result", ref); !errors.Is(err, ErrDeliveryBinding) || f.authorizations != 0 {
		t.Fatal("operation ID established authority")
	}
}

// E3b regression: a deployment switch of the producer locator (program_path and
// friends), WorkDir or agent locator must not strand an in-flight delivery
// behind a fingerprint refusal. The claim-time snapshot keeps the binding at
// the identity tuple that HistoricalTargetMatches already defines.
func TestDeliveryToleratesDeploymentDriftViaSnapshot(t *testing.T) {
	f, s, ctx, ref := newDeliveryFixture(t)
	f.target.NativeRuntimeID = "runtime-fixture"
	f.target.WorkDir = `C:\Synthetic\work`
	f.target.Producer = computertarget.ProducerLocator{ProgramPath: `C:\Synthetic\producer\transferqueue.exe`, ConfigDir: `C:\Synthetic\producer\config`, StateDir: `C:\Synthetic\producer\state`}
	snapshot := f.target
	details, err := json.Marshal(Details{Kind: "herdr_pi_task", Batch: &BatchDetails{Progress: computertarget.BatchProgress{Attempt: f.id.Attempt, Generation: f.id.Generation}}, Phase: "execution-completed", TargetSnapshot: &snapshot})
	if err != nil {
		t.Fatal(err)
	}
	f.record.Details = details
	f.record.TargetFingerprint = computertarget.TargetFingerprint(f.target)
	// The 2026-11-02 incident shape: only deployment fields move.
	f.target.Producer.ProgramPath = `C:\Synthetic\producer\v2\transferqueue.exe`
	f.target.WorkDir = `C:\Synthetic\work-2`
	f.target.Agent.Provider = "other-provider"
	if out, err := s.Commit(ctx, f.id.OperationID, "result", ref); err != nil || out.Outcome != "committed" {
		t.Fatalf("deployment drift must not strand the delivery: %+v %v", out, err)
	}
	if out, err := s.Resolve(ctx, f.id.OperationID, "result", ref, false); err != nil || out.Outcome != "committed" {
		t.Fatalf("resolve after drift-tolerant commit: %+v %v", out, err)
	}
}

// A fingerprint refusal must carry its own cause so endpoints can separate
// target drift from every other binding failure and from rejected credentials.
func TestDeliveryTargetDriftIsDistinctFromBindingAndCredentialRefusals(t *testing.T) {
	// Identity drift with a snapshot: distinct refusal.
	f, s, ctx, ref := newDeliveryFixture(t)
	f.target.NativeRuntimeID = "runtime-fixture"
	snapshot := f.target
	details, _ := json.Marshal(Details{Kind: "herdr_pi_task", Batch: &BatchDetails{Progress: computertarget.BatchProgress{Attempt: f.id.Attempt, Generation: f.id.Generation}}, TargetSnapshot: &snapshot})
	f.record.Details = details
	f.record.TargetFingerprint = computertarget.TargetFingerprint(f.target)
	f.target.NativeRuntimeID = "runtime-replaced"
	if _, err := s.Commit(ctx, f.id.OperationID, "result", ref); !errors.Is(err, ErrDeliveryTargetDrift) || f.record.Revision != 3 {
		t.Fatalf("identity drift: %v", err)
	}
	// Legacy row without a snapshot: still refused, still with the drift cause.
	f2, s2, ctx2, ref2 := newDeliveryFixture(t)
	f2.target.WorkDir = `C:\Synthetic\moved`
	if _, err := s2.Commit(ctx2, f2.id.OperationID, "result", ref2); !errors.Is(err, ErrDeliveryTargetDrift) {
		t.Fatalf("legacy drift: %v", err)
	}
	// Credential-class refusals keep their own errors.
	f3, s3, ctx3, ref3 := newDeliveryFixture(t)
	f3.revoked = true
	if _, err := s3.Commit(ctx3, f3.id.OperationID, "result", ref3); !errors.Is(err, ErrDenied) {
		t.Fatalf("revoked authorization must stay ErrDenied: %v", err)
	}
}

func TestDeliveryRechecksRevocationAndBoundsCASRetries(t *testing.T) {
	for _, mode := range []string{"revoked-before", "revoked-after-commit", "revoke-on-conflict", "revoke-during-verify", "retry-success", "retry-exhausted"} {
		t.Run(mode, func(t *testing.T) {
			f, s, ctx, ref := newDeliveryFixture(t)
			switch mode {
			case "revoked-after-commit":
				if _, err := s.Commit(ctx, f.id.OperationID, "result", ref); err != nil {
					t.Fatal(err)
				}
				fallthrough
			case "revoked-before":
				f.revoked = true
			case "revoke-on-conflict":
				f.conflicts, f.revokeAfterConflict = 1, true
			case "revoke-during-verify":
				f.revokeDuringVerify = true
			case "retry-success":
				f.conflicts = 2
			case "retry-exhausted":
				f.conflicts = 5
			}
			_, err := s.Commit(ctx, f.id.OperationID, "result", ref)
			switch mode {
			case "retry-success":
				if err != nil || f.authorizations != 4 || f.verifications != 1 {
					t.Fatalf("retry: %v checks=%d", err, f.authorizations)
				}
			case "retry-exhausted":
				if !errors.Is(err, ErrDeliveryRetry) || f.authorizations != 4 || f.verifications != 1 {
					t.Fatalf("budget: %v", err)
				}
			default:
				if !errors.Is(err, ErrDenied) {
					t.Fatalf("revocation: %v", err)
				}
				if _, err := s.Resolve(ctx, f.id.OperationID, "result", ref, true); !errors.Is(err, ErrDenied) {
					t.Fatalf("resolve leaked revoked outcome: %v", err)
				}
			}
		})
	}
}

func TestDeliveryImmutableReferenceLimitsAndVersions(t *testing.T) {
	f, s, ctx, ref := newDeliveryFixture(t)
	if _, err := s.Commit(ctx, f.id.OperationID, "result", ref); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"direction", "hash", "size", "mime"} {
		changed := ref
		switch field {
		case "direction":
			changed.Direction = "download"
		case "hash":
			changed.ContentHash = strings.Repeat("d", 64)
		case "size":
			changed.SizeBytes++
		case "mime":
			changed.Mime = "text/plain"
		}
		if _, err := s.Resolve(ctx, f.id.OperationID, "result", changed, true); !errors.Is(err, ErrDeliveryConflict) {
			t.Fatalf("rebound %s: %v", field, err)
		}
	}
	if out, err := s.Resolve(ctx, f.id.OperationID, "overflow", ref, false); err != nil || out.Outcome != "absent" {
		t.Fatalf("plain lookup: %+v %v", out, err)
	}
	stored := f.record.DeliveryEntries["result"]
	stored.Version = 2
	f.record.DeliveryEntries["result"] = stored
	if _, err := s.Resolve(ctx, f.id.OperationID, "result", ref, false); !errors.Is(err, ErrDeliveryVersion) {
		t.Fatalf("version: %v", err)
	}
}

func TestDeliveryMediaAndInputValidation(t *testing.T) {
	for _, field := range []string{"bot", "hash", "size", "mime", "direction", "id", "version", "legacy"} {
		t.Run(field, func(t *testing.T) {
			f, s, ctx, ref := newDeliveryFixture(t)
			id := "result"
			switch field {
			case "bot":
				f.asset.BotID = uuid.NewString()
			case "hash":
				f.asset.ContentHash = strings.Repeat("d", 64)
			case "size":
				f.asset.SizeBytes++
			case "mime":
				ref.Mime = "text/plain; charset=utf-8"
			case "direction":
				ref.Direction = "other"
			case "id":
				id = "../result"
			case "version":
				ref.Version = 2
			case "legacy":
				f.target.Agent.ExecutionMode = ""
			}
			if _, err := s.Commit(ctx, f.id.OperationID, id, ref); err == nil || f.record.Revision != 3 {
				t.Fatalf("invalid reference accepted: %v", err)
			}
		})
	}
}

func TestDeliveryTransactionErrorClassification(t *testing.T) {
	for _, code := range []string{"40001", "40P01"} {
		if !errors.Is(deliveryTransactionError(&pgconn.PgError{Code: code}, true), ErrDeliveryRetry) {
			t.Fatal("known abort must retry")
		}
	}
	for _, err := range []error{context.Canceled, context.DeadlineExceeded} {
		out := deliveryTransactionError(err, true)
		if !errors.Is(out, db.ErrCommitOutcomeUnknown) || !errors.Is(out, err) {
			t.Fatalf("lost classification: %v", out)
		}
	}
}

func TestDeliveryUnknownCancellationRemainsFenced(t *testing.T) {
	f, s, ctx, ref := newDeliveryFixture(t)
	f.loseResponse = context.DeadlineExceeded
	if _, err := s.Resolve(ctx, f.id.OperationID, "result", ref, true); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lost cancel: %v", err)
	}
	if out, err := s.Resolve(ctx, f.id.OperationID, "result", ref, false); err != nil || out.Outcome != "canceled" {
		t.Fatalf("lost fence: %+v %v", out, err)
	}
	if _, err := s.Commit(ctx, f.id.OperationID, "result", ref); !errors.Is(err, ErrDeliveryConflict) || f.verifications != 0 {
		t.Fatalf("late commit: %v", err)
	}
}

func TestDeliveryFrozenClientIDCompatibility(t *testing.T) {
	f, s, ctx, ref := newDeliveryFixture(t)
	// Same bounded alphabet as transferclient.validID at frozen PR #15.
	for _, id := range []string{"_result", "-result", strings.Repeat("A", 128)} {
		if out, err := s.Resolve(ctx, f.id.OperationID, id, ref, true); err != nil || out.Outcome != "canceled" {
			t.Fatalf("client ID %q: %+v %v", id, out, err)
		}
	}
}

type deliveryZeros struct{}

func (deliveryZeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// Reproducible cached-filesystem cost of the unchanged Media verifier. This
// excludes PostgreSQL/network and does not measure peak RSS or physical disks.
func BenchmarkDeliveryVerifiedCommit(b *testing.B) {
	for _, size := range []int64{64 << 20, 512 << 20} {
		b.Run(strconv.FormatInt(size>>20, 10)+"MiB", func(b *testing.B) {
			f, _, ctx, ref := newDeliveryFixture(b)
			assets := media.NewService(nil, localfs.NewOriginals(b.TempDir()))
			assets.SetRequirePersistence(true)
			asset, err := assets.Ingest(ctx, media.IngestInput{BotID: f.id.Binding.BotID, Mime: ref.Mime, Reader: io.LimitReader(deliveryZeros{}, size), MaxBytes: size})
			if err != nil {
				b.Fatal(err)
			}
			ref.ContentHash, ref.SizeBytes = asset.ContentHash, size
			s := NewDeliveryService(f.transact, assets)
			original := f.record
			b.SetBytes(size)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				f.record = original
				if _, err := s.Commit(ctx, f.id.OperationID, "result", ref); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
