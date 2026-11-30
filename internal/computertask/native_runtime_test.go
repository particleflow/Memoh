package computertask

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/db"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/deliverymeta"
	"github.com/felinics/memoh/internal/toolcontext"
)

type nativeTaskStore struct {
	*fixtureStore
}

type resumeOperationStore struct {
	*nativeTaskStore
	mu                sync.Mutex
	faultPhase        string
	commitBeforeError bool
	paused            bool
	admitted          []string
	onSaved           func(string)
}

func (s *resumeOperationStore) SaveComputerOperation(ctx context.Context, r dbstore.ComputerOperationRecord) (dbstore.ComputerOperationRecord, error) {
	return s.save(ctx, r, false)
}

func (s *resumeOperationStore) SaveComputerOperationWithAdmission(ctx context.Context, r dbstore.ComputerOperationRecord) (dbstore.ComputerOperationRecord, error) {
	return s.save(ctx, r, true)
}

func (s *resumeOperationStore) save(ctx context.Context, r dbstore.ComputerOperationRecord, admission bool) (dbstore.ComputerOperationRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var details Details
	if err := json.Unmarshal(r.Details, &details); err != nil || details.Batch == nil {
		return r, ErrInvalid
	}
	phase := details.Batch.Progress.Phase
	if admission && s.paused {
		return r, db.ErrComputerAdmissionPaused
	}
	if s.faultPhase != "" && phase == s.faultPhase && !s.commitBeforeError {
		return r, errors.New("synthetic save rejected before commit")
	}
	next, err := s.nativeTaskStore.SaveComputerOperation(ctx, r)
	if err == nil && admission {
		s.admitted = append(s.admitted, phase)
	}
	if err == nil && s.onSaved != nil {
		s.onSaved(phase)
	}
	if err == nil && s.faultPhase != "" && phase == s.faultPhase {
		return next, errors.New("synthetic lost save acknowledgement")
	}
	return next, err
}

type nativeTaskFixture struct {
	t        *testing.T
	store    *nativeTaskStore
	batch    *batchTransport
	assets   *batchAssets
	binding  toolcontext.ComputerBinding
	profile  computertarget.NativeHerdrProfile
	taskRoot string
	files    InputFileResolver
	denied   bool
}

func (f *nativeTaskFixture) HasBotPermission(_ context.Context, bot, user, permission string) (bool, error) {
	return !f.denied && bot == f.binding.BotID && user == f.binding.UserID && permission == "workspace_exec", nil
}

func newNativeTaskFixture(t *testing.T) (*nativeTaskFixture, *Service, context.Context) {
	t.Helper()
	_, store, batch, assets := setupBatch(t)
	f := &nativeTaskFixture{
		files: fixtureInputFiles(t), t: t, store: &nativeTaskStore{fixtureStore: store}, batch: batch, assets: assets,
		binding:  toolcontext.ComputerBinding{BotID: uuid.NewString(), UserID: uuid.NewString(), SessionID: uuid.NewString(), TargetID: uuid.NewString(), RunID: "native-first-run"},
		taskRoot: `C:\Synthetic`,
		profile:  computertarget.NativeHerdrProfile{InstanceID: "herdr-native", Session: "synthetic", BashPath: `C:\Synthetic\Git\bin\bash.exe`, HerdrCLI: `C:\Synthetic\herdr.exe`, HerdrConfigRoot: `C:\Synthetic\herdr`, Agent: computertarget.AgentProfile{Provider: "synthetic", Model: "synthetic-model", ConfigDir: `C:\Synthetic\Pi`, ExecutionMode: "pi-json-v1"}},
	}
	f.profile.Producer = computertarget.ProducerLocator{ProgramPath: `C:\Synthetic\producer.exe`, ConfigDir: `C:\Synthetic\producer-config`, StateDir: `C:\Synthetic\producer-state`}
	raw, err := json.Marshal(map[string]any{"herdr": f.profile})
	if err != nil {
		t.Fatal(err)
	}
	store.mounts = map[string]dbstore.BotRemoteRuntimeBindingRecord{f.binding.TargetID: {
		ID: f.binding.TargetID, BotID: f.binding.BotID, RuntimeID: uuid.NewString(), RuntimeName: "Synthetic native PC", RuntimeUserID: "owner", BotOwnerUserID: "owner", RuntimeProvider: "memoh", RuntimeProviderConfig: raw,
	}}
	ctx, err := toolcontext.WithComputerBinding(t.Context(), f.binding)
	if err != nil {
		t.Fatal(err)
	}
	return f, f.service(), ctx
}

