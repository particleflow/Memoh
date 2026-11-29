package computertask

import (
	"context"
	"encoding/json"
	"time"

	"github.com/felinics/memoh/internal/computertarget"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/toolcontext"
)

type PiAssertion struct {
	Command  string                 `json:"command,omitempty"`
	WorkDir  string                 `json:"work_dir,omitempty"`
	State    string                 `json:"state"`
	Expected int                    `json:"expected"`
	Actual   int                    `json:"actual"`
	Failed   []string               `json:"failed,omitempty"`
	Result   *computertarget.Result `json:"result,omitempty"`
}

func (s *Service) assertRound(ctx context.Context, b toolcontext.ComputerBinding, in Submit) (Result, error) {
	r, d, err := s.load(ctx, b, in.AssertionFor)
	if err != nil {
		return Result{}, err
	}
	if r.CancelRequested || d.Batch == nil || len(d.Batch.Rounds) == 0 || in.Kind != "foreground_bash" {
		return result(r, d), ErrInvalid
	}
	round := &d.Batch.Rounds[len(d.Batch.Rounds)-1]
	if round.End == nil || round.Cleanup != "" || !round.AcceptedAt.IsZero() || round.ExpectedAssertions < 1 {
		return result(r, d), ErrInvalid
	}
	if err := s.authorize(ctx, b, r.TargetID, in.Kind, in.Task); err != nil {
		return result(r, d), err
	}
	if round.Assertion != nil && round.Assertion.State == "running" {
		return result(r, d), ErrConflict
	}
	if in.WorkDir == "" {
		in.WorkDir = d.DefaultWorkDir
	}
	round.Assertion = &PiAssertion{Command: in.Task, WorkDir: in.WorkDir, State: "running", Expected: round.ExpectedAssertions}
	if r, err = s.saveRoundDetails(ctx, r, d); err != nil {
		return Result{}, err
	}
	return s.runRoundAssertion(ctx, b, r, d, round.Assertion)
}

func (s *Service) ResumeRoundAssertion(ctx context.Context, b toolcontext.ComputerBinding, id string) error {
	r, d, err := s.load(ctx, b, id)
	if err != nil {
		return err
	}
	if r.CancelRequested || d.Batch == nil || len(d.Batch.Rounds) == 0 {
		return nil
	}
	round := &d.Batch.Rounds[len(d.Batch.Rounds)-1]
	a := round.Assertion
	if round.End == nil || round.Cleanup != "" || !round.AcceptedAt.IsZero() || a == nil || a.State != "running" || a.Result != nil {
		return nil
	}
	if err := s.authorize(ctx, b, r.TargetID, "foreground_bash", a.Command); err != nil {
		return err
	}
	_, err = s.runRoundAssertion(ctx, b, r, d, a)
	return err
}

func (s *Service) runRoundAssertion(ctx context.Context, b toolcontext.ComputerBinding, r dbstore.ComputerOperationRecord, d Details, a *PiAssertion) (Result, error) {
	if _, running := s.roundAssertions.LoadOrStore(r.ID, struct{}{}); running {
		return result(r, d), nil
	}
	defer s.roundAssertions.Delete(r.ID)

	var out computertarget.Result
	target, runErr := s.relay.ResolveTarget(ctx, scope(b, r.TargetID))
	if runErr == nil {
		var cwd string
		cwd, runErr = s.resolveDispatchWorkDir(ctx, b, r.TargetID, target, a.WorkDir)
		if runErr == nil {
			out, runErr = s.relay.Execute(ctx, computertarget.Request{Scope: scope(b, r.TargetID), Command: a.Command, WorkDir: cwd})
		}
	}
	ctx = context.WithoutCancel(ctx)
	r, d, err := s.load(ctx, b, r.ID)
	if err != nil {
		return Result{}, err
	}
	if d.Batch == nil || len(d.Batch.Rounds) == 0 {
		return result(r, d), nil
	}
	a = d.Batch.Rounds[len(d.Batch.Rounds)-1].Assertion
	if a == nil || a.State != "running" {
		return result(r, d), nil
	}
	a.Result = &out
	a.State = "unknown"
	if runErr == nil && out.ExitCode != nil && !out.Truncated {
		var counts struct {
			Actual int      `json:"actual"`
			Failed []string `json:"failed"`
		}
		parsed := json.Unmarshal([]byte(out.Output), &counts) == nil
		if parsed {
			a.Actual, a.Failed = counts.Actual, counts.Failed
		}
		if parsed && *out.ExitCode == 0 && counts.Actual >= a.Expected && len(counts.Failed) == 0 {
			a.State = "passed"
		} else if parsed || *out.ExitCode != 0 {
			a.State = "failed"
		}
	}
	r, err = s.saveRoundDetails(ctx, r, d)
	if err != nil {
		return Result{}, err
	}
	return result(r, d), runErr
}

