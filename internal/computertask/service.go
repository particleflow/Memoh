// Package computertask owns bounded computer operations independently of any
// Agent engine. MCP and native tool adapters use the same host binding/service.
package computertask

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/db"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/deliverymeta"
	"github.com/felinics/memoh/internal/media"
	"github.com/felinics/memoh/internal/toolcontext"
)

var (
	ErrDenied    = errors.New("computer operation is unavailable in this conversation")
	ErrAmbiguous = errors.New("multiple authorized computers match")
	ErrInvalid   = errors.New("invalid computer task arguments")
	ErrApproval  = errors.New("computer execution requires approval under the existing target policy")
	ErrConflict  = errors.New("another unresolved computer operation blocks this task")
	// Only used before the ledger claim and any business dispatch. It does not
	// classify an in-flight transport failure, which must remain unknown.
	ErrPreflightUnavailable = errors.New("computer connection is unavailable before submission; no operation was created")
)

type Registry interface {
	ListMounts(context.Context, string) ([]dbstore.BotRemoteRuntimeBindingRecord, error)
	GetMount(context.Context, string, string) (dbstore.BotRemoteRuntimeBindingRecord, error)
}
type Assets interface {
	Ingest(context.Context, media.IngestInput) (media.Asset, error)
	Open(context.Context, string, string) (io.ReadCloser, media.Asset, error)
}
type Authorize func(context.Context, toolcontext.ComputerBinding, string, string, string) error

// PiModel is one id from the live Magpie catalog response, as returned at read
// time. No subset, ordering guarantee or default is attached to it. The
// capability fields are internal dispatch data: they are not part of the model
// listing or the selection error face, so the caller-visible catalog is
// unchanged.
type PiModel struct {
	ID            string   `json:"id"`
	Kind          string   `json:"kind,omitempty"`
	Input         []string `json:"input,omitempty"`
	Output        []string `json:"output,omitempty"`
	ContextWindow *int     `json:"-"`
	MaxOutput     *int     `json:"-"`
}

// PiModelList reads the live Magpie model catalog (the provider gateway's
// GET /v1/models result at call time). It reuses the saved provider wiring;
// no provider or credential configuration is owned here.
type PiModelList func(ctx context.Context) ([]PiModel, error)

type Service struct {
	nativeObservationLimit int
	store                  dbstore.ComputerOperationStore
	registry               Registry
	relay                  *computertarget.Service
	assets                 Assets
	authorize              Authorize
	inputFiles             InputFileResolver
	inputReference         InputReferenceOpener
	terminalObservation    func(context.Context, dbstore.ComputerOperationRecord, Details)
	piModelList            PiModelList
	batches                dbstore.ComputerTaskBatchQueue
	batchContext           func(context.Context, toolcontext.ComputerBinding) (context.Context, error)
	roundContext           context.Context
	roundMonitors          sync.Map
	roundAssertions        sync.Map
	workspaceClaims        func(context.Context, string) (map[string]bool, error)
	deliveryProject        func(context.Context, toolcontext.ComputerBinding) (string, error)
}

// WithTerminalObservation registers a host callback for the save that first
// persists a terminal Pi outcome. It runs after the receipt CAS committed and
// must not retry the observation or mutate the operation.
func (s *Service) WithTerminalObservation(observe func(context.Context, dbstore.ComputerOperationRecord, Details)) *Service {
	s.terminalObservation = observe
	return s
}

// reportTerminalOutcome is called only where an immutable parsed outcome is
// saved for the first time; re-reading a saved outcome never re-fires it.
func (s *Service) reportTerminalOutcome(ctx context.Context, r dbstore.ComputerOperationRecord, d Details) {
	if s.terminalObservation != nil {
		s.terminalObservation(ctx, r, d)
	}
}

func (s *Service) WithDeliveryProject(project func(context.Context, toolcontext.ComputerBinding) (string, error)) {
	s.deliveryProject = project
}

func (s *Service) WithWorkspaceClaims(claimed func(context.Context, string) (map[string]bool, error)) {
	s.workspaceClaims = claimed
}

func (s *Service) ReconcileTarget(ctx context.Context, b toolcontext.ComputerBinding) {
	if s.workspaceClaims == nil {
		return
	}
	s.relay.ReconcileWorkspaces(ctx, scope(b, b.TargetID), func(target computertarget.Target) (map[string]bool, error) {
		return s.workspaceClaims(ctx, target.NativeRuntimeID)
	})
}

func NewService(store dbstore.ComputerOperationStore, registry Registry, relay *computertarget.Service, assets Assets, authorize Authorize) *Service {
	return &Service{store: store, registry: registry, relay: relay, assets: assets, authorize: authorize, nativeObservationLimit: 32}
}

