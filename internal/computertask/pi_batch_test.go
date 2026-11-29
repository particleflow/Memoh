package computertask

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/media"
	"github.com/felinics/memoh/internal/storage/providers/localfs"
)

type batchAssets struct {
	mu   sync.Mutex
	data map[string][]byte
	fail bool
}

func (a *batchAssets) Ingest(_ context.Context, in media.IngestInput) (media.Asset, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fail {
		return media.Asset{}, errors.New("PRIVATE-storage-diagnostic")
	}
	b, err := io.ReadAll(in.Reader)
	if err != nil {
		return media.Asset{}, err
	}
	if len(b) == 0 {
		return media.Asset{}, errors.New("asset payload is empty")
	}
	h := sha256.Sum256(b)
	id := hex.EncodeToString(h[:])
	a.data[id] = b
	return media.Asset{ContentHash: id}, nil
}

func (a *batchAssets) Open(_ context.Context, _, hash string) (io.ReadCloser, media.Asset, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	b, ok := a.data[hash]
	if !ok {
		return nil, media.Asset{}, errors.New("PRIVATE-storage-diagnostic")
	}
	return io.NopCloser(bytes.NewReader(b)), media.Asset{ContentHash: hash}, nil
}

// This fixture is a standard MCP tool -> service -> direct native port test.
// Pi/Herdr are synthetic: it is not a vendor binary or Windows acceptance.
type batchTransport struct {
	t                                                *testing.T
	store                                            *fixtureStore
	runs, reads                                      int
	producerWakes                                    int
	producerScripts                                  []string
	calls                                            []string
	progress                                         computertarget.BatchProgress
	receipt                                          computertarget.BatchReceipt
	stdout, stderr                                   []byte
	control                                          string
	missing, hiddenFrame, corrupt, changedPane, lost bool
	reason                                           string
	exit                                             int
	onPage                                           func()
	readSchema                                       *jsonschema.Resolved
	columns, delay, remaining, maxLines, oversized   int
	pending                                          string
	framePrefix, frameSuffix                         string
	rejectRead                                       bool
	pageOffsets                                      []int
	completion                                       []byte
	logReads                                         int
	lastScript                                       string
}

func (f *batchTransport) seedLegacyBatch(t *testing.T, id string) BatchDetails {
	t.Helper()
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	r := f.store.records[id]
	var d Details
	if err := json.Unmarshal(r.Details, &d); err != nil {
		t.Fatal(err)
	}
	// The historical one-shot operation ran on job, with control as its reader.
	d.Batch.Rounds = nil
	p := &d.Batch.Progress
	p.PaneID, p.ControlPane = p.ControlPane, p.PaneID
	p.TerminalID, p.ControlTerminal = p.ControlTerminal, p.TerminalID
	f.progress = *p
	f.recordBatchExit(*p)
	r.Details, _ = json.Marshal(d)
	f.store.records[id] = r
	return *d.Batch
}

// seedLegacySummary models a summary saved by the previous version. The receipt
// and diagnostic progress remain unread so tests exercise the retained reader.
func (f *batchTransport) seedLegacySummary(t *testing.T, id string) {
	t.Helper()
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	r := f.store.records[id]
	var d Details
	if err := json.Unmarshal(r.Details, &d); err != nil {
		t.Fatal(err)
	}
	d.Batch.Result = &computertarget.PiJSONResult{Outcome: "succeeded", StopReason: "stop", Records: 8}
	r.Details, _ = json.Marshal(d)
	f.store.records[id] = r
}

func persistLegacyBatchResult(t *testing.T, store *fixtureStore, id string) {
	t.Helper()
	legacy := batchTransport{store: store, reason: "stop"}
	batch := legacy.seedLegacyBatch(t, id)
	legacy.projectCompletion()
	batch.Receipt = &legacy.receipt
	batch.Result = &computertarget.PiJSONResult{Outcome: "succeeded", StopReason: "stop", Output: "42 中文 ✓", Records: 8}
	if err := computertarget.ValidateBatchCompletionResult(*batch.Result, batch.Progress, legacy.receipt); err != nil {
		t.Fatal(err)
	}
	r := store.records[id]
	var d Details
	if err := json.Unmarshal(r.Details, &d); err != nil {
		t.Fatal(err)
	}
	d.Batch = &batch
	r.State = "completed"
	var err error
	r.Details, err = json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	store.records[id] = r
}

func (f *batchTransport) recordBatchExit(p computertarget.BatchProgress) {
	f.stdout = syntheticPiStream(p.PiSessionID, f.reason)
	// More than one page and the old 64KiB relay limit, never in one call.
	f.stderr = []byte(strings.Repeat("diagnostic 中文\n", 6000))
	f.receipt = computertarget.BatchReceipt{Version: 1, Attempt: p.Attempt, Generation: p.Generation, RequestHash: p.RequestHash, PiSessionID: p.PiSessionID, WorkspaceID: p.WorkspaceID, PaneID: p.PaneID, TerminalID: p.TerminalID, Exited: true, Started: true, ExitCode: f.exit, Stdout: batchFile("stdout.jsonl", f.stdout), Stderr: batchFile("stderr.txt", f.stderr)}

}