func (f *nativeTaskFixture) relay(call computertarget.NativeCaller) *computertarget.Service {
	relay := computertarget.NewService(f.store, f, call)
	relay.SetUploadTokens(deliverymeta.NewUploadTokens("task-test-signing-key"))
	relay.SetTaskRoot(func(string) (string, error) { return f.taskRoot, nil })
	return relay
}

func (f *nativeTaskFixture) service() *Service {
	relay := f.relay(f.invoke)
	return NewService(f.store, f.store, relay, f.assets, func(context.Context, toolcontext.ComputerBinding, string, string, string) error { return nil }).WithInputFiles(f.files).WithPiModelList(testPiModelList)
}

// invoke checks the selected Runtime and forwards fixed native operations to
// the synthetic CLI fixture. nativeherdr separately tests the Exec transport.
func (f *nativeTaskFixture) invoke(ctx context.Context, scope computertarget.Scope, target computertarget.Target, method string, params map[string]any) (computertarget.Receipt, error) {
	f.t.Helper()
	mount := f.store.mounts[f.binding.TargetID]
	if scope.BotID != f.binding.BotID || scope.UserID != f.binding.UserID || scope.TargetID != f.binding.TargetID || target.NativeRuntimeID != mount.RuntimeID || target.ConnectionID != mount.RuntimeID || target.DeviceID != mount.RuntimeID || target.InstanceID != f.profile.InstanceID {
		f.t.Fatalf("native dispatch lost selected Runtime identity: scope=%+v target=%+v", scope, target)
	}
	return f.batch.call(ctx, scope, target, method, params)
}

func (f *nativeTaskFixture) restart() *Service {
	f.t.Helper()
	// Reconstruct the host service from serialized ledger rows, with no service
	// object or active-turn state retained. Real PG/Runtime process restart is
	// covered by the dedicated integration suites, not claimed by this fixture.
	raw, err := json.Marshal(f.store.records)
	if err != nil {
		f.t.Fatal(err)
	}
	reopened := &fixtureStore{mounts: f.store.mounts}
	if err = json.Unmarshal(raw, &reopened.records); err != nil {
		f.t.Fatal(err)
	}
	f.store = &nativeTaskStore{fixtureStore: reopened}
	f.batch.store = reopened
	return f.service()
}

func acceptRecordedTestRound(t *testing.T, ctx context.Context, service *Service, binding toolcontext.ComputerBinding, id string, call computertarget.NativeCaller) Result {
	t.Helper()
	present, _ := recordTestRound(t, ctx, service, binding, id, call, "stop")
	defer service.relay.SetNativeCaller(call)
	accepted, err := service.acceptRound(ctx, binding, id, 1)
	if err != nil || *present {
		t.Fatalf("round acceptance: %+v, %v, workspace present=%v", accepted, err, *present)
	}
	return accepted
}

