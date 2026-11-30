package core

import (
	"context"
	"time"

	"github.com/felinics/memoh/internal/botworkspace"
)

type turnWorkspaces interface {
	Get(context.Context, string) (botworkspace.Workspace, error)
	Observe(context.Context, string) (botworkspace.Workspace, error)
	Kick()
}

type turnBridge interface {
	WaitForWorkspaceReady(context.Context, string) error
}

var (
	turnWorkspaceWait  = 45 * time.Second
	turnWorkspaceProbe = 3 * time.Second
)

// turnWorkspaceReady holds a turn until its Bot's workspace bridge answers.
// A workspace whose container is gone is looked at again so the reconciler
// rebuilds it. The wait is bounded and never fails the turn.
func turnWorkspaceReady(ctx context.Context, workspaces turnWorkspaces, bridge turnBridge, botID string) {
	ctx, cancel := context.WithTimeout(ctx, turnWorkspaceWait)
	defer cancel()
	probe, done := context.WithTimeout(ctx, turnWorkspaceProbe)
	err := bridge.WaitForWorkspaceReady(probe, botID)
	done()
	if err == nil {
		return
	}
	w, err := workspaces.Get(ctx, botID)
	if err != nil || w.Desired != botworkspace.DesiredPresent {
		return
	}
	// The reconciler acts on what it last recorded; look at the container now
	// so a vanished one is rebuilt, then wait for the bridge itself.
	_, _ = workspaces.Observe(ctx, botID)
	workspaces.Kick()
	_ = bridge.WaitForWorkspaceReady(ctx, botID)
}