func (f *batchTransport) projectCompletion() {
	if f.progress.CompletionVersion == 0 || !f.receipt.Started {
		f.receipt.Completion = nil
		return
	}
	parsed := computertarget.PiJSONResult{Outcome: "succeeded", StopReason: f.reason, Output: "42 中文 ✓", Records: 8}
	switch {
	case f.receipt.Stdout.Size > 64<<20:
		parsed = computertarget.PiJSONResult{Outcome: "output_limit"}
	case len(f.stdout) == 0:
		parsed = computertarget.PiJSONResult{Outcome: "invalid_protocol"}
	case f.reason == "aborted":
		parsed.Outcome = "aborted"
	case f.receipt.ExitCode != 0 || f.reason == "error":
		parsed.Outcome = "failed"
	}
	if _, output, ok := bytes.Cut(f.stdout, []byte(`"text":"PRIVATE_OUTPUT`)); ok {
		text, _, _ := bytes.Cut(output, []byte(`"`))
		parsed.Output = "PRIVATE_OUTPUT" + string(text)
	}
	p := f.progress
	f.completion, _ = json.Marshal(map[string]any{
		"version": 1, "attempt": p.Attempt, "generation": p.Generation, "request_hash": p.RequestHash,
		"pi_session_id": p.PiSessionID, "workspace_id": p.WorkspaceID, "pane_id": p.PaneID, "terminal_id": p.TerminalID,
		"stdout": f.receipt.Stdout, "result": parsed,
	})
	meta := batchFile("result.json", f.completion)
	f.receipt.Completion = &meta
}

func syntheticPiStream(session, reason string) []byte {
	var out bytes.Buffer
	for _, event := range []any{
		map[string]any{"type": "session", "version": 3, "id": session},
		map[string]string{"type": "agent_start"},
		map[string]string{"type": "turn_start"},
		map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant"}},
		map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "provider": "synthetic", "model": "synthetic-model", "stopReason": reason, "content": []any{map[string]string{"type": "text", "text": "42 中文 ✓"}}}},
		map[string]string{"type": "turn_end"},
		map[string]any{"type": "agent_end", "willRetry": false},
		map[string]any{"type": "agent_settled", "aborted": false},
	} {
		raw, _ := json.Marshal(event)
		out.Write(raw)
		out.WriteByte('\n')
	}
	return out.Bytes()
}

func batchFile(name string, raw []byte) computertarget.BatchFile {
	h := sha256.Sum256(raw)
	return computertarget.BatchFile{Name: name, Hash: hex.EncodeToString(h[:]), Size: int64(len(raw))}
}

func adaptNativePaneRead(target computertarget.Target, params map[string]any) (map[string]any, error) {
	if target.NativeRuntimeID == "" {
		return params, nil
	}
	if params["format"] != "ansi" {
		return nil, errors.New("native pane.read requires format=ansi")
	}
	adapted := make(map[string]any, len(params)-1)
	for key, value := range params {
		if key != "format" {
			adapted[key] = value
		}
	}
	return adapted, nil
}

func TestNativeBatchSnapshotRequiresANSI(t *testing.T) {
	target := computertarget.Target{NativeRuntimeID: "native"}
	for _, params := range []map[string]any{{}, {"format": "plain"}} {
		if _, err := adaptNativePaneRead(target, params); err == nil {
			t.Fatal("accepted missing or non-ANSI format")
		}
	}
	params := map[string]any{"format": "ansi", "source": "recent-unwrapped"}
	adapted, err := adaptNativePaneRead(target, params)
	if err != nil || adapted["source"] != "recent-unwrapped" || params["format"] != "ansi" {
		t.Fatalf("invalid native adaptation: %v %v", adapted, err)
	}
	if _, ok := adapted["format"]; ok {
		t.Fatal("legacy simulator received native-only format")
	}
}

