package computertask

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/felinics/memoh/internal/computertarget"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/toolcontext"
)

func (s *Service) WithRoundContext(lifecycle context.Context) {
	s.roundContext = lifecycle
}

func (s *Service) ResumeRounds(ctx context.Context, b toolcontext.ComputerBinding, r dbstore.ComputerOperationRecord, d Details) {
	for i := range d.Batch.Rounds {
		round := d.Batch.Rounds[i]
		if round.End == nil && (round.PromptState == "accepted" || round.PromptState == "unknown" || round.PromptState == "dispatching") {
			s.startRoundMonitor(ctx, b, r, round.Number)
		}
	}
}

func (s *Service) startRoundMonitor(ctx context.Context, b toolcontext.ComputerBinding, r dbstore.ComputerOperationRecord, number int) {
	if s.roundContext == nil {
		return
	}
	key := struct {
		operation string
		round     int
	}{r.ID, number}
	if _, watching := s.roundMonitors.LoadOrStore(key, struct{}{}); watching {
		return
	}
	work, stop := context.WithCancel(context.WithoutCancel(ctx))
	unhook := context.AfterFunc(s.roundContext, stop)
	go func() {
		defer s.roundMonitors.Delete(key)
		defer unhook()
		defer stop()
		s.monitorRound(work, b, r, number)
	}()
}

type PiRound struct {
	Number             int                              `json:"number"`
	TaskFile           string                           `json:"task_file"`
	StartedAt          time.Time                        `json:"started_at"`
	PromptState        string                           `json:"prompt_state"`
	IdleAt             time.Time                        `json:"idle_at,omitzero"`
	End                *PiRoundEnd                      `json:"end,omitempty"`
	Events             []PiRoundEvent                   `json:"events,omitempty"`
	LastProgress       string                           `json:"last_progress,omitempty"`
	ErrorLine          int                              `json:"error_line,omitempty"`
	WaitFailure        *computertarget.RoundWaitFailure `json:"wait_failure,omitempty"`
	Cleanup            string                           `json:"cleanup,omitempty"`
	Assertion          *PiAssertion                     `json:"assertion,omitempty"`
	ExpectedAssertions int                              `json:"expected_assertions,omitempty"`
	AcceptedAt         time.Time                        `json:"accepted_at,omitzero"`
}

type PiRoundView struct {
	Number         int       `json:"number"`
	StartedAt      time.Time `json:"started_at"`
	DurationMS     int64     `json:"duration_ms"`
	PromptState    string    `json:"prompt_state"`
	StopReason     string    `json:"stop_reason,omitempty"`
	Thinking       string    `json:"thinking,omitempty"`
	AssertionState string    `json:"assertion_state,omitempty"`
	Progress       string    `json:"progress,omitempty"`
	Cleanup        string    `json:"cleanup,omitempty"`
}

func (r PiRound) view() *PiRoundView {
	out := &PiRoundView{Number: r.Number, StartedAt: r.StartedAt, DurationMS: time.Since(r.StartedAt).Milliseconds(), PromptState: r.PromptState, Progress: r.LastProgress, Cleanup: r.Cleanup}
	if r.End != nil {
		out.StopReason, out.Thinking = r.End.StopReason, r.End.Thinking
	}
	if r.Assertion != nil {
		out.AssertionState = r.Assertion.State
	}
	return out
}

type PiRoundEnd struct {
	File       string `json:"file"`
	Line       int    `json:"line"`
	StopReason string `json:"stop_reason"`
	Thinking   string `json:"thinking,omitempty"`
	Size       int64  `json:"size,omitempty"`
	SHA256     string `json:"sha256,omitempty"`
}

type PiRoundEvent struct {
	ID    string    `json:"id"`
	Kind  string    `json:"kind"`
	At    time.Time `json:"at"`
	State string    `json:"state"`
	RunID string    `json:"run_id,omitempty"`
}

func (r *PiRound) event(operation string, kind string, at time.Time) {
	id := fmt.Sprintf("computer-round:v1:%s:%d:%s", operation, r.Number, kind)
	if kind == "idle" {
		id += ":" + at.UTC().Format(time.RFC3339Nano)
	}
	r.Events = append(r.Events, PiRoundEvent{ID: id, Kind: kind, At: at, State: "pending"})
}

