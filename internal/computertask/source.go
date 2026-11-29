package computertask

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/felinics/memoh/internal/computertarget"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/deliverymeta"
	"github.com/felinics/memoh/internal/mcp"
	"github.com/felinics/memoh/internal/toolcontext"
)

// Source exposes the same service to any standard MCP tools client. Authority
// comes from the existing host-owned tool mount, never an MCP session header.
type Source struct {
	service   *Service
	logger    *slog.Logger
	associate func(context.Context, dbstore.ComputerOperationRecord, []DeliveryRequest) error
}

func NewSource(service *Service) *Source { return &Source{service: service} }

// SetLogger injects the existing host logger; no global logger or new sink.
func (s *Source) SetLogger(log *slog.Logger) { s.logger = log }

func (s *Source) logResultReadFailure(ctx context.Context, session mcp.ToolSessionContext, id string, started time.Time, trace *computertarget.BatchReadTrace) {
	s.logger.WarnContext(ctx, "computer task result read failed",
		slog.String("operation_id", id), slog.String("operation_run_id", trace.OperationRunID), slog.String("run_id", session.RunID), slog.String("tool_call_id", session.ToolCallID),
		slog.String("stage", trace.Stage), slog.String("read_stage", trace.ReadStage), slog.String("reason", trace.Reason),
		slog.Int("snapshot_attempts", trace.SnapshotAttempts), slog.Int("snapshot_lines", trace.SnapshotLines), slog.Int64("snapshot_last_elapsed_ms", trace.SnapshotLastElapsedMS),
		slog.Int64("elapsed_ms", time.Since(started).Milliseconds()), slog.Int64("read_elapsed_ms", trace.ReadElapsedMS),
		slog.Int64("feedback_elapsed_ms", trace.FeedbackElapsedMS), slog.Int64("delivery_wake_elapsed_ms", trace.DeliveryWakeElapsedMS),
		slog.Bool("feedback_failed", trace.FeedbackFailed), slog.Bool("delivery_wake_failed", trace.DeliveryWakeFailed),
		slog.Bool("deadline_exceeded", trace.DeadlineExceeded), slog.Bool("canceled", trace.Canceled),
		slog.String("file_kind", trace.FileKind), slog.String("native_method", trace.Method),
		slog.Int64("offset", trace.Offset), slog.Int64("count", trace.Count), slog.Int64("actual_bytes", trace.ActualBytes), slog.Int64("completed_pages", trace.CompletedPages),
		slog.String("save_kind", trace.SaveKind), slog.Int64("expected_revision", trace.ExpectedRevision), slog.String("save_error_class", trace.SaveErrorClass))
}

