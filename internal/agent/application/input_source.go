package application

import (
	"context"
	"strings"

	"github.com/felinics/memoh/internal/agent/runtime/native"
	sessionruntime "github.com/felinics/memoh/internal/agent/runtime/session"
	"github.com/felinics/memoh/internal/agent/sessionmode"
	"github.com/felinics/memoh/internal/agent/turn"
	chatview "github.com/felinics/memoh/internal/agent/view"
	messagepkg "github.com/felinics/memoh/internal/chat/message"
	"github.com/felinics/memoh/internal/inputsource"
	"github.com/felinics/memoh/internal/schedule"
)

func requestInputSource(req ChatRequest) inputsource.Source {
	if req.InputSource != nil {
		return req.InputSource.Scoped(req.BotID, req.ThreadID)
	}
	// These inputs must be resolved by their host ledger, never guessed from
	// the authorization user carried alongside them.
	if req.SessionType == sessionmode.Schedule || req.SessionType == sessionmode.Subagent || req.DelegationResultID != "" || req.TaskResultReceipt != "" || req.ShutdownResume || req.ReusePersistedUserMessage {
		return inputsource.Unattributed(req.BotID, req.ThreadID)
	}
	return (inputsource.Source{Kind: inputsource.User, BotID: req.BotID, SessionID: req.ThreadID, UserID: req.UserID, ChannelIdentityID: req.SourceChannelIdentityID, Channel: req.CurrentChannel}).Scoped(req.BotID, req.ThreadID)
}

func scheduleInputSource(bot string, payload schedule.TriggerPayload) inputsource.Source {
	return (inputsource.Source{Kind: inputsource.Schedule, BotID: bot, SessionID: payload.SessionID, TaskKind: "schedule", TaskID: payload.ID, OccurrenceID: payload.FireID}).Scoped(bot, payload.SessionID)
}

func sourceSystemSection(source inputsource.Source) native.SystemSection {
	return native.SystemSection{ID: "system.input_source", Kind: "runtime_context", Priority: 15, RetentionTier: "required", Text: source.Prompt()}
}

// resolveSteerIdentity reads the attribution the claimed item recorded at
// ingress. The queue payload is the complete turn the ingress admitted, so its
// sender and channel are the same facts an idle send would have carried. An
// item without a command (written by an older release) has no recorded sender
// and stays unattributed rather than borrowing the enclosing turn's actor.
func (q *queueStepCoordinator) resolveSteerIdentity(ctx context.Context, item sessionruntime.SteerItem) steerInputIdentity {
	identity := steerInputIdentity{}
	cmd := decodeQueuePayload(item.Payload).Command
	if cmd == nil || cmd.DelegationResultID != "" || cmd.TaskResultReceipt != "" {
		identity.Source = inputsource.Unattributed(q.run.BotID, q.run.SessionID)
		return identity
	}
	channelIdentityID, senderUserID := q.service.resolvePersistSenderIDs(ctx, ChatRequest{
		BotID: q.run.BotID, ThreadID: q.run.SessionID,
		UserID: strings.TrimSpace(cmd.UserID), SourceChannelIdentityID: strings.TrimSpace(cmd.SourceChannelIdentityID),
		CurrentChannel: strings.TrimSpace(cmd.CurrentChannel),
	})
	if senderUserID == "" && channelIdentityID == "" {
		// The recorded actor does not resolve to an account this deployment can
		// name. The row stays unattributed rather than claiming a user it cannot
		// identify: the client renders kind=user without a sender as a foreign,
		// unknown author anyway.
		identity.Source = inputsource.Unattributed(q.run.BotID, q.run.SessionID)
		return identity
	}
	identity.SenderUserID = senderUserID
	identity.SenderChannelIdentityID = channelIdentityID
	identity.Source = (inputsource.Source{
		Kind: inputsource.User, BotID: q.run.BotID, SessionID: q.run.SessionID,
		UserID: strings.TrimSpace(cmd.UserID), ChannelIdentityID: strings.TrimSpace(cmd.SourceChannelIdentityID),
		Channel: strings.TrimSpace(cmd.CurrentChannel),
	}).Scoped(q.run.BotID, q.run.SessionID)
	if identity.Source.Kind != inputsource.User {
		// A recorded source that cannot be scoped to this conversation is not
		// usable; the sender fields still describe the row we are writing.
		identity.Source = inputsource.Unattributed(q.run.BotID, q.run.SessionID)
	}
	return identity
}

