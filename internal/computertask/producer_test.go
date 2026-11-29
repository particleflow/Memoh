package computertask

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/felinics/memoh/internal/computertarget"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/deliverymeta"
	"github.com/felinics/memoh/internal/mcp"
	"github.com/felinics/memoh/internal/toolcontext"
)

func TestRoundDeliveryRegistration(t *testing.T) {
	for _, name := range []string{"dispatch", "missing", "all-missing", "cleanup", "accept-round"} {
		t.Run(name, func(t *testing.T) {
			source, store, transport, _ := setupBatch(t)
			s := source.service
			binding := toolcontext.ComputerBinding{BotID: uuid.NewString(), UserID: uuid.NewString(), SessionID: uuid.NewString(), TargetID: uuid.NewString(), RunID: "producer-run"}
			mount := store.mounts["pc-a"]
			mount.ID, mount.BotID = binding.TargetID, binding.BotID
			store.mounts = map[string]dbstore.BotRemoteRuntimeBindingRecord{mount.ID: mount}
			call := func(ctx context.Context, scope computertarget.Scope, target computertarget.Target, method string, params map[string]any) (computertarget.Receipt, error) {
				if method == "pi.task.date" {
					return envelope(map[string]string{"date": "2026-01-02"}), nil
				}
				return transport.call(ctx, scope, target, method, params)
			}
			s.relay = newFixtureRelay(store, producerPermissions{}, call)
			ctx := t.Context()
			target, files := fixtureProducerDirectory(t, ctx, s, binding)
			in := Submit{Kind: "herdr_pi_task", Model: "synthetic-model", Task: "write declared results", Artifacts: []deliverymeta.Artifact{{SourceRef: "result.txt", Mime: "text/plain"}, {SourceRef: "notes.md", Mime: "text/plain"}}}
			first, err := s.submit(ctx, binding, in)
			if err != nil {
				t.Fatal(err)
			}
			r, d, err := s.load(ctx, binding, first.ID)
			if err != nil {
				t.Fatal(err)
			}
			prefix := binding.BotID + "/project/2026-01-02/"
			plans := d.Batch.Progress.Producer.FilePlans()
			if name == "dispatch" {
				file, err := files.ReadRaw(ctx, d.Batch.Rounds[0].TaskFile)
				if err != nil {
					t.Fatal(err)
				}
				defer file.Close()
				var task struct {
					Artifacts []deliverymeta.Artifact `json:"artifacts"`
					Directory string                  `json:"delivery_directory"`
				}
				if err := json.NewDecoder(file).Decode(&task); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(task.Artifacts, in.Artifacts) || task.Directory != strings.TrimRight(target.WorkDir, `\/`)+`\`+strings.ReplaceAll(strings.TrimSuffix(prefix, "/"), "/", `\`) {
					t.Fatalf("task.json changed declarations or directory: %+v", task)
				}
				if !d.Batch.Progress.Producer.Valid() || plans[0].Artifact.SourceRef != prefix+"result.txt" || plans[1].Artifact.SourceRef != prefix+"notes.md" {
					t.Fatalf("saved references = %q, %q", plans[0].Artifact.SourceRef, plans[1].Artifact.SourceRef)
				}
				return
			}
			const contents = "synthetic result"
			if name != "all-missing" {
				if _, err := files.WriteRaw(ctx, d.Batch.DeliveryDirectory+`\result.txt`, strings.NewReader(contents)); err != nil {
					t.Fatal(err)
				}
			}
			present, _ := recordTestRound(t, ctx, s, binding, first.ID, call, "stop")
			r, d, err = s.load(ctx, binding, first.ID)
			if err != nil {
				t.Fatal(err)
			}
			if name == "accept-round" {
				bound, err := toolcontext.WithComputerBinding(ctx, binding)
				if err != nil {
					t.Fatal(err)
				}
				session := mcp.ToolSessionContext{BotID: binding.BotID, UserID: binding.UserID, SessionID: binding.SessionID, RunID: binding.RunID}
				_, err = source.CallTool(bound, session, "computer_task_result", map[string]any{"operation_id": r.ID, "accept_round": 1})
				if err != nil || *present || len(transport.producerScripts) != 1 {
					t.Fatalf("accept_round registration calls = %d, workspace present = %v, error = %v", len(transport.producerScripts), *present, err)
				}
				return
			}
			if name == "cleanup" {
				d.Batch.Rounds[0].AcceptedAt, d.Batch.Rounds[0].Cleanup = time.Now(), "pending"
				if _, err := s.saveRoundDetails(ctx, r, d); err != nil {
					t.Fatal(err)
				}
				if err := s.ResumeRoundCleanup(ctx, binding, r.ID); err != nil || len(transport.producerScripts) != 0 {
					t.Fatalf("registration before workspace closure: calls=%d error=%v", len(transport.producerScripts), err)
				}
				*present = false
				if err := s.ResumeRoundCleanup(ctx, binding, r.ID); err != nil {
					t.Fatal(err)
				}
				if len(transport.producerScripts) != 1 {
					t.Fatalf("registration calls after confirmed cleanup = %d, want 1", len(transport.producerScripts))
				}
				_, closed, err := s.load(ctx, binding, r.ID)
				if err != nil || closed.Batch.Rounds[0].Cleanup != "closed" {
					t.Fatalf("cleanup was not persisted: %v", err)
				}
				lines := strings.Split(strings.TrimSuffix(transport.producerScripts[0], "\n"), "\n")
				wantLines := []string{`exec >/dev/null 2>&1`, `PATH="/usr/bin:$PATH"`, `set -e`, `export HERDR_PLUGIN_CONFIG_DIR='C:\Synthetic\producer-config' HERDR_PLUGIN_STATE_DIR='C:\Synthetic\producer-state'`, `p="$(cygpath -u 'C:\Synthetic\producer.exe')"`}
				if len(lines) != len(wantLines)+1 || !slices.Equal(lines[:len(wantLines)], wantLines) {
					t.Fatalf("unexpected registration script: %q", lines)
				}
				payload, hasPrefix := strings.CutPrefix(lines[len(wantLines)], `printf '%s' '`)
				payload, hasSuffix := strings.CutSuffix(payload, `' | base64 -d | "$p" -action enqueue-result`)
				if !hasPrefix || !hasSuffix {
					t.Fatalf("unexpected registration line: %q", lines[len(wantLines)])
				}
				raw, err := base64.StdEncoding.DecodeString(payload)
				if err != nil {
					t.Fatal(err)
				}
				file := batchFile(prefix+"result.txt", []byte(contents))
				plan := plans[0]
				token := deliverymeta.NewUploadTokens("task-test-signing-key").Sign(deliverymeta.SelectionV1(plan.Task, "upload", file.Hash, file.Size, plan.Artifact.Mime))
				want, err := json.Marshal(deliverymeta.Closed{Plan: plan, Closed: true, SHA256: file.Hash, SizeBytes: file.Size, UploadToken: token})
				if err != nil || string(raw) != string(want) || plan.Artifact.SourceRef != file.Name {
					t.Fatal("registration record differs from the original closed selection")
				}
				return
			}
			evidence := d.Batch.DeliveryEvidence
			if name == "missing" && evidence[plans[0].DeliveryID()] != batchFile(plans[0].Artifact.SourceRef, []byte(contents)) {
				t.Fatal("written artifact has no matching evidence")
			}
			if evidence[plans[1].DeliveryID()] != (computertarget.BatchFile{Name: plans[1].Artifact.SourceRef}) {
				t.Fatal("missing artifact was not recorded")
			}
			delivery := result(r, d).Delivery
			if f := delivery.Files[1]; f.State != "failed" || f.Stage != "source_missing" || f.Retryable {
				t.Fatalf("missing artifact result = %+v", f)
			}
			if name == "all-missing" {
				if delivery.canAdvance(time.Now()) {
					t.Fatal("missing artifacts can advance")
				}
			} else if delivery.Files[0].State != "pending" || !delivery.canAdvance(time.Now()) {
				t.Fatal("written artifact is not pending")
			}
		})
	}
}

