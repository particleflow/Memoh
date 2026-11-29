package computertask

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/felinics/memoh/internal/computertarget"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/toolcontext"
)

type Followup struct {
	OperationID string `json:"operation_id"`
	RequestID   string `json:"request_id"`
	Mode        string `json:"mode"`
	Task        string `json:"task"`
}

// FollowupRecord is appended to the original operation's JSON under its
// revision CAS. Fingerprints are local deduplication, not a Herdr generation.
// Prompt text and private session paths are never projected in the response.
type FollowupRecord struct {
	RequestID   string                               `json:"request_id"`
	Fingerprint string                               `json:"fingerprint"`
	RunID       string                               `json:"run_id"`
	Mode        string                               `json:"mode"`
	Progress    computertarget.AgentFollowupProgress `json:"progress"`
}

type FollowupResult struct {
	RequestID                string `json:"request_id"`
	Mode                     string `json:"mode"`
	State                    string `json:"state"`
	Reason                   string `json:"reason"`
	SessionRelation          string `json:"session_relation"`
	SessionObserved          bool   `json:"session_observed"`
	InputMayHaveBeenSent     bool   `json:"input_may_have_been_sent"`
	PromptAccepted           bool   `json:"prompt_accepted"`
	BusinessOutcome          string `json:"business_outcome"`
	ContinuityVerified       bool   `json:"continuity_verified"`
	AtomicIdentityGuaranteed bool   `json:"atomic_identity_guaranteed"`
	StrictResumeAvailable    bool   `json:"strict_resume_available"`
}

func followupResult(f FollowupRecord) FollowupResult {
	p := f.Progress
	out := FollowupResult{RequestID: f.RequestID, Mode: f.Mode, State: p.State, Reason: p.Reason, SessionRelation: p.SessionRelation, SessionObserved: p.Session.Valid(), BusinessOutcome: "unknown", PromptAccepted: p.State == "accepted", InputMayHaveBeenSent: p.State == "dispatching" || p.State == "unknown" || p.State == "accepted"}
	if p.State == "reserved" || p.State == "dispatching" {
		out.State, out.Reason = "unknown", "request_in_progress_or_interrupted"
	}
	return out
}

func followupResponse(r dbstore.ComputerOperationRecord, d Details, id string) Result {
	out := result(r, d)
	for _, f := range d.Followups {
		if f.RequestID == id {
			v := followupResult(f)
			out.Followup = &v
		}
	}
	return out
}

func followupError(f FollowupRecord) error {
	switch f.Progress.State {
	case "accepted":
		return nil
	case "rejected":
		return computertarget.ErrRejected
	default:
		return computertarget.ErrUnknown
	}
}

func (s *Service) followup(ctx context.Context, b toolcontext.ComputerBinding, in Followup) (Result, error) {
	id, err := uuid.Parse(in.RequestID)
	if err != nil || id == uuid.Nil || id.String() != in.RequestID || in.OperationID == "" || b.RunID == "" || (in.Mode != "current_agent" && in.Mode != "bound_session") || strings.TrimSpace(in.Task) == "" || len(in.Task) > 32000 || !utf8.ValidString(in.Task) || strings.ContainsRune(in.Task, 0) {
		return Result{}, ErrInvalid
	}
	r, d, err := s.loadHistory(ctx, b, in.OperationID)
	if err != nil {
		return Result{}, err
	}
	requestHash := fingerprint(in)
	for refreshed := false; ; refreshed = true {
		for _, old := range d.Followups {
			if old.RequestID == in.RequestID {
				out := followupResponse(r, d, in.RequestID)
				if old.Fingerprint != requestHash {
					out.RequestConflict = true
					return out, ErrInvalid
				}
				return out, followupError(old)
			}
		}
		if refreshed {
			break
		}
		if in.Mode != "current_agent" || d.Batch == nil || len(d.Batch.Rounds) == 0 || r.CancelRequested || s.inputFiles == nil {
			return result(r, d), computertarget.ErrUnsupported
		}
		r, d, err = s.load(ctx, b, in.OperationID)
		if err != nil {
			return result(r, d), err
		}
	}
	if err := s.authorize(ctx, b, r.TargetID, d.Kind, in.Task); err != nil {
		return result(r, d), err
	}
	target, err := s.relay.ResolveTarget(ctx, scope(b, r.TargetID))
	if err != nil {
		return result(r, d), err
	}
	files, err := s.inputFiles(ctx, b, r.TargetID, target)
	if err != nil {
		return result(r, d), err
	}
	var cwd string
	if d.Batch.Rounds[len(d.Batch.Rounds)-1].Cleanup == "closed" {
		cwd, err = s.resolveDispatchWorkDir(ctx, b, r.TargetID, target, d.DefaultWorkDir)
		if err != nil {
			return result(r, d), err
		}
	}
	progress := d.Batch.Progress
	file := strings.TrimRight(target.WorkDir, `\/`) + `\attempts\` + progress.Attempt + `\` + in.RequestID + `.txt`
	number := len(d.Batch.Rounds) + 1
	d.Batch.Rounds = append(d.Batch.Rounds, PiRound{Number: number, TaskFile: file, StartedAt: time.Now().UTC(), PromptState: "reserved"})
	d.Followups = append(d.Followups, FollowupRecord{RequestID: in.RequestID, Fingerprint: requestHash, RunID: b.RunID, Mode: in.Mode, Progress: computertarget.AgentFollowupProgress{State: "reserved"}})
	admission, ok := s.store.(dbstore.ComputerOperationAdmissionStore)
	if !ok {
		return result(r, d), computertarget.ErrUnavailable
	}
	write := func(save func(context.Context, dbstore.ComputerOperationRecord) (dbstore.ComputerOperationRecord, error)) error {
		r.Details, _ = json.Marshal(d)
		next, err := save(ctx, r)
		if err == nil {
			r = next
		}
		return err
	}
	r.State = "submitted"
	if err := write(admission.SaveComputerOperationWithAdmission); err != nil {
		return result(r, d), err
	}
	if n, err := files.WriteRaw(ctx, file, strings.NewReader(in.Task)); err != nil || n != int64(len(in.Task)) {
		return followupResponse(r, d, in.RequestID), ErrDeliveryAsset
	}
	round := &d.Batch.Rounds[number-1]
	follow := &d.Followups[len(d.Followups)-1]
	round.PromptState, follow.Progress.State = "dispatching", "dispatching"
	if err := write(s.store.SaveComputerOperation); err != nil {
		return followupResponse(r, d, in.RequestID), err
	}
	previous := d.Batch.Rounds[number-2]
	if previous.Cleanup == "closed" {
		progress.Phase = ""
		model := progress.SelectedModel
		var restarted computertarget.BatchProgress
		restarted, err = s.relay.SubmitBatch(ctx, scope(b, r.TargetID), file, cwd, model, progress, func(p computertarget.BatchProgress) error {
			d.Batch.Progress = p
			return write(s.store.SaveComputerOperation)
		})
		d.Batch.Progress = restarted
	} else {
		_, err = s.relay.PromptRound(ctx, scope(b, r.TargetID), progress, file)
	}
	state := "accepted"
	if err != nil {
		state = "unknown"
	}
	round.PromptState, follow.Progress.State = state, state
	if saveErr := write(s.store.SaveComputerOperation); saveErr != nil {
		return followupResponse(r, d, in.RequestID), saveErr
	}
	s.startRoundMonitor(ctx, b, r, number)
	return followupResponse(r, d, in.RequestID), err
}
