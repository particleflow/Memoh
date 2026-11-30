package tools

import (
	"context"

	sdk "github.com/felinics/twilight/sdk"

	"github.com/felinics/memoh/internal/agent/turn"
)

type SpawnHistoryMessage struct {
	Message sdk.Message
	Source  turn.ContextMessageSource
}

// SetHistoryLoader installs the application's checkpoint-aware child history reader.
func (p *SpawnProvider) SetHistoryLoader(load func(context.Context, string, string) ([]SpawnHistoryMessage, error)) {
	p.historyLoader = load
}

func (p *SpawnProvider) loadAgentMessages(ctx context.Context, sessionID, currentID string) ([]SpawnHistoryMessage, error) {
	if p.historyLoader != nil {
		return p.historyLoader(ctx, sessionID, currentID)
	}
	if p.messageService == nil || sessionID == "" {
		return nil, nil
	}
	msgs, err := p.messageService.ListBySession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	var out []SpawnHistoryMessage
	for _, msg := range msgs {
		if currentID != "" && msg.ID == currentID {
			continue
		}
		if converted, ok := sdkMessageFromPersisted(msg); ok {
			out = append(out, SpawnHistoryMessage{converted, turn.ContextMessageSource{Kind: "history", ID: msg.ID}})
		}
	}
	return out, nil
}