func fixtureProducerDirectory(t *testing.T, ctx context.Context, s *Service, binding toolcontext.ComputerBinding) (computertarget.Target, InputFileSystem) {
	t.Helper()
	s.WithDeliveryProject(func(context.Context, toolcontext.ComputerBinding) (string, error) { return "project", nil })
	target, err := s.relay.ResolveTarget(ctx, scope(binding, binding.TargetID))
	if err != nil {
		t.Fatal(err)
	}
	files, err := s.inputFiles(ctx, binding, binding.TargetID, target)
	if err != nil {
		t.Fatal(err)
	}
	root := strings.TrimRight(target.WorkDir, `\/`)
	for _, path := range []string{root + `\` + binding.BotID, root + `\` + binding.BotID + `\project`} {
		if err := files.Mkdir(ctx, path); err != nil {
			t.Fatal(err)
		}
	}
	return target, files
}

func TestProducerResultRequiresCommittedOriginalLedger(t *testing.T) {
	r := dbstore.ComputerOperationRecord{ID: uuid.NewString(), BotID: uuid.NewString(), UserID: uuid.NewString(), SessionID: uuid.NewString(), TargetID: uuid.NewString(), RunID: "fixture"}
	p := &deliverymeta.Plan{Version: 1, Task: deliverymeta.Task{OperationID: r.ID, BotID: r.BotID, UserID: r.UserID, SessionID: r.SessionID, TargetID: r.TargetID, RunID: r.RunID, Attempt: strings.Repeat("a", 32), Generation: strings.Repeat("b", 32), RootHash: deliverymeta.RootHash(`C:\Fixture`)}, Artifact: deliverymeta.Artifact{SourceRef: "result", Mime: "text/plain"}}
	d := Details{Kind: "herdr_pi_task", Batch: &BatchDetails{Progress: computertarget.BatchProgress{Attempt: p.Task.Attempt, Generation: p.Task.Generation, Producer: p}, Result: &computertarget.PiJSONResult{Outcome: "succeeded"}}}
	entry := deliveryEntry{Reference: DeliveryRequest{Version: 1, Direction: "upload", ContentHash: strings.Repeat("c", 64), SizeBytes: 7, Mime: "text/plain"}, Scope: strings.Repeat("d", 64), At: time.Now(), Outcome: "pending", Lease: "lease", Until: time.Now().Add(time.Minute), Attempts: 1}
	for _, outcome := range []string{"pending", "committed", "failed", "canceled"} {
		entry.Outcome = outcome
		r.Details, _ = json.Marshal(map[string]any{"delivery_ledger": deliveryLedger{Version: 3, Entries: map[string]deliveryEntry{p.DeliveryID(): entry}}})
		got := result(r, d)
		if got.Delivery == nil || got.PiResult.Outcome != "succeeded" || (got.Delivery.Reference != nil) != (outcome == "committed") {
			t.Fatal("execution became delivery proof", outcome)
		}
	}
	d.Batch.DeliveryEvidence = map[string]computertarget.BatchFile{p.DeliveryID(): {Name: p.Artifact.SourceRef}}
	entry.Outcome = "committed"
	r.Details, _ = json.Marshal(map[string]any{"delivery_ledger": deliveryLedger{Version: 3, Entries: map[string]deliveryEntry{p.DeliveryID(): entry}}})
	if got := result(r, d).Delivery; got.State != "delivered" || got.Reference == nil {
		t.Fatal("missing source overrode committed delivery")
	}
	r.Details, _ = json.Marshal(map[string]any{"delivery_ledger": deliveryLedger{Version: 3, Entries: map[string]deliveryEntry{"another-delivery": entry}}})
	if result(r, d).Delivery.Reference != nil {
		t.Fatal("unrelated delivery exposed")
	}
	p.Task.OperationID = uuid.NewString()
	if got := result(r, d).Delivery; got.State != "unavailable" || got.Reference != nil {
		t.Fatal("foreign plan exposed")
	}
}

type producerPermissions struct{}

func (producerPermissions) HasBotPermission(context.Context, string, string, string) (bool, error) {
	return true, nil
}

func TestProducerOriginalOperationAndFiniteWake(t *testing.T) {
	t.Run("single", func(t *testing.T) { exerciseProducerWake(t, false) })
	t.Run("multiple", func(t *testing.T) { exerciseProducerWake(t, true) })
}

func exerciseProducerWake(t *testing.T, multiple bool) {
	t.Helper()
	source, store, transport, _ := setupBatch(t)
	// The integrated compact result path must not import full logs to make
	// producer delivery progress, including after execution has completed.
	source.service.assets = nil
	binding := toolcontext.ComputerBinding{BotID: uuid.NewString(), UserID: uuid.NewString(), SessionID: uuid.NewString(), TargetID: uuid.NewString(), RunID: "producer-run"}
	mount := store.mounts["pc-a"]
	mount.ID = binding.TargetID
	mount.BotID = binding.BotID
	store.mounts = map[string]dbstore.BotRemoteRuntimeBindingRecord{mount.ID: mount}
	call := func(ctx context.Context, scope computertarget.Scope, target computertarget.Target, method string, params map[string]any) (computertarget.Receipt, error) {
		if method == "pi.task.date" {
			return envelope(map[string]string{"date": "2026-01-02"}), nil
		}
		return transport.call(ctx, scope, target, method, params)
	}
	source.service.relay = newFixtureRelay(store, producerPermissions{}, call)
	ctx, err := toolcontext.WithComputerBinding(t.Context(), binding)
	if err != nil {
		t.Fatal(err)
	}
	_, files := fixtureProducerDirectory(t, ctx, source.service, binding)
	input := Submit{Kind: "herdr_pi_task", Model: "synthetic-model", Task: "write declared result", Artifact: &deliverymeta.Artifact{SourceRef: "result", Mime: "text/plain"}}
	if multiple {
		input.Artifacts = []deliverymeta.Artifact{*input.Artifact, {SourceRef: "second", Mime: "text/plain"}}
		input.Artifact = nil
	}
	first, err := source.service.submit(ctx, binding, input)
	if err != nil {
		t.Fatal(err)
	}
	second, err := source.service.submit(ctx, binding, input)
	if err != nil || second.ID != first.ID || transport.runs != 1 {
		t.Fatal("duplicate business submission", err)
	}
	_, saved, err := source.service.load(ctx, binding, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	p := saved.Batch.Progress
	if p.CompletionVersion != computertarget.BatchCompletionVersion || p.Producer == nil || p.Producer.Task.OperationID != first.ID || p.Producer.Task.RunID != binding.RunID {
		t.Fatal("original operation identity lost")
	}
	if _, err := files.WriteRaw(ctx, saved.Batch.DeliveryDirectory+`\result`, strings.NewReader("synthetic result")); err != nil {
		t.Fatal(err)
	}
	acceptRecordedTestRound(t, ctx, source.service, binding, first.ID, call)
	current, err := source.service.observe(ctx, binding, first.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if current.PiResult == nil || current.Delivery == nil || current.Delivery.State != "pending" || current.Delivery.Reference != nil || transport.producerWakes == 0 || transport.runs != 1 {
		t.Fatalf("business completion or acceptance became delivery: result=%+v delivery=%+v wakes=%d runs=%d", current.PiResult, current.Delivery, transport.producerWakes, transport.runs)
	}
	wakes := transport.producerWakes
	if _, err = source.service.observe(ctx, binding, first.ID, true); err != nil || transport.producerWakes != wakes+1 || transport.runs != 1 {
		t.Fatal("completed task did not safely wake pending delivery", err)
	}
	canceled, err := source.service.cancel(ctx, binding, first.ID)
	if err != nil || !canceled.CancelRequested || canceled.State != "completed" || canceled.Delivery.State != "canceled" || canceled.Delivery.Reference != nil {
		t.Fatal("completed execution cannot cancel pending delivery", err)
	}
	if _, err = source.service.observe(ctx, binding, first.ID, true); err != nil || transport.producerWakes != wakes+1 || transport.runs != 1 {
		t.Fatal("canceled producer was woken or rerun", err)
	}
	store.revoked = true
	if _, err = source.service.observe(ctx, binding, first.ID, true); err == nil || transport.producerWakes != wakes+1 {
		t.Fatal("revoked target was used")
	}
}

func TestProducerMultipleLedgerPartialAndCancellation(t *testing.T) {
	r := dbstore.ComputerOperationRecord{ID: uuid.NewString(), BotID: uuid.NewString(), UserID: uuid.NewString(), SessionID: uuid.NewString(), TargetID: uuid.NewString(), RunID: "fixture"}
	p := &deliverymeta.Plan{Version: 2, Task: deliverymeta.Task{OperationID: r.ID, BotID: r.BotID, UserID: r.UserID, SessionID: r.SessionID, TargetID: r.TargetID, RunID: r.RunID, Attempt: strings.Repeat("a", 32), Generation: strings.Repeat("b", 32), RootHash: deliverymeta.RootHash(`C:\Fixture`)}, Artifacts: []deliverymeta.Artifact{{SourceRef: "first", Mime: "text/plain"}, {SourceRef: "second", Mime: "text/plain"}, {SourceRef: "third", Mime: "text/plain"}}}
	d := Details{Batch: &BatchDetails{Progress: computertarget.BatchProgress{Attempt: p.Task.Attempt, Generation: p.Task.Generation, Producer: p}}}
	entries := map[string]deliveryEntry{}
	read := func() *ProducerResult {
		r.Details, _ = json.Marshal(map[string]any{"delivery_ledger": deliveryLedger{Version: 3, Entries: entries}})
		return producerResult(r, d)
	}
	out := read()
	if out.State != "pending" || out.Total != 3 || out.Pending != 3 || out.Files[0].Stage != "closure_or_admission_unknown" {
		t.Fatal("pre-closure falsely completed", out)
	}
	files := p.FilePlans()
	entry := deliveryEntry{Reference: DeliveryRequest{Version: 1, Direction: "upload", ContentHash: strings.Repeat("c", 64), SizeBytes: 7, Mime: "text/plain"}, Scope: strings.Repeat("d", 64), At: time.Now(), Outcome: "committed"}
	entries[files[0].DeliveryID()] = entry
	out = read()
	if out.State != "partial" || out.Delivered != 1 || out.Pending != 2 || !out.hasPending() || out.Reference != nil || out.Files[0].Reference == nil || out.Files[1].Reference != nil {
		t.Fatal("partial delivery lost", out)
	}
	r.CancelRequested = true
	out = read()
	if out.State != "partial" || out.Delivered != 1 || out.Pending != 0 || out.hasPending() || out.Files[0].State != "delivered" || out.Files[1].State != "canceled" {
		t.Fatal("cancel retracted commit", out)
	}
	// Commit can have won each CAS before the observed cancellation.
	for _, file := range files {
		entries[file.DeliveryID()] = entry
	}
	out = read()
	if out.State != "delivered" || out.Delivered != 3 || out.Pending != 0 {
		t.Fatal("committed winners lost", out)
	}
}
