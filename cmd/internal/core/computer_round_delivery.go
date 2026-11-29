package core

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/felinics/memoh/internal/agent/application"
	"github.com/felinics/memoh/internal/agent/turn"
	"github.com/felinics/memoh/internal/botdelegation"
	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/computertask"
	"github.com/felinics/memoh/internal/db/postgres/sqlc"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/toolcontext"
)

const rearmComputerRoundSQL = `
UPDATE session_runs AS r
SET state='accepted', owner_id=NULL, owner_since=NULL, live_generation=NULL,
    error_code=NULL, error_message=NULL, input_json=r.input_json-'resume',updated_at=now()
FROM bot_sessions AS s
WHERE r.team_id=public.memoh_current_team_id() AND r.bot_id=$1 AND r.session_id=$2 AND r.invocation_id=$3
  AND r.state='lost' AND r.error_code IN ('runtime_owner_lease_expired','runtime_live_backend_lost')
  AND r.owner_id IS NOT NULL AND r.fencing_token>0 AND r.abort_requested_at IS NULL
  AND r.input_json->>'query'=$4 AND r.proposed_terminal_state IS NULL
  AND s.team_id=r.team_id AND s.id=r.session_id AND s.deleted_at IS NULL
  AND s.runtime_fencing_token=r.fencing_token
  AND NOT EXISTS (SELECT 1 FROM bot_history_messages m
    WHERE m.team_id=r.team_id AND m.session_id=r.session_id AND (m.run_id=r.run_id OR m.turn_id=r.turn_id))
  AND NOT EXISTS (SELECT 1 FROM session_runs active
    WHERE active.team_id=r.team_id AND active.session_id=r.session_id
      AND active.state IN ('accepted','running','waiting_decision','finishing'))
RETURNING r.run_id::text`