// steerInputIdentity is the attribution of one claimed queue input.
type steerInputIdentity struct {
	SenderUserID            string
	SenderChannelIdentityID string
	Source                  inputsource.Source
}

// stampSteerIdentity gives the injected user row the attribution the queue item
// recorded at ingress. buildPersistInputs cannot know it: the steer text is not
// the turn's request, so that layer correctly refuses to borrow the turn's own
// sender and would record an unknown author. The claimed item is the authority
// here, exactly as it is for the turn slot above.
func (c *agentStepCommitter) stampSteerIdentity(input *messagepkg.PersistInput) {
	identity := c.queueStep.pendingSteerIdentity
	input.SenderUserID = identity.SenderUserID
	input.SenderChannelIdentityID = identity.SenderChannelIdentityID
	input.Metadata = mergeMetadata(input.Metadata, map[string]any{inputsource.MetadataKey: identity.Source})
}

// claimedSteerTurn renders the claimed input as the user turn the client
// applies attribution to. Its identity is the slot drawn for the claim, and its
// author is the sender and input source the queue item recorded, so the live
// bubble and the row the step later writes describe one input the same way.
// A claim whose attribution could not be resolved is still published: the turn
// carries an explicit unknown source rather than guessing an actor.
func (c *agentStepCommitter) claimedSteerTurn(outcome queueStepOutcome) *chatview.UITurn {
	if c == nil || c.queueStep == nil || outcome.claimedSteer == nil || outcome.claimedSteerTurn == nil {
		return nil
	}
	turnID := strings.TrimSpace(outcome.claimedSteerTurn.TurnID)
	if turnID == "" {
		return nil
	}
	identity := outcome.claimedSteerIdentity
	source := identity.Source
	position := outcome.claimedSteerTurn.Position
	turn := chatview.UITurn{
		TurnID:       turnID,
		TurnPosition: &position,
		Role:         "user",
		Text:         QueuePayloadText(outcome.claimedSteer.Payload),
		Timestamp:    outcome.claimedSteer.CreatedAt,
		InputSource:  &source,
	}
	if strings.TrimSpace(identity.SenderUserID) != "" {
		turn.SenderUserID = identity.SenderUserID
	}
	return &turn
}

func (c *agentStepCommitter) appendClaimedSteerTurn(update *sessionruntime.QueueUserTurnUpdate, outcome queueStepOutcome) {
	// The claimed input is published as a user turn as well, under the
	// slot drawn for it. That is the only frame shape the UI applies
	// attribution to (a claimed steer row carries no sender of its own),
	// so without it the live bubble is rendered as a foreign, unknown
	// author until its history row lands. Same turn id, same sender, same
	// input source as the row the step will write.
	if claimed := c.claimedSteerTurn(outcome); claimed != nil {
		update.PersistedTurns = append(update.PersistedTurns, *claimed)
	}
}

func (data *resumeContext) recordInputSource(req ChatRequest) {
	source := requestInputSource(req)
	data.InputSource = &source
	if req.InputSource != nil {
		// Older consumers must not resume an automated input as its owner.
		data.Version = 4
	}
	for _, a := range req.Attachments {
		if hash := strings.TrimSpace(a.ContentHash); hash != "" {
			data.InputAssetHashes = append(data.InputAssetHashes, hash)
		}
	}
}

func (data *resumeContext) recordDelegationResult(req ChatRequest) {
	if req.DelegationResultID != "" {
		data.Version, data.Query = 3, req.Query
		data.DelegationResultID, data.RouteID = req.DelegationResultID, req.RouteID
	}
}

func (data resumeContext) resumableInputSource() bool {
	switch data.Version {
	case 3:
		return data.DelegationResultID != "" && data.SessionType != string(turn.ModeDiscuss) && strings.TrimSpace(data.Query) != ""
	case 4:
		return data.InputSource != nil && data.InputSource.Kind != inputsource.Unknown && strings.TrimSpace(data.Query) != ""
	default:
		return false
	}
}

func resumeSourceFromContext(ctx context.Context, botID, sessionID string) *inputsource.Source {
	source, known := inputsource.FromContext(ctx, botID, sessionID)
	var origin *inputsource.Source
	if known {
		origin = &source
	}
	return origin
}

func (data resumeContext) restoreInputSource(req *ChatRequest) {
	req.InputSource = data.InputSource
	req.DelegationResultID, req.RouteID = data.DelegationResultID, data.RouteID
	if data.Version == 3 {
		req.Query = data.Query
	}
}
