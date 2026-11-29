package tools

import (
	"context"
	"errors"
	"testing"

	message "github.com/felinics/memoh/internal/chat/message"
)

type unavailableChildHistory struct {
	*fakeAgentMessageService
	err error
}

func (s unavailableChildHistory) ListBySession(context.Context, string) ([]message.Message, error) {
	return nil, s.err
}

func TestSubagentHistoryReadFailure(t *testing.T) {
	agent := &fakeSpawnAgent{}
	p, _, _, ms := newAgentControlProvider(t, agent)
	failure := errors.New("child history unavailable")
	p.SetMessageService(unavailableChildHistory{ms, failure})
	res := p.runSubagentTask(context.Background(), &agentRequest{agentSessionID: "child", message: "current"})
	if !errors.Is(res.Cause, failure) || len(agent.calls) != 0 {
		t.Fatalf("cause=%v model_calls=%d want history failure before dispatch", res.Cause, len(agent.calls))
	}
}
