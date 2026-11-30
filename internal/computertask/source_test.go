package computertask

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/felinics/memoh/internal/computertarget"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/deliverymeta"
	"github.com/felinics/memoh/internal/mcp"
	"github.com/felinics/memoh/internal/testutil/pcfiles"
	"github.com/felinics/memoh/internal/toolcontext"
)

type fixtureStore struct {
	mu           sync.Mutex
	records      map[string]dbstore.ComputerOperationRecord
	mounts       map[string]dbstore.BotRemoteRuntimeBindingRecord
	revoked      bool
	failRevision *int64
	onClaim      func()
}

func (s *fixtureStore) ClaimComputerOperation(_ context.Context, r dbstore.ComputerOperationRecord) (dbstore.ComputerOperationRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, old := range s.records {
		if old.BotID == r.BotID && old.SessionID == r.SessionID && old.UserID == r.UserID && ((old.RunID == r.RunID && old.Fingerprint == r.Fingerprint) || (old.TargetID == r.TargetID && (old.State == "unknown" || old.State == "submitted" || old.State == "dispatching"))) {
			return old, false, nil
		}
	}
	if s.onClaim != nil {
		s.onClaim()
	}
	r.State = "dispatching"
	s.records[r.ID] = r
	return r, true, nil
}

func (s *fixtureStore) ReadComputerOperation(_ context.Context, r dbstore.ComputerOperationRecord) (dbstore.ComputerOperationRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.records[r.ID]
	if !ok || old.BotID != r.BotID || old.SessionID != r.SessionID || old.UserID != r.UserID {
		return r, ErrDenied
	}
	return old, nil
}

func (s *fixtureStore) SaveComputerOperation(_ context.Context, r dbstore.ComputerOperationRecord) (dbstore.ComputerOperationRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failRevision != nil && r.Revision == *s.failRevision {
		return r, errors.New("synthetic persistence failure")
	}
	if s.records[r.ID].Revision != r.Revision {
		return r, errors.New("concurrent update")
	}
	r.Revision++
	s.records[r.ID] = r
	return r, nil
}

func (s *fixtureStore) GetMount(_ context.Context, bot, target string) (dbstore.BotRemoteRuntimeBindingRecord, error) {
	r, ok := s.mounts[target]
	if !ok || r.BotID != bot {
		return r, ErrDenied
	}
	r.RuntimeRevoked = s.revoked
	return r, nil
}

func (s *fixtureStore) ListMounts(ctx context.Context, bot string) ([]dbstore.BotRemoteRuntimeBindingRecord, error) {
	var out []dbstore.BotRemoteRuntimeBindingRecord
	for id := range s.mounts {
		r, e := s.GetMount(ctx, bot, id)
		if e == nil {
			out = append(out, r)
		}
	}
	return out, nil
}

type permissionChecker struct{}

func (permissionChecker) HasBotPermission(_ context.Context, bot, user, _ string) (bool, error) {
	return bot == "bot-a" && user == "user-a", nil
}

type transportFixture struct {
	t         *testing.T
	calls     []string
	runs      int
	lost      bool
	agentName string
	cwd       string
	onRemote  func(method string)
}

func (f *transportFixture) call(_ context.Context, scope computertarget.Scope, target computertarget.Target, method string, params map[string]any) (computertarget.Receipt, error) {
	f.t.Helper()
	if scope.BotID != "bot-a" || target.NativeRuntimeID == "" || target.InstanceID != "herdr-a" {
		f.t.Fatal("wrong native Runtime identity")
	}

	params = fixtureParams(params)
	f.calls = append(f.calls, method)
	var body any
	switch method {
	case "status.server":
		return envelope(map[string]any{"running": true, "status": "running", "session": target.Session}), nil
	case "agent.list":
		body = map[string]any{"agents": []any{}}
	case "workspace.list":
		body = map[string]any{"workspaces": []any{}}
	case "workspace.close":
		if f.onRemote != nil {
			f.onRemote(method)
		}
		body = map[string]string{"type": "workspace_closed"}
	case "bash.run":
		if f.onRemote != nil {
			f.onRemote(method)
		}
		f.cwd, _ = params["cwd"].(string)
		f.runs++
		if f.lost {
			return computertarget.Receipt{}, errors.New("synthetic lost response")
		}
		return bashResult("42\n"), nil
	default:
		f.t.Fatalf("unexpected method %s", method)
	}
	return envelope(map[string]any{"result": body, "session": "synthetic"}), nil
}