func recordTestRound(t *testing.T, ctx context.Context, service *Service, binding toolcontext.ComputerBinding, id string, call computertarget.NativeCaller, reason string, onRemote ...func(string)) (*bool, func(string, string)) {
	t.Helper()
	r, d, err := service.load(ctx, binding, id)
	if err != nil || d.Batch == nil || len(d.Batch.Rounds) != 1 {
		t.Fatalf("missing durable round: %v", err)
	}
	p := d.Batch.Progress
	target, err := service.relay.ResolveTarget(ctx, scope(binding, r.TargetID))
	if err != nil {
		t.Fatal(err)
	}
	files, err := service.inputFiles(ctx, binding, r.TargetID, target)
	if err != nil {
		t.Fatal(err)
	}
	name := "synthetic_" + p.SessionNumber() + ".jsonl"
	prompt, _ := json.Marshal(computertarget.TaskFilePrompt(d.Batch.Rounds[0].TaskFile))
	contents := `{"type":"session","version":3,"cwd":"synthetic"}` + "\n" +
		`{"type":"message","id":"u","message":{"role":"user","content":[{"type":"text","text":` + string(prompt) + `}]}}` + "\n" +
		`{"type":"message","id":"a","parentId":"u","message":{"role":"assistant","stopReason":"` + reason + `"}}` + "\n"
	write := func(file, text string) {
		t.Helper()
		if _, err := files.WriteRaw(ctx, p.SessionDirectory(target.WorkDir)+`\`+file, strings.NewReader(text)); err != nil {
			t.Fatal(err)
		}
	}
	write(name, contents)
	present := true
	label := "memoh-batch-" + p.Attempt
	service.relay.SetNativeCaller(func(ctx context.Context, scope computertarget.Scope, target computertarget.Target, method string, params map[string]any) (computertarget.Receipt, error) {
		var body any
		switch method {
		case "pi.round.wait":
			return envelope(map[string]any{"event": "round_end", "file": name, "line": 3, "stopReason": reason}), nil
		case "workspace.list":
			rows := []map[string]string{}
			if present {
				rows = append(rows, map[string]string{"workspace_id": p.WorkspaceID, "label": label})
			}
			body = map[string]any{"workspaces": rows}
		case "agent.list":
			body = map[string]any{"agents": []any{}}
		case "workspace.close":
			for _, hook := range onRemote {
				hook(method)
			}
			if params["workspaceId"] != p.WorkspaceID {
				return computertarget.Receipt{}, computertarget.ErrTargetChanged
			}
			present = false
			body = map[string]any{"type": "workspace_closed"}
		default:
			return call(ctx, scope, target, method, params)
		}
		return envelope(map[string]any{"session": target.Session, "result": body}), nil
	})
	service.monitorRound(ctx, binding, r, 1)
	return &present, func(old, new string) {
		foreign := "foreign_" + p.SessionNumber() + ".jsonl"
		write(foreign, strings.Replace(contents, old, new, 1))
		r, d, err := service.load(ctx, binding, id)
		if err != nil {
			t.Fatal(err)
		}
		d.Batch.Rounds[0].End.File = foreign
		if _, err := service.saveRoundDetails(ctx, r, d); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNativeRuntimeTaskUnknownReopensSameOperationWithoutBusinessReplay(t *testing.T) {
	f, service, ctx := newNativeTaskFixture(t)
	f.batch.lost, f.batch.missing = true, true
	in := Submit{Kind: "herdr_pi_task", Model: "synthetic-model", Task: "compute synthetic 42"}
	first, err := service.submit(ctx, f.binding, in)
	if !errors.Is(err, computertarget.ErrUnknown) || first.State != "unknown" || first.ID == "" || f.batch.runs != 1 || first.ProcessStopped || first.PiResult != nil {
		t.Fatalf("lost native dispatch: %+v %v runs=%d", first, err, f.batch.runs)
	}
	before := f.store.records[first.ID]
	service = f.restart()
	later := f.binding
	later.RunID = "native-reconnected-run"
	ctx, err = toolcontext.WithComputerBinding(t.Context(), later)
	if err != nil {
		t.Fatal(err)
	}
	again, err := service.submit(ctx, later, in)
	if err != nil || again.ID != first.ID || again.State != "unknown" || len(f.store.records) != 1 || f.batch.runs != 1 {
		t.Fatalf("reconnect replaced or replayed unknown operation: %+v %v", again, err)
	}
	in.Task = "different synthetic request"
	blocked, err := service.submit(ctx, later, in)
	if !errors.Is(err, ErrConflict) || blocked.BlockedByOperation != first.ID || f.batch.runs != 1 {
		t.Fatalf("unknown did not block fresh business input: %+v %v", blocked, err)
	}
	got, err := service.observe(ctx, later, first.ID, true)
	if err != nil || got.ID != first.ID || got.State != "unknown" || got.ProcessStopped || got.PiResult != nil {
		t.Fatalf("missing receipt was treated as completion: %+v %v", got, err)
	}
	f.batch.missing, f.batch.lost = false, false
	acceptRecordedTestRound(t, ctx, service, later, first.ID, f.invoke)
	got, err = service.observe(ctx, later, first.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	after := f.store.records[first.ID]
	if got.State != "completed" || got.PiResult == nil || got.PiResult.Outcome != "succeeded" || f.batch.runs != 1 || after.RunID != before.RunID || after.ID != before.ID || after.TargetID != before.TargetID || after.TargetFingerprint != before.TargetFingerprint {
		t.Fatalf("recovered receipt lost original task/run identity: %+v original=%+v current=%+v", got, before, after)
	}
}

func TestNativeRuntimeAcceptedCLIRequiresMatchingPiCompletion(t *testing.T) {
	for _, mode := range []string{"missing_receipt", "wrong_receipt", "missing_completion", "exit_zero_error"} {
		t.Run(mode, func(t *testing.T) {
			f, service, ctx := newNativeTaskFixture(t)
			first, err := service.submit(ctx, f.binding, Submit{Kind: "herdr_pi_task", Model: "synthetic-model", Task: "synthetic completion boundary"})
			if err != nil || first.State != "submitted" || first.PiResult != nil || first.ProcessStopped {
				t.Fatalf("accepted CLI manufactured completion: %+v %v", first, err)
			}
			var got Result
			switch mode {
			case "missing_receipt":
				got, err = service.observe(ctx, f.binding, first.ID, true)
			case "missing_completion":
				got, err = service.acceptRound(ctx, f.binding, first.ID, 1)
			case "wrong_receipt":
				_, rewrite := recordTestRound(t, ctx, service, f.binding, first.ID, f.invoke, "stop")
				defer service.relay.SetNativeCaller(f.invoke)
				rewrite(`"parentId":"u"`, `"parentId":"another-round"`)
				got, err = service.acceptRound(ctx, f.binding, first.ID, 1)
			case "exit_zero_error":
				recordTestRound(t, ctx, service, f.binding, first.ID, f.invoke, "error")
				defer service.relay.SetNativeCaller(f.invoke)
				r, d, loadErr := service.load(ctx, f.binding, first.ID)
				if loadErr != nil {
					t.Fatal(loadErr)
				}
				exit := 0
				round := &d.Batch.Rounds[0]
				round.ExpectedAssertions = 1
				round.Assertion = &PiAssertion{State: "passed", Expected: 1, Actual: 1, Result: &computertarget.Result{ExitCode: &exit}}
				if _, err := service.saveRoundDetails(ctx, r, d); err != nil {
					t.Fatal(err)
				}
				got, err = service.acceptRound(ctx, f.binding, first.ID, 1)
			}
			if mode == "wrong_receipt" || mode == "missing_completion" {
				if err == nil {
					t.Fatal("unverified completion accepted")
				}
			} else if err != nil {
				t.Fatal(err)
			}
			var persisted Details
			if err := json.Unmarshal(f.store.records[first.ID].Details, &persisted); err != nil {
				t.Fatal(err)
			}
			if mode == "exit_zero_error" {
				if got.PiResult == nil || got.PiResult.Outcome != "failed" || !got.ProcessStopped || got.ExitCode == nil || *got.ExitCode != 0 {
					t.Fatalf("exit 0 replaced Pi outcome: %+v", got)
				}
			} else if !persisted.Batch.Rounds[0].AcceptedAt.IsZero() || got.PiResult != nil {
				t.Fatal("receipt failure published a Pi result")
			}
			if f.batch.runs != 1 {
				t.Fatal("completion failure replayed business input")
			}
		})
	}
}

func TestNativeRuntimeTaskRechecksSelectedPCPermissionAndFingerprint(t *testing.T) {
	for _, mode := range []string{"other_selected_pc", "permission_revoked", "runtime_revoked", "owner_changed", "runtime_replaced", "profile_changed"} {
		t.Run(mode, func(t *testing.T) {
			f, service, ctx := newNativeTaskFixture(t)
			first, err := service.submit(ctx, f.binding, Submit{Kind: "herdr_pi_task", Model: "synthetic-model", Task: "synthetic scoped task"})
			if err != nil {
				t.Fatal(err)
			}
			before := len(f.batch.calls)
			mount := f.store.mounts[f.binding.TargetID]
			binding := f.binding
			switch mode {
			case "other_selected_pc":
				binding.TargetID = uuid.NewString()
				ctx, err = toolcontext.WithComputerBinding(t.Context(), binding)
				if err != nil {
					t.Fatal(err)
				}
			case "permission_revoked":
				f.denied = true
			case "runtime_revoked":
				f.store.revoked = true
			case "owner_changed":
				mount.BotOwnerUserID = "different-owner"
			case "runtime_replaced":
				mount.RuntimeID = uuid.NewString()
			case "profile_changed":
				profile := f.profile
				profile.HerdrConfigRoot = `C:\Different\herdr`
				mount.RuntimeProviderConfig, _ = json.Marshal(map[string]any{"herdr": profile})
			}
			f.store.mounts[f.binding.TargetID] = mount
			if _, err = service.observe(ctx, binding, first.ID, true); err == nil {
				t.Fatal("changed authority/registration observed task")
			}
			if _, err = service.cancel(ctx, binding, first.ID); err == nil {
				t.Fatal("changed authority/registration canceled task")
			}
			if len(f.batch.calls) != before || f.batch.runs != 1 {
				t.Fatal("denial reached native Runtime")
			}
		})
	}
}

func TestNativeRuntimeArtifactRequiresProducerLocatorBeforeClaim(t *testing.T) {
	f, service, ctx := newNativeTaskFixture(t)
	f.profile.Producer = computertarget.ProducerLocator{}
	mount := f.store.mounts[f.binding.TargetID]
	mount.RuntimeProviderConfig, _ = json.Marshal(map[string]any{"herdr": f.profile})
	f.store.mounts[f.binding.TargetID] = mount
	_, err := service.submit(ctx, f.binding, Submit{Kind: "herdr_pi_task", Model: "synthetic-model", Task: "write result", Artifact: &deliverymeta.Artifact{SourceRef: "result", Mime: "text/plain"}})
	if !errors.Is(err, computertarget.ErrUnsupported) || len(f.store.records) != 0 || len(f.batch.calls) != 0 {
		t.Fatal("missing producer location claimed or dispatched work", err)
	}
}

func TestNativeRuntimeBusinessCompletionDoesNotBypassProducerDelivery(t *testing.T) {
	f, service, ctx := newNativeTaskFixture(t)
	// No HostFS/media importer is supplied. The compact result can complete,
	// but a file is deliverable only from the original producer's NAS ledger.
	service.assets = nil
	in := Submit{Kind: "herdr_pi_task", Model: "synthetic-model", Task: "write declared synthetic output", Artifact: &deliverymeta.Artifact{SourceRef: "result", Mime: "text/plain"}}
	first, err := service.submit(ctx, f.binding, in)
	if err != nil {
		t.Fatal(err)
	}
	_, saved, err := service.load(ctx, f.binding, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	plan := saved.Batch.Progress.Producer
	if plan == nil || plan.Task.OperationID != first.ID || plan.Task.RunID != f.binding.RunID || plan.Task.TargetID != f.binding.TargetID || plan.Task.RootHash != deliverymeta.RootHash(f.taskRoot) {
		t.Fatal("native transport replaced producer authority")
	}
	acceptRecordedTestRound(t, ctx, service, f.binding, first.ID, f.invoke)
	got, err := service.observe(ctx, f.binding, first.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if got.PiResult == nil || got.PiResult.Outcome != "succeeded" || got.Delivery == nil || got.Delivery.State != "pending" || got.Delivery.Reference != nil || got.ArtifactHash != "" || len(f.assets.data) != 0 || f.batch.runs != 1 {
		t.Fatalf("execution/CLI success became file delivery: %+v", got)
	}
	artifact, err := service.artifactForObservation(ctx, f.binding, first.ID, "")
	if err != nil || artifact.Delivery == nil || artifact.Delivery.Reference != nil || artifact.ArtifactHash != "" || len(f.assets.data) != 0 {
		t.Fatalf("artifact read imported PC bytes outside producer ledger: %+v %v", artifact, err)
	}
	before := f.batch.producerWakes
	canceled, err := service.cancel(ctx, f.binding, first.ID)
	if err != nil || !canceled.CancelRequested || canceled.State != "completed" || canceled.Delivery.State != "canceled" || canceled.Delivery.Reference != nil {
		t.Fatalf("delivery cancellation rewrote business outcome: %+v %v", canceled, err)
	}
	if _, err = service.observe(ctx, f.binding, first.ID, true); err != nil || f.batch.producerWakes != before || f.batch.runs != 1 {
		t.Fatal("canceled delivery was rewoken or business rerun", err)
	}
}

func TestNativeRuntimeDeliveryRequiresVerifiedDeviceAndOriginalRegistration(t *testing.T) {
	for _, mode := range []string{"valid", "host_binding_only", "other_connection", "other_device", "other_instance", "changed_config"} {
		t.Run(mode, func(t *testing.T) {
			f, service, _, ref := newDeliveryFixture(t)
			runtimeID := uuid.NewString()
			profile := computertarget.NativeHerdrProfile{InstanceID: "herdr-native", Session: "synthetic", BashPath: `C:\Synthetic\Git\bin\bash.exe`, HerdrCLI: `C:\Synthetic\herdr.exe`, HerdrConfigRoot: `C:\Synthetic\herdr`, Agent: computertarget.AgentProfile{Provider: "synthetic", Model: "synthetic-model", ConfigDir: `C:\Synthetic\Pi`, ExecutionMode: "pi-json-v1"}}
			config, _ := json.Marshal(map[string]any{"herdr": profile})
			var err error
			f.target, err = computertarget.DecodeNativeTarget(runtimeID, config)
			if err != nil {
				t.Fatal(err)
			}
			f.id.DeviceID, f.id.InstanceID = f.target.DeviceID, f.target.InstanceID
			f.record.TargetFingerprint = computertarget.TargetFingerprint(f.target)
			now := time.Now()
			p := VerifiedTransfer{Identity: f.id, DeliveryID: "native-file", Reference: ref, Audience: TransferAudience, CredentialID: "synthetic-device-grant", IssuedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Minute), Device: VerifiedTransferDevice{CredentialID: "synthetic-device-grant", ConnectionID: runtimeID, DeviceID: runtimeID, InstanceID: profile.InstanceID}}
			if mode == "host_binding_only" {
				ctx, err := toolcontext.WithComputerBinding(t.Context(), f.id.Binding)
				if err != nil {
					t.Fatal(err)
				}
				if err = service.ReserveTransfer(ctx); !errors.Is(err, ErrDeliveryBinding) || f.record.Revision != 3 {
					t.Fatal("Runtime/HostFS context alone established delivery authority", err)
				}
				return
			}
			switch mode {
			case "other_connection":
				p.Device.ConnectionID = uuid.NewString()
			case "other_device":
				p.Device.DeviceID = uuid.NewString()
			case "other_instance":
				p.Device.InstanceID = "different-herdr"
			case "changed_config":
				f.target.HerdrConfigRoot = `C:\Different\herdr`
			}
			ctx, err := BindVerifiedTransfer(t.Context(), p)
			if err != nil {
				t.Fatal(err)
			}
			err = service.ReserveTransfer(ctx)
			if mode == "valid" {
				if err != nil || f.record.Revision != 4 {
					t.Fatal("original native producer could not reserve its transfer", err)
				}
			} else if err == nil || f.record.Revision != 3 || f.verifications != 0 {
				t.Fatal("another native identity/config acquired file authority", err)
			}
		})
	}
}