func (h *delegationHost) rearmComputerRound(ctx context.Context, r dbstore.ComputerOperationRecord, invocation string) (bool, error) {
	tx, err := h.store.Pool().Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := h.store.SQLC().WithTx(tx).LockBotForSessionRunClaim(ctx, nativeTaskUUID(r.BotID)); err != nil {
		return false, err
	}
	var runID string
	err = tx.QueryRow(ctx, rearmComputerRoundSQL, nativeTaskUUID(r.BotID), nativeTaskUUID(r.SessionID), invocation, computerRoundInput).Scan(&runID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

func (h *delegationHost) computerWorkspaceClaims(ctx context.Context, runtimeID string) (map[string]bool, error) {
	rows, err := h.store.Pool().Query(ctx, `SELECT details FROM computer_operations
		WHERE team_id=public.memoh_current_team_id() AND details->'target_snapshot'->>'native_runtime_id'=$1
		AND state NOT IN ('completed','rejected','not_started')`, runtimeID)
	if err != nil {
		return nil, err
	}
	operations, err := pgx.CollectRows(rows, pgx.RowTo[computertask.Details])
	if err != nil {
		return nil, err
	}
	return workspaceClaims(operations), nil
}

func workspaceClaims(operations []computertask.Details) map[string]bool {
	labels := make(map[string]bool)
	for _, d := range operations {
		if d.Batch != nil {
			labels["memoh-batch-"+d.Batch.Progress.Attempt] = true
		}
	}
	return labels
}

func (h *delegationHost) computerRoundWork(ctx context.Context, r dbstore.ComputerOperationRecord) (context.Context, toolcontext.ComputerBinding, error) {
	b := toolcontext.ComputerBinding{BotID: r.BotID, SessionID: r.SessionID, UserID: r.UserID, TargetID: r.TargetID, RunID: r.RunID}
	work, err := toolcontext.WithComputerBinding(ctx, b)
	if err == nil {
		work, err = h.computerResume(work, b)
	}
	return work, b, err
}

func (h *delegationHost) scanComputerRounds(ctx context.Context) error {
	if h.computerRoundService == nil {
		return nil
	}
	rows, err := h.store.Pool().Query(ctx, `SELECT op.id::text,op.bot_id::text,op.session_id::text,op.user_id::text,op.target_id::text,op.run_id,op.state,op.revision,op.details,op.cancel_requested,
		work.scan_rounds,work.resume_assertion,work.finish_cleanup
		FROM computer_operations op
		CROSS JOIN LATERAL (SELECT EXISTS (
		 SELECT FROM jsonb_array_elements(op.details->'batch'->'rounds') AS round
		 WHERE (round->'end' IS NULL AND round->>'prompt_state' IN ('accepted','unknown','dispatching') AND NOT op.cancel_requested)
		 OR EXISTS (SELECT FROM jsonb_array_elements(round->'events') AS event
		   WHERE event->>'state' IN ('pending','queued') OR EXISTS (
		     SELECT FROM session_runs wake WHERE wake.team_id=op.team_id AND wake.session_id=op.session_id
		     AND wake.run_id::text=event->>'run_id' AND wake.state IN ('accepted','lost')))) AS scan_rounds,
		 (NOT op.cancel_requested AND op.details->'batch'->'rounds'->-1->'assertion'->>'state'='running'
			   AND op.details->'batch'->'rounds'->-1->'assertion'->'result' IS NULL) IS TRUE AS resume_assertion,
			 (op.details->'batch'->'rounds'->-1->>'cleanup' IN ('pending','abandon_pending')) IS TRUE AS finish_cleanup
			) AS work
			WHERE op.team_id=public.memoh_current_team_id() AND op.details->'batch' ? 'rounds'
			AND (work.scan_rounds OR work.resume_assertion OR work.finish_cleanup)`)
	if err != nil {
		return err
	}
	type roundWork struct {
		operation                                  dbstore.ComputerOperationRecord
		scanRounds, resumeAssertion, finishCleanup bool
	}
	operations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (roundWork, error) {
		var job roundWork
		var details []byte
		r := &job.operation
		err := row.Scan(&r.ID, &r.BotID, &r.SessionID, &r.UserID, &r.TargetID, &r.RunID, &r.State, &r.Revision, &details, &r.CancelRequested, &job.scanRounds, &job.resumeAssertion, &job.finishCleanup)
		r.Details = details
		return job, err
	})
	if err != nil {
		return err
	}
	var failures []error
	for _, job := range operations {
		r := job.operation
		work, b, workErr := h.computerRoundWork(ctx, r)
		if job.scanRounds {
			var d computertask.Details
			if json.Unmarshal(r.Details, &d) != nil || d.Batch == nil {
				continue
			}
			if workErr == nil {
				h.computerRoundService.ResumeRounds(work, b, r, d)
			}
			if err := h.submitComputerRoundEvents(ctx, r, d); err != nil && !errors.Is(err, botdelegation.ErrDenied) {
				failures = append(failures, err)
			}
		}
		if job.resumeAssertion && workErr == nil {
			_ = h.computerRoundService.ResumeRoundAssertion(work, b, r.ID)
		}
		if job.finishCleanup && workErr == nil {
			_ = h.computerRoundService.ResumeRoundCleanup(work, b, r.ID)
		}
	}
	return errors.Join(failures...)
}

const computerRoundPrefix = "computer-round:v1:"
const computerRoundInput = "computer-round-event"

func (h *delegationHost) prepareComputerRound(ctx context.Context, req application.ChatRequest) (application.ChatRequest, error) {
	id, _, ok := strings.Cut(strings.TrimPrefix(req.DelegationResultID, computerRoundPrefix), ":")
	if !ok {
		return req, botdelegation.ErrDenied
	}
	if id == "batch" {
		batchID, ok := strings.CutSuffix(strings.TrimPrefix(req.DelegationResultID, computerRoundPrefix+"batch:"), ":end")
		if !ok {
			return req, botdelegation.ErrDenied
		}
		rec, err := h.store.ReadComputerTaskBatch(ctx, batchID, req.BotID, req.ThreadID, req.UserID)
		if err != nil || rec.State != computertask.BatchCompleted {
			return req, botdelegation.ErrDenied
		}
		var delivery map[string]computertask.PiRoundEvent
		if json.Unmarshal(rec.Delivery, &delivery) != nil || delivery[req.DelegationResultID].ID != req.DelegationResultID {
			return req, botdelegation.ErrDenied
		}
		if err := h.authorizeComputerRound(ctx, req, rec.TargetID); err != nil {
			return req, err
		}
		return computerRoundRequest(req, computerBatchResultText(rec)), nil
	}
	r, err := h.store.ReadComputerOperation(ctx, dbstore.ComputerOperationRecord{ID: id, BotID: req.BotID, SessionID: req.ThreadID, UserID: req.UserID})
	if err != nil {
		return req, botdelegation.ErrDenied
	}
	if err := h.authorizeComputerRound(ctx, req, r.TargetID); err != nil {
		return req, err
	}
	var details computertask.Details
	if json.Unmarshal(r.Details, &details) != nil || details.Batch == nil {
		return req, botdelegation.ErrDenied
	}
	for _, round := range details.Batch.Rounds {
		i := slices.IndexFunc(round.Events, func(e computertask.PiRoundEvent) bool { return e.ID == req.DelegationResultID })
		if i < 0 {
			continue
		}
		facts, err := json.Marshal(map[string]any{
			"event": round.Events[i].Kind, "event_at": round.Events[i].At,
			"operation_id": id, "operation_state": r.State, "round": round.Number,
			"round_started_at": round.StartedAt, "round_end": round.End, "prompt_state": round.PromptState,
			"batch_id": details.BatchOwner, "progress": round.LastProgress,
		})
		if err != nil {
			return req, err
		}
		return computerRoundRequest(req, string(facts)), nil
	}
	return req, botdelegation.ErrDenied
}

func (h *delegationHost) authorizeComputerRound(ctx context.Context, req application.ChatRequest, targetID string) error {
	b, route, err := h.computerResultRouting(ctx, req.BotID, req.UserID, req.ThreadID)
	if err != nil || !delegationRequestMatchesRoute(req, route) || req.WorkspaceTargetID != "" && req.WorkspaceTargetID != b.SourceSelection {
		return botdelegation.ErrDenied
	}
	mount, err := h.store.GetMount(ctx, req.BotID, targetID)
	if err != nil || !computertarget.MountMatchesOwner(mount, req.BotID, targetID) {
		return botdelegation.ErrDenied
	}
	return nil
}

func computerRoundRequest(req application.ChatRequest, facts string) application.ChatRequest {
	req.Query = computerRoundInput
	req.ModelQuery = facts
	req.SkipTitleGeneration = true
	req.SkipMemoryExtraction = true
	return req
}

func (h *delegationHost) submitComputerRoundEvents(ctx context.Context, r dbstore.ComputerOperationRecord, d computertask.Details) error {
	b, route, err := h.computerResultRouting(ctx, r.BotID, r.UserID, r.SessionID)
	if err != nil {
		return err
	}
	for i := range d.Batch.Rounds {
		for j := range d.Batch.Rounds[i].Events {
			event := &d.Batch.Rounds[i].Events[j]
			changed, err := h.submitComputerRoundEvent(ctx, r, b, route, event)
			if err != nil {
				return err
			}
			if !changed {
				continue
			}
			r.Details, err = json.Marshal(d)
			if err != nil {
				return err
			}
			r, err = h.store.SaveComputerOperation(ctx, r)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (h *delegationHost) submitComputerRoundEvent(ctx context.Context, r dbstore.ComputerOperationRecord, b botdelegation.Identity, route botdelegation.ReturnRoute, event *computertask.PiRoundEvent) (bool, error) {
	invocation := application.HostFollowUpInvocation(r.BotID, r.SessionID, event.ID)
	found, err := h.store.TaskResultPublication(ctx, sqlc.TaskResultPublicationParams{BotID: nativeTaskUUID(r.BotID), SessionID: nativeTaskUUID(r.SessionID), InvocationID: invocation})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	itemEvent := !strings.HasPrefix(event.ID, computerRoundPrefix+"batch:")
	send := errors.Is(err, pgx.ErrNoRows) || itemEvent && found.State == "accepted"
	if itemEvent && found.State == "lost" {
		send, err = h.rearmComputerRound(ctx, r, invocation)
		if err != nil {
			return false, err
		}
	}
	if send {
		if event.State == "woken" && found.State != "lost" && found.State != "accepted" {
			return false, nil
		}
		command := turn.StartTurnCommand{SchemaVersion: 1, Mode: turn.ModeChat, TeamID: b.TeamID, BotID: r.BotID, ThreadID: r.SessionID, UserID: r.UserID, ActorAccountID: r.UserID, SourceChannelIdentityID: r.UserID, CurrentChannel: route.Channel, ChatID: route.ChatID, RouteID: route.RouteID, ReplyTarget: route.ReplyTarget, ConversationType: route.ConversationType, WorkspaceTargetID: b.SourceSelection, DelegationResultID: event.ID, Query: computerRoundInput}
		if err := h.resultSubmit(ctx, event.ID, command); err != nil {
			return false, err
		}
		if event.State == "queued" {
			return false, nil
		}
		event.State = "queued"
	} else {
		if event.State == "woken" && event.RunID == found.RunID.String() {
			return false, nil
		}
		event.State, event.RunID = "woken", found.RunID.String()
	}
	return true, nil
}

func (h *delegationHost) submitComputerBatchEnd(ctx context.Context, rec dbstore.ComputerTaskBatchRecord, delivery map[string]computertask.PiRoundEvent, event computertask.PiRoundEvent) error {
	b, route, err := h.computerResultRouting(ctx, rec.BotID, rec.UserID, rec.SessionID)
	if err != nil {
		return err
	}
	r := dbstore.ComputerOperationRecord{BotID: rec.BotID, SessionID: rec.SessionID, UserID: rec.UserID}
	changed, err := h.submitComputerRoundEvent(ctx, r, b, route, &event)
	if err != nil || !changed {
		return err
	}
	delivery[event.ID] = event
	raw, err := json.Marshal(delivery)
	if err != nil {
		return err
	}
	_, err = h.store.SaveComputerTaskBatchDelivery(ctx, rec.ID, rec.Delivery, raw)
	return err
}