func (f *batchTransport) call(_ context.Context, scope computertarget.Scope, target computertarget.Target, method string, params map[string]any) (computertarget.Receipt, error) {
	f.t.Helper()
	mount := f.store.mounts[scope.TargetID]
	if scope.BotID != mount.BotID || target.NativeRuntimeID != mount.RuntimeID || target.InstanceID != fixtureTarget(mount).InstanceID {
		f.t.Fatal("wrong native Runtime mapping")
	}

	params = fixtureParams(params)
	f.calls = append(f.calls, method)
	f.projectCompletion()
	body := map[string]any{}
	switch method {
	case "status.server":
		return envelope(map[string]any{"running": true, "status": "running", "session": target.Session}), nil
	case "pane.wait-output":
		body = map[string]any{"type": "output_matched"}
	case "agent.start":
		body = map[string]any{"agent": map[string]any{"name": params["name"], "pane_id": params["paneId"], "interactive_ready": true}}
	case "agent.prompt":
		f.runs++
		if f.lost {
			return computertarget.Receipt{}, computertarget.ErrUnknown
		}
		body = map[string]any{"type": "agent_prompted"}
	case "agent.read":
		return envelope(map[string]any{"output": "synthetic pane", "session": target.Session}), nil
	case "workspace.create":
		body = map[string]any{"workspace": map[string]any{"workspace_id": "w-test", "label": params["label"]}, "root_pane": map[string]string{"pane_id": "control", "terminal_id": "control-terminal", "workspace_id": "w-test"}}
	case "tab.create":
		body = map[string]any{"root_pane": map[string]string{"pane_id": "job", "terminal_id": "job-terminal", "workspace_id": "w-test"}}
	case "pi.round.enqueue-result":
		script, _ := params["script"].(string)
		if !strings.HasPrefix(script, "exec >/dev/null 2>&1\n") || !strings.Contains(script, ` | base64 -d | "$p" -action enqueue-result`) || !strings.Contains(script, "HERDR_PLUGIN_STATE_DIR=") {
			f.t.Fatal("native producer registration lost its fixed execution-stream script")
		}
		f.producerWakes++
		f.producerScripts = append(f.producerScripts, script)
		return envelope(map[string]any{}), nil
	case "pane.run":
		command, _ := params["command"].(string)
		match := regexp.MustCompile(`printf %s ([A-Za-z0-9+/=]+) \| base64`).FindStringSubmatch(command)
		packed := false
		if len(match) != 2 {
			match = regexp.MustCompile(`FromBase64String\('([A-Za-z0-9+/=]+)'\)`).FindStringSubmatch(command)
			packed = true
		}
		if len(match) != 2 {
			f.t.Fatal("missing fixed Bash launch")
		}
		raw, _ := base64.StdEncoding.DecodeString(match[1])
		if packed {
			reader, err := gzip.NewReader(bytes.NewReader(raw))
			if err != nil {
				f.t.Fatal(err)
			}
			raw, err = io.ReadAll(reader)
			if err != nil {
				f.t.Fatal(err)
			}
			_ = reader.Close()
		}
		script := string(raw)
		f.lastScript = script
		switch params["paneId"] {
		case "job":
			f.runs++
			f.store.mu.Lock()
			for _, r := range f.store.records {
				var d Details
				_ = json.Unmarshal(r.Details, &d)
				if d.Batch != nil && d.Batch.Progress.Phase == "batch_submitting" {
					f.progress = d.Batch.Progress
				}
			}
			f.store.mu.Unlock()
			p := f.progress
			if p.Attempt == "" || !strings.Contains(script, "pi --mode json") || !strings.Contains(script, p.Attempt) || !strings.Contains(script, p.PiSessionID) {
				f.t.Fatal("dispatch preceded durable identity or wrong CLI")
			}
			f.recordBatchExit(p)
			if f.lost {
				return computertarget.Receipt{}, computertarget.ErrUnknown
			}
		case "control":
			f.reads++
			if strings.Contains(script, "pi --mode") {
				f.t.Fatal("Pi on control pane")
			}
			m := regexp.MustCompile(`MEMOH_FILE_([a-f0-9]{32}):`).FindStringSubmatch(script)
			page := regexp.MustCompile(`skip=(\d+) count=(\d+)`).FindStringSubmatch(script)
			if len(m) != 2 || len(page) != 3 {
				f.t.Fatal("not bounded fixed file read")
			}
			offset, _ := strconv.Atoi(page[1])
			count, _ := strconv.Atoi(page[2])
			f.pageOffsets = append(f.pageOffsets, offset)
			data := f.stdout
			if strings.Contains(script, "/stderr.txt\"") {
				data = f.stderr
			}
			if strings.Contains(script, "/stdout.jsonl\"") || strings.Contains(script, "/stderr.txt\"") {
				f.logReads++
			}
			if strings.Contains(script, "/result.json\"") {
				data = f.completion
			}
			if strings.Contains(script, "/receipt.json\"") {
				data, _ = json.Marshal(f.receipt)
				if f.missing {
					data = nil
				}
			}
			limit := computertarget.BatchPageBytes
			if strings.Contains(script, "/receipt.json\"") {
				limit = 4096 // Separate complete-receipt budget, not data-page size.
			}
			if count > limit || offset > len(data) {
				f.t.Fatal("page exceeds bounds")
			}
			data = append([]byte(nil), data[offset:min(offset+count, len(data))]...)
			if f.corrupt && len(data) > 0 {
				data[0] ^= 1
			}
			f.control += "\r\nPS C:\\Synthetic> " + command + "\r\n"
			f.pending = "\r\n" + f.framePrefix + "MEMOH_FILE_" + m[1] + ":" + base64.StdEncoding.EncodeToString(data) + ":END_FILE_" + m[1] + f.frameSuffix + "\r\nPS C:\\Synthetic>\r\n"
			f.remaining = f.delay
			if f.onPage != nil {
				f.onPage()
			}
		default:
			f.t.Fatal("query or dispatch on an unowned pane")
		}
	case "pane.get":
		terminal := "control-terminal"
		if f.changedPane {
			terminal = "reused-terminal"
		}
		body = map[string]any{"type": "pane_info", "pane": map[string]string{"pane_id": "control", "terminal_id": terminal, "workspace_id": f.progress.WorkspaceID}}
	case "pane.read":
		var err error
		params, err = adaptNativePaneRead(target, params)
		if err != nil {
			f.t.Error(err)
			return computertarget.Receipt{}, err
		}
		if err := f.readSchema.Validate(params); err != nil {
			f.t.Errorf("pane.read v0.2.0 schema rejected params: %v", err)
			return computertarget.Receipt{}, err
		}
		if strings.HasPrefix(params["paneId"].(string), "-") {
			return computertarget.Receipt{}, errors.New("vendor pane ID refinement rejected leading dash")
		}
		lines := int(params["lines"].(float64))
		f.maxLines = max(f.maxLines, lines)
		if f.rejectRead {
			return batchReadError("not_started", "invalid_params"), nil
		}
		if params["paneId"] == "control" && f.pending != "" {
			if f.remaining > 0 {
				if lines > 8 {
					f.t.Error("expanded into unrelated history before current response arrived")
				}
				f.remaining--
			} else {
				f.control += f.pending
				f.pending = ""
			}
		}
		text := f.control
		if params["paneId"] == f.progress.PaneID {
			text = "prompt without receipt"
			if !f.missing && !f.hiddenFrame {
				raw, _ := json.Marshal(f.receipt)
				text = "echo is not a receipt\r\nMEMOH_BATCH_" + f.progress.Generation + ":" + base64.StdEncoding.EncodeToString(raw) + ":END_BATCH_" + f.progress.Generation + "\r\n"
			}
		}
		// Accumulated history, command echo, delayed current frame and prompt
		// all consume rendered rows before recent-unwrapped joins them.
		if params["paneId"] == "control" {
			text = renderedTail(text, f.columns, lines)
		}
		bounded, _ := json.Marshal(map[string]any{"execution": "accepted", "result": map[string]any{"session": "synthetic", "output": text}})
		if len(bounded) >= 64*1024-2048 {
			f.oversized++
			return batchReadError("accepted", "result_too_large"), nil
		}
		return envelope(map[string]any{"session": "synthetic", "output": text}), nil
	default:
		f.t.Fatalf("unexpected native operation: %s", method)
	}
	return envelope(map[string]any{"session": "synthetic", "result": body}), nil
}