type Target struct {
	ID            string   `json:"target_id"`
	Name          string   `json:"name"`
	Capabilities  []string `json:"capabilities"`
	Availability  string   `json:"availability"`
	AgentProtocol string   `json:"agent_protocol,omitempty"`
	// AvailableModels is the live model catalog read at listing time, present
	// only on targets whose configured agent accepts agent tasks.
	AvailableModels []PiModel `json:"available_models,omitempty"`
}
type Submit struct {
	AssertionFor       string                  `json:"assertion_for,omitempty"`
	ExpectedAssertions int                     `json:"expected_assertions,omitempty"`
	Thinking           string                  `json:"thinking,omitempty"`
	Inputs             []string                `json:"inputs,omitempty"`
	Artifact           *deliverymeta.Artifact  `json:"artifact,omitempty"`
	Artifacts          []deliverymeta.Artifact `json:"artifacts,omitempty"`
	TargetID           string                  `json:"target_id,omitempty"`
	Kind               string                  `json:"kind"`
	Task               string                  `json:"task"`
	// Model is this request's Pi model id, one id from the Magpie catalog
	// current at dispatch time. Required for herdr_pi_task; no default exists.
	Model   string `json:"model,omitempty"`
	WorkDir string `json:"work_dir,omitempty"`
	// BatchOwner and BatchItem are set only by the batch dispatcher. Neither
	// is request JSON. A batched item is its own queue entry even when two
	// items have identical bodies, so BatchItem (its 1-based position) is part
	// of its claim identity; a direct submit is identified by its body alone.
	BatchOwner string `json:"-"`
	BatchItem  int    `json:"-"`
}
type Details struct {
	InputPreparationUntil time.Time              `json:"input_preparation_until,omitzero"`
	InputPreparation      string                 `json:"input_preparation,omitempty"`
	TargetSnapshot        *computertarget.Target `json:"target_snapshot,omitempty"`
	DefaultWorkDir        string                 `json:"default_work_dir,omitempty"`
	NativeEvidence        *NativeEvidenceLedger  `json:"native_evidence,omitempty"`
	Followups             []FollowupRecord       `json:"followups,omitempty"`
	Batch                 *BatchDetails          `json:"batch,omitempty"`
	// BatchOwner names the ordered batch this operation advances, when it was
	// dispatched by one. It is the only marker that keeps a batched item out of
	// the per-operation result scan: the batch reports once, for all items.
	BatchOwner   string                           `json:"batch_owner,omitempty"`
	Kind         string                           `json:"kind"`
	Agent        computertarget.AgentProgress     `json:"agent"`
	Output       string                           `json:"output,omitempty"`
	ExitCode     *int                             `json:"exit_code,omitempty"`
	Truncated    bool                             `json:"truncated"`
	Observation  *computertarget.AgentObservation `json:"observation,omitempty"`
	ArtifactHash string                           `json:"artifact_hash,omitempty"`
	Phase        string                           `json:"phase"`
	Foreground   *computertarget.Result           `json:"foreground,omitempty"`
}
type Result struct {
	Round              *PiRoundView                     `json:"round,omitempty"`
	Inputs             *InputResult                     `json:"inputs,omitempty"`
	NativeEvidence     *NativeEvidenceResult            `json:"native_evidence,omitempty"`
	NativeAgentName    string                           `json:"native_agent_name,omitempty"`
	SessionBinding     string                           `json:"session_binding,omitempty"`
	Followups          []FollowupResult                 `json:"followups,omitempty"`
	Followup           *FollowupResult                  `json:"followup,omitempty"`
	BlockedByRequest   string                           `json:"blocked_by_request,omitempty"`
	RequestConflict    bool                             `json:"request_conflict,omitempty"`
	Delivery           *ProducerResult                  `json:"delivery,omitempty"`
	PiResult           *computertarget.PiJSONResult     `json:"pi_result,omitempty"`
	DiagnosticsState   string                           `json:"diagnostics_state,omitempty"`
	StdoutHash         string                           `json:"stdout_hash,omitempty"`
	StderrHash         string                           `json:"stderr_hash,omitempty"`
	StdoutEmpty        bool                             `json:"stdout_empty,omitempty"`
	StderrEmpty        bool                             `json:"stderr_empty,omitempty"`
	ID                 string                           `json:"operation_id"`
	TargetID           string                           `json:"target_id"`
	State              string                           `json:"state"`
	Phase              string                           `json:"phase"`
	Kind               string                           `json:"kind"`
	Output             string                           `json:"output,omitempty"`
	ExitCode           *int                             `json:"exit_code,omitempty"`
	Truncated          bool                             `json:"truncated"`
	Observation        *computertarget.AgentObservation `json:"observation,omitempty"`
	ArtifactHash       string                           `json:"artifact_hash,omitempty"`
	CancelRequested    bool                             `json:"cancel_requested"`
	ProcessStopped     bool                             `json:"process_stopped"`
	CleanupRequired    bool                             `json:"cleanup_required"`
	BlockedByOperation string                           `json:"blocked_by_operation,omitempty"`
	WorkspaceID        string                           `json:"workspace_id,omitempty"`
	PaneID             string                           `json:"pane_id,omitempty"`
	RequestID          string                           `json:"request_id,omitempty"`
}

