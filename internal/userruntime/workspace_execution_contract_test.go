package userruntime_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/computertask"
	"github.com/felinics/memoh/internal/db"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/mcp"
	"github.com/felinics/memoh/internal/testutil/pcfiles"
	"github.com/felinics/memoh/internal/toolcontext"
	"github.com/felinics/memoh/internal/userruntime"
	"github.com/felinics/memoh/internal/workspace"
	"github.com/felinics/memoh/internal/workspace/bridge"
	pb "github.com/felinics/memoh/internal/workspace/bridgepb"
)

const (
	serviceTestRuntimeID = "11111111-1111-4111-8111-111111111111"
	executionBot         = "22222222-2222-4222-8222-222222222222"
	executionTarget      = "33333333-3333-4333-8333-333333333333"
	storageTestShare     = `\\synthetic-nas\existing-share\workspaces`
)

type executionContractRegistry struct {
	dbstore.ComputerTargetStore
	dbstore.UserRuntimeStore
	dbstore.BotRemoteRuntimeBindingStore
	raw       dbstore.JSON
	operation dbstore.ComputerOperationRecord
	key       string
}

func (r *executionContractRegistry) GetUserRuntimeByAPIToken(ctx context.Context, _ string) (dbstore.UserRuntimeRecord, error) {
	return r.OwnedNativeHerdrRuntime(ctx, "owner", serviceTestRuntimeID)
}

func (r *executionContractRegistry) ActivateUserRuntime(ctx context.Context, _, _ string) (dbstore.UserRuntimeRecord, error) {
	return r.OwnedNativeHerdrRuntime(ctx, "owner", serviceTestRuntimeID)
}

func (r *executionContractRegistry) OwnedNativeHerdrRuntime(_ context.Context, owner, id string) (dbstore.UserRuntimeRecord, error) {
	if owner != "owner" || id != serviceTestRuntimeID {
		return dbstore.UserRuntimeRecord{}, db.ErrNotFound
	}
	return dbstore.UserRuntimeRecord{ID: id, UserID: owner, Provider: "memoh", ProviderConfig: r.raw, APIToken: r.key, ActivatedAt: time.Now()}, nil
}

func (r *executionContractRegistry) ConfigureNativeHerdrRuntime(ctx context.Context, owner, id string, before, after dbstore.JSON) (dbstore.UserRuntimeRecord, error) {
	if string(before) != string(r.raw) {
		return dbstore.UserRuntimeRecord{}, db.ErrNotFound
	}
	r.raw = after
	return r.OwnedNativeHerdrRuntime(ctx, owner, id)
}

type executionShareRPC struct {
	pb.UnimplementedContainerServiceServer
	root        string
	unavailable *atomic.Bool
	reads       *atomic.Int64
}