func batchReadError(execution, code string) computertarget.Receipt {
	body, _ := json.Marshal(map[string]any{"execution": execution, "error": map[string]string{"code": code}})
	var receipt computertarget.Receipt
	_ = json.Unmarshal(body, &receipt)
	return receipt
}

func renderedTail(text string, columns, limit int) string {
	rows := []string{}
	for _, line := range strings.SplitAfter(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		for len(line) > columns {
			rows = append(rows, line[:columns])
			line = line[columns:]
		}
		if line != "" {
			rows = append(rows, line)
		}
	}
	return strings.Join(rows[max(0, len(rows)-limit):], "")
}

func setupBatch(t *testing.T) (*Source, *fixtureStore, *batchTransport, *batchAssets) {
	t.Helper()
	source, store, _ := setup(t)
	r := store.mounts["pc-a"]
	target := fixtureTarget(r)
	target.Producer = computertarget.ProducerLocator{ProgramPath: `C:\Synthetic\producer.exe`, ConfigDir: `C:\Synthetic\producer-config`, StateDir: `C:\Synthetic\producer-state`}
	target.Agent = computertarget.AgentProfile{Provider: "synthetic", Model: "synthetic-model", ConfigDir: `C:\Synthetic\Pi`, ExecutionMode: "pi-json-v1"}
	r.RuntimeProviderConfig = fixtureConfig(target)
	store.mounts["pc-a"] = r
	raw, err := os.ReadFile("testdata/pane-read-v0.2.0.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	f := &batchTransport{t: t, store: store, reason: "stop", readSchema: resolved, columns: 80}
	a := &batchAssets{data: map[string][]byte{}}
	source.service.relay = newFixtureRelay(store, permissionChecker{}, f.call)
	source.service.assets = a
	return source, store, f, a
}

func batchResultUntilReady(t *testing.T, c *sdkmcp.ClientSession, id string) Result {
	t.Helper()
	for range 10 {
		r := parseResult(t, invoke(t, c, "computer_task_result", map[string]any{"operation_id": id}, false))
		if r.PiResult != nil {
			return r
		}
	}
	t.Fatal("bounded observations did not finish stored byte offsets")
	return Result{}
}

func batchLogsUntilReady(t *testing.T, c *sdkmcp.ClientSession, id string) Result {
	t.Helper()
	for range 10 {
		r := parseResult(t, invoke(t, c, "computer_task_logs", map[string]any{"operation_id": id}, false))
		if r.DiagnosticsState == "ready" {
			return r
		}
	}
	t.Fatal("bounded diagnostic collection did not finish")
	return Result{}
}

func TestNativeBatchColoredFramesAndOtherControls(t *testing.T) {
	source, store, f, _ := setupBatch(t)
	f.hiddenFrame = true
	f.framePrefix, f.frameSuffix = "\x1b[32m", "\x1b[0m"
	c := standardClient(t, source, "pc-a", false)
	r := parseResult(t, invoke(t, c, "computer_task_submit", map[string]any{"kind": "herdr_pi_task", "model": "synthetic-model", "task": "compute 42"}, false))
	f.seedLegacyBatch(t, r.ID)
	f.seedLegacySummary(t, r.ID)
	got := parseResult(t, invoke(t, c, "computer_task_result", map[string]any{"operation_id": r.ID}, false))
	if got.State != "completed" || !got.ProcessStopped {
		t.Fatalf("colored result: %+v", got)
	}
	f.framePrefix, f.frameSuffix = "\x1b[2J", ""
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	var d Details
	if err := json.Unmarshal(store.records[r.ID].Details, &d); err != nil || d.Batch == nil || d.Batch.Receipt == nil {
		t.Fatalf("saved batch: %+v %v", d.Batch, err)
	}
	beforeReads := f.reads
	data, err := source.service.relay.ReadBatchPage(ctx, computertarget.Scope{BotID: "bot-a", UserID: "user-a", TargetID: "pc-a"}, d.Batch.Progress, *d.Batch.Receipt, d.Batch.Receipt.Stdout, 0)
	if !errors.Is(err, computertarget.ErrUnknown) || len(data) != 0 || f.runs != 1 || f.reads != beforeReads+1 {
		t.Fatalf("control-bearing frame accepted: bytes=%d err=%v runs=%d reads=%d before=%d", len(data), err, f.runs, f.reads, beforeReads)
	}
}

func TestStandardMCPPiBatchCompletesWithReadyHashedResults(t *testing.T) {
	source, _, f, a := setupBatch(t)
	f.hiddenFrame = true // Recover the durable receipt after terminal eviction.
	c := standardClient(t, source, "pc-a", false)
	listing := invoke(t, c, "computer_targets", map[string]any{}, false)
	if !strings.Contains(string(listing), "pi-json-v1") || strings.Contains(string(listing), "pc-b") {
		t.Fatal("wrong inventory scope/protocol")
	}
	for _, target := range []string{"pc-b", "native"} {
		invoke(t, c, "computer_task_submit", map[string]any{"target_id": target, "kind": "herdr_pi_task", "model": "synthetic-model", "task": "compute 42"}, true)
	}
	if len(f.calls) != 0 {
		t.Fatal("denial dispatched")
	}
	args := map[string]any{"kind": "herdr_pi_task", "model": "synthetic-model", "task": "compute 42"}
	r := parseResult(t, invoke(t, c, "computer_task_submit", args, false))
	f.seedLegacyBatch(t, r.ID)
	if r.State != "submitted" || r.ProcessStopped || r.PiResult != nil || f.runs != 1 {
		t.Fatalf("submission=%+v", r)
	}
	if f.progress.LayoutVersion != computertarget.BatchLayoutVersion {
		t.Fatal("new operation did not persist its layout before dispatch")
	}
	f.seedLegacySummary(t, r.ID)
	got := parseResult(t, invoke(t, c, "computer_task_result", map[string]any{"operation_id": r.ID}, false))
	if got.State != "completed" || !got.ProcessStopped || got.ExitCode == nil || *got.ExitCode != 0 {
		t.Fatalf("result=%+v", got)
	}
	if got.StdoutHash != "" || got.StderrHash != "" || f.logReads != 0 || len(a.data) != 0 || got.DiagnosticsState != "not_collected" {
		t.Fatal("small completion depended on diagnostic log transfer")
	}
	got = batchLogsUntilReady(t, c, r.ID)
	if got.StdoutHash != f.receipt.Stdout.Hash || got.StderrHash != f.receipt.Stderr.Hash {
		t.Fatal("missing paged ready refs")
	}
	if !bytes.Equal(a.data[got.StderrHash], f.stderr) {
		t.Fatal("large result lost")
	}
	before := len(f.calls)
	for _, tool := range []string{"computer_task_get", "computer_task_result", "computer_task_artifact"} {
		invoke(t, c, tool, map[string]any{"operation_id": r.ID}, false)
	}
	again := parseResult(t, invoke(t, c, "computer_task_submit", args, false))
	if again.ID != r.ID || len(f.calls) != before {
		t.Fatal("completed task or results re-dispatched")
	}
}

func TestStandardMCPPiBatchUnknownDoesNotRetryAndCancellationStaysHonest(t *testing.T) {
	source, store, f, _ := setupBatch(t)
	f.lost = true
	f.missing = true
	var workspaceLabel string
	var closeRequested bool
	source.service.relay = newFixtureRelay(store, permissionChecker{}, func(ctx context.Context, scope computertarget.Scope, target computertarget.Target, method string, params map[string]any) (computertarget.Receipt, error) {
		var body map[string]any
		switch method {
		case "workspace.create":
			workspaceLabel, _ = params["label"].(string)
			return f.call(ctx, scope, target, method, params)
		case "workspace.list":
			rows := []map[string]string{}
			if workspaceLabel != "" && (!closeRequested || f.missing) {
				rows = append(rows, map[string]string{"workspace_id": "w-test", "label": workspaceLabel})
			}
			body = map[string]any{"workspaces": rows}
		case "agent.list":
			body = map[string]any{"agents": []any{}}
		case "workspace.close":
			if params["workspaceId"] != "w-test" {
				return computertarget.Receipt{}, computertarget.ErrTargetChanged
			}
			closeRequested = true
			body = map[string]any{"type": "workspace_closed"}
		default:
			return f.call(ctx, scope, target, method, params)
		}
		f.calls = append(f.calls, method)
		return envelope(map[string]any{"session": target.Session, "result": body}), nil
	})
	c := standardClient(t, source, "pc-a", false)
	// Bound the MCP call that previously waited for a response that never came.
	cancelTask := func(id string) Result {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		response, err := c.CallTool(ctx, &sdkmcp.CallToolParams{Name: "computer_task_cancel", Arguments: map[string]any{"operation_id": id}})
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatal("computer_task_cancel did not return within 30s")
		}
		if err != nil {
			t.Fatal(err)
		}
		if response.IsError {
			t.Fatalf("computer_task_cancel error=%v content=%v", response.IsError, response.Content)
		}
		raw, _ := json.Marshal(response.StructuredContent)
		return parseResult(t, raw)
	}
	r := parseResult(t, invoke(t, c, "computer_task_submit", map[string]any{"kind": "herdr_pi_task", "model": "synthetic-model", "task": "compute 42"}, true))
	if r.State != "unknown" || f.runs != 1 {
		t.Fatal("lost submission not retained")
	}
	for i := 0; i < 2; i++ {
		blocked := parseResult(t, invoke(t, c, "computer_task_submit", map[string]any{"kind": "herdr_pi_task", "model": "synthetic-model", "task": fmt.Sprintf("other %d", i)}, true))
		if blocked.BlockedByOperation != r.ID {
			t.Fatal("unknown task not fenced")
		}
	}
	cancel := cancelTask(r.ID)
	if !cancel.CancelRequested || cancel.ProcessStopped {
		t.Fatal("pretended cancellation")
	}
	got := parseResult(t, invoke(t, c, "computer_task_result", map[string]any{"operation_id": r.ID}, false))
	if got.PiResult != nil || got.ProcessStopped || got.State != "unknown" {
		t.Fatal("missing receipt completed")
	}
	f.missing = false
	got = parseResult(t, invoke(t, c, "computer_task_result", map[string]any{"operation_id": r.ID}, false))
	if !got.CancelRequested || !got.ProcessStopped || f.runs != 1 {
		t.Fatal("late exit rewrote cancellation intent or resubmitted")
	}
	store.revoked = true
	before := len(f.calls)
	for _, tool := range []string{"computer_task_get", "computer_task_result", "computer_task_artifact", "computer_task_cancel", "computer_task_logs"} {
		invoke(t, c, tool, map[string]any{"operation_id": r.ID}, tool != "computer_task_get")
	}
	if before != len(f.calls) {
		t.Fatal("revoked observation reached relay")
	}
}

