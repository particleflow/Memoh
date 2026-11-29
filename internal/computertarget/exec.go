package computertarget

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// Request supports bounded, foreground Bash commands only. It does not
// claim POSIX exec, a PTY, binary stdin, or persistent/background processes.
type Request struct {
	Scope      Scope
	Command    string
	WorkDir    string
	Timeout    time.Duration
	Stdin      []byte
	Env        []string
	PTY        bool
	Background bool
}

type Result struct {
	State           string `json:"state"`
	Output          string `json:"output,omitempty"`
	ExitCode        *int   `json:"exit_code,omitempty"`
	Truncated       bool   `json:"truncated"`
	WorkspaceID     string `json:"workspace_id,omitempty"`
	WorkspaceLabel  string `json:"workspace_label,omitempty"`
	PaneID          string `json:"pane_id,omitempty"`
	RequestID       string `json:"request_id,omitempty"`
	CleanupRequired bool   `json:"cleanup_required"`
}

type Executor struct {
	client *Client
}

func NewExecutor(client *Client) *Executor {
	return &Executor{client: client}
}

// Execute runs one bounded foreground command through the endpoint's exec
// stream: no workspace, pane or terminal input, and no second send after an
// uncertain outcome. Completion requires the wrapper's own result line.
func (e *Executor) Execute(ctx context.Context, req Request) (result Result, err error) {
	result.State = "not_started"
	if len(req.Stdin) != 0 || len(req.Env) != 0 || req.PTY || req.Background {
		return result, ErrUnsupported
	}
	if strings.TrimSpace(req.Command) == "" || len(req.Command) > 4096 {
		return result, ErrUnsupported
	}
	if req.Timeout == 0 {
		req.Timeout = 30 * time.Second
	}
	if req.Timeout < time.Millisecond || req.Timeout > 5*time.Minute {
		return result, ErrUnsupported
	}
	if e == nil || e.client == nil {
		return result, ErrUnavailable
	}
	target, err := e.client.resolveTarget(ctx, req.Scope)
	if err != nil {
		return result, err
	}
	if !windowsBash.MatchString(target.BashPath) || len(target.BashPath) > 4096 || strings.ContainsRune(target.BashPath, 0) {
		return result, ErrUnsupported
	}
	if err := ValidateWorkDir(target.WorkDir, req.WorkDir); err != nil {
		return result, err
	}
	if err := e.client.checkRunning(ctx, req.Scope, target); err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(ctx, req.Timeout)
	defer cancel()
	receipt, err := e.client.native(ctx, req.Scope, target, "bash.run", map[string]any{"bash": target.BashPath, "script": bashScript(req.Command), "cwd": req.WorkDir})
	result.RequestID = receipt.RequestID
	if err != nil {
		if errors.Is(err, ErrRejected) {
			result.State = "rejected"
		} else {
			result.State = "unknown"
		}
		return result, err
	}
	var run struct {
		Stdout string `json:"stdout"`
	}
	if json.Unmarshal(receipt.Result, &run) != nil {
		result.State = "unknown"
		return result, ErrUnknown
	}
	completion, err := parseCompletion(run.Stdout)
	if err != nil {
		result.State = "unknown"
		return result, err
	}
	if completion.Failure != "" {
		result.State = "rejected"
		return result, ErrUnsupported
	}
	result.State, result.Output, result.ExitCode, result.Truncated = "completed", completion.Output, completion.ExitCode, completion.Truncated
	return result, nil
}

type completion struct {
	Output    string
	ExitCode  *int
	Truncated bool
	Failure   string
}

// parseCompletion reads the wrapper's result: the last non-empty stdout line of
// a launcher that exited 0. Anything else is an unknown outcome.
func parseCompletion(stdout string) (completion, error) {
	line := ""
	for _, candidate := range strings.Split(strings.ReplaceAll(stdout, "\r\n", "\n"), "\n") {
		if trimmed := strings.TrimSpace(candidate); trimmed != "" {
			line = trimmed
		}
	}
	if line == "" || len(line) > 32768 {
		return completion{}, ErrUnknown
	}
	var wire struct {
		OutputBase64 *string `json:"output_base64"`
		ExitCode     *int    `json:"exit_code"`
		Truncated    bool    `json:"truncated"`
		Failure      string  `json:"failure"`
	}
	if json.Unmarshal([]byte(line), &wire) != nil {
		return completion{}, ErrUnknown
	}
	parsed := completion{ExitCode: wire.ExitCode, Truncated: wire.Truncated, Failure: wire.Failure}
	if wire.Failure != "" {
		if wire.ExitCode != nil || wire.OutputBase64 != nil || (wire.Failure != "unsupported_bash_host" && wire.Failure != "bash_tools_unavailable") {
			return completion{}, ErrUnknown
		}
		return parsed, nil
	}
	if wire.ExitCode == nil || *wire.ExitCode < 0 || *wire.ExitCode > 255 || wire.OutputBase64 == nil {
		return completion{}, ErrUnknown
	}
	output, err := base64.StdEncoding.DecodeString(*wire.OutputBase64)
	if err != nil || len(output) > 4096 {
		return completion{}, ErrUnknown
	}
	// A byte limit may split only the final UTF-8 rune. Reject binary
	// or malformed text; trim an incomplete suffix only on truncation.
	if wire.Truncated {
		for len(output) > 0 && !utf8.Valid(output) {
			start := len(output) - 1
			for start > 0 && !utf8.RuneStart(output[start]) {
				start--
			}
			if utf8.FullRune(output[start:]) {
				break
			}
			output = output[:start]
		}
	}
	if !utf8.Valid(output) || strings.ContainsRune(string(output), 0) {
		return completion{}, ErrUnknown
	}
	parsed.Output = string(output)
	return parsed, nil
}
