package computertarget

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/felinics/memoh/internal/deliverymeta"
)

const (
	BatchCompletionVersion = 1
	BatchCompletionBytes   = 8192
)

// BatchProgress is owned by the durable operation. Generation is a fresh
// invocation nonce, NOT Herdr's unexposed server generation or a safe kill key.
type BatchProgress struct {
	Inputs            *deliverymeta.InputPlan `json:"inputs,omitempty"`
	CompletionVersion int                     `json:"completion_version,omitempty"`
	Producer          *deliverymeta.Plan      `json:"producer,omitempty"`
	LayoutVersion     int                     `json:"layout_version,omitempty"`
	Attempt           string                  `json:"attempt"`
	Generation        string                  `json:"generation"`
	RequestHash       string                  `json:"request_hash"`
	PiSessionID       string                  `json:"pi_session_id"`
	SelectedModel     string                  `json:"selected_model,omitempty"`
	Thinking          string                  `json:"thinking,omitempty"`
	Phase             string                  `json:"phase"`
	WorkspaceID       string                  `json:"workspace_id"`
	PaneID            string                  `json:"pane_id"`
	TerminalID        string                  `json:"terminal_id"`
	RequestID         string                  `json:"request_id,omitempty"`
	ControlPane       string                  `json:"control_pane"`
	ControlTerminal   string                  `json:"control_terminal"`
}

type BatchFile struct {
	Name string `json:"name"`
	Hash string `json:"sha256"`
	Size int64  `json:"size"`
}

type BatchReceipt struct {
	Version     int        `json:"version"`
	Attempt     string     `json:"attempt"`
	Generation  string     `json:"generation"`
	RequestHash string     `json:"request_hash"`
	PiSessionID string     `json:"pi_session_id"`
	WorkspaceID string     `json:"workspace_id"`
	PaneID      string     `json:"pane_id"`
	TerminalID  string     `json:"terminal_id"`
	Exited      bool       `json:"exited"`
	Started     bool       `json:"started"`
	ExitCode    int        `json:"exit_code"`
	Stdout      BatchFile  `json:"stdout"`
	Stderr      BatchFile  `json:"stderr"`
	Completion  *BatchFile `json:"completion,omitempty"`
	// Preflight names the first failed preflight check when Pi never started.
	// Empty on receipts written before this field existed; "ok" when every
	// check passed. Without it a silent 125 exit is indistinguishable from any
	// other launch failure (incident E3).
	Preflight string `json:"preflight,omitempty"`
}

// Fixed preflight reason codes, written to stderr.txt and the receipt so a
// never-started batch is diagnosable without pane snapshots.
const (
	batchPreflightOK      = "ok"
	batchPreflightCwd     = "preflight_cwd_failed"
	batchPreflightPi      = "preflight_pi_missing"
	batchPreflightNode    = "preflight_node_missing"
	batchPreflightCatalog = "preflight_pi_catalog_unavailable"
	batchPreflightLock    = "preflight_lock_failed"
)

var (
	batchHex = regexp.MustCompile(`^[a-f0-9]{64}$`)
	batchID  = regexp.MustCompile(`^[a-f0-9]{32}$`)
)

func (p BatchProgress) valid() bool {
	_, err := resolveBatchLayout(p)
	return err == nil && (p.CompletionVersion == 0 || p.CompletionVersion == BatchCompletionVersion) && batchID.MatchString(p.Generation) && batchHex.MatchString(p.RequestHash) && (p.Producer == nil || p.Producer.Valid() && p.Producer.Task.Attempt == p.Attempt && p.Producer.Task.Generation == p.Generation) && (p.Inputs == nil || p.Inputs.Valid() && p.Inputs.Task.Attempt == p.Attempt && p.Inputs.Task.Generation == p.Generation && (p.Producer == nil || p.Producer.Task == p.Inputs.Task))
}

func (r BatchReceipt) Validate(p BatchProgress) error {
	if !p.valid() || r.Version != 1 || r.Attempt != p.Attempt || r.Generation != p.Generation || r.RequestHash != p.RequestHash || r.PiSessionID != p.PiSessionID || r.WorkspaceID != p.WorkspaceID || r.PaneID != p.PaneID || r.TerminalID != p.TerminalID || !r.Exited || r.ExitCode < 0 || r.ExitCode > 255 {
		return ErrUnknown
	}
	switch r.Preflight {
	case "", batchPreflightOK, batchPreflightCwd, batchPreflightPi, batchPreflightNode, batchPreflightLock, batchPreflightCatalog:
	default:
		return ErrUnknown
	}
	if r.Started && r.Preflight != "" && r.Preflight != batchPreflightOK {
		return ErrUnknown
	}
	for i, f := range []BatchFile{r.Stdout, r.Stderr} {
		if f.Name != []string{"stdout.jsonl", "stderr.txt"}[i] || !batchHex.MatchString(f.Hash) || f.Size < 0 {
			return ErrUnknown
		}
		if f.Size == 0 && f.Hash != fmt.Sprintf("%x", sha256.Sum256(nil)) {
			return ErrUnknown
		}
	}
	if f := r.Completion; f != nil && (p.CompletionVersion != BatchCompletionVersion || f.Name != "result.json" || !batchHex.MatchString(f.Hash) || f.Size <= 0 || f.Size > BatchCompletionBytes) {
		return ErrUnknown
	}
	return nil
}

// ValidateBatchCompletionResult checks the same bounded result facts for both
// ingestion and read-only projections of already verified, persisted receipts.
// It does not re-read files or independently verify a business outcome.
func ValidateBatchCompletionResult(result PiJSONResult, p BatchProgress, r BatchReceipt) error {
	if p.CompletionVersion != BatchCompletionVersion || r.Validate(p) != nil || !r.Started || r.Completion == nil || len(result.Output) > 2048 || !utf8.ValidString(result.Output) || result.Records < 0 {
		return ErrUnknown
	}
	valid := false
	switch result.Outcome {
	case "succeeded":
		valid = r.ExitCode == 0 && result.StopReason == "stop" && result.Records >= 8
	case "failed":
		valid = (r.ExitCode != 0 || result.StopReason == "error") && result.Records >= 8
	case "aborted":
		valid = result.Records >= 8
	case "incomplete":
		valid = (result.StopReason == "length" || result.StopReason == "toolUse") && result.Records >= 8
	case "invalid_protocol", "output_limit":
		valid = result.Output == "" && result.StopReason == "" && !result.Truncated
	}
	if !valid {
		return ErrUnknown
	}
	return nil
}

// validBatchModel applies the same bounded-data contract as the historical
// profile model to this invocation's id. It is a shape check only; catalog
// membership is the task layer's live-list decision, never inferred here.
func validBatchModel(model string) error {
	if model == "" || len(model) > 256 || strings.ContainsAny(model, "\x00\r\n") || strings.HasPrefix(model, "-") || strings.TrimSpace(model) != model {
		return ErrUnsupported
	}
	return nil
}