func TestStandardMCPPiBatchFailureBoundaries(t *testing.T) {
	for _, mode := range []string{"output_limit", "bad_hash", "reused_control", "wrong_receipt", "revoked_mid_read"} {
		t.Run(mode, func(t *testing.T) {
			source, store, f, _ := setupBatch(t)
			c := standardClient(t, source, "pc-a", false)
			r := parseResult(t, invoke(t, c, "computer_task_submit", map[string]any{"kind": "herdr_pi_task", "model": "synthetic-model", "task": "compute 42"}, false))
			f.seedLegacyBatch(t, r.ID)
			switch mode {
			case "output_limit":
				f.receipt.Stdout.Size = 65 << 20
			case "bad_hash":
				f.corrupt = true
			case "reused_control":
				f.changedPane = true
			case "wrong_receipt":
				f.receipt.RequestHash = strings.Repeat("0", 64)
			case "revoked_mid_read":
				f.onPage = func() { store.revoked = true }
			}
			wantError := mode != "output_limit"
			raw := invoke(t, c, "computer_task_result", map[string]any{"operation_id": r.ID}, wantError)
			if strings.Contains(string(raw), "PRIVATE-") {
				t.Fatal("private cause leaked")
			}
			if !wantError {
				got := parseResult(t, raw)
				if got.PiResult == nil || got.PiResult.Outcome != "output_limit" || !got.ProcessStopped {
					t.Fatalf("failed invocation=%+v", got)
				}
				if f.logReads != 0 || got.StdoutHash != "" || got.StderrHash != "" {
					t.Fatal("oversized output imported")
				}
			} else {
				store.mu.Lock()
				persisted := store.records[r.ID]
				store.mu.Unlock()
				var d Details
				_ = json.Unmarshal(persisted.Details, &d)
				if d.Batch.Result != nil {
					t.Fatal("failure published Pi success")
				}
				if mode == "wrong_receipt" && persisted.State == "completed" {
					t.Fatal("unrelated receipt released slot")
				}
			}
			if f.runs != 1 {
				t.Fatal("automatic Pi retry")
			}
		})
	}
}

