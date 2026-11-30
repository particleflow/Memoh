package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	sdk "github.com/felinics/twilight/sdk"

	"github.com/felinics/memoh/internal/agent/background"
	"github.com/felinics/memoh/internal/agent/toolexec"
	sessionpkg "github.com/felinics/memoh/internal/chat/thread"
	dbstore "github.com/felinics/memoh/internal/db/store"
)

// NativeTaskQueue is a host-owned persistence port at tool submission. The
// native Agent and its runtime admission/ownership algorithms are unchanged.
type NativeTaskQueue interface {
	Lookup(context.Context, SessionContext, string, string) (dbstore.NativeTaskReceipt, bool, error)
	Enqueue(context.Context, SessionContext, string, string, string, sessionpkg.SubagentConfig, string, string) (dbstore.NativeTaskReceipt, bool, error)
	Claim(context.Context, dbstore.NativeTaskReceipt) (dbstore.NativeTaskReceipt, bool, error)
	Finish(context.Context, dbstore.NativeTaskReceipt, string, string) (string, error)
	Reject(context.Context, dbstore.NativeTaskReceipt) error
	Pending(context.Context) ([]dbstore.NativeTaskReceipt, error)
	RestoreSession(context.Context, dbstore.NativeTaskReceipt) (context.Context, SessionContext, error)
}

type (
	nativeTaskCallKey struct{}
	nativeTaskCall    struct{ ID, Fingerprint string }
)

func withNativeTaskCall(ctx context.Context, id, name string, args any) context.Context {
	data, _ := json.Marshal(args)
	sum := sha256.Sum256(append([]byte(name+"\x00"), data...))
	return context.WithValue(ctx, nativeTaskCallKey{}, nativeTaskCall{id, hex.EncodeToString(sum[:])})
}

func NativeTaskCallFingerprint(ctx context.Context) string {
	v, _ := ctx.Value(nativeTaskCallKey{}).(nativeTaskCall)
	return v.Fingerprint
}

func (p *SpawnProvider) replayNativeTask(ctx context.Context, s SessionContext) (any, bool, error) {
	if p.taskQueue == nil {
		return nil, false, nil
	}
	call, _ := ctx.Value(nativeTaskCallKey{}).(nativeTaskCall)
	r, found, err := p.taskQueue.Lookup(ctx, s, call.ID, call.Fingerprint)
	if err != nil || !found {
		return nil, found, err
	}
	return nativeTaskResponse(r), true, nil
}

func (p *SpawnProvider) SetNativeTaskQueue(queue NativeTaskQueue) { p.taskQueue = queue }

func nativeTaskResponse(r dbstore.NativeTaskReceipt) map[string]any {
	return map[string]any{"task_id": r.TaskID, "agent_id": r.AgentID, "session_id": r.SessionID, "status": r.State, "description": r.Description}
}

