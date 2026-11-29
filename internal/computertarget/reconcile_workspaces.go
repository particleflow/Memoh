package computertarget

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
)

var ownedWorkspaceLabel = regexp.MustCompile(`^memoh-(?:batch-)?[0-9a-f]{32}$|^memoh-reader-[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$`)

func (s *Service) ReconcileWorkspaces(ctx context.Context, scope Scope, claimed func(Target) (map[string]bool, error)) {
	c, target, err := s.Client(ctx, scope)
	if err != nil {
		reconcileStopped(ctx, scope, "client", err)
		return
	}
	workspaces, agents, err := nativeWorkspaceInventory(ctx, c, scope, target)
	if err != nil {
		reconcileStopped(ctx, scope, "lists", err)
		return
	}
	labels, err := claimed(target)
	if err != nil {
		reconcileStopped(ctx, scope, "claims", err)
		return
	}
	closed := 0
	for _, workspace := range workspaces {
		if ownedWorkspaceLabel.MatchString(workspace.Label) && !labels[workspace.Label] && !labels[workspace.ID] {
			if err := s.closeOwnedWorkspace(ctx, scope, workspace.ID, workspace.Label); err != nil {
				reconcileStopped(ctx, scope, "close", err)
				return
			}
			closed++
		}
	}
	if closed == 0 {
		return
	}
	afterWorkspaces, afterAgents, err := nativeWorkspaceInventory(ctx, c, scope, target)
	if err != nil {
		reconcileStopped(ctx, scope, "lists", err)
		return
	}
	slog.InfoContext(ctx, "workspace reconciliation", "target", scope.TargetID, "closed", closed,
		"workspaces_before", len(workspaces), "agents_before", len(agents),
		"workspaces_after", len(afterWorkspaces), "agents_after", len(afterAgents))
}

func reconcileStopped(ctx context.Context, scope Scope, step string, err error) {
	class := "read_error"
	switch {
	case errors.Is(err, ErrUnavailable):
		class = "unavailable"
	case errors.Is(err, ErrUnknown):
		class = "unknown"
	case errors.Is(err, ErrForbidden):
		class = "forbidden"
	case errors.Is(err, ErrTargetChanged):
		class = "target_changed"
	case errors.Is(err, context.Canceled):
		class = "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		class = "deadline_exceeded"
	}
	slog.WarnContext(ctx, "workspace reconciliation stopped", "target", scope.TargetID, "step", step, "error_class", class)
}

type nativeWorkspaceRow struct {
	ID    string `json:"workspace_id"`
	Label string `json:"label"`
}

type nativeAgentRow struct {
	WorkspaceID string `json:"workspace_id"`
}

func nativeWorkspaceInventory(ctx context.Context, c *Client, scope Scope, target Target) ([]nativeWorkspaceRow, []nativeAgentRow, error) {
	params := map[string]any{"session": target.Session}
	w, err := c.native(ctx, scope, target, "workspace.list", params)
	if err != nil {
		return nil, nil, err
	}
	a, err := c.native(ctx, scope, target, "agent.list", params)
	if err != nil {
		return nil, nil, err
	}
	var workspaces struct {
		Rows []nativeWorkspaceRow `json:"workspaces"`
	}
	var agents struct {
		Rows []nativeAgentRow `json:"agents"`
	}
	if resultBody(w, &workspaces) != nil || workspaces.Rows == nil {
		return nil, nil, ErrUnknown
	}
	if resultBody(a, &agents) != nil || agents.Rows == nil {
		return nil, nil, ErrUnknown
	}
	return workspaces.Rows, agents.Rows, nil
}