func collectRoundEvidence(reader io.Reader, prompt string, signal computertarget.RoundSignal) (*PiRoundEnd, error) {
	input := bufio.NewReader(reader)
	digest := sha256.New()
	var size int64
	parents := map[string]bool{}
	active := false
	for line := 1; ; line++ {
		data, err := input.ReadBytes('\n')
		if err != nil {
			return nil, computertarget.ErrUnknown
		}
		size += int64(len(data))
		_, _ = digest.Write(data)
		var r struct {
			Type     string `json:"type"`
			ID       string `json:"id"`
			ParentID string `json:"parentId"`
			Message  struct {
				Role       string          `json:"role"`
				StopReason string          `json:"stopReason"`
				Thinking   string          `json:"thinkingLevel"`
				Content    json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(data, &r) != nil {
			return nil, computertarget.ErrUnknown
		}
		if r.Type == "message" && r.Message.Role == "user" {
			if active {
				return nil, computertarget.ErrUnknown
			}
			type contentPart struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			var content []contentPart
			_ = json.Unmarshal(r.Message.Content, &content)
			active = slices.ContainsFunc(content, func(c contentPart) bool { return c.Type == "text" && c.Text == prompt })
			if active && r.ID != "" {
				parents[r.ID] = true
			}
		} else if active && r.ID != "" && parents[r.ParentID] {
			parents[r.ID] = true
			if line == signal.Line && r.Type == "message" && r.Message.Role == "assistant" && r.Message.StopReason == signal.StopReason {
				return &PiRoundEnd{
					File: signal.File, Line: line, StopReason: r.Message.StopReason, Thinking: r.Message.Thinking,
					Size: size, SHA256: hex.EncodeToString(digest.Sum(nil)),
				}, nil
			}
		}
		if line >= signal.Line {
			return nil, computertarget.ErrUnknown
		}
	}
}

func readRoundEnd(ctx context.Context, files InputFileSystem, workDir string, progress computertarget.BatchProgress, taskFile string, signal computertarget.RoundSignal) (*PiRoundEnd, error) {
	if signal.Line < 1 || signal.StopReason == "" || path.Base(signal.File) != signal.File || strings.ContainsRune(signal.File, '\\') || !strings.HasSuffix(signal.File, "_"+progress.SessionNumber()+".jsonl") {
		return nil, computertarget.ErrUnknown
	}
	reader, err := files.ReadRaw(ctx, progress.SessionDirectory(workDir)+`\`+signal.File)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return collectRoundEvidence(reader, computertarget.TaskFilePrompt(taskFile), signal)
}

var piRetrying = regexp.MustCompile(`Retrying \([0-9]+/[0-9]+\) in `)

func (s *Service) monitorRound(ctx context.Context, b toolcontext.ComputerBinding, record dbstore.ComputerOperationRecord, number int) {
	var r dbstore.ComputerOperationRecord
	var d Details
	var round *PiRound
	saveWaitFailure := func(failure *computertarget.RoundWaitFailure) {
		round.WaitFailure = failure
		d.Phase = "pi_round_wait_failed"
		_, _ = s.saveRoundDetails(ctx, r, d)
	}
	stop := func(reason string) {
		saveWaitFailure(&computertarget.RoundWaitFailure{
			ExitCode: -1,
			Evidence: json.RawMessage(`{"reason":"` + reason + `"}`),
		})
	}
	loadRound := func() bool {
		var err error
		r, d, err = s.load(ctx, b, record.ID)
		if r.CancelRequested {
			return false
		}
		if err != nil || d.Batch == nil || number > len(d.Batch.Rounds) {
			r, d = record, Details{}
			if !r.CancelRequested && json.Unmarshal(r.Details, &d) == nil && d.Batch != nil && number <= len(d.Batch.Rounds) {
				round = &d.Batch.Rounds[number-1]
				if round.End == nil {
					stop("operation_unreadable")
				}
			}
			return false
		}
		round = &d.Batch.Rounds[number-1]
		return round.End == nil
	}
	for {
		if !loadRound() {
			return
		}
		if round.PromptState == "not_started" || round.PromptState == "reserved" {
			return
		}
		signal, err := s.relay.WaitRound(ctx, scope(b, r.TargetID), d.Batch.Progress, round.TaskFile, round.ErrorLine, !round.IdleAt.IsZero())
		if err != nil && signal.Failure == nil {
			stop("wait_unavailable")
			return
		}
		if !loadRound() {
			return
		}
		if signal.Failure != nil {
			saveWaitFailure(signal.Failure)
			return
		}
		notify := false
		switch signal.Event {
		case "idle":
			if !signal.PromptSeen {
				stop("prompt_not_delivered")
				_, _ = s.abandonRound(ctx, b, r.ID, "pi_prompt_not_delivered")
				return
			}
			if round.IdleAt.IsZero() {
				round.IdleAt = time.Now().UTC()
				round.event(r.ID, "idle", round.IdleAt)
				notify = true
			}
		case "round_end":
			target, err := s.relay.ResolveTarget(ctx, scope(b, r.TargetID))
			if err != nil {
				stop("target_unresolved")
				return
			}
			files, err := s.inputFiles(ctx, b, r.TargetID, target)
			if err != nil {
				stop("evidence_unreadable")
				return
			}
			end, err := readRoundEnd(ctx, files, target.WorkDir, d.Batch.Progress, round.TaskFile, signal)
			if err != nil {
				stop("evidence_unreadable")
				return
			}
			if end.StopReason == "error" {
				pane, err := s.relay.ReadRoundPane(ctx, scope(b, r.TargetID), d.Batch.Progress.AgentName())
				if err != nil {
					stop("evidence_unreadable")
					return
				}
				if piRetrying.MatchString(pane) {
					round.ErrorLine = end.Line
					break
				}
			}
			if d.Batch.DeliveryDirectory != "" && d.Batch.Progress.Producer != nil {
				d.Batch.DeliveryEvidence = make(map[string]computertarget.BatchFile)
				for _, plan := range d.Batch.Progress.Producer.FilePlans() {
					name := plan.Artifact.SourceRef
					evidence := computertarget.BatchFile{Name: name}
					if file, err := files.ReadRaw(ctx, d.Batch.DeliveryDirectory+`\`+path.Base(name)); err == nil {
						hash := sha256.New()
						size, readErr := io.Copy(hash, file)
						closeErr := file.Close()
						if readErr == nil && closeErr == nil {
							evidence.Size, evidence.Hash = size, hex.EncodeToString(hash.Sum(nil))
						}
					}
					d.Batch.DeliveryEvidence[plan.DeliveryID()] = evidence
				}
			}
			round.End = end
			round.PromptState = "accepted"
			round.event(r.ID, "end", time.Now().UTC())
			d.Phase = fmt.Sprintf("pi_round_%d_end", round.Number)
			notify = true
		default:
			stop("event_unsupported")
			return
		}
		if r, err = s.saveRoundDetails(ctx, r, d); err != nil {
			return
		}
		if notify {
			s.reportTerminalOutcome(ctx, r, d)
		}
		if round.End != nil {
			return
		}
	}
}
