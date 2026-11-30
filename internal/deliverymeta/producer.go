// Package deliverymeta defines non-secret producer handoff data. It owns no
// filesystem root, credential, task scheduler or persistent registry.
package deliverymeta

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

const (
	// MaxResultRefLength bounds the complete task-relative result reference.
	MaxResultRefLength = 240
	// MaxArtifacts bounds one declaration or closed page, not the total backlog.
	MaxArtifacts = 16
)

var (
	reservedName = regexp.MustCompile(`^(COM|LPT)[1-9]$`)
	resultName   = regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`)
	hex32        = regexp.MustCompile(`^[a-f0-9]{32}$`)
	hex64        = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

// Artifact selects one explicitly requested closed result, never a directory
// scan of task outputs, logs, configuration or arbitrary producer paths.
type Artifact struct {
	SourceRef string `json:"source_ref"`
	Mime      string `json:"mime"`
}

func (a Artifact) Valid() bool { return a.InvalidField() == "" }

// ValidResultFilename checks one result filename for the caller's length limit.
func ValidResultFilename(name string, maxLength int) bool {
	if len(name) > maxLength || !resultName.MatchString(name) || strings.HasSuffix(name, ".") {
		return false
	}
	stem, _, _ := strings.Cut(name, ".")
	stem = strings.ToUpper(stem)
	switch stem {
	case "CON", "PRN", "AUX", "NUL":
		return false
	}
	return !reservedName.MatchString(stem)
}

// ValidResultRef checks a slash-separated path relative to the task root.
func ValidResultRef(ref string) bool {
	if len(ref) > MaxResultRefLength {
		return false
	}
	segments := strings.Split(ref, "/")
	if len(segments) > 8 {
		return false
	}
	for _, segment := range segments {
		if !ValidResultFilename(segment, 64) {
			return false
		}
	}
	return true
}

// InvalidRef returns the first invalid field in a planned result reference.
func (a Artifact) InvalidRef() string {
	if !ValidResultRef(a.SourceRef) {
		return "source_ref"
	}
	kind, params, err := mime.ParseMediaType(a.Mime)
	if err != nil || len(params) != 0 || kind != a.Mime || len(a.Mime) > 255 {
		return "mime"
	}
	return ""
}

// InvalidField returns the JSON field name of the first invalid value.
func (a Artifact) InvalidField() string {
	if !ValidResultFilename(a.SourceRef, 64) {
		return "source_ref"
	}
	kind, params, err := mime.ParseMediaType(a.Mime)
	if err != nil || len(params) != 0 || kind != a.Mime || len(a.Mime) > 255 {
		return "mime"
	}
	return ""
}

// Task comes from the original durable operation/BatchProgress, not a new
// delivery attempt. Selectors are reauthorized by Server; this is not authority.
type Task struct {
	OperationID string `json:"operation_id"`
	BotID       string `json:"bot_id"`
	UserID      string `json:"user_id"`
	SessionID   string `json:"session_id"`
	TargetID    string `json:"target_id"`
	RunID       string `json:"run_id"`
	Attempt     string `json:"attempt"`
	Generation  string `json:"generation"`
	RootHash    string `json:"root_hash"`
}

func (t Task) Valid() bool {
	for _, id := range []string{t.OperationID, t.BotID, t.UserID, t.SessionID, t.TargetID} {
		u, err := uuid.Parse(id)
		if err != nil || u.String() != id {
			return false
		}
	}
	return t.RunID != "" && len(t.RunID) <= 256 && hex32.MatchString(t.Attempt) && hex32.MatchString(t.Generation) && hex64.MatchString(t.RootHash)
}

// RootHash checks that existing execution and producer configuration agree.
// It is a consistency check, never a lookup root or an authorization claim.
func RootHash(root string) string {
	normalized := strings.ToLower(strings.TrimRight(strings.ReplaceAll(root, "/", `\`), `\`))
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:])
}

type Plan struct {
	Version   int        `json:"version"`
	Task      Task       `json:"task"`
	Artifact  Artifact   `json:"artifact"`
	Artifacts []Artifact `json:"artifacts,omitempty"`
}

// ValidArtifacts rejects case aliases too: the intended host is Windows.
func ValidArtifacts(artifacts []Artifact) bool { return InvalidArtifactsField(artifacts) == "" }

// InvalidArtifactsField returns the JSON field path of the first invalid value.
func InvalidArtifactsField(artifacts []Artifact) string {
	if len(artifacts) < 1 || len(artifacts) > MaxArtifacts {
		return "artifacts"
	}
	seen := make(map[string]bool, len(artifacts))
	for i, a := range artifacts {
		name := strings.ToLower(a.SourceRef)
		field := a.InvalidField()
		if field == "" && seen[name] {
			field = "source_ref"
		}
		if field != "" {
			return fmt.Sprintf("artifacts[%d].%s", i, field)
		}
		seen[name] = true
	}
	return ""
}

func validResultArtifacts(artifacts []Artifact) bool {
	if len(artifacts) < 1 || len(artifacts) > MaxArtifacts {
		return false
	}
	seen := make(map[string]bool, len(artifacts))
	for _, artifact := range artifacts {
		ref := strings.ToLower(artifact.SourceRef)
		if artifact.InvalidRef() != "" || seen[ref] {
			return false
		}
		seen[ref] = true
	}
	return true
}

func (p Plan) Valid() bool {
	if !p.Task.Valid() {
		return false
	}
	switch p.Version {
	case 1:
		return p.Artifact.InvalidRef() == "" && len(p.Artifacts) == 0
	case 2:
		return p.Artifact == (Artifact{}) && validResultArtifacts(p.Artifacts)
	default:
		return false
	}
}

// FilePlans expands only declared metadata. Each closed record keeps the
// existing version 1 single-file format, with identity independent of list order.
func (p Plan) FilePlans() []Plan {
	if !p.Valid() {
		return nil
	}
	if p.Version == 1 {
		return []Plan{p}
	}
	plans := make([]Plan, 0, len(p.Artifacts))
	for _, artifact := range p.Artifacts {
		plans = append(plans, Plan{Version: 1, Task: p.Task, Artifact: artifact})
	}
	return plans
}

func (p Plan) DeliveryID() string {
	if p.Version != 1 {
		return ""
	}
	raw, _ := json.Marshal(struct{ Operation, Attempt, Generation, Source string }{p.Task.OperationID, p.Task.Attempt, p.Task.Generation, p.Artifact.SourceRef})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

type Closed struct {
	Plan
	Closed      bool   `json:"closed"`
	SHA256      string `json:"sha256"`
	SizeBytes   int64  `json:"size_bytes"`
	UploadToken string `json:"upload_token"`
}

func (c Closed) Valid() bool {
	return c.Version == 1 && c.Plan.Valid() && c.Closed && hex64.MatchString(c.SHA256) && c.SizeBytes > 0 && c.SizeBytes <= 1<<40 && ValidUploadToken(c.UploadToken)
}