func (*Source) ListTools(context.Context, mcp.ToolSessionContext) ([]mcp.ToolDescriptor, error) {
	text := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description}
	}
	schema := func(properties map[string]any, required ...string) map[string]any {
		if required == nil {
			required = []string{}
		}
		return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
	}
	artifact := schema(map[string]any{"source_ref": text("Result filename under the task root. Embedded dots are allowed. Filenames in a list are distinct under Windows case folding."), "mime": text("Canonical media type of the result file.")}, "source_ref", "mime")
	id := schema(map[string]any{"operation_id": text("Identifier of a task operation in this conversation.")}, "operation_id")
	root := schema(map[string]any{"operation_id": text("Identifier of a task operation in this conversation."), "accept_round": map[string]any{"type": "integer", "minimum": 1, "description": "Number of the ended round to finalize. Omission reads the task result."}}, "operation_id")
	return []mcp.ToolDescriptor{
		{Name: "computer_workspaces", Description: "Lists workspaces on one authorized computer.\nInput: target_id is the authorized computer ID. Omission selects the bound or sole eligible target.\nReturns: target_id identifies the computer, availability describes the connection, and workspaces lists workspace_id, label, pane_count and agent_status per workspace. truncated indicates a bounded list with entries omitted.", InputSchema: schema(map[string]any{"target_id": text("Authorized computer ID. Omission selects the bound or sole eligible target.")})},
		{Name: "computer_task_recover", Description: "Returns saved task evidence and current workspace references.\nInput: operation_id is the required task ID in this conversation.\nReturns: operation_id and target_id identify the task and computer. state and process_state describe task and process status. pi_result and business_outcome carry separate outcome evidence. result_reason gives the evidence code. cancel_requested records intent. attempt, pi_session_id, workspace_id and pane_id are tracked references. result_summary contains saved text, truncation and source. native describes current reference presence and match. reconciliation contains checkpoints.", InputSchema: id},
		{Name: "computer_targets", Description: "Lists Windows targets authorized for this conversation.\nInput: no defined parameters.\nReturns: target_id and name identify each target. capabilities lists configured task kinds. availability is not_probed when no live check was made. agent_protocol identifies the configured agent protocol. available_models lists current models, including id, kind, input and output types when available.", InputSchema: schema(map[string]any{})},
		{Name: "computer_task_submit", Description: "Submits a Windows task or records a round's assertion result.\nInput: kind and task are required: a foreground_bash command or a herdr_pi_task instruction. target_id identifies the authorized target. Agent tasks require a current model ID. work_dir defaults to the task root. Missing relative dirs are created there. Absolute dirs must exist. inputs are authorized original-file hashes. artifact or artifacts declares result filenames and media types. assertion_for identifies the original operation for a foreground assertion. expected_assertions is the agent task's assertion count, with zero meaning no assertion. thinking is the agent task's thinking level.\nReturns: operation_id identifies the task. Identical requests in the same run return the existing receipt. state is the lifecycle and phase is the current stage. Rejections can include code, available_models, operation_created and business_dispatched. Field validation errors name the invalid field.", InputSchema: schema(map[string]any{"assertion_for": text("Original operation ID for a foreground assertion. The assertion command is read-only and has no side effects when repeated."), "expected_assertions": map[string]any{"type": "integer", "minimum": 0, "description": "Agent task's expected assertion count. Zero means no assertion."}, "target_id": text("Authorized target ID."), "kind": map[string]any{"type": "string", "enum": []string{"foreground_bash", "herdr_pi_task"}}, "task": text("Foreground Bash command or agent instruction, according to kind."), "model": text("Current model ID required for an agent task. Model selection errors include the current catalog."), "work_dir": text("Omit for task root. Relative dirs are created under it as needed. Absolute dirs must exist."), "inputs": map[string]any{"type": "array", "minItems": 1, "maxItems": deliverymeta.MaxArtifacts, "uniqueItems": true, "items": map[string]any{"type": "string", "pattern": "^[a-f0-9]{64}$"}, "description": "Content hashes of authorized original files for an agent task."}, "artifact": artifact, "artifacts": map[string]any{"type": "array", "minItems": 1, "maxItems": deliverymeta.MaxArtifacts, "items": artifact, "description": "List of result-file declarations, mutually exclusive with artifact."}}, "kind", "task")},
		{Name: "computer_task_followup", Description: "Adds an instruction round to an existing task.\nInput: operation_id is the original task, request_id is a canonical UUID, mode is current_agent for a new round, and task is the new instruction. All four are required. bound_session is accepted for saved requests.\nReturns: operation_id identifies the task and followup carries the instruction receipt. Repeating the same request ID and arguments returns the saved receipt. request_conflict indicates different arguments for the same request ID. followup.state=accepted indicates prompt delivery; followup.business_outcome is separate.", InputSchema: schema(map[string]any{"operation_id": text("Original task operation ID in this conversation."), "request_id": text("Canonical UUID identifying the instruction within the operation."), "mode": map[string]any{"type": "string", "enum": []string{"current_agent", "bound_session"}, "description": "current_agent adds a new instruction round. bound_session is accepted for saved requests."}, "task": text("Instruction for the next round. For an existing request ID it is part of the parameter comparison.")}, "operation_id", "request_id", "mode", "task")},
		{Name: "computer_task_get", Description: "Returns task progress, saved observation history, or a delivery page.\nInput: operation_id is the required task ID. history_offset is a zero-based saved observation index. delivery_after is a delivery cursor; an empty string selects the first page. The two cursors are mutually exclusive.\nReturns: operation_id, state and phase identify the task and its progress. followups contains saved instruction receipts. round can include number, started_at, duration_ms, prompt_state, stop_reason, thinking, assertion_state, progress and cleanup. A history response contains native_evidence with saved observation summaries and export references. A delivery page contains version, operation_id, revision, files, next_after and has_more. Each file has delivery_id and state, plus reference when committed.", InputSchema: schema(map[string]any{"operation_id": text("Identifier of a task operation in this conversation."), "history_offset": map[string]any{"type": "integer", "minimum": 0, "description": "Zero-based saved observation index. Mutually exclusive with delivery_after."}, "delivery_after": text("Delivery page cursor. An empty string selects the first page. Mutually exclusive with history_offset.")}, "operation_id")},
		{Name: "computer_task_result", Description: "Returns execution outcome and file delivery state or finalizes an ended round.\nInput: operation_id is the required task ID. accept_round is the ended round number, eligible after a passed assertion or when no assertion was expected.\nReturns: operation_id identifies the task. state is the operation lifecycle. pi_result.outcome is the execution outcome, separate from acceptance of the task objective. delivery describes file delivery, including committed references. round can include number, prompt_state, stop_reason, thinking, assertion_state, progress and cleanup.", InputSchema: root},
		{Name: "computer_task_cancel", Description: "Records cancellation intent and closes the task-owned workspace for an active round.\nInput: operation_id is the required task ID.\nReturns: operation_id identifies the task. cancel_requested records intent. process_stopped is true after round cancellation confirms closure. round.cleanup records the round's cleanup state. cleanup_required indicates outstanding cleanup.", InputSchema: id},
		{Name: "computer_task_artifact", Description: "Returns declared file references or exports saved terminal text.\nInput: operation_id is the required task ID. observation_id identifies a saved terminal sample. Omission selects the latest sample for a sample export.\nReturns: operation_id identifies the task. delivery.reference and references in delivery.files identify committed files. artifact_hash identifies exported text by content hash. native_evidence contains saved observation and export metadata.", InputSchema: schema(map[string]any{"operation_id": text("Identifier of a task operation in this conversation."), "observation_id": text("Identifier of a saved terminal sample. Omission selects the latest sample for a sample export.")}, "operation_id")},
		{Name: "computer_task_logs", Description: "Collects invocation stdout and stderr as verified file references.\nInput: operation_id is the required task ID.\nReturns: operation_id identifies the task. diagnostics_state describes log collection. stdout_hash and stderr_hash identify verified log files. stdout_empty and stderr_empty indicate empty streams.", InputSchema: id},
		{Name: "computer_task_batch_submit", Description: "Queues an ordered batch of agent tasks for one target.\nInput: target_id and items are required. label is the optional batch name. Each item requires kind=herdr_pi_task, task and model, with optional work_dir, inputs, artifact or artifacts, expected_assertions and thinking.\nReturns: batch_id identifies the batch, target_id identifies its target, state describes its lifecycle, and created indicates a new claim. Identical requests in the same run return the existing batch. Model selection errors include available_models. Rejections can include code, batch_created and business_dispatched.", InputSchema: schema(map[string]any{"target_id": text("Authorized target ID shared by all items."), "label": text("Optional batch name."), "items": map[string]any{"type": "array", "minItems": 1, "items": map[string]any{"type": "object", "properties": map[string]any{"kind": map[string]any{"type": "string", "enum": []string{"herdr_pi_task"}}, "task": text("Agent instruction for this item."), "model": text("Current model ID for this item."), "inputs": map[string]any{"type": "array", "maxItems": deliverymeta.MaxArtifacts, "uniqueItems": true, "items": map[string]any{"type": "string", "pattern": "^[a-f0-9]{64}$"}, "description": "Content hashes of authorized original files for this item."}, "artifact": artifact, "artifacts": map[string]any{"type": "array", "minItems": 1, "maxItems": deliverymeta.MaxArtifacts, "items": artifact, "description": "List of result-file declarations, mutually exclusive with artifact."}, "work_dir": text("Omit for task root. Relative dirs are created under it as needed. Absolute dirs must exist.")}, "required": []string{"kind", "task", "model"}, "additionalProperties": false}}}, "target_id", "items")},
		{Name: "computer_task_batch_get", Description: "Returns one batch or the conversation's recent batches.\nInput: batch_id is optional. Omission selects the recent list.\nReturns: batches contains the summaries, with one entry for a specified batch_id. Each summary has batch_id, target_id and state. total, succeeded, failed, canceled, queued and in_flight count items. head is the advancing item. items lists non-successful items, and more_items counts those omitted. blocked_on identifies the unresolved operation when present.", InputSchema: schema(map[string]any{"batch_id": text("Batch identifier in this conversation. Omission selects the recent batches.")})},
		{Name: "computer_task_batch_cancel", Description: "Cancels queued items in one batch.\nInput: batch_id is the required batch ID in this conversation.\nReturns: batch_id identifies the batch, state is the batch lifecycle, canceled counts items canceled before dispatch, and in_flight counts items still in flight.", InputSchema: schema(map[string]any{"batch_id": text("Batch identifier in this conversation.")}, "batch_id")},
	}, nil
}