func TestStandardMCPPiBatchRejectsOversizeBeforeClaim(t *testing.T) {
	source, store, f, _ := setupBatch(t)
	c := standardClient(t, source, "pc-a", false)
	invoke(t, c, "computer_task_submit", map[string]any{"kind": "herdr_pi_task", "model": "synthetic-model", "task": strings.Repeat("x", 32001)}, true)
	if len(store.records) != 0 || len(f.calls) != 0 {
		t.Fatal("oversized launch reserved or dispatched")
	}
}

func TestStandardMCPPiBatchEmptyOutputsDoNotInventMediaRefs(t *testing.T) {
	for _, mode := range []string{"stderr", "stdout", "not_started"} {
		t.Run(mode, func(t *testing.T) {
			source, _, f, _ := setupBatch(t)
			// Exercise the actual media spool/hash/persistence contract, not
			// a permissive fake that accidentally accepts zero-byte assets.
			assets := media.NewService(nil, localfs.NewOriginals(t.TempDir()))
			assets.SetRequirePersistence(true)
			if _, err := assets.Ingest(t.Context(), media.IngestInput{BotID: "bot-a", Reader: strings.NewReader("")}); err == nil {
				t.Fatal("media empty-payload contract changed")
			}
			source.service.assets = assets
			c := standardClient(t, source, "pc-a", false)
			r := parseResult(t, invoke(t, c, "computer_task_submit", map[string]any{"kind": "herdr_pi_task", "model": "synthetic-model", "task": "compute 42"}, false))
			f.seedLegacyBatch(t, r.ID)
			if mode != "stdout" {
				f.stderr = nil
				f.receipt.Stderr = batchFile("stderr.txt", nil)
			}
			if mode != "stderr" {
				f.stdout = nil
				f.receipt.Stdout = batchFile("stdout.jsonl", nil)
			}
			if mode == "not_started" {
				f.receipt.Started = false
				f.receipt.ExitCode = 125
			}
			f.seedLegacySummary(t, r.ID)
			parseResult(t, invoke(t, c, "computer_task_result", map[string]any{"operation_id": r.ID}, false))
			if f.logReads != 0 {
				t.Fatal("empty-output result fetched logs")
			}
			got := batchLogsUntilReady(t, c, r.ID)
			if !got.ProcessStopped {
				t.Fatalf("empty output=%+v", got)
			}
			if mode != "stdout" && (!got.StderrEmpty || got.StderrHash != "") {
				t.Fatal("empty stderr claimed a media ref")
			}
			if mode != "stderr" && (!got.StdoutEmpty || got.StdoutHash != "") {
				t.Fatal("empty stdout claimed a media ref")
			}
		})
	}
}