func fingerprint(value any) string {
	raw, _ := json.Marshal(value)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// claimFingerprint identifies a request within its run.
func claimFingerprint(request Submit) string {
	if request.BatchItem == 0 {
		return fingerprint(request)
	}
	return fingerprint(struct {
		Submit
		Item int
	}{request, request.BatchItem})
}

func scope(b toolcontext.ComputerBinding, target string) computertarget.Scope {
	return computertarget.Scope{BotID: b.BotID, UserID: b.UserID, TargetID: target}
}

func result(r dbstore.ComputerOperationRecord, d Details) Result {
	// A persisted reservation is not proof a worker is still alive. In
	// particular, a process restart must not turn it into a running claim.
	if r.State == "dispatching" {
		r.State = "unknown"
	}
	out := Result{ID: r.ID, TargetID: r.TargetID, State: r.State, Phase: d.Phase, Kind: d.Kind, Output: d.Output, ExitCode: d.ExitCode, Truncated: d.Truncated, Observation: d.Observation, ArtifactHash: d.ArtifactHash, CancelRequested: r.CancelRequested, CleanupRequired: d.Phase != ""}
	out.Inputs = inputResult(d)
	out.Delivery = producerResult(r, d)
	if d.Batch == nil && d.Agent.Name != "" {
		out.NativeEvidence = nativeEvidenceResult(d.NativeEvidence)
		out.NativeAgentName, out.WorkspaceID, out.PaneID = d.Agent.Name, d.Agent.WorkspaceID, d.Agent.PaneID
		out.SessionBinding = "unavailable"
		if d.Agent.AgentSession.Valid() {
			out.SessionBinding = "observed"
		}
		for _, f := range d.Followups {
			out.Followups = append(out.Followups, followupResult(f))
		}
	}
	if d.Foreground != nil {
		out.WorkspaceID, out.PaneID, out.RequestID, out.CleanupRequired = d.Foreground.WorkspaceID, d.Foreground.PaneID, d.Foreground.RequestID, d.Foreground.CleanupRequired
	}
	if d.Batch != nil {
		if len(d.Batch.Rounds) != 0 {
			last := d.Batch.Rounds[len(d.Batch.Rounds)-1]
			out.Round = last.view()
			out.ProcessStopped = last.Cleanup == "closed" || last.Cleanup == "abandoned"
			if !last.AcceptedAt.IsZero() && last.End != nil && last.End.StopReason != "" {
				out.PiResult = &computertarget.PiJSONResult{Outcome: "succeeded", StopReason: last.End.StopReason}
				switch last.End.StopReason {
				case "error":
					out.PiResult.Outcome = "failed"
				case "aborted":
					out.PiResult.Outcome = "aborted"
				case "length":
					out.PiResult.Outcome = "incomplete"
				}
				if last.Assertion != nil && last.Assertion.Result != nil {
					out.ExitCode = last.Assertion.Result.ExitCode
				}
			} else if last.PromptState == "not_started" || last.Cleanup == "abandoned" {
				out.PiResult = &computertarget.PiJSONResult{Outcome: "not_started"}
			}
		}
		out.WorkspaceID, out.PaneID, out.RequestID = d.Batch.Progress.WorkspaceID, d.Batch.Progress.PaneID, d.Batch.Progress.RequestID
		if len(d.Batch.Rounds) == 0 {
			out.ProcessStopped = d.Batch.Receipt != nil && d.Batch.Receipt.Validate(d.Batch.Progress) == nil
			out.PiResult = d.Batch.Result
		}
		if d.Batch.Receipt != nil {
			out.DiagnosticsState = "not_collected"
			ready := len(d.Batch.Files) == 2
			for _, f := range d.Batch.Files {
				ready = ready && (f.ReadyHash != "" || f.Meta.Size == 0)
				if f.Offset > 0 {
					out.DiagnosticsState = "collecting"
				}
			}
			if ready {
				out.DiagnosticsState = "ready"
			}
		}
		for _, f := range d.Batch.Files {
			switch f.Meta.Name {
			case "stdout.jsonl":
				out.StdoutHash = f.ReadyHash
				out.StdoutEmpty = out.ProcessStopped && f.Meta.Size == 0
			case "stderr.txt":
				out.StderrHash = f.ReadyHash
				out.StderrEmpty = out.ProcessStopped && f.Meta.Size == 0
			}
		}
	}
	return out
}

func (s *Service) targets(ctx context.Context, b toolcontext.ComputerBinding) ([]Target, error) {
	var records []dbstore.BotRemoteRuntimeBindingRecord
	if b.TargetID != "native" {
		r, err := s.registry.GetMount(ctx, b.BotID, b.TargetID)
		if err != nil {
			return nil, ErrDenied
		}
		records = []dbstore.BotRemoteRuntimeBindingRecord{r}
	} else {
		var err error
		records, err = s.registry.ListMounts(ctx, b.BotID)
		if err != nil {
			return nil, ErrDenied
		}
	}
	items := []Target{}
	for _, r := range records {
		t, err := s.relay.ResolveTarget(ctx, scope(b, r.ID))
		if err != nil {
			continue
		}
		caps := []string{"foreground_bash"}
		if t.Agent != (computertarget.AgentProfile{}) {
			caps = append(caps, "herdr_pi_task")
		}
		protocol := t.Agent.ExecutionMode
		items = append(items, Target{ID: r.ID, Name: r.RuntimeName, Capabilities: caps, Availability: "not_probed", AgentProtocol: protocol})
	}
	return items, nil
}

func (s *Service) choose(ctx context.Context, b toolcontext.ComputerBinding, requested, kind string) (string, computertarget.Target, error) {
	if requested == "" && b.TargetID != "native" {
		requested = b.TargetID
	}
	if requested == "" {
		items, err := s.targets(ctx, b)
		if err != nil {
			return "", computertarget.Target{}, err
		}
		for _, item := range items {
			for _, capability := range item.Capabilities {
				if capability == kind {
					if requested != "" {
						return "", computertarget.Target{}, ErrAmbiguous
					}
					requested = item.ID
				}
			}
		}
	}
	if requested == "" {
		return "", computertarget.Target{}, ErrDenied
	}
	if err := toolcontext.CheckComputerTarget(ctx, requested); err != nil {
		return "", computertarget.Target{}, ErrDenied
	}
	t, err := s.relay.ResolveTarget(ctx, scope(b, requested))
	if err != nil {
		if errors.Is(err, computertarget.ErrUnavailable) {
			// No connection to this computer right now is not a denial of this request.
			return "", computertarget.Target{}, ErrPreflightUnavailable
		}
		return "", computertarget.Target{}, ErrDenied
	}
	return requested, t, nil
}

func invalidField(path string) error { return fmt.Errorf("%w: %s", ErrInvalid, path) }

func (s *Service) submit(ctx context.Context, b toolcontext.ComputerBinding, in Submit) (Result, error) {
	switch {
	case b.RunID == "":
		return Result{}, ErrInvalid
	case in.Kind != "foreground_bash" && in.Kind != "herdr_pi_task":
		return Result{}, invalidField("kind")
	case strings.TrimSpace(in.Task) == "" || len(in.Task) > 32000 || !utf8.ValidString(in.Task) || strings.ContainsRune(in.Task, 0) || (in.Kind == "foreground_bash" && len(in.Task) > 4096):
		return Result{}, invalidField("task")
	}
	if in.ExpectedAssertions < 0 || in.ExpectedAssertions != 0 && in.Kind != "herdr_pi_task" || in.Thinking != "" && (in.Kind != "herdr_pi_task" || in.Thinking != "high" && in.Thinking != "xhigh" && in.Thinking != "max") {
		return Result{}, ErrInvalid
	}
	if in.AssertionFor != "" {
		return s.assertRound(ctx, b, in)
	}
	if in.WorkDir != "" && in.WorkDir != "." {
		ctx = toolcontext.WithExplicitWorkdir(ctx, in.WorkDir)
	}
	id, target, err := s.choose(ctx, b, in.TargetID, in.Kind)
	if err != nil {
		return Result{}, err
	}
	in.TargetID = id
	if in.Kind == "herdr_pi_task" && target.Agent == (computertarget.AgentProfile{}) {
		return Result{}, computertarget.ErrAgentNotConfigured
	}
	if in.Kind == "herdr_pi_task" && target.Agent.ExecutionMode != "pi-json-v1" {
		return Result{}, computertarget.ErrUnsupported
	}
	// The Pi model is a per-request choice checked against the live Magpie
	// catalog before any durable claim. No default and no substitution exist.
	if in.Kind == "herdr_pi_task" {
		if _, err = s.piModelSnapshot(ctx, in.Model); err != nil {
			return Result{}, err
		}
	} else if in.Model != "" {
		return Result{}, invalidField("model")
	}

	if err := computertarget.ValidateWorkDir(target.WorkDir, in.WorkDir); err != nil {
		return Result{}, err
	}
	if s.authorize == nil {
		return Result{}, ErrDenied
	}
	if err := s.authorize(ctx, b, id, in.Kind, in.Task); err != nil {
		return Result{}, err
	}
	if in.Artifact != nil || in.Artifacts != nil {
		field := "artifact"
		if in.Artifacts != nil {
			field = "artifacts"
		}
		switch {
		case in.Artifact != nil && in.Artifacts != nil, in.Kind != "herdr_pi_task", target.Agent.ExecutionMode != "pi-json-v1":
			return Result{}, invalidField(field)
		case in.Artifact != nil:
			if child := in.Artifact.InvalidField(); child != "" {
				return Result{}, invalidField("artifact." + child)
			}
		default:
			if path := deliverymeta.InvalidArtifactsField(in.Artifacts); path != "" {
				return Result{}, invalidField(path)
			}
		}
	}
	inputs, err := s.inputReferences(ctx, b, in, target)
	if err != nil {
		return Result{}, err
	}
	operationID := uuid.NewString()
	prepare := func(operationID string) (Details, string, error) {
		d := Details{Kind: in.Kind, BatchOwner: in.BatchOwner}
		if target.NativeRuntimeID != "" {
			snapshot := target
			d.TargetSnapshot = &snapshot
		}
		if in.WorkDir != "" {
			d.DefaultWorkDir = in.WorkDir
		}
		if in.Kind == "herdr_pi_task" && target.Agent.ExecutionMode == "pi-json-v1" {
			d.Batch = &BatchDetails{Progress: computertarget.BatchProgress{LayoutVersion: computertarget.BatchLayoutVersion, CompletionVersion: computertarget.BatchCompletionVersion, Attempt: strings.ReplaceAll(uuid.NewString(), "-", ""), Generation: strings.ReplaceAll(uuid.NewString(), "-", ""), RequestHash: fingerprint(in), PiSessionID: fingerprint([]string{b.BotID, b.SessionID, b.UserID, id, in.WorkDir})}}
			if len(inputs) != 0 {
				d.Batch.Progress.Inputs = &deliverymeta.InputPlan{Version: 2, Task: deliverymeta.Task{OperationID: operationID, BotID: b.BotID, UserID: b.UserID, SessionID: b.SessionID, TargetID: id, RunID: b.RunID, Attempt: d.Batch.Progress.Attempt, Generation: d.Batch.Progress.Generation, RootHash: deliverymeta.RootHash(target.WorkDir)}, Files: inputs}
			}
			d.Batch.Progress.Thinking = in.Thinking

			if in.Artifact != nil || in.Artifacts != nil {
				d.Batch.Progress.Producer = &deliverymeta.Plan{Version: 1, Task: deliverymeta.Task{OperationID: operationID, BotID: b.BotID, UserID: b.UserID, SessionID: b.SessionID, TargetID: id, RunID: b.RunID, Attempt: d.Batch.Progress.Attempt, Generation: d.Batch.Progress.Generation, RootHash: deliverymeta.RootHash(target.WorkDir)}}
				if in.Artifact != nil {
					d.Batch.Progress.Producer.Artifact = *in.Artifact
				} else {
					d.Batch.Progress.Producer.Version = 2
					d.Batch.Progress.Producer.Artifacts = append([]deliverymeta.Artifact(nil), in.Artifacts...)
				}
			}
			if err := computertarget.ValidateBatchRequest(d.Batch.Progress, target, in.WorkDir, in.Task, in.Model); err != nil {
				return Details{}, "", err
			}
		}
		cwd, err := s.resolveDispatchWorkDir(ctx, b, id, target, in.WorkDir)
		if err != nil {
			return Details{}, "", err
		}
		return d, cwd, nil
	}
	d, cwd, err := prepare(operationID)
	if err != nil {
		return Result{}, err
	}
	s.ReconcileTarget(ctx, toolcontext.ComputerBinding{BotID: b.BotID, UserID: b.UserID, SessionID: b.SessionID, RunID: b.RunID, TargetID: id})
	raw, _ := json.Marshal(d)
	r, created, err := s.store.ClaimComputerOperation(ctx, dbstore.ComputerOperationRecord{ID: operationID, BotID: b.BotID, SessionID: b.SessionID, UserID: b.UserID, RunID: b.RunID, TargetID: id, Fingerprint: claimFingerprint(in), TargetFingerprint: computertarget.TargetFingerprint(target), Details: raw})
	if err != nil {
		if admissionBlocked(err) {
			return Result{}, err
		}
		return Result{}, ErrDenied
	}
	if !created {
		if r.TargetFingerprint != computertarget.TargetFingerprint(target) {
			return Result{}, computertarget.ErrTargetChanged
		}
		d = Details{} // absent legacy fields must not inherit a new request's defaults
		if json.Unmarshal(r.Details, &d) != nil {
			return Result{}, computertarget.ErrUnknown
		}
		if r.Fingerprint != claimFingerprint(in) {
			blocked := result(r, d)
			blocked.BlockedByOperation = r.ID
			return blocked, ErrConflict
		}
		if r.State != "not_started" {
			return result(r, d), nil
		}
		// The same request in this run was accepted before but never started
		// (its dispatch was interrupted before anything was sent): carry it
		// out now, on that same operation.
		if d, cwd, err = prepare(r.ID); err != nil {
			return Result{}, err
		}
	}
	save := func(state string) error {
		r.State = state
		if d.Batch != nil && hasBatchInputs(d.Batch.Progress) {
			var err error
			r.Details, err = preparedInputDetails(r.Details, d)
			if err != nil {
				return computertarget.ErrUnknown
			}
		} else {
			r.Details, _ = json.Marshal(d)
		}
		persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		next, err := s.store.SaveComputerOperation(persist, r)
		if err != nil {
			r.State = "unknown"
			d.ExitCode = nil
			return computertarget.ErrUnknown
		}
		r = next
		return nil
	}
	work, cancel := context.WithTimeout(computertarget.PinRegistration(ctx, scope(b, id), r.TargetFingerprint), 35*time.Second)
	defer cancel()
	if in.Kind == "foreground_bash" {
		d.Phase = "foreground_dispatch"
		if err := save("dispatching"); err != nil {
			return result(r, d), err
		}
		out, runErr := s.relay.Execute(work, computertarget.Request{Scope: scope(b, id), Command: in.Task, WorkDir: cwd, Timeout: 30 * time.Second})
		d.Foreground = &out
		d.Output, d.ExitCode, d.Truncated = out.Output, out.ExitCode, out.Truncated
		state := out.State
		if state != "completed" && state != "not_started" && state != "rejected" {
			state = "unknown"
		}
		d.Phase = "foreground_" + state
		if err := save(state); err != nil {
			return result(r, d), err
		}
		if runErr != nil && state == "unknown" {
			return result(r, d), nil
		}
		return result(r, d), runErr
	}
	if d.Batch != nil {
		return s.dispatchBatch(work, b, in, cwd, target, &r, &d, save)
	}
	return result(r, d), computertarget.ErrUnsupported
}

func (s *Service) load(ctx context.Context, b toolcontext.ComputerBinding, id string) (dbstore.ComputerOperationRecord, Details, error) {
	return s.loadWithResolver(ctx, b, id, s.relay.ResolveTarget, false)
}

func (s *Service) loadHistory(ctx context.Context, b toolcontext.ComputerBinding, id string) (dbstore.ComputerOperationRecord, Details, error) {
	return s.loadWithResolver(ctx, b, id, nil, true)
}

// Result association can write links and therefore retains registration checks.
func (s *Service) loadBoundHistory(ctx context.Context, b toolcontext.ComputerBinding, id string) (dbstore.ComputerOperationRecord, Details, error) {
	return s.loadWithResolver(ctx, b, id, s.relay.ResolveHistoricalTarget, true)
}

func (s *Service) loadWithResolver(ctx context.Context, b toolcontext.ComputerBinding, id string, resolve func(context.Context, computertarget.Scope) (computertarget.Target, error), history bool) (dbstore.ComputerOperationRecord, Details, error) {
	r, err := s.store.ReadComputerOperation(ctx, dbstore.ComputerOperationRecord{ID: id, BotID: b.BotID, SessionID: b.SessionID, UserID: b.UserID})
	if err != nil || r.BotID != b.BotID || r.SessionID != b.SessionID || r.UserID != b.UserID {
		return r, Details{}, ErrDenied
	}
	if err := toolcontext.CheckComputerTarget(ctx, r.TargetID); err != nil {
		return r, Details{}, ErrDenied
	}
	var t computertarget.Target
	if history && resolve == nil {
		err = s.relay.AuthorizeOperationHistory(ctx, scope(b, r.TargetID))
	} else {
		t, err = resolve(ctx, scope(b, r.TargetID))
	}
	if err != nil {
		return r, Details{}, ErrDenied
	}
	var d Details
	if json.Unmarshal(r.Details, &d) != nil {
		return r, d, computertarget.ErrUnknown
	}
	if history && resolve != nil && !computertarget.HistoricalTargetMatches(t, d.TargetSnapshot, r.TargetFingerprint) {
		return r, d, computertarget.ErrTargetChanged
	}
	if !history && computertarget.TargetFingerprint(t) != r.TargetFingerprint {
		return r, d, computertarget.ErrTargetChanged
	}
	if r.TargetFingerprint == "" || d.TargetSnapshot != nil && computertarget.TargetFingerprint(*d.TargetSnapshot) != r.TargetFingerprint {
		return r, d, computertarget.ErrUnknown
	}
	if d.NativeEvidence != nil {
		d.NativeEvidence.Limit = s.nativeObservationLimit
	}
	if rows, ok := s.store.(dbstore.ComputerDeliveryEntryStore); ok && d.Batch != nil && d.Batch.Progress.Producer != nil {
		r.DeliveryEntries = make(map[string]dbstore.ComputerDeliveryEntry)
		for _, plan := range d.Batch.Progress.Producer.FilePlans() {
			entry, err := rows.ReadComputerDeliveryEntry(ctx, r, plan.DeliveryID())
			if errors.Is(err, db.ErrNotFound) {
				continue
			}
			if err != nil {
				return r, d, err
			}
			r.DeliveryEntries[plan.DeliveryID()] = entry
		}
	}
	return r, d, nil
}

func (s *Service) ResumeRoundCleanup(ctx context.Context, b toolcontext.ComputerBinding, id string) error {
	_, err := s.observe(ctx, b, id, true)
	return err
}

func (s *Service) observe(ctx context.Context, b toolcontext.ComputerBinding, id string, refresh bool) (Result, error) {
	load := s.loadHistory
	if refresh {
		load = s.load
	}
	r, d, err := load(ctx, b, id)
	if err != nil {
		return Result{}, err
	}
	if d.Batch != nil && len(d.Batch.Rounds) != 0 {
		last := &d.Batch.Rounds[len(d.Batch.Rounds)-1]
		if refresh {
			if r.CancelRequested && last.Cleanup == "abandon_pending" {
				p := d.Batch.Progress
				if p.WorkspaceID == "" {
					return s.finishRoundCancellation(ctx, b, r.ID)
				}
				closed, err := s.relay.OwnedWorkspaceClosed(ctx, scope(b, r.TargetID), p.WorkspaceID, "memoh-batch-"+p.Attempt)
				if err != nil && !errors.Is(err, computertarget.ErrUnknown) {
					return result(r, d), err
				}
				if closed {
					return s.finishRoundCancellation(ctx, b, r.ID)
				}
			}
			if !last.AcceptedAt.IsZero() && !r.CancelRequested {
				if last.Cleanup == "pending" {
					p := d.Batch.Progress
					closed, err := s.relay.OwnedWorkspaceClosed(ctx, scope(b, r.TargetID), p.WorkspaceID, "memoh-batch-"+p.Attempt)
					if err != nil {
						return result(r, d), err
					}
					if closed {
						done, err := s.finishAcceptedRoundCleanup(ctx, b, r.ID, last.Number)
						if err != nil {
							return result(r, d), err
						}
						s.registerRoundDelivery(ctx, b, r, d)
						return done, nil
					}
				} else if last.Cleanup == "closed" {
					s.registerRoundDelivery(ctx, b, r, d)
				}
			}
			return result(r, d), nil
		}
		if last.End == nil && last.PromptState != "not_started" && !r.CancelRequested {
			if pane, err := s.relay.ReadRoundPane(ctx, scope(b, r.TargetID), d.Batch.Progress.AgentName()); err == nil {
				last.LastProgress = pane
				if r, err = s.saveRoundDetails(ctx, r, d); err != nil {
					return result(r, d), err
				}
			}
		}
		return result(r, d), nil
	}
	if refresh && d.Batch != nil {
		return s.observeBatch(ctx, b, r, d)
	}
	if refresh && d.Kind == "herdr_pi_task" && d.Agent.Name != "" && r.State != "rejected" {
		return s.observeNative(ctx, b, r.ID)
	}
	return result(r, d), nil
}

func (s *Service) registerRoundDelivery(ctx context.Context, b toolcontext.ComputerBinding, r dbstore.ComputerOperationRecord, d Details) {
	if delivery := producerResult(r, d); delivery != nil && delivery.canAdvance(time.Now()) {
		if err := s.relay.AdvanceRoundDelivery(ctx, scope(b, r.TargetID), d.Batch.Progress.Producer, d.Batch.DeliveryEvidence); err != nil {
			slog.WarnContext(ctx, "register round delivery", "operation_id", r.ID, "delivery_id", d.Batch.Progress.Producer.DeliveryID(), "error", err)
		}
	}
}

func (s *Service) cancel(ctx context.Context, b toolcontext.ComputerBinding, id string) (Result, error) {
	r, d, err := s.load(ctx, b, id)
	if err != nil {
		return Result{}, err
	}
	var round *PiRound
	if d.Batch != nil && len(d.Batch.Rounds) != 0 {
		round = &d.Batch.Rounds[len(d.Batch.Rounds)-1]
	}
	if round != nil && round.Cleanup == "closed" && d.Batch.Progress.Producer == nil {
		return result(r, d), nil
	}
	if round != nil && round.Cleanup != "closed" {
		return s.abandonRound(ctx, b, id, "pi_round_abandoned")
	}
	active := r.State != "completed" && r.State != "not_started" && r.State != "rejected"
	delivery := producerResult(r, d)
	// A later producer page may not have reached NAS yet. Persist intent for a
	// completed batch too; absence of a current page is not proof of no delivery.
	if active || d.Batch != nil || delivery != nil && delivery.hasPending() {
		if active {
			r.State = "unknown"
		}
		r.CancelRequested = true
		r, err = s.store.SaveComputerOperation(ctx, r)
		if err != nil {
			return Result{}, computertarget.ErrUnknown
		}
	}
	return result(r, d), nil // no atomic safe stop contract; never send kill/close/keys
}

func (s *Service) abandonRound(ctx context.Context, b toolcontext.ComputerBinding, id, phase string) (Result, error) {
	r, d, err := s.load(ctx, b, id)
	if err != nil {
		return Result{}, err
	}
	if d.Batch == nil || len(d.Batch.Rounds) == 0 {
		return result(r, d), nil
	}
	round := &d.Batch.Rounds[len(d.Batch.Rounds)-1]
	if round.Cleanup == "closed" || round.Cleanup == "abandoned" || round.Cleanup == "abandon_pending" {
		return result(r, d), nil
	}
	r.CancelRequested = true
	round.Cleanup = "abandon_pending"
	d.Phase = phase
	if r, err = s.saveRoundDetails(ctx, r, d); err != nil {
		return Result{}, err
	}
	p := d.Batch.Progress
	if p.WorkspaceID == "" {
		return s.finishRoundCancellation(ctx, b, r.ID)
	}
	if err = s.relay.CloseOwnedWorkspace(ctx, scope(b, r.TargetID), p.WorkspaceID, "memoh-batch-"+p.Attempt); err != nil {
		if errors.Is(err, computertarget.ErrUnknown) {
			err = nil
		}
		return result(r, d), err
	}
	return s.finishRoundCancellation(ctx, b, r.ID)
}

func (s *Service) finishRoundCancellation(ctx context.Context, b toolcontext.ComputerBinding, id string) (Result, error) {
	r, d, err := s.load(ctx, b, id)
	if err != nil {
		return Result{}, err
	}
	if d.Batch == nil || len(d.Batch.Rounds) == 0 {
		return result(r, d), nil
	}
	round := &d.Batch.Rounds[len(d.Batch.Rounds)-1]
	if round.AcceptedAt.IsZero() {
		round.Cleanup, r.State = "abandoned", "not_started"
	} else {
		round.Cleanup, r.State = "closed", "completed"
	}
	saved, err := s.saveRoundDetails(ctx, r, d)
	if err != nil {
		return Result{}, err
	}
	s.reportTerminalOutcome(ctx, saved, d)
	return result(saved, d), nil
}

func (s *Service) artifactForObservation(ctx context.Context, b toolcontext.ComputerBinding, id, observationID string) (Result, error) {
	r, d, err := s.load(ctx, b, id)
	if err != nil {
		return Result{}, err
	}
	if d.Batch == nil && d.Kind == "herdr_pi_task" && d.Agent.Name != "" {
		return s.exportNative(ctx, b, r.ID, observationID)
	}
	if observationID != "" {
		return Result{}, ErrInvalid
	}
	if d.Batch != nil {
		out := result(r, d)
		if out.PiResult == nil {
			return Result{}, computertarget.ErrUnknown
		}
		return out, nil
	}
	if s.assets == nil || d.Output == "" {
		return Result{}, computertarget.ErrUnsupported
	}
	a, err := s.assets.Ingest(ctx, media.IngestInput{BotID: b.BotID, Mime: "text/plain", Reader: strings.NewReader(d.Output), MaxBytes: 16384, OriginalExt: ".txt"})
	if err != nil {
		return Result{}, err
	}
	reader, ready, err := s.assets.Open(ctx, b.BotID, a.ContentHash)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = reader.Close() }()
	data, err := io.ReadAll(io.LimitReader(reader, 16385))
	if err != nil || string(data) != d.Output || ready.ContentHash != a.ContentHash {
		return Result{}, computertarget.ErrUnknown
	}
	if _, _, err := s.load(ctx, b, id); err != nil {
		return Result{}, err
	}
	// Only the bounded terminal snapshot is supported, not arbitrary PC files.
	d.ArtifactHash = a.ContentHash
	r.Details, _ = json.Marshal(d)
	r, err = s.store.SaveComputerOperation(ctx, r)
	if err != nil {
		return Result{}, computertarget.ErrUnknown
	}
	return result(r, d), nil
}

func (s *Service) diagnostics(ctx context.Context, b toolcontext.ComputerBinding, id string) (Result, error) {
	r, d, err := s.load(ctx, b, id)
	if err != nil {
		return Result{}, err
	}
	if d.Batch == nil {
		return Result{}, computertarget.ErrUnsupported
	}
	return s.readBatch(ctx, b, r, d, true)
}