func decodeArguments(args map[string]any, dest any) error {
	raw, err := json.Marshal(args)
	if err != nil {
		return ErrInvalid
	}
	if err = json.Unmarshal(raw, dest); err != nil {
		return ErrInvalid
	}
	return nil
}

func (s *Source) CallTool(ctx context.Context, session mcp.ToolSessionContext, name string, args map[string]any) (map[string]any, error) {
	ctx, cancel := toolcontext.Bind(ctx, session)
	defer cancel()
	if err := toolcontext.ValidateRuntimeGuard(ctx, session); err != nil {
		return nil, err
	}
	b, err := toolcontext.ResolveComputerBinding(ctx, session)
	if err != nil {
		if s.logger != nil {
			bound, present := toolcontext.HostComputerBinding(ctx)
			s.logger.WarnContext(ctx, "computer tool host binding unavailable",
				slog.String("tool", name), slog.String("run_id", session.RunID), slog.String("tool_call_id", session.ToolCallID),
				slog.Bool("binding_present", present), slog.Bool("public_request", session.PublicRequest),
				slog.Bool("bot_matches", present && bound.BotID == session.BotID),
				slog.Bool("session_matches", present && bound.SessionID == session.SessionID),
				slog.Bool("user_matches", present && (session.UserID == "" || bound.UserID == session.UserID)))
		}
		return nil, err
	}
	if s.service == nil {
		return nil, ErrDenied
	}
	var value any
	switch name {
	case "computer_workspaces":
		var input struct {
			TargetID string `json:"target_id"`
		}
		if err = decodeArguments(args, &input); err == nil {
			value, err = s.service.workspaces(ctx, b, input.TargetID)
		}
	case "computer_task_recover":
		var input struct {
			ID string `json:"operation_id"`
		}
		if err = decodeArguments(args, &input); err == nil {
			if input.ID == "" {
				return nil, ErrInvalid
			}
			value, err = s.service.Recover(ctx, b, input.ID)
		}
	case "computer_targets":
		value, err = s.service.listedTargets(ctx, b)
	case "computer_task_followup":
		var input Followup
		if err = decodeArguments(args, &input); err == nil {
			value, err = s.service.followup(ctx, b, input)
		}
	case "computer_task_submit":
		var input Submit
		if err = decodeArguments(args, &input); err == nil {
			value, err = s.service.submit(ctx, b, input)
		}
	case "computer_task_artifact":
		var input struct {
			ID            string `json:"operation_id"`
			ObservationID string `json:"observation_id"`
		}
		if err = decodeArguments(args, &input); err != nil || input.ID == "" {
			return nil, ErrInvalid
		}
		value, err = s.service.artifactForObservation(ctx, b, input.ID, input.ObservationID)
	case "computer_task_get":
		var input struct {
			ID            string  `json:"operation_id"`
			HistoryOffset *int    `json:"history_offset"`
			DeliveryAfter *string `json:"delivery_after"`
		}
		if err = decodeArguments(args, &input); err != nil || input.ID == "" {
			return nil, ErrInvalid
		}
		switch {
		case input.DeliveryAfter != nil:
			if input.HistoryOffset != nil {
				return nil, ErrInvalid
			}
			value, err = s.service.deliveryPage(ctx, b, input.ID, *input.DeliveryAfter)
		case input.HistoryOffset != nil:
			value, err = s.service.nativeHistory(ctx, b, input.ID, *input.HistoryOffset)
		default:
			value, err = s.service.observe(ctx, b, input.ID, false)
		}
	case "computer_task_batch_submit":
		var input BatchRequest
		if err = decodeArguments(args, &input); err == nil {
			value, err = s.service.BatchSubmit(ctx, b, input)
		}
	case "computer_task_batch_get":
		var input struct {
			ID string `json:"batch_id"`
		}
		if err = decodeArguments(args, &input); err == nil {
			value, err = s.service.BatchStatus(ctx, b, input.ID)
		}
	case "computer_task_batch_cancel":
		var input struct {
			ID string `json:"batch_id"`
		}
		if err = decodeArguments(args, &input); err == nil {
			value, err = s.service.BatchCancel(ctx, b, input.ID)
		}
	case "computer_task_result", "computer_task_cancel", "computer_task_logs":
		var input struct {
			ID          string `json:"operation_id"`
			AcceptRound int    `json:"accept_round,omitempty"`
		}
		if err = decodeArguments(args, &input); err != nil || input.ID == "" || input.AcceptRound < 0 || (input.AcceptRound != 0 && name != "computer_task_result") {
			return nil, ErrInvalid
		}
		switch name {
		case "computer_task_result":
			if input.AcceptRound != 0 {
				value, err = s.service.acceptRound(ctx, b, input.ID, input.AcceptRound)
				break
			}
			if s.logger != nil {
				trace := &computertarget.BatchReadTrace{ActualBytes: -1}
				ctx = computertarget.WithBatchReadTrace(ctx, trace)
				started := time.Now()
				defer func() {
					if receipt, ok := value.(Result); err != nil && ok && receipt.ID != "" {
						s.logResultReadFailure(ctx, session, receipt.ID, started, trace)
					}
				}()
			}
			value, err = s.service.observe(ctx, b, input.ID, true)
		case "computer_task_cancel":
			value, err = s.service.cancel(ctx, b, input.ID)
		case "computer_task_logs":
			value, err = s.service.diagnostics(ctx, b, input.ID)
		}
	default:
		return nil, mcp.ErrToolNotFound
	}
	// Reading saved details must not create attachment links or require a live
	// registration. Result collection and artifact export retain those checks.
	if err == nil && (name == "computer_task_result" || name == "computer_task_artifact") {
		switch receipt := value.(type) {
		case Result:
			if receipt.ID != "" {
				err = s.associateResult(ctx, b, receipt.ID)
			}
		case DeliveryPage:
			if receipt.OperationID != "" {
				err = s.associateResult(ctx, b, receipt.OperationID)
			}
		}
	}
	// Follow-up receipts can be reconstructed directly from JSON. Capacity is
	// current server configuration, never a stale persisted quota.
	if receipt, ok := value.(Result); ok && receipt.NativeEvidence != nil {
		receipt.NativeEvidence.Limit = s.service.nativeObservationLimit
		receipt.NativeEvidence.Full = receipt.NativeEvidence.Count >= s.service.nativeObservationLimit
		value = receipt
	}
	if err != nil {
		batchSubmit := name == "computer_task_batch_submit"
		if errors.Is(err, ErrBatchUnavailable) {
			// The batch lane is simply not wired on this deployment. Every
			// single-task path stays available, so this states the fact instead
			// of failing the whole tool.
			out := mcp.BuildToolSuccessResult(map[string]any{
				"ok": false, "code": "computer.batches_unavailable", "phase": "configuration",
				"business_dispatched": false,
				"retry":               map[string]any{"automatic": false},
			})
			out["isError"] = true
			return out, nil
		}
		if (name == "computer_task_submit" || name == "computer_task_followup" || batchSubmit) && admissionBlocked(err) {
			facts := map[string]any{"ok": false, "code": admissionErrorCode(err), "phase": "admission", "business_dispatched": false, "retry": map[string]any{"automatic": false}}
			switch {
			case name == "computer_task_submit":
				facts["operation_created"] = false
			case batchSubmit:
				facts["batch_created"] = false
			default:
				facts["request_reserved"] = false
			}
			if receipt, ok := value.(Result); ok && receipt.ID != "" {
				facts["computer"] = receipt
			}
			out := mcp.BuildToolSuccessResult(facts)
			out["isError"] = true
			return out, nil
		}
		if name == "computer_task_submit" || batchSubmit {
			var selection *ModelSelectionError
			if errors.As(err, &selection) {
				// The live catalog is the correction surface: the caller picks
				// from it. No model is chosen, defaulted or cached here.
				facts := map[string]any{
					"ok": false, "code": "computer.model_selection_required", "phase": "validation",
					"business_dispatched": false, "available_models": selection.Models,
					"retry": map[string]any{"automatic": false},
				}
				if batchSubmit {
					facts["batch_created"] = false
				} else {
					facts["operation_created"] = false
				}
				out := mcp.BuildToolSuccessResult(facts)
				out["isError"] = true
				return out, nil
			}
		}
		if (name == "computer_task_submit" || batchSubmit) && errors.Is(err, ErrPreflightUnavailable) {
			// These facts describe this call, not the state of any older task.
			// Do not use this envelope for uncertain claim/dispatch outcomes.
			facts := map[string]any{
				"ok": false, "code": "computer.connection_unavailable", "phase": "preflight",
				"business_dispatched": false,
				"retry":               map[string]any{"automatic": false},
			}
			if batchSubmit {
				facts["batch_created"] = false
			} else {
				facts["operation_created"] = false
			}
			out := mcp.BuildToolSuccessResult(facts)
			out["isError"] = true
			return out, nil
		}
		if receipt, ok := value.(Result); ok && receipt.ID != "" {
			out := mcp.BuildToolSuccessResult(map[string]any{"computer": receipt, "error": err.Error()})
			out["isError"] = true
			return out, nil
		}
		return nil, err
	}
	if name == "computer_task_batch_get" {
		// The batch list is one body, not a single {@code computer} object: an
		// omitted batch_id returns ranked rows and a batch_id returns one row.
		if summaries, ok := value.([]BatchSummary); ok {
			return mcp.BuildToolSuccessResult(map[string]any{"batches": summaries}), nil
		}
	}
	return mcp.BuildToolSuccessResult(map[string]any{"computer": value}), nil
}

// Observe performs the same authorized refresh read as computer_task_result
// for a trusted host caller that rebuilt the operation's owning conversation.
func (s *Source) Observe(ctx context.Context, b toolcontext.ComputerBinding, id string) (Result, error) {
	if s.service == nil {
		return Result{}, ErrDenied
	}
	return s.service.observe(ctx, b, id, true)
}

// Recover exposes the existing read-only task recovery to authenticated host
// adapters. The binding must be resolved from persisted ownership by the host.
func (s *Source) Recover(ctx context.Context, binding toolcontext.ComputerBinding, id string) (Recovery, error) {
	return s.service.Recover(ctx, binding, id)
}

// ScanBatches advances the durable batch queue under the scan's own authority
// rebuild. It never creates a conversation, and every dispatch still goes
// through the unchanged single-task submit path.
func (s *Source) ScanBatches(ctx context.Context) error {
	if s.service == nil {
		return ErrDenied
	}
	return s.service.ScanBatches(ctx)
}