func (s *Service) saveRoundDetails(ctx context.Context, r dbstore.ComputerOperationRecord, d Details) (dbstore.ComputerOperationRecord, error) {
	raw, err := json.Marshal(d)
	if err != nil {
		return r, err
	}
	r.Details = raw
	return s.store.SaveComputerOperation(ctx, r)
}

func (s *Service) acceptRound(ctx context.Context, b toolcontext.ComputerBinding, id string, number int) (Result, error) {
	r, d, err := s.load(ctx, b, id)
	if err != nil {
		return Result{}, err
	}
	if r.CancelRequested || d.Batch == nil || number < 1 || number != len(d.Batch.Rounds) {
		return result(r, d), ErrInvalid
	}
	round := &d.Batch.Rounds[number-1]
	if round.End == nil || round.ExpectedAssertions > 0 && (round.Assertion == nil || round.Assertion.State != "passed") {
		return result(r, d), ErrInvalid
	}
	if round.AcceptedAt.IsZero() {
		target, err := s.relay.ResolveTarget(ctx, scope(b, r.TargetID))
		if err != nil {
			return result(r, d), err
		}
		files, err := s.inputFiles(ctx, b, r.TargetID, target)
		if err != nil {
			return result(r, d), err
		}
		end := round.End
		verified, err := readRoundEnd(ctx, files, target.WorkDir, d.Batch.Progress, round.TaskFile, computertarget.RoundSignal{File: end.File, Line: end.Line, StopReason: end.StopReason})
		if err != nil || *verified != *end {
			return result(r, d), computertarget.ErrUnknown
		}
		if round.Assertion == nil {
			round.Assertion = &PiAssertion{State: "none"}
		}
		round.AcceptedAt = time.Now().UTC()
		round.Cleanup = "pending"
		d.Phase = "pi_round_accepted"
		if r, err = s.saveRoundDetails(ctx, r, d); err != nil {
			return Result{}, err
		}
	}
	if round.Cleanup == "pending" {
		if err = s.relay.CloseOwnedWorkspace(ctx, scope(b, r.TargetID), d.Batch.Progress.WorkspaceID, "memoh-batch-"+d.Batch.Progress.Attempt); err != nil {
			return result(r, d), err
		}
		done, err := s.finishAcceptedRoundCleanup(ctx, b, r.ID, number)
		if err == nil {
			s.registerRoundDelivery(ctx, b, r, d)
		}
		return done, err
	}
	return result(r, d), nil
}

func (s *Service) finishAcceptedRoundCleanup(ctx context.Context, b toolcontext.ComputerBinding, id string, number int) (Result, error) {
	r, d, err := s.load(ctx, b, id)
	if err != nil {
		return Result{}, err
	}
	if d.Batch == nil || number < 1 || number != len(d.Batch.Rounds) {
		return result(r, d), ErrInvalid
	}
	round := &d.Batch.Rounds[number-1]
	if round.Cleanup != "pending" && round.Cleanup != "closed" {
		return result(r, d), ErrInvalid
	}
	round.Cleanup = "closed"
	r.State = "completed"
	saved, err := s.saveRoundDetails(ctx, r, d)
	if err != nil {
		return Result{}, err
	}
	return result(saved, d), nil
}