func bashResult(output string) computertarget.Receipt {
	line, _ := json.Marshal(map[string]any{"output_base64": base64.StdEncoding.EncodeToString([]byte(output)), "exit_code": 0, "truncated": false})
	return envelope(map[string]string{"stdout": string(line) + "\n"})
}

func envelope(result any) computertarget.Receipt { return receipt("accepted", result) }
func receipt(execution string, result any) computertarget.Receipt {
	body, _ := json.Marshal(result)
	return computertarget.Receipt{Execution: execution, RequestID: "synthetic-request", Result: body}
}

func fixtureConfig(target computertarget.Target) []byte {
	profile := computertarget.NativeHerdrProfile{InstanceID: target.InstanceID, Session: target.Session, BashPath: target.BashPath, HerdrCLI: `C:\Synthetic\herdr.exe`, HerdrConfigRoot: `C:\Synthetic\herdr`, Agent: target.Agent, Producer: target.Producer}
	raw, _ := json.Marshal(map[string]any{"herdr": profile})
	return raw
}

const fixtureTaskRoot = `C:\Synthetic`

func newFixtureRelay(store dbstore.ComputerTargetStore, permissions computertarget.PermissionChecker, call computertarget.NativeCaller) *computertarget.Service {
	relay := computertarget.NewService(store, permissions, call)
	relay.SetUploadTokens(deliverymeta.NewUploadTokens("task-test-signing-key"))
	relay.SetTaskRoot(func(string) (string, error) { return fixtureTaskRoot, nil })
	return relay
}

func fixtureTarget(record dbstore.BotRemoteRuntimeBindingRecord) computertarget.Target {
	target, err := computertarget.DecodeRuntimeTarget(record.RuntimeProvider, record.RuntimeID, record.RuntimeProviderConfig)
	if err != nil {
		panic(err)
	}
	target.WorkDir = fixtureTaskRoot
	return target
}

func fixtureInputFiles(t *testing.T) InputFileResolver {
	resolve := pcfiles.New(t)
	return func(ctx context.Context, binding toolcontext.ComputerBinding, id string, target computertarget.Target) (InputFileSystem, error) {
		return resolve(ctx, binding, id, target)
	}
}

func setup(t *testing.T) (*Source, *fixtureStore, *transportFixture) {
	t.Helper()
	store := &fixtureStore{records: map[string]dbstore.ComputerOperationRecord{}, mounts: map[string]dbstore.BotRemoteRuntimeBindingRecord{}}
	for _, name := range []string{"a", "b"} {
		target := computertarget.Target{ConnectionID: "11111111-1111-4111-8111-111111111111", DeviceID: "device-" + name, InstanceID: "herdr-" + name, Session: "synthetic", WorkDir: `C:\Synthetic`, BashPath: `C:\Synthetic\Git\bin\bash.exe`}
		raw := fixtureConfig(target)
		store.mounts["pc-"+name] = dbstore.BotRemoteRuntimeBindingRecord{ID: "pc-" + name, BotID: "bot-a", RuntimeName: "PC-" + name, RuntimeID: "11111111-1111-4111-8111-111111111111", RuntimeUserID: "owner", BotOwnerUserID: "owner", RuntimeProvider: "memoh", RuntimeProviderConfig: raw}
	}
	f := &transportFixture{t: t}
	relay := newFixtureRelay(store, permissionChecker{}, f.call)
	service := NewService(store, store, relay, nil, func(context.Context, toolcontext.ComputerBinding, string, string, string) error { return nil }).WithPiModelList(testPiModelList)
	return NewSource(service.WithInputFiles(fixtureInputFiles(t))), store, f
}

type testHeaders struct{ base http.RoundTripper }

func (h testHeaders) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("X-Memoh-Session-Id", "forged-session")
	r.Header.Set("X-Memoh-Workspace-Target-Id", "pc-b")
	return h.base.RoundTrip(r)
}