func TestStandardMCPPiBatchDelayedFramesWithinVendorLimits(t *testing.T) {
	for _, columns := range []int{16, 43, 44, 80, 240, 16384} {
		t.Run(strconv.Itoa(columns), func(t *testing.T) {
			source, _, f, _ := setupBatch(t)
			f.columns, f.delay, f.hiddenFrame = columns, 2, true
			// Old 16 KiB pages and command echoes remain in the same pane.
			// At very wide widths even eight legal rendered rows can exceed
			// the connector's actual 64 KiB minus envelope allowance.
			f.control = strings.Repeat("old-frame:"+strings.Repeat("x", 21848)+":old-end\r\n", 8)
			if columns == 16384 {
				f.control += strings.Repeat("historical decoration ", 20000) + "\r\n"
			}
			c := standardClient(t, source, "pc-a", false)
			r := parseResult(t, invoke(t, c, "computer_task_submit", map[string]any{"kind": "herdr_pi_task", "model": "synthetic-model", "task": "compute 42"}, false))
			f.seedLegacyBatch(t, r.ID)
			f.stderr = []byte(strings.Repeat("z", 6000))
			f.receipt.Stderr = batchFile("stderr.txt", f.stderr)
			f.seedLegacySummary(t, r.ID)
			got := parseResult(t, invoke(t, c, "computer_task_result", map[string]any{"operation_id": r.ID}, false))
			if got.StderrHash != "" || f.logReads != 0 || f.reads != 1 {
				t.Fatal("cached summary required more than the receipt read")
			}
			got = batchLogsUntilReady(t, c, r.ID)
			if got.StderrHash != f.receipt.Stderr.Hash || f.maxLines > 500 || f.runs != 1 || f.reads != 5 {
				t.Fatalf("result or single read dispatch contract: result=%+v runs=%d reads=%d lines=%d", got, f.runs, f.reads, f.maxLines)
			}
			if columns == 16384 && f.oversized == 0 {
				t.Fatal("fixture did not exercise actual oversized history rejection")
			}
		})
	}
}

func TestPaneReadV020SchemaBounds(t *testing.T) {
	_, _, f, _ := setupBatch(t)
	for _, n := range []int{1, 8, 256, 500} {
		if err := f.readSchema.Validate(map[string]any{"session": "synthetic", "paneId": "control", "lines": n, "source": "recent-unwrapped"}); err != nil {
			t.Fatalf("vendor valid lines %d: %v", n, err)
		}
	}
	for _, n := range []int{0, 501, 512, 1000} {
		if err := f.readSchema.Validate(map[string]any{"session": "synthetic", "paneId": "control", "lines": n}); err == nil {
			t.Fatalf("vendor invalid lines %d accepted", n)
		}
	}
	if err := f.readSchema.Validate(map[string]any{"session": "synthetic", "paneId": "control", "lines": 500, "raw": true}); err == nil {
		t.Fatal("invented pane.read parameter accepted")
	}
}

func TestStandardMCPPiBatchReadRejectionPreservesSubmittedOperation(t *testing.T) {
	source, store, f, _ := setupBatch(t)
	c := standardClient(t, source, "pc-a", false)
	r := parseResult(t, invoke(t, c, "computer_task_submit", map[string]any{"kind": "herdr_pi_task", "model": "synthetic-model", "task": "compute 42"}, false))
	f.seedLegacyBatch(t, r.ID)
	f.rejectRead = true
	raw := invoke(t, c, "computer_task_result", map[string]any{"operation_id": r.ID}, true)
	got := parseResult(t, raw)
	if got.ID != r.ID || got.State != "submitted" || got.ProcessStopped || got.PiResult != nil || strings.Contains(string(raw), "not_started") || strings.Contains(string(raw), "PRIVATE-") {
		t.Fatalf("read rejection changed task outcome: %s", raw)
	}
	store.mu.Lock()
	persisted := store.records[r.ID]
	store.mu.Unlock()
	if persisted.State != "submitted" {
		t.Fatal("read rejection released invocation slot")
	}
	blocked := parseResult(t, invoke(t, c, "computer_task_submit", map[string]any{"kind": "herdr_pi_task", "model": "synthetic-model", "task": "different task"}, true))
	if blocked.BlockedByOperation != r.ID {
		t.Fatal("unknown read permitted another task")
	}
	f.rejectRead = false
	got = parseResult(t, invoke(t, c, "computer_task_result", map[string]any{"operation_id": r.ID}, false))
	if got.State != "completed" || !got.ProcessStopped || f.runs != 1 {
		t.Fatal("existing submitted operation did not recover without redispatch")
	}
}

func submitRestartPageFixture(t *testing.T, source *Source, f *batchTransport) Result {
	t.Helper()
	c := standardClient(t, source, "pc-a", false)
	r := parseResult(t, invoke(t, c, "computer_task_submit", map[string]any{"kind": "herdr_pi_task", "model": "synthetic-model", "task": "compute 42"}, false))
	f.seedLegacyBatch(t, r.ID)
	return r
}

func TestStandardMCPPiBatchRestartPagePrefix(t *testing.T) {
	source, _, f, _ := setupBatch(t)
	submitRestartPageFixture(t, source, f)
	_ = f.stderr[:16384]
}