func (r executionShareRPC) Stat(_ context.Context, in *pb.StatRequest) (*pb.StatResponse, error) {
	r.reads.Add(1)
	if r.unavailable.Load() {
		return nil, status.Error(codes.Unavailable, "synthetic share disconnected")
	}
	if in.Path != storageTestShare && !strings.HasPrefix(in.Path, storageTestShare+`\`) {
		return nil, status.Error(codes.PermissionDenied, "outside synthetic share")
	}
	rel := strings.TrimPrefix(strings.TrimPrefix(in.Path, storageTestShare), `\`)
	v, e := os.Stat(filepath.Join(r.root, filepath.FromSlash(strings.ReplaceAll(rel, `\`, "/"))))
	if e != nil {
		return nil, status.Error(codes.NotFound, "synthetic directory absent")
	}
	return &pb.StatResponse{Entry: &pb.FileEntry{IsDir: v.IsDir()}}, nil
}

func executionStorageFixture(t *testing.T) (*userruntime.Service, *executionContractRegistry, *atomic.Bool, *atomic.Int64) {
	t.Helper()
	root := t.TempDir()
	r := &executionContractRegistry{raw: []byte(`{}`), key: "mrk_" + strings.Repeat("a", 64)}
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	offline := &atomic.Bool{}
	reads := &atomic.Int64{}
	pb.RegisterContainerServiceServer(server, executionShareRPC{root: root, unavailable: offline, reads: reads})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///synthetic-UNC-source-contract", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	svc := userruntime.NewService(r, userruntime.NewHub(nil))
	svc.SetWorkspaceStorage(root, storageTestShare)
	err = svc.ActivateConnection(t.Context(), r.key, serviceTestRuntimeID, userruntime.HandshakeInfo{Version: 1, OS: "win32", Capabilities: []string{userruntime.CapabilityFS, userruntime.CapabilityExec, userruntime.CapabilityHostFS}}, &userruntime.Connection{ConnectionID: "synthetic-execution-generation", Client: bridge.NewClientFromConn(conn)}, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	return svc, r, offline, reads
}

func (r *executionContractRegistry) GetMount(context.Context, string, string) (dbstore.BotRemoteRuntimeBindingRecord, error) {
	return dbstore.BotRemoteRuntimeBindingRecord{ID: executionTarget, BotID: executionBot, RuntimeID: serviceTestRuntimeID, RuntimeProvider: "memoh", RuntimeUserID: "owner", BotOwnerUserID: "owner", RuntimeProviderConfig: r.raw}, nil
}

func (r *executionContractRegistry) ListMounts(ctx context.Context, bot string) ([]dbstore.BotRemoteRuntimeBindingRecord, error) {
	m, e := r.GetMount(ctx, bot, executionTarget)
	return []dbstore.BotRemoteRuntimeBindingRecord{m}, e
}

func (r *executionContractRegistry) ClaimComputerOperation(_ context.Context, v dbstore.ComputerOperationRecord) (dbstore.ComputerOperationRecord, bool, error) {
	v.State = "dispatching"
	r.operation = v
	return v, true, nil
}

func (r *executionContractRegistry) SaveComputerOperation(_ context.Context, v dbstore.ComputerOperationRecord) (dbstore.ComputerOperationRecord, error) {
	if r.operation.Revision != v.Revision {
		return v, db.ErrNotFound
	}
	v.Revision++
	r.operation = v
	return v, nil
}

func (r *executionContractRegistry) ReadComputerOperation(_ context.Context, v dbstore.ComputerOperationRecord) (dbstore.ComputerOperationRecord, error) {
	if v.ID != r.operation.ID || v.BotID != r.operation.BotID || v.SessionID != r.operation.SessionID || v.UserID != r.operation.UserID {
		return v, db.ErrNotFound
	}
	return r.operation, nil
}

type executionContractPermission struct{}

func (executionContractPermission) HasBotPermission(context.Context, string, string, string) (bool, error) {
	return true, nil
}

// Exercise the actual owned selection, trusted tool Source and native adapter.
// The controlled native call stops at workspace.create; no Pi input is sent.
// This is not a Windows, SMB, production or producer acceptance test.
type executionProbeOptions struct {
	offline bool
}

func selectedNASSubmission(t *testing.T, configuredRoot, requested string, options ...executionProbeOptions) (string, string, int, error) {
	t.Helper()
	svc, store, offline, reads := executionStorageFixture(t)
	var option executionProbeOptions
	if len(options) > 0 {
		option = options[0]
	}
	profile := computertarget.NativeHerdrProfile{
		InstanceID: "synthetic", Session: "synthetic",
		BashPath: `C:\Synthetic\Git\bin\bash.exe`, HerdrCLI: `C:\Synthetic\herdr.exe`,
		HerdrConfigRoot: `C:\Synthetic\herdr`,
		Agent:           computertarget.AgentProfile{ExecutionMode: "pi-json-v1", Provider: "synthetic", Model: "synthetic", ConfigDir: `C:\Synthetic\Pi`},
		Producer:        computertarget.ProducerLocator{ProgramPath: `C:\Synthetic\transferqueue.exe`, ConfigDir: `C:\Synthetic\transfer-config`, StateDir: `C:\Synthetic\transfer-state`},
	}
	var err error
	store.raw, err = json.Marshal(map[string]any{"herdr": profile})
	if err != nil {
		t.Fatal(err)
	}
	connection, ok := svc.Connection(serviceTestRuntimeID)
	if !ok {
		t.Fatal("missing controlled Runtime")
	}
	connection.Info.WorkspaceBase = configuredRoot
	if err = svc.SelectWorkspaceDirectory(t.Context(), "owner", serviceTestRuntimeID, "project"); err != nil {
		t.Fatal(err)
	}
	selected, err := svc.WorkspaceDirectories(t.Context(), "owner", serviceTestRuntimeID, "")
	if err != nil {
		t.Fatal(err)
	}
	registry := store
	relay := computertarget.NewService(registry, executionContractPermission{}, nil)
	relay.SetTaskRoot(func(string) (string, error) { return connection.Info.WorkspaceBase, nil })
	calls, actualCWD := 0, ""
	relay.SetNativeCaller(func(_ context.Context, _ computertarget.Scope, target computertarget.Target, method string, args map[string]any) (computertarget.Receipt, error) {
		calls++
		if method == "status.server" {
			var reply computertarget.Receipt
			raw, err := json.Marshal(map[string]any{"execution": "accepted", "result": map[string]any{"running": true, "status": "running", "session": target.Session}})
			if err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(raw, &reply); err != nil {
				t.Fatal(err)
			}
			return reply, nil
		}
		if method != "workspace.create" {
			t.Fatal("unexpected native mutation", method)
		}
		actualCWD, _ = args["cwd"].(string)
		return computertarget.Receipt{}, computertarget.ErrUnknown
	})
	manager := workspace.NewRemoteWorkspaceService(registry, svc)
	files := pcfiles.New(t)
	taskService := computertask.NewService(registry, registry, relay, nil, func(ctx context.Context, _ toolcontext.ComputerBinding, _, _, _ string) error {
		_, err := manager.ResolveMount(ctx, executionBot, executionTarget)
		return err
	}).WithInputFiles(func(ctx context.Context, b toolcontext.ComputerBinding, id string, target computertarget.Target) (computertask.InputFileSystem, error) {
		return files(ctx, b, id, target)
	}).WithPiModelList(func(context.Context) ([]computertask.PiModel, error) {
		return []computertask.PiModel{{ID: "synthetic-model"}}, nil
	})
	binding := toolcontext.ComputerBinding{BotID: executionBot, UserID: "owner", SessionID: "synthetic-session", TargetID: executionTarget, RunID: "synthetic-run"}
	ctx, bindErr := toolcontext.WithComputerBinding(t.Context(), binding)
	if bindErr != nil {
		t.Fatal(bindErr)
	}
	session := mcp.ToolSessionContext{BotID: binding.BotID, UserID: binding.UserID, SessionID: binding.SessionID, RunID: binding.RunID, RuntimeActive: true, RunContext: ctx}
	offline.Store(option.offline)
	reads.Store(0)
	args := map[string]any{"kind": "herdr_pi_task", "model": "synthetic-model", "task": "synthetic task"}
	if requested != "" {
		args["work_dir"] = requested
	}
	response, callErr := computertask.NewSource(taskService).CallTool(t.Context(), session, "computer_task_submit", args)
	if callErr != nil {
		if calls == 0 && registry.operation.ID != "" {
			t.Fatal("preflight failure reserved an operation")
		}
		return actualCWD, connection.Info.WorkspaceBase, calls, callErr
	}
	err = nil
	if response["isError"] == true {
		err = computertarget.ErrUnknown
	}
	if calls == 0 && response["isError"] == true {
		raw, _ := json.Marshal(response)
		if !strings.Contains(string(raw), "work_dir must stay within") {
			t.Fatalf("unexpected pre-dispatch error: %s", raw)
		}
		err = computertarget.ErrUnsupported
	}

	explicitPath := ""
	if requested != "" && requested != "." {
		explicitPath = requested
	}
	fileCtx := toolcontext.WithExplicitWorkdir(t.Context(), explicitPath)
	if calls > 0 {
		var details computertask.Details
		if json.Unmarshal(registry.operation.Details, &details) != nil || details.TargetSnapshot == nil || details.TargetSnapshot.WorkDir != configuredRoot || details.TargetSnapshot.Producer != profile.Producer || computertarget.TargetFingerprint(*details.TargetSnapshot) != registry.operation.TargetFingerprint {
			t.Fatal("original root/producer directory pair was not pinned with target fingerprint")
		}
	}
	resolved, resolveErr := workspace.NewRemoteWorkspaceService(registry, svc).ResolveMount(fileCtx, executionBot, executionTarget)
	if resolveErr != nil {
		t.Fatal("file workspace resolution", resolveErr)
	}
	expectedFileBase := selected.WindowsPath
	if explicitPath != "" {
		expectedFileBase = configuredRoot
	}
	if resolved.Info.DefaultWorkDir != expectedFileBase {
		t.Fatalf("file default=%q want=%q", resolved.Info.DefaultWorkDir, expectedFileBase)
	}
	if connection.Info.WorkspaceBase != configuredRoot {
		t.Fatal("default projection rewrote Runtime handshake")
	}

	if option.offline && reads.Load() != 0 {
		t.Fatal("explicit local request probed unrelated NAS share")
	}
	return actualCWD, connection.Info.WorkspaceBase, calls, err
}

func TestNASDefaultExplicitLocalAndUnavailable(t *testing.T) {
	t.Run("explicit local request survives unrelated NAS disconnect", func(t *testing.T) {
		cwd, _, calls, err := selectedNASSubmission(t, `C:\Synthetic`, `C:\Synthetic`, executionProbeOptions{offline: true})
		if !errors.Is(err, computertarget.ErrUnknown) || calls != 2 || cwd != `C:\Synthetic` {
			t.Fatalf("explicit local cwd=%q calls=%d err=%v", cwd, calls, err)
		}
	})
}