func standardClient(t *testing.T, source *Source, target string, public bool) *sdkmcp.ClientSession {
	t.Helper()
	// This is the existing host tool-mount contract: an authenticated active
	// turn supplies immutable identity. HTTP headers are deliberately ignored.
	run, err := toolcontext.WithComputerBinding(t.Context(), toolcontext.ComputerBinding{BotID: "bot-a", UserID: "user-a", SessionID: "thread-a", TargetID: target, RunID: "run-a"})
	if err != nil {
		t.Fatal(err)
	}
	session := mcp.ToolSessionContext{BotID: "bot-a", SessionID: "thread-a", RunID: "run-a", RequireActiveRun: true, RuntimeActive: true, RunContext: run, PublicRequest: public}
	gateway := mcp.NewToolGatewayService(slog.New(slog.DiscardHandler), []mcp.ToolSource{source})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mcp.ServeToolMCPHTTP(w, r, slog.New(slog.DiscardHandler), gateway, nil, session)
	}))
	t.Cleanup(server.Close)
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "unmodified-standard-client", Version: "test"}, nil)
	cs, err := client.Connect(t.Context(), &sdkmcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: &http.Client{Transport: testHeaders{http.DefaultTransport}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func invoke(t *testing.T, c *sdkmcp.ClientSession, name string, args map[string]any, wantError bool) json.RawMessage {
	t.Helper()
	r, err := c.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	if r.IsError != wantError {
		t.Fatalf("%s error=%v content=%v", name, r.IsError, r.Content)
	}
	raw, _ := json.Marshal(r.StructuredContent)
	return raw
}

func parseResult(t *testing.T, raw []byte) Result {
	t.Helper()
	var v struct {
		Computer Result `json:"computer"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v.Computer
}

func TestStandardMCPSubmitInvalidField(t *testing.T) {
	source, _, _, _ := setupBatch(t)
	client := standardClient(t, source, "pc-a", false)
	valid := map[string]any{"source_ref": "result", "mime": "text/plain"}
	badName := map[string]any{"source_ref": "", "mime": "text/plain"}
	badMIME := map[string]any{"source_ref": "other", "mime": "text/plain; charset=utf-8"}
	for _, tc := range []struct {
		field string
		args  map[string]any
	}{
		{"kind", map[string]any{"kind": "unknown"}},
		{"task", map[string]any{"task": " "}},
		{"model", map[string]any{"kind": "foreground_bash"}},
		{"artifact", map[string]any{"kind": "foreground_bash", "model": "", "artifact": valid}},
		{"artifact.source_ref", map[string]any{"artifact": badName}},
		{"artifact.mime", map[string]any{"artifact": badMIME}},
		{"artifacts", map[string]any{"artifacts": []any{}}},
		{"artifacts[1].source_ref", map[string]any{"artifacts": []any{valid, badName}}},
		{"artifacts[1].mime", map[string]any{"artifacts": []any{valid, badMIME}}},
		{"artifacts[1].source_ref", map[string]any{"artifacts": []any{valid, valid}}},
	} {
		t.Run(tc.field, func(t *testing.T) {
			args := map[string]any{"kind": "herdr_pi_task", "model": "synthetic-model", "task": "Compute 42"}
			for key, value := range tc.args {
				args[key] = value
			}
			response, err := client.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: "computer_task_submit", Arguments: args})
			if err != nil || response == nil || !response.IsError || len(response.Content) != 1 {
				t.Fatalf("MCP result = %v, error = %v", response, err)
			}
			content, ok := response.Content[0].(*sdkmcp.TextContent)
			if want := "invalid computer task arguments: " + tc.field; !ok || content.Text != want {
				t.Fatalf("MCP error content = %v, want %q", response.Content[0], want)
			}
		})
	}
}

func assertPublicErrorRetryFacts(t *testing.T, facts map[string]any) {
	t.Helper()
	if _, exists := facts["message"]; exists {
		t.Errorf("unexpected message in public error: %v", facts)
	}
	retry, ok := facts["retry"].(map[string]any)
	if !ok || retry["automatic"] != false {
		t.Fatalf("missing public retry fact: %v", facts)
	}
	if _, exists := retry["requires"]; exists {
		t.Errorf("unexpected retry.requires in public error: %v", facts)
	}
}

func TestPublicComputerErrorText(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"ambiguous", ErrAmbiguous, "multiple authorized computers match"},
		{"conflict", ErrConflict, "another unresolved computer operation blocks this task"},
		{"preflight", ErrPreflightUnavailable, "computer connection is unavailable before submission; no operation was created"},
		{"unknown", computertarget.ErrUnknown, "computer operation outcome is unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.err.Error(); got != tc.want {
				t.Fatalf("error text = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestStandardMCPBatchUnavailableHasOnlyFacts(t *testing.T) {
	source, _, _ := setup(t)
	client := standardClient(t, source, "pc-a", false)
	raw := invoke(t, client, "computer_task_batch_submit", map[string]any{}, true)
	var facts map[string]any
	if err := json.Unmarshal(raw, &facts); err != nil {
		t.Fatal(err)
	}
	if facts["ok"] != false || facts["code"] != "computer.batches_unavailable" || facts["phase"] != "configuration" || facts["business_dispatched"] != false {
		t.Fatalf("batch unavailable machine contract=%s", raw)
	}
	assertPublicErrorRetryFacts(t, facts)
}

func TestStandardMCPPreflightFailureHasNonRetryableStructuredFacts(t *testing.T) {
	source, store, transport, _ := setupBatch(t)
	source.service.authorize = func(context.Context, toolcontext.ComputerBinding, string, string, string) error {
		return fmt.Errorf("private diagnostic SECRET: %w", ErrPreflightUnavailable)
	}
	client := standardClient(t, source, "pc-a", false)
	response, err := client.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: "computer_task_submit", Arguments: map[string]any{"kind": "herdr_pi_task", "model": "synthetic-model", "task": "Compute synthetic 42", "work_dir": "."}})
	if err != nil || !response.IsError {
		t.Fatalf("MCP preflight result=%v err=%v", response, err)
	}
	wire, err := json.Marshal(response.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var facts map[string]any
	if err := json.Unmarshal(wire, &facts); err != nil {
		t.Fatal(err)
	}
	if facts["ok"] != false || facts["code"] != "computer.connection_unavailable" || facts["phase"] != "preflight" || facts["operation_created"] != false || facts["business_dispatched"] != false {
		t.Fatalf("preflight machine contract=%s", wire)
	}
	assertPublicErrorRetryFacts(t, facts)
	if _, exists := facts["computer"]; exists {
		t.Fatal("invented operation receipt")
	}
	if _, exists := facts["operation_id"]; exists {
		t.Fatal("invented operation ID")
	}
	if len(response.Content) != 1 {
		t.Fatal("missing MCP text fallback")
	}
	text, ok := response.Content[0].(*sdkmcp.TextContent)
	if !ok || text.Text != string(wire) {
		t.Fatal("MCP text and structured facts differ")
	}
	if strings.Contains(string(wire), "SECRET") || len(store.records) != 0 || len(transport.calls) != 0 || transport.runs != 0 {
		t.Fatal("private diagnostic leaked or preflight dispatched work")
	}
}

func TestStandardMCPPreflightFailurePreservesUnknownOperation(t *testing.T) {
	source, store, transport, _ := setupBatch(t)
	transport.lost, transport.missing = true, true
	var unavailable atomic.Bool
	authorize := source.service.authorize
	source.service.authorize = func(ctx context.Context, b toolcontext.ComputerBinding, target, kind, task string) error {
		if unavailable.Load() {
			return ErrPreflightUnavailable
		}
		return authorize(ctx, b, target, kind, task)
	}
	client := standardClient(t, source, "pc-a", false)
	args := map[string]any{"kind": "herdr_pi_task", "model": "synthetic-model", "task": "Compute synthetic 42", "work_dir": "."}
	old := parseResult(t, invoke(t, client, "computer_task_submit", args, true))
	if old.ID == "" || old.State != "unknown" || transport.runs != 1 {
		t.Fatal("fixture did not persist the single uncertain dispatch")
	}
	snapshot := func() []byte {
		t.Helper()
		store.mu.Lock()
		defer store.mu.Unlock()
		raw, err := json.Marshal(store.records)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	before, calls := snapshot(), len(transport.calls)
	unavailable.Store(true)
	// Deliberately hostile client retries exercise the server boundary; these
	// are not automatic retries or permission to resubmit a real unknown task.
	for _, task := range []string{"Compute synthetic 42", "A different synthetic task"} {
		for _, explicit := range []bool{false, true} {
			retryArgs := map[string]any{"kind": "herdr_pi_task", "model": "synthetic-model", "task": task, "work_dir": "."}
			if explicit {
				retryArgs["target_id"] = "pc-a"
			}
			raw := invoke(t, client, "computer_task_submit", retryArgs, true)
			var facts map[string]any
			if err := json.Unmarshal(raw, &facts); err != nil {
				t.Fatal(err)
			}
			if facts["code"] != "computer.connection_unavailable" || facts["operation_created"] != false || facts["business_dispatched"] != false {
				t.Fatalf("missing current-call preflight facts: %s", raw)
			}
			assertPublicErrorRetryFacts(t, facts)
			if !bytes.Equal(before, snapshot()) || len(transport.calls) != calls || transport.runs != 1 {
				t.Fatal("failed preflight changed the old record/revision or redispatched")
			}
		}
	}
	// Restoring connectivity is not permission to forget the unresolved claim.
	unavailable.Store(false)
	got := parseResult(t, invoke(t, client, "computer_task_submit", args, false))
	if got.ID != old.ID || got.State != "unknown" {
		t.Fatal("recovered connection did not retain the original unknown receipt")
	}
	blocked := parseResult(t, invoke(t, client, "computer_task_submit", map[string]any{"kind": "herdr_pi_task", "model": "synthetic-model", "task": "A different synthetic task"}, true))
	if blocked.ID != old.ID || blocked.BlockedByOperation != old.ID || !bytes.Equal(before, snapshot()) || len(transport.calls) != calls || transport.runs != 1 {
		t.Fatal("connection recovery released the old slot or dispatched another task")
	}
}

func TestStandardMCPTrustedPCBindingAndSingleTask(t *testing.T) {
	source, _, f := setup(t)
	c := standardClient(t, source, "pc-a", false)
	tools, err := c.ListTools(t.Context(), nil)
	if err != nil || len(tools.Tools) != 13 {
		t.Fatalf("tools=%v err=%v", tools, err)
	}
	listing := invoke(t, c, "computer_targets", map[string]any{}, false)
	if !strings.Contains(string(listing), "pc-a") || strings.Contains(string(listing), "pc-b") || strings.Contains(string(listing), "device-a") {
		t.Fatalf("inventory leak: %s", listing)
	}
	for _, target := range []string{"pc-b", "native", "missing"} {
		invoke(t, c, "computer_task_submit", map[string]any{"target_id": target, "kind": "foreground_bash", "task": "printf 42"}, true)
	}
	if len(f.calls) != 0 {
		t.Fatal("denial dispatched transport")
	}
	args := map[string]any{"kind": "foreground_bash", "task": "printf 42", "work_dir": "."}
	r := parseResult(t, invoke(t, c, "computer_task_submit", args, false))
	if r.State != "completed" || r.Output != "42\n" || r.ExitCode == nil || *r.ExitCode != 0 || f.runs != 1 {
		t.Fatalf("result=%+v runs=%d", r, f.runs)
	}
	for _, tool := range []string{"computer_task_get", "computer_task_result"} {
		got := parseResult(t, invoke(t, c, tool, map[string]any{"operation_id": r.ID}, false))
		if got.ID != r.ID || got.State != "completed" {
			t.Fatalf("receipt=%+v", got)
		}
	}
	again := parseResult(t, invoke(t, c, "computer_task_submit", args, false))
	if again.ID != r.ID || f.runs != 1 {
		t.Fatal("duplicate submission")
	}
}

func TestStandardMCPSubmitIgnoresUnknownArgument(t *testing.T) {
	source, _, f := setup(t)
	c := standardClient(t, source, "pc-a", false)
	args := map[string]any{"kind": "foreground_bash", "task": "printf 42"}
	original := parseResult(t, invoke(t, c, "computer_task_submit", args, false))
	if original.ID == "" || original.State != "completed" || f.runs != 1 {
		t.Fatalf("original operation=%+v runs=%d", original, f.runs)
	}
	args["extra"] = true
	again := parseResult(t, invoke(t, c, "computer_task_submit", args, false))
	if again.ID != original.ID || f.runs != 1 {
		t.Fatalf("repeat operation=%q want %q; runs=%d want 1", again.ID, original.ID, f.runs)
	}
}

func TestStandardMCPSubmitRejectsWrongArgumentType(t *testing.T) {
	source, _, f := setup(t)
	c := standardClient(t, source, "pc-a", false)
	invoke(t, c, "computer_task_submit", map[string]any{"kind": "foreground_bash", "task": "printf 42", "work_dir": true}, true)
	if len(f.calls) != 0 {
		t.Fatal("invalid argument reached the transport")
	}
}

func TestStandardMCPTargetsIgnoresExtraArguments(t *testing.T) {
	source, _, _ := setup(t)
	c := standardClient(t, source, "pc-a", false)
	original := invoke(t, c, "computer_targets", nil, false)
	if !strings.Contains(string(original), `"target_id":"pc-a"`) {
		t.Fatalf("authorized target missing: %s", original)
	}
	again := invoke(t, c, "computer_targets", map[string]any{"extra": true}, false)
	if !bytes.Equal(again, original) {
		t.Fatalf("target list=%s, want %s", again, original)
	}
}

func TestStandardMCPGetRejectsBothCursors(t *testing.T) {
	source, _, _ := setup(t)
	c := standardClient(t, source, "pc-a", false)
	r := parseResult(t, invoke(t, c, "computer_task_submit", map[string]any{"kind": "foreground_bash", "task": "printf 42"}, false))
	invoke(t, c, "computer_task_get", map[string]any{"operation_id": r.ID, "history_offset": 0, "delivery_after": ""}, true)
}

func TestStandardMCPUnknownIsDurableAndCancellationDoesNotKill(t *testing.T) {
	source, store, f := setup(t)
	f.lost = true
	c := standardClient(t, source, "pc-a", false)
	r := parseResult(t, invoke(t, c, "computer_task_submit", map[string]any{"kind": "foreground_bash", "task": "printf 42"}, false))
	if r.ID == "" || r.State != "unknown" || r.ExitCode != nil {
		t.Fatalf("unknown=%+v", r)
	}
	for i := 0; i < 3; i++ {
		got := parseResult(t, invoke(t, c, "computer_task_submit", map[string]any{"kind": "foreground_bash", "task": fmt.Sprintf("different %d", i)}, true))
		if got.ID != r.ID || got.BlockedByOperation != r.ID || got.State != "unknown" {
			t.Fatalf("conflict did not identify the original unknown operation: %+v", got)
		}
	}
	cancel := parseResult(t, invoke(t, c, "computer_task_cancel", map[string]any{"operation_id": r.ID}, false))
	if cancel.ID != r.ID || !cancel.CancelRequested || cancel.ProcessStopped || cancel.State != "unknown" || f.runs != 1 {
		t.Fatalf("cancel=%+v runs=%d", cancel, f.runs)
	}
	store.revoked = true
	for _, tool := range []string{"computer_task_get", "computer_task_result", "computer_task_cancel", "computer_task_artifact", "computer_task_logs"} {
		invoke(t, c, tool, map[string]any{"operation_id": r.ID}, tool != "computer_task_get")
	}
}

func TestStandardMCPPublicHeadersCannotGrantBinding(t *testing.T) {
	source, _, f := setup(t)
	c := standardClient(t, source, "pc-a", true)
	invoke(t, c, "computer_targets", map[string]any{}, true)
	invoke(t, c, "computer_task_submit", map[string]any{"kind": "foreground_bash", "task": "printf 42"}, true)
	if len(f.calls) != 0 {
		t.Fatal("untrusted dispatch")
	}
}

func TestStandardMCPPersistenceFailureRetainsUnknownReceiptWithoutRedispatch(t *testing.T) {
	source, store, f := setup(t)
	revision := int64(1) // Dispatch intent is saved before execution.
	store.failRevision = &revision
	c := standardClient(t, source, "pc-a", false)
	args := map[string]any{"kind": "foreground_bash", "task": "printf 42"}
	raw := invoke(t, c, "computer_task_submit", args, true)
	r := parseResult(t, raw)
	var failure struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &failure); err != nil || failure.Error != computertarget.ErrUnknown.Error() {
		t.Fatalf("save failure receipt: %s (%v)", raw, err)
	}
	if r.ID == "" || r.State != "unknown" || r.ExitCode != nil || f.runs != 1 {
		t.Fatalf("failed receipt=%+v runs=%d", r, f.runs)
	}
	store.failRevision = nil
	got := parseResult(t, invoke(t, c, "computer_task_submit", args, false))
	if got.ID != r.ID || got.State != "unknown" || f.runs != 1 {
		t.Fatal("persistence failure allowed duplicate effect")
	}
}

func TestStandardMCPInvalidWorkdirDoesNotReserveOrDispatch(t *testing.T) {
	source, store, f := setup(t)
	c := standardClient(t, source, "pc-a", false)
	invoke(t, c, "computer_task_submit", map[string]any{"kind": "foreground_bash", "task": "printf 42", "work_dir": "child\x00invalid"}, true)
	if len(store.records) != 0 || len(f.calls) != 0 {
		t.Fatal("invalid workdir reserved or dispatched")
	}
}

func TestStandardMCPNASAmbiguityDoesNotGuess(t *testing.T) {
	source, _, f := setup(t)
	c := standardClient(t, source, "native", false)
	raw := invoke(t, c, "computer_targets", map[string]any{}, false)
	if !strings.Contains(string(raw), "pc-a") || !strings.Contains(string(raw), "pc-b") {
		t.Fatalf("missing authorized targets: %s", raw)
	}
	invoke(t, c, "computer_task_submit", map[string]any{"kind": "foreground_bash", "task": "printf 42"}, true)
	if len(f.calls) != 0 {
		t.Fatal("ambiguous dispatch")
	}
	invoke(t, c, "computer_task_submit", map[string]any{"target_id": "pc-a", "kind": "foreground_bash", "task": "printf 42"}, false)
}

func TestStandardMCPRegistrationChangeAfterClaimNeverDispatches(t *testing.T) {
	source, store, f := setup(t)
	store.onClaim = func() {
		r := store.mounts["pc-a"]
		target := fixtureTarget(r)
		target.Session = "moved"
		r.RuntimeProviderConfig = fixtureConfig(target)
		store.mounts["pc-a"] = r
	}
	c := standardClient(t, source, "pc-a", false)
	got := parseResult(t, invoke(t, c, "computer_task_submit", map[string]any{"kind": "foreground_bash", "task": "printf 42"}, true))
	if got.State != "not_started" || len(f.calls) != 0 {
		t.Fatalf("changed registration dispatched: %+v %v", got, f.calls)
	}
}

func TestStandardMCPRootRelativePathAndForegroundEvidence(t *testing.T) {
	for _, tt := range []struct{ root, input, want string }{{`C:\Synthetic`, ".", `C:\Synthetic`}, {`C:\Synthetic`, "child", `C:\Synthetic\child`}, {`D:\Moved`, "child", `D:\Moved\child`}, {`C:\Synthetic`, `C:\Synthetic`, `C:\Synthetic`}} {
		t.Run(tt.root+tt.input, func(t *testing.T) {
			source, _, f := setup(t)
			source.service.relay.SetTaskRoot(func(string) (string, error) { return tt.root, nil })
			c := standardClient(t, source, "pc-a", false)
			got := parseResult(t, invoke(t, c, "computer_task_submit", map[string]any{"kind": "foreground_bash", "task": "printf 42", "work_dir": tt.input}, false))
			if f.cwd != tt.want || got.CleanupRequired {
				t.Fatalf("cwd=%q result=%+v", f.cwd, got)
			}
			persisted := parseResult(t, invoke(t, c, "computer_task_get", map[string]any{"operation_id": got.ID}, false))
			if persisted.CleanupRequired {
				t.Fatal("foreground evidence lost")
			}
		})
	}
}

func fixtureParams(params map[string]any) map[string]any {
	raw, _ := json.Marshal(params)
	var decoded map[string]any
	_ = json.Unmarshal(raw, &decoded)
	return decoded
}