func TestStandardMCPPiBatchResumesOldPageOffsetsAfterServiceRestart(t *testing.T) {
	source, store, f, a := setupBatch(t)
	r := submitRestartPageFixture(t, source, f)
	// Seed the durable format from the previous 16 KiB reader. No attempt,
	// identity, chunk hash or byte offset may be reset by the corrected reader.
	stdout := batchFile("stdout.jsonl", f.stdout)
	prefix := batchFile("stderr.txt", f.stderr[:16384])
	a.data[stdout.Hash], a.data[prefix.Hash] = f.stdout, f.stderr[:16384]
	store.mu.Lock()
	old := store.records[r.ID]
	var d Details
	_ = json.Unmarshal(old.Details, &d)
	attempt := d.Batch.Progress.Attempt
	d.Batch.Progress.LayoutVersion = 0 // Historical JSON had no layout_version.
	d.Batch.Progress.CompletionVersion = 0
	f.progress.CompletionVersion = 0
	f.receipt.Completion = nil
	d.Batch.Receipt = &f.receipt
	d.Batch.Result = &computertarget.PiJSONResult{Outcome: "succeeded", StopReason: "stop", Output: "42 中文 ✓", Records: 8}
	d.Batch.Files = []BatchTransfer{
		{Meta: stdout, Offset: stdout.Size, ReadyHash: stdout.Hash, Chunks: []BatchChunk{{Hash: stdout.Hash, Size: stdout.Size}}},
		{Meta: f.receipt.Stderr, Offset: 16384, Chunks: []BatchChunk{{Hash: prefix.Hash, Size: 16384}}},
	}
	d.Phase, old.State = "pi_exited_output_pending", "completed"
	d.ExitCode = &f.receipt.ExitCode
	old.Details, _ = json.Marshal(d)
	if bytes.Contains(old.Details, []byte("layout_version")) {
		t.Fatal("legacy fixture contains a layout version")
	}
	store.records[r.ID] = old
	store.mu.Unlock()
	restarted := NewSource(NewService(store, store, source.service.relay, a, source.service.authorize).WithPiModelList(testPiModelList))
	resumed := standardClient(t, restarted, "pc-a", false)
	got := batchLogsUntilReady(t, resumed, r.ID)
	if got.PiResult.Outcome != "succeeded" || got.StdoutHash != stdout.Hash || got.StderrHash != f.receipt.Stderr.Hash || f.runs != 1 || len(f.pageOffsets) == 0 || f.pageOffsets[0] != 16384 {
		t.Fatal("resume reset byte offset, refs or business attempt")
	}
	store.mu.Lock()
	_ = json.Unmarshal(store.records[r.ID].Details, &d)
	store.mu.Unlock()
	if d.Batch.Progress.Attempt != attempt || d.Batch.Progress.LayoutVersion != 0 || d.Batch.Files[1].Chunks[0].Hash != prefix.Hash || d.Batch.Files[1].Chunks[0].Size != 16384 {
		t.Fatal("legacy persisted chunk was replaced")
	}
}

func TestStandardMCPPiBatchUnknownLayoutDoesNotReadOrRedispatch(t *testing.T) {
	source, store, f, a := setupBatch(t)
	c := standardClient(t, source, "pc-a", false)
	r := parseResult(t, invoke(t, c, "computer_task_submit", map[string]any{"kind": "herdr_pi_task", "model": "synthetic-model", "task": "compute 42"}, false))
	f.seedLegacyBatch(t, r.ID)
	store.mu.Lock()
	record := store.records[r.ID]
	var d Details
	_ = json.Unmarshal(record.Details, &d)
	d.Batch.Progress.LayoutVersion = computertarget.BatchLayoutVersion + 1
	record.Details, _ = json.Marshal(d)
	store.records[r.ID] = record
	store.mu.Unlock()
	before := len(f.calls)
	restarted := NewSource(NewService(store, store, source.service.relay, a, source.service.authorize).WithPiModelList(testPiModelList))
	resumed := standardClient(t, restarted, "pc-a", false)
	got := parseResult(t, invoke(t, resumed, "computer_task_result", map[string]any{"operation_id": r.ID}, true))
	if got.ID != r.ID || got.State != "submitted" || got.ProcessStopped || got.PiResult != nil || len(f.calls) != before || f.runs != 1 {
		t.Fatal("unknown layout performed remote IO or released the invocation slot")
	}
}

func TestStandardMCPPiBatchCompleteReceiptBudgetWithLongNativeIDs(t *testing.T) {
	source, store, f, _ := setupBatch(t)
	f.hiddenFrame = true
	c := standardClient(t, source, "pc-a", false)
	r := parseResult(t, invoke(t, c, "computer_task_submit", map[string]any{"kind": "herdr_pi_task", "model": "synthetic-model", "task": "compute 42"}, false))
	f.seedLegacyBatch(t, r.ID)
	// Preserve the maximum identities accepted by the earlier saved format.
	f.progress.WorkspaceID = strings.Repeat("w", 256)
	f.progress.PaneID = strings.Repeat("p", 128)
	f.progress.TerminalID = strings.Repeat("t", 256)
	f.receipt.WorkspaceID, f.receipt.PaneID, f.receipt.TerminalID = f.progress.WorkspaceID, f.progress.PaneID, f.progress.TerminalID
	raw, _ := json.Marshal(f.receipt)
	if len(raw) <= 1024 {
		t.Fatal("receipt fixture does not exceed one KiB")
	}
	store.mu.Lock()
	record := store.records[r.ID]
	var d Details
	_ = json.Unmarshal(record.Details, &d)
	d.Batch.Progress = f.progress
	record.Details, _ = json.Marshal(d)
	store.records[r.ID] = record
	store.mu.Unlock()
	got := parseResult(t, invoke(t, c, "computer_task_result", map[string]any{"operation_id": r.ID}, false))
	if got.State != "completed" || !got.ProcessStopped || f.runs != 1 {
		t.Fatal("receipt recovery was truncated by a data-page budget")
	}
}
