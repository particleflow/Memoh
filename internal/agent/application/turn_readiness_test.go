package application

import (
	"context"
	"testing"
	"time"

	"github.com/felinics/memoh/internal/agent/turn"
)

func TestStartTurnWaitsForWorkspaceReadinessBeforeAdmission(t *testing.T) {
	service, admitter := newAdmittedTurnTestService(&fakeRunner{})
	cmd := turn.StartTurnCommand{
		TeamID: "team1", Mode: turn.ModeChat, BotID: "workspace-bot", ThreadID: "thread1",
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan string, 1)
	release := make(chan struct{})
	service.SetTurnReadiness(func(ctx context.Context, botID string) {
		entered <- botID
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	type result struct {
		handle turn.RunHandle
		err    error
	}
	returned := make(chan result, 1)
	go func() {
		handle, err := service.StartTurn(ctx, cmd)
		returned <- result{handle: handle, err: err}
	}()

	select {
	case botID := <-entered:
		if botID != cmd.BotID {
			t.Fatalf("readiness BotID = %q, want %q", botID, cmd.BotID)
		}
	case got := <-returned:
		t.Fatalf("StartTurn returned before readiness: %v", got.err)
	case <-time.After(2 * time.Second):
		t.Fatal("StartTurn did not enter workspace readiness")
	}
	if got := len(admitter.admitted()); got != 0 {
		t.Fatalf("admissions before readiness = %d, want 0", got)
	}
	select {
	case got := <-returned:
		t.Fatalf("StartTurn returned while readiness was blocked: %v", got.err)
	default:
	}

	close(release)
	select {
	case got := <-returned:
		if got.err != nil || got.handle == nil {
			t.Fatalf("StartTurn returned (%v, %v), want a handle and nil", got.handle, got.err)
		}
		drainHandle(got.handle)
	case <-time.After(2 * time.Second):
		t.Fatal("StartTurn did not return after workspace readiness")
	}
	if got := len(admitter.admitted()); got != 1 {
		t.Fatalf("admissions after readiness = %d, want 1", got)
	}
}
