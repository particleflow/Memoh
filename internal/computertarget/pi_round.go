package computertarget

import (
	"context"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
)

func (p BatchProgress) AgentName() string {
	attempt, _ := hex.DecodeString(p.Attempt)
	return "p" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(attempt))
}

func (p BatchProgress) SessionNumber() string {
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte("memoh-pi-session:"+p.PiSessionID)).String()
}

func (p BatchProgress) SessionDirectory(root string) string {
	return strings.TrimRight(root, `\/`) + `\sessions\` + p.PiSessionID
}

func TaskFilePrompt(file string) string { return "Read and execute the task file: " + file }

// Pi records a user message as soon as the prompt is submitted: wait 60 seconds
// without changes to detect non-delivery, or 660 seconds after seeing the prompt.
const (
	PromptIdleMS = 60_000
	RoundIdleMS  = 660_000
)

type RoundSignal struct {
	Event      string            `json:"event"`
	File       string            `json:"file"`
	Line       int               `json:"line"`
	StopReason string            `json:"stopReason"`
	PromptSeen bool              `json:"promptSeen"`
	Failure    *RoundWaitFailure `json:"-"`
}

// RoundWaitFailure preserves the execution stream's nonzero exit evidence.
type RoundWaitFailure struct {
	ExitCode int             `json:"exit_code"`
	Evidence json.RawMessage `json:"evidence"`
}

func (s *Service) TaskLocalDate(ctx context.Context, scope Scope) (string, error) {
	c, target, err := s.Client(ctx, scope)
	if err != nil {
		return "", err
	}
	r, err := c.native(ctx, scope, target, "pi.task.date", map[string]any{})
	if err != nil {
		return "", err
	}
	var value struct {
		Date string `json:"date"`
	}
	if json.Unmarshal(r.Result, &value) != nil {
		return "", ErrUnknown
	}
	if _, err := time.Parse(time.DateOnly, value.Date); err != nil {
		return "", ErrUnknown
	}
	return value.Date, nil
}

func (s *Service) WaitRound(ctx context.Context, scope Scope, p BatchProgress, taskFile string, afterLine int, idleAlready bool) (RoundSignal, error) {
	var signal RoundSignal
	c, target, err := s.Client(ctx, scope)
	if err != nil {
		return signal, err
	}
	r, err := c.native(ctx, scope, target, "pi.round.wait", map[string]any{
		"directory": p.SessionDirectory(target.WorkDir), "sessionId": p.SessionNumber(), "prompt": TaskFilePrompt(taskFile), "afterLine": afterLine, "idleAlready": idleAlready,
		"promptIdleMs": PromptIdleMS, "idleMs": RoundIdleMS,
	})
	if err != nil {
		if r.Execution == "rejected" && len(r.Result) != 0 {
			var failure RoundWaitFailure
			if json.Unmarshal(r.Result, &failure) == nil && failure.ExitCode != 0 {
				signal.Failure = &failure
			}
		}
		return signal, err
	}
	if err := json.Unmarshal(r.Result, &signal); err != nil {
		return signal, ErrUnknown
	}
	return signal, nil
}

func (s *Service) PromptRound(ctx context.Context, scope Scope, p BatchProgress, file string) (Receipt, error) {
	c, target, err := s.Client(ctx, scope)
	if err != nil {
		return Receipt{}, err
	}
	return c.native(ctx, scope, target, "agent.prompt", map[string]any{"session": target.Session, "name": p.AgentName(), "text": TaskFilePrompt(file)})
}

func (s *Service) CloseOwnedWorkspace(ctx context.Context, scope Scope, workspaceID, label string) error {
	return s.closeOwnedWorkspace(ctx, scope, workspaceID, label)
}

func (s *Service) closeOwnedWorkspace(ctx context.Context, scope Scope, workspaceID, label string) error {
	c, target, err := s.Client(ctx, scope)
	if err != nil {
		return err
	}
	present, err := ownedWorkspacePresent(ctx, c, scope, target, workspaceID, label)
	if err != nil || !present {
		return err
	}
	if _, err := c.native(ctx, scope, target, "workspace.close", map[string]any{"session": target.Session, "workspaceId": workspaceID}); err != nil {
		return err
	}
	present, err = ownedWorkspacePresent(ctx, c, scope, target, workspaceID, label)
	if present && err == nil {
		return ErrUnknown
	}
	return err
}

// OwnedWorkspaceClosed observes both native lists without sending a close.
func (s *Service) OwnedWorkspaceClosed(ctx context.Context, scope Scope, workspaceID, label string) (bool, error) {
	c, target, err := s.Client(ctx, scope)
	if err != nil {
		return false, err
	}
	present, err := ownedWorkspacePresent(ctx, c, scope, target, workspaceID, label)
	return err == nil && !present, err
}

func ownedWorkspacePresent(ctx context.Context, c *Client, scope Scope, target Target, workspaceID, label string) (bool, error) {
	workspaces, agents, err := nativeWorkspaceInventory(ctx, c, scope, target)
	if err != nil {
		return false, err
	}
	for _, ws := range workspaces {
		if ws.ID == workspaceID {
			if ws.Label != label || !strings.HasPrefix(label, "memoh-") {
				return false, ErrTargetChanged
			}
			return true, nil
		}
	}
	for _, agent := range agents {
		if agent.WorkspaceID == workspaceID {
			return false, ErrUnknown
		}
	}
	return false, nil
}

func (s *Service) ReadRoundPane(ctx context.Context, scope Scope, name string) (string, error) {
	c, target, err := s.Client(ctx, scope)
	if err != nil {
		return "", err
	}
	r, err := c.native(ctx, scope, target, "agent.read", map[string]any{"session": target.Session, "name": name})
	if err != nil {
		return "", err
	}
	var result struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(r.Result, &result); err != nil {
		return "", ErrUnknown
	}
	return result.Output, nil
}
