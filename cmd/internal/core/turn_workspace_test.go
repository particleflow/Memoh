package core

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/felinics/memoh/internal/botworkspace"
)

const turnReadyTestBotID = "workspace-bot"

var errTurnReadyTest = errors.New("workspace unavailable")

type turnReadyTestWorkspaces struct {
	calls    *[]string
	get      botworkspace.Workspace
	getErr   error
	observed botworkspace.Workspace
}

func (w turnReadyTestWorkspaces) Get(_ context.Context, botID string) (botworkspace.Workspace, error) {
	*w.calls = append(*w.calls, "get "+botID)
	return w.get, w.getErr
}

func (w turnReadyTestWorkspaces) Observe(_ context.Context, botID string) (botworkspace.Workspace, error) {
	*w.calls = append(*w.calls, "observe "+botID)
	return w.observed, nil
}

func (w turnReadyTestWorkspaces) Kick() {
	*w.calls = append(*w.calls, "kick")
}

type turnReadyTestBridge struct {
	calls  *[]string
	errors []error
}

func (b *turnReadyTestBridge) WaitForWorkspaceReady(_ context.Context, botID string) error {
	*b.calls = append(*b.calls, "probe "+botID)
	if len(b.errors) == 0 {
		return errTurnReadyTest
	}
	err := b.errors[0]
	b.errors = b.errors[1:]
	return err
}

type turnReadyTestBridgeFunc func(context.Context, string) error

func (f turnReadyTestBridgeFunc) WaitForWorkspaceReady(ctx context.Context, botID string) error {
	return f(ctx, botID)
}

func TestTurnWorkspaceReady(t *testing.T) {
	running := botworkspace.Workspace{Desired: botworkspace.DesiredPresent, Observed: botworkspace.ObservedRunning, DesiredGeneration: 7}
	absent := botworkspace.Workspace{Desired: botworkspace.DesiredPresent, Observed: botworkspace.ObservedAbsent, DesiredGeneration: 7}
	failed := botworkspace.Workspace{Desired: botworkspace.DesiredPresent, Observed: botworkspace.ObservedFailed, DesiredGeneration: 7}
	probe := "probe " + turnReadyTestBotID
	get := "get " + turnReadyTestBotID
	observe := "observe " + turnReadyTestBotID
	for _, tt := range []struct {
		name        string
		probeErrors []error
		get         botworkspace.Workspace
		getErr      error
		observed    botworkspace.Workspace
		wantCalls   []string
	}{
		{name: "ready", probeErrors: []error{nil}, wantCalls: []string{probe}},
		{name: "rebuilt", probeErrors: []error{errTurnReadyTest, nil}, get: running, observed: absent, wantCalls: []string{probe, get, observe, "kick", probe}},
		{name: "observe reports failed", probeErrors: []error{errTurnReadyTest, errTurnReadyTest}, get: running, observed: failed, wantCalls: []string{probe, get, observe, "kick", probe}},
		{name: "not requested", get: botworkspace.Workspace{Desired: botworkspace.DesiredAbsent}, wantCalls: []string{probe, get}},
		{name: "no record", getErr: errTurnReadyTest, wantCalls: []string{probe, get}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls []string
			workspaces := turnReadyTestWorkspaces{calls: &calls, get: tt.get, getErr: tt.getErr, observed: tt.observed}
			bridge := &turnReadyTestBridge{calls: &calls, errors: tt.probeErrors}
			turnWorkspaceReady(context.Background(), workspaces, bridge, turnReadyTestBotID)
			if !slices.Equal(calls, tt.wantCalls) {
				t.Fatalf("calls = %v, want %v", calls, tt.wantCalls)
			}
		})
	}
}

func TestTurnWorkspaceReadyWaitsForRebuiltWorkspace(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var calls []string
	workspaces := turnReadyTestWorkspaces{
		calls:    &calls,
		get:      botworkspace.Workspace{Desired: botworkspace.DesiredPresent, Observed: botworkspace.ObservedRunning, DesiredGeneration: 7},
		observed: botworkspace.Workspace{Desired: botworkspace.DesiredPresent, Observed: botworkspace.ObservedAbsent, DesiredGeneration: 7},
	}
	probing, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	first := true
	bridge := turnReadyTestBridgeFunc(func(ctx context.Context, _ string) error {
		if first {
			first = false
			return errTurnReadyTest
		}
		close(probing)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	go func() {
		turnWorkspaceReady(ctx, workspaces, bridge, turnReadyTestBotID)
		close(returned)
	}()
	select {
	case <-probing:
	case <-returned:
		t.Fatal("workspace readiness returned before the second bridge probe")
	case <-ctx.Done():
		t.Fatal("second bridge probe did not start")
	}
	select {
	case <-returned:
		t.Fatal("workspace readiness returned before the bridge was released")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case <-returned:
	case <-ctx.Done():
		t.Fatal("workspace readiness did not return after the bridge was released")
	}
}

func TestTurnWorkspaceReadyWaitIsBounded(t *testing.T) {
	originalWait := turnWorkspaceWait
	turnWorkspaceWait = 200 * time.Millisecond
	t.Cleanup(func() { turnWorkspaceWait = originalWait })

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var calls []string
	workspaces := turnReadyTestWorkspaces{
		calls: &calls,
		get:   botworkspace.Workspace{Desired: botworkspace.DesiredPresent},
	}
	var probeCtx context.Context
	first := true
	bridge := turnReadyTestBridgeFunc(func(ctx context.Context, _ string) error {
		if first {
			first = false
			return errTurnReadyTest
		}
		probeCtx = ctx
		<-ctx.Done()
		return ctx.Err()
	})
	started := time.Now()
	turnWorkspaceReady(ctx, workspaces, bridge, turnReadyTestBotID)
	if elapsed := time.Since(started); elapsed >= 2*time.Second {
		t.Fatalf("workspace readiness waited %s, want less than 2s", elapsed)
	}
	if probeCtx == nil || !errors.Is(probeCtx.Err(), context.DeadlineExceeded) {
		t.Fatal("second bridge probe did not receive a context whose deadline expired")
	}
}