// RecoverNativeTasks restores only requests that never obtained a durable claim.
// Claimed/unknown work is never automatically executed again after restart.
func (p *SpawnProvider) RecoverNativeTasks(ctx context.Context) error {
	if p.taskQueue == nil {
		return nil
	}
	rows, err := p.taskQueue.Pending(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, r := range rows {
		runCtx, s, err := p.taskQueue.RestoreSession(ctx, r)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		var config sessionpkg.SubagentConfig
		if err = json.Unmarshal(r.Config, &config); err != nil {
			failures = append(failures, err)
			continue
		}
		_, err = p.submitAgentTaskWithReceipt(runCtx, s, agentRecord{AgentID: r.AgentID, SessionID: r.SessionID}, config, r.Message, true, &r)
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (p *SpawnProvider) startRecordedAgentTask(ctx context.Context, req *agentRequest, description string, queued bool) (string, context.Context, error) {
	if req.receipt == nil {
		return p.bgManager.StartAgentTask(ctx, req.parentSession.BotID, req.parentSession.SessionID, req.agentID, req.agentSessionID, req.message, description, queued)
	}
	return p.bgManager.RestoreAgentTask(ctx, req.receipt.TaskID, req.parentSession.BotID, req.parentSession.SessionID, req.agentID, req.agentSessionID, req.message, description, queued)
}

func (p *SpawnProvider) claimRecordedAgentTask(ctx context.Context, req *agentRequest) error {
	if req.receipt == nil {
		return nil
	}
	r, won, err := p.taskQueue.Claim(ctx, *req.receipt)
	if err != nil {
		return err
	}
	if !won {
		return fmt.Errorf("native task %s is not available for a new execution", req.taskID)
	}
	req.receipt = &r
	return nil
}

func (p *SpawnProvider) finishRecordedAgentTask(ctx context.Context, req *agentRequest, result *agentRunResult) {
	if req.receipt == nil || req.receipt.ClaimToken == "" {
		return
	}
	state := "completed"
	if result.Status == string(background.TaskKilled) {
		state = "aborted"
	} else if result.Error != "" {
		state = "failed"
	}
	state, err := p.taskQueue.Finish(context.WithoutCancel(ctx), *req.receipt, req.admission.RunID, state)
	switch {
	case err != nil || state == "unknown":
		result.Status = string(background.TaskUnknown)
		result.Error = "Task execution outcome could not be recorded; inspect the original execution before retrying."
		result.Text = ""
	case state == "aborted":
		result.Status = string(background.TaskKilled)
	case state == "failed":
		result.Status = string(background.TaskFailed)
		if result.Error == "" {
			result.Error = "Task execution failed"
		}
	}
}

func executeNativeTask[A any](ctx context.Context, p *SpawnProvider, session SessionContext, id, name string, args A, execute func(context.Context, SessionContext, A) (any, error)) (sdk.ToolOutput, error) {
	callCtx := withNativeTaskCall(ctx, id, name, args)
	if result, found, err := p.replayNativeTask(callCtx, session); found || err != nil {
		return toolexec.OutputPair(result, err)
	}
	return toolexec.OutputPair(execute(callCtx, session, args))
}

func (p *SpawnProvider) submitAgentTaskWithReceipt(ctx context.Context, session SessionContext, rec agentRecord, config sessionpkg.SubagentConfig, message string, runInBackground bool, receipt *dbstore.NativeTaskReceipt) (any, error) {
	if p.bgManager == nil {
		return nil, errors.New("background task manager not available")
	}
	// Checked before a task record exists, so an unwired runtime is one clean
	// error instead of a task that is created only to be failed.
	if p.admitter == nil {
		return nil, errors.New("session runtime is not available")
	}
	description := truncateTitle(fmt.Sprintf("%s: %s", rec.AgentID, message), 120)
	if p.taskQueue != nil && receipt == nil {
		call, _ := ctx.Value(nativeTaskCallKey{}).(nativeTaskCall)
		r, created, err := p.taskQueue.Enqueue(ctx, session, call.ID, rec.AgentID, rec.SessionID, config, message, description)
		if err != nil {
			return nil, err
		}
		if !created {
			return nativeTaskResponse(r), nil
		}
		receipt = &r
	}
	runtime, err := p.modelResolver(context.WithoutCancel(ctx), session, config.ModelUUID, config.ModelID, config.ProviderName)
	if err != nil {
		if receipt != nil {
			err = errors.Join(err, p.taskQueue.Reject(context.WithoutCancel(ctx), *receipt))
		}
		return nil, fmt.Errorf("resolve model: %w", err)
	}
	systemPrompt := ""
	if p.systemPromptFn != nil {
		systemPrompt = p.systemPromptFn(sessionpkg.TypeSubagent)
	}

	req := &agentRequest{
		receipt:        receipt,
		agentID:        rec.AgentID,
		agentSessionID: rec.SessionID,
		message:        message,
		parentSession:  session,
		config:         config,
		runtime:        runtime,
		systemPrompt:   systemPrompt,
	}

	key := agentStateKey(session.BotID, session.SessionID, rec.AgentID)
	p.coord.mu.Lock()
	if receipt != nil && p.bgManager.Get(receipt.TaskID) != nil {
		p.coord.mu.Unlock()
		return nativeTaskResponse(*receipt), nil
	}
	st := p.coord.ensure(session.BotID, session.SessionID, rec.AgentID, rec.SessionID)
	if st.runningTaskID != "" {
		taskID, _, err := p.startRecordedAgentTask(ctx, req, description, true)
		if err != nil {
			p.coord.mu.Unlock()
			return nil, err
		}
		req.taskID = taskID
		st.queue = append(st.queue, req)
		queuePosition := len(st.queue)
		p.coord.mu.Unlock()
		return map[string]any{
			"agent_id":       rec.AgentID,
			"session_id":     rec.SessionID,
			"task_id":        taskID,
			"model_id":       config.ModelID,
			"provider":       config.ProviderName,
			"fork":           config.Forked,
			"status":         string(background.TaskQueued),
			"description":    description,
			"queue_position": queuePosition,
			"message":        "Agent is currently running. Message queued. Use wait_until(task_id), then get_background_status(task_id) to inspect result.",
		}, nil
	}

	taskID, taskCtx, err := p.startRecordedAgentTask(ctx, req, description, false)
	if err != nil {
		p.coord.mu.Unlock()
		return nil, err
	}
	req.taskID = taskID
	st.runningTaskID = taskID
	p.coord.mu.Unlock()

	if runInBackground {
		go p.runAgentRequest(taskCtx, key, req)
		return map[string]any{
			"agent_id":    rec.AgentID,
			"session_id":  rec.SessionID,
			"task_id":     taskID,
			"model_id":    config.ModelID,
			"provider":    config.ProviderName,
			"fork":        config.Forked,
			"status":      "background_started",
			"description": description,
			"message":     fmt.Sprintf("Agent %s started in background with task ID: %s. Use wait_until(task_id), then get_background_status(task_id) to inspect result.", rec.AgentID, taskID),
		}, nil
	}

	progressCtx, progressCancel := context.WithCancel(ctx)
	defer progressCancel()
	p.startSpawnProgress(progressCtx, session)
	result := p.runAgentRequest(taskCtx, key, req)
	return agentResultMap(result), nil
}
