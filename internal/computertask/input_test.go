package computertask

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/deliverymeta"
	"github.com/felinics/memoh/internal/mcp"
	"github.com/felinics/memoh/internal/media"
	"github.com/felinics/memoh/internal/storage/providers/localfs"
	"github.com/felinics/memoh/internal/toolcontext"
	"github.com/felinics/memoh/internal/workspace/bridge"
	pb "github.com/felinics/memoh/internal/workspace/bridgepb"
	"github.com/felinics/memoh/internal/workspace/bridgesvc"
)

type taskInputPeer struct {
	*bridgesvc.Server
	drop   atomic.Bool
	writes atomic.Int32
}

type taskInputStream struct {
	pb.ContainerService_WriteRawServer
	peer    *taskInputPeer
	payload bool
}

func (s *taskInputStream) Recv() (*pb.WriteRawChunk, error) {
	chunk, err := s.ContainerService_WriteRawServer.Recv()
	if err == nil && chunk.GetPath() != "" && deliveryHash.MatchString(filepath.Base(chunk.GetPath())) {
		s.payload = true
		s.peer.writes.Add(1)
	}
	return chunk, err
}

func (s *taskInputStream) SendAndClose(response *pb.WriteRawResponse) error {
	if s.payload && s.peer.drop.Swap(false) {
		return status.Error(codes.Unavailable, "synthetic reply lost after atomic write")
	}
	return s.ContainerService_WriteRawServer.SendAndClose(response)
}

func (s *taskInputPeer) WriteRaw(stream pb.ContainerService_WriteRawServer) error {
	return s.Server.WriteRaw(&taskInputStream{ContainerService_WriteRawServer: stream, peer: s})
}

// This translates only the declared Windows root into the Linux peer's physical
// fixture directory. Production receives real Windows paths, with no /data map.
type taskInputPathView struct {
	client    *bridge.Client
	root, win string
}

func (v taskInputPathView) path(path string) string {
	base := strings.TrimRight(v.win, `\/`)
	if path != v.win && !strings.HasPrefix(path, base+`\`) {
		panic("test attempted another Windows root")
	}
	return filepath.Join(v.root, filepath.FromSlash(strings.ReplaceAll(strings.TrimPrefix(path, base), `\`, "/")))
}

func (v taskInputPathView) Stat(ctx context.Context, path string) (*pb.FileEntry, error) {
	return v.client.Stat(ctx, v.path(path))
}

func (v taskInputPathView) Mkdir(ctx context.Context, path string) error {
	return v.client.Mkdir(ctx, v.path(path))
}

func (v taskInputPathView) ReadRaw(ctx context.Context, path string) (io.ReadCloser, error) {
	return v.client.ReadRaw(ctx, v.path(path))
}

func (v taskInputPathView) WriteRaw(ctx context.Context, path string, reader io.Reader) (int64, error) {
	return v.client.WriteRaw(ctx, v.path(path), reader)
}

func (v taskInputPathView) ListDir(ctx context.Context, path string, recursive bool, offset, limit, collapse int32) (*bridge.ListDirResult, error) {
	if path == `C:\` && v.win == `C:\Synthetic` {
		// Read the real fixture root's own directory entry (including symlink
		// mode), while presenting its declared Windows name to the adapter.
		page, err := v.client.ListDir(ctx, filepath.Dir(v.root), false, offset, limit, collapse)
		if page != nil {
			for _, entry := range page.Entries {
				if entry.Path == filepath.Base(v.root) {
					entry.Path = "Synthetic"
				}
			}
		}
		return page, err
	}
	return v.client.ListDir(ctx, v.path(path), recursive, offset, limit, collapse)
}

type taskInputDirectoryPages struct {
	InputFileSystem
	list func(int32) *bridge.ListDirResult
	t    *testing.T
}

func (v taskInputDirectoryPages) ListDir(_ context.Context, path string, recursive bool, offset, limit, collapse int32) (*bridge.ListDirResult, error) {
	if path != "fixture" || recursive || limit != 64 || collapse != 0 {
		v.t.Helper()
		v.t.Fatalf("unexpected ListDir arguments: path=%q recursive=%v limit=%d collapse=%d", path, recursive, limit, collapse)
	}
	return v.list(offset), nil
}

func TestInputChildDirectoryPaging(t *testing.T) {
	first := &pb.FileEntry{Path: "first"}
	second := &pb.FileEntry{Path: "second"}
	wanted := &pb.FileEntry{Path: "wanted", IsDir: true}
	for _, tc := range []struct {
		name  string
		pages []*bridge.ListDirResult
		entry *pb.FileEntry
		err   error
	}{
		{"find on last page", []*bridge.ListDirResult{{Entries: []*pb.FileEntry{first, second}, Truncated: true}, {Entries: []*pb.FileEntry{wanted}}}, wanted, nil},
		{"empty final page", []*bridge.ListDirResult{{Entries: []*pb.FileEntry{first, second}, Truncated: true}, {}}, nil, bridge.ErrNotFound},
		{"empty truncated page", []*bridge.ListDirResult{{Entries: []*pb.FileEntry{first, second}, Truncated: true}, {Truncated: true}}, nil, ErrDeliveryAsset},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, nextOffset := 0, int32(0)
			fs := taskInputDirectoryPages{t: t, list: func(offset int32) *bridge.ListDirResult {
				if offset != nextOffset || calls >= len(tc.pages) {
					t.Fatalf("call %d: got offset %d, want %d", calls, offset, nextOffset)
				}
				page := tc.pages[calls]
				calls++
				nextOffset += int32(len(page.Entries))
				return page
			}}
			entry, err := inputChild(t.Context(), fs, "fixture", "wanted")
			if entry != tc.entry || !errors.Is(err, tc.err) || calls != len(tc.pages) {
				t.Fatalf("entry=%v error=%v calls=%d, want entry=%v error=%v calls=%d", entry, err, calls, tc.entry, tc.err, len(tc.pages))
			}
		})
	}
}

func TestInputChildDirectoryPagingBeyondFormerOffsetLimit(t *testing.T) {
	const finalOffset int32 = 1<<30 + 2*64
	// Reuse page storage as a stand-in for entries unrelated to the lookup.
	page := &bridge.ListDirResult{Entries: make([]*pb.FileEntry, 64), Truncated: true}
	other := &pb.FileEntry{Path: "other"}
	for i := range page.Entries {
		page.Entries[i] = other
	}
	wanted := &pb.FileEntry{Path: "wanted", IsDir: true}
	var nextOffset int32
	// Keep the large fixture allocation-free on intermediate page requests.
	fs := taskInputDirectoryPages{t: t, list: func(offset int32) *bridge.ListDirResult {
		if offset != nextOffset || offset > finalOffset {
			t.Fatalf("got offset %d, want %d and at most %d", offset, nextOffset, finalOffset)
		}
		nextOffset += 64
		if offset == finalOffset {
			return &bridge.ListDirResult{Entries: []*pb.FileEntry{wanted}}
		}
		return page
	}}
	entry, err := inputChild(t.Context(), fs, "fixture", "wanted")
	if entry != wanted || err != nil || nextOffset != finalOffset+64 {
		t.Fatalf("entry=%v error=%v last offset=%d, want entry=%v and offset=%d", entry, err, nextOffset-64, wanted, finalOffset)
	}
}

type taskInputAssets struct {
	*media.Service
	revoked      bool
	corrupt      bool
	revokeOnRead bool
}

type taskInputRevokeReader struct {
	media.ReadSeekCloser
	assets *taskInputAssets
}

func (r taskInputRevokeReader) Read(p []byte) (int, error) {
	n, err := r.ReadSeekCloser.Read(p)
	if n > 0 {
		r.assets.revoked = true
	}
	return n, err
}

type taskInputReadSeeker struct{ *bytes.Reader }

func (taskInputReadSeeker) Close() error { return nil }

func (a *taskInputAssets) OpenSeekable(ctx context.Context, bot, hash string) (media.ReadSeekCloser, media.Asset, error) {
	if a.revoked {
		return nil, media.Asset{}, ErrDenied
	}
	r, asset, err := a.Service.OpenSeekable(ctx, bot, hash)
	if err == nil && a.corrupt {
		size, seekErr := r.Seek(0, io.SeekEnd)
		_ = r.Close()
		if seekErr != nil {
			return nil, media.Asset{}, seekErr
		}
		return taskInputReadSeeker{bytes.NewReader(bytes.Repeat([]byte("x"), int(size)))}, asset, nil
	}
	if err == nil && a.revokeOnRead {
		return taskInputRevokeReader{ReadSeekCloser: r, assets: a}, asset, nil
	}
	return r, asset, err
}

// The reference-following read keeps the same failure hooks: it only adds the
// owner resolution the embedded service would do without them.
func (a *taskInputAssets) OpenSeekableFor(ctx context.Context, bot, hash string) (media.ReadSeekCloser, media.Asset, error) {
	asset, err := a.Resolve(ctx, bot, hash)
	if err != nil {
		return nil, media.Asset{}, err
	}
	return a.OpenSeekable(ctx, asset.BotID, hash)
}

func (a *taskInputAssets) Open(ctx context.Context, bot, hash string) (io.ReadCloser, media.Asset, error) {
	if a.revoked {
		return nil, media.Asset{}, ErrDenied
	}
	r, asset, err := a.Service.Open(ctx, bot, hash)
	if err == nil && a.corrupt {
		_ = r.Close()
		return io.NopCloser(strings.NewReader(strings.Repeat("x", int(asset.SizeBytes)))), asset, nil
	}
	return r, asset, err
}

type taskInputFixture struct {
	base    *nativeTaskFixture
	service *Service
	ctx     context.Context
	root    string
	assets  *taskInputAssets
	asset   media.Asset
	data    []byte
	peer    *taskInputPeer
	files   taskInputPathView
	nas     string
	address string
	ca      []byte
}

func newTaskInputFixture(t *testing.T) taskInputFixture {
	t.Helper()
	f, service, ctx := newNativeTaskFixture(t)
	root := t.TempDir()
	nas, pc := filepath.Join(root, "nas-originals"), filepath.Join(root, "pc-task-root")
	if err := os.MkdirAll(pc, 0o700); err != nil {
		t.Fatal(err)
	}
	assets := &taskInputAssets{Service: media.NewService(nil, localfs.New(nas))}
	data := make([]byte, 3*65536+117)
	for i := range data {
		data[i] = byte((i*37 + i/197) % 256)
	}
	asset, err := assets.Ingest(ctx, media.IngestInput{BotID: f.binding.BotID, Mime: "application/octet-stream", Reader: bytes.NewReader(data)})
	if err != nil {
		t.Fatal(err)
	}
	certServer := httptest.NewTLSServer(nil)
	cert := certServer.TLS.Certificates[0]
	certificate := certServer.Certificate()
	certServer.Close()
	pool := x509.NewCertPool()
	pool.AddCert(certificate)
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// Match cmd/bridge's existing native-host absolute path policy. The test
	// adapter above still rejects every caller path outside its fixed Win root,
	// except the read-only ancestor listing needed to detect a root link.
	peer := &taskInputPeer{Server: bridgesvc.New(bridgesvc.Options{DefaultWorkDir: pc, WorkspaceRoot: pc, DataMount: pc, AllowHostAbsolute: true})}
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})))
	pb.RegisterContainerServiceServer(server, peer)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{RootCAs: pool, ServerName: "example.com", MinVersion: tls.VersionTLS12})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	files := taskInputPathView{client: bridge.NewClientFromConn(conn).FilesOnly(), root: pc, win: f.taskRoot}
	service.assets = assets
	service.WithInputFiles(func(_ context.Context, b toolcontext.ComputerBinding, targetID string, target computertarget.Target) (InputFileSystem, error) {
		if b != f.binding || targetID != f.binding.TargetID || target.WorkDir != f.taskRoot || target.Producer != f.profile.Producer {
			t.Fatal("input resolver changed original target/root/config pair")
		}
		return files, nil
	})
	return taskInputFixture{base: f, service: service, ctx: ctx, root: pc, assets: assets, asset: asset, data: data, peer: peer, files: files, nas: nas, address: listener.Addr().String(), ca: certificate.Raw}
}

func (f taskInputFixture) request() Submit {
	return Submit{Kind: "herdr_pi_task", Model: "synthetic-model", Task: "Read the supplied binary input and report its exact SHA256.", Inputs: []string{f.asset.ContentHash}}
}

func TestTaskInputSubmitStreamsAuthorizedOriginal(t *testing.T) {
	f := newTaskInputFixture(t)
	session := mcp.ToolSessionContext{BotID: f.base.binding.BotID, UserID: f.base.binding.UserID, SessionID: f.base.binding.SessionID, RunID: f.base.binding.RunID, RunContext: f.ctx}
	response, err := NewSource(f.service).CallTool(f.ctx, session, "computer_task_submit", map[string]any{"kind": f.request().Kind, "model": f.request().Model, "task": f.request().Task, "inputs": []any{f.asset.ContentHash}})
	wire, _ := json.Marshal(response["structuredContent"])
	result := parseResult(t, wire)
	if err != nil || result.State != "submitted" || result.Inputs == nil || result.Inputs.State != "verified" || len(result.Inputs.Files) != 1 || f.peer.writes.Load() != 1 || f.base.batch.runs != 1 {
		t.Fatal("formal input/dispatch did not finish", result.State, result.Phase, err)
	}
	r, d, err := f.service.load(f.ctx, f.base.binding, result.ID)
	if err != nil {
		t.Fatal(err)
	}
	p := d.Batch.Progress.Inputs
	if p.Version != 2 {
		t.Errorf("stored input plan version = %d, want 2", p.Version)
	}
	path := filepath.Join(f.root, "inputs", p.Task.Attempt, f.asset.ContentHash)
	actual, err := os.ReadFile(path) // #nosec G304 -- Test-owned fixture file; subprocess paths are passed only by this test parent.
	if err != nil || !bytes.Equal(actual, f.data) || p.Task.OperationID != result.ID || p.Task.SessionID != f.base.binding.SessionID || p.Task.Attempt != d.Batch.Progress.Attempt || p.Task.Generation != d.Batch.Progress.Generation || p.Task.RootHash != deliverymeta.RootHash(f.base.taskRoot) || r.Fingerprint != fingerprint(Submit{TargetID: f.base.binding.TargetID, Kind: f.request().Kind, Model: f.request().Model, Task: f.request().Task, Inputs: f.request().Inputs}) {
		t.Fatal("actual PC bytes or original task identity differ", err)
	}
	var taskFile struct {
		Inputs []InputFileResult `json:"inputs"`
	}
	raw, err := os.ReadFile(filepath.Join(f.root, "attempts", p.Task.Attempt, "task.json"))
	if err != nil {
		t.Fatal(err)
	}
	wantPath := f.base.taskRoot + `\inputs\` + p.Task.Attempt + `\` + f.asset.ContentHash
	if err := json.Unmarshal(raw, &taskFile); err != nil || len(taskFile.Inputs) != 1 || taskFile.Inputs[0].Path != wantPath {
		t.Errorf("task file inputs = %+v, want one at %q: %v", taskFile.Inputs, wantPath, err)
	}
	legacy := *p
	legacy.Version = 1
	legacyDetails := Details{Batch: &BatchDetails{Progress: computertarget.BatchProgress{Inputs: &legacy}}}
	wantLegacy := ".memoh-computer/inputs/" + p.Task.Attempt + "/" + f.asset.ContentHash
	if !legacy.Valid() || legacy.Path(legacy.Files[0]) != wantLegacy {
		t.Errorf("stored version 1 plan must remain valid at %q", wantLegacy)
	}
	if got := inputResult(legacyDetails); got == nil || len(got.Files) != 1 || got.Files[0].Path != wantLegacy {
		t.Errorf("version 1 model input = %+v, want one at %q", got, wantLegacy)
	}
	prior := f.peer.writes.Load()
	duplicate, err := f.service.submit(f.ctx, f.base.binding, f.request())
	if err != nil || duplicate.ID != result.ID || f.peer.writes.Load() != prior || f.base.batch.runs != 1 {
		t.Fatal("duplicate submit repeated file or Pi work", err)
	}
	nas, _, err := f.assets.Open(f.ctx, f.base.binding.BotID, f.asset.ContentHash)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := io.ReadAll(nas)
	_ = nas.Close()
	if err != nil || !bytes.Equal(kept, f.data) {
		t.Fatal("NAS original changed")
	}
	t.Logf("actual_NAS_to_PC_bytes=%d sha256=%s TLS=true file_RPC_writes=1 original_task=true original_RootHash=true duplicate_submit_Pi=0", len(actual), f.asset.ContentHash)
}

func TestTaskInputRejectsUnauthorizedCorruptAndConflictingBytes(t *testing.T) {
	for _, kind := range []string{"NAS-revoked", "revoked-during-stream", "corrupt-source", "root-symlink", "ancestor-symlink", "conflicting-input", "target-changed", "bad-hash", "duplicate-hash"} {
		t.Run(kind, func(t *testing.T) {
			f := newTaskInputFixture(t)
			in := f.request()
			switch kind {
			case "NAS-revoked":
				f.assets.revoked = true
			case "corrupt-source":
				f.assets.corrupt = true
			case "revoked-during-stream":
				f.assets.revokeOnRead = true
			case "ancestor-symlink":
				if err := os.Symlink(t.TempDir(), filepath.Join(f.root, "inputs")); err != nil {
					t.Fatal(err)
				}
			case "root-symlink":
				if err := os.Rename(f.root, f.root+"-original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(f.root+"-original", f.root); err != nil {
					t.Fatal(err)
				}
			case "bad-hash":
				in.Inputs = []string{"../original"}
			case "duplicate-hash":
				in.Inputs = append(in.Inputs, in.Inputs[0])
			case "target-changed":
				old := f.service.inputFiles
				f.service.inputFiles = func(ctx context.Context, b toolcontext.ComputerBinding, id string, target computertarget.Target) (InputFileSystem, error) {
					files, err := old(ctx, b, id, target)
					f.base.denied = true
					return files, err
				}
			case "conflicting-input":
				old := f.service.inputFiles
				f.service.inputFiles = func(ctx context.Context, b toolcontext.ComputerBinding, id string, target computertarget.Target) (InputFileSystem, error) {
					files, err := old(ctx, b, id, target)
					for _, r := range f.base.store.records {
						var d Details
						_ = json.Unmarshal(r.Details, &d)
						if d.Batch != nil && d.Batch.Progress.Inputs != nil {
							p := d.Batch.Progress.Inputs
							path := filepath.Join(f.root, filepath.FromSlash(p.Path(p.Files[0])))
							if os.MkdirAll(filepath.Dir(path), 0o700) != nil || os.WriteFile(path, []byte("preserved-conflict"), 0o600) != nil {
								t.Fatal("conflict fixture")
							}
						}
					}
					return files, err
				}
			}
			result, err := f.service.submit(f.ctx, f.base.binding, in)
			if err == nil || f.base.batch.runs != 0 || f.peer.writes.Load() > 1 {
				t.Fatal("invalid input reached Pi", err)
			}
			if kind != "corrupt-source" && kind != "revoked-during-stream" && f.peer.writes.Load() != 0 {
				t.Fatal("invalid input reached file write")
			}
			if result.Inputs != nil && len(result.Inputs.Files) != 0 {
				path := filepath.Join(f.root, filepath.FromSlash(result.Inputs.Files[0].Path))
				kept, readErr := os.ReadFile(path) // #nosec G304 -- Test-owned fixture file; subprocess paths are passed only by this test parent.
				if kind == "conflicting-input" && (readErr != nil || string(kept) != "preserved-conflict") {
					t.Fatal("conflicting input overwritten", readErr)
				}
				if (kind == "corrupt-source" || kind == "revoked-during-stream") && !os.IsNotExist(readErr) {
					t.Fatal("corrupt/revoked bytes were committed", readErr)
				}
			}
		})
	}
}

func TestPreparedInputDetailsPreservesOpaqueIdentityAndDeliveryLedger(t *testing.T) {
	f := newTaskInputFixture(t)
	f.peer.drop.Store(true)
	in := f.request()
	in.Artifact = &deliverymeta.Artifact{SourceRef: "existing-flat-result", Mime: "text/plain"}
	first, err := f.service.submit(f.ctx, f.base.binding, in)
	if !errors.Is(err, ErrDeliveryAsset) {
		t.Fatal("uncertain input fixture", err)
	}
	record := f.base.store.records[first.ID]
	var details, batch, progress, input map[string]json.RawMessage
	if json.Unmarshal(record.Details, &details) != nil || json.Unmarshal(details["batch"], &batch) != nil || json.Unmarshal(batch["progress"], &progress) != nil || json.Unmarshal(progress["inputs"], &input) != nil {
		t.Fatal("original details")
	}
	opaque := json.RawMessage(`{"original_sequence":9007199254740993,"opaque":"preserve exactly"}`)
	details["future_task_identity"], details["deliveries"] = opaque, opaque
	batch["future_batch"], input["future_input"] = opaque, opaque
	progress["inputs"], _ = json.Marshal(input)
	batch["progress"], _ = json.Marshal(progress)
	details["batch"], _ = json.Marshal(batch)
	record.Details, _ = json.Marshal(details)
	f.base.store.records[first.ID] = record
	wantInput, wantProducer := progress["inputs"], progress["producer"]
	var prepared Details
	if err := json.Unmarshal(record.Details, &prepared); err != nil {
		t.Fatal(err)
	}
	updated, err := preparedInputDetails(record.Details, prepared)
	if err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal(updated, &details) != nil || json.Unmarshal(details["batch"], &batch) != nil || json.Unmarshal(batch["progress"], &progress) != nil {
		t.Fatal("continued details")
	}
	for _, actual := range []json.RawMessage{details["future_task_identity"], details["deliveries"], batch["future_batch"]} {
		if !bytes.Equal(actual, opaque) {
			t.Fatal("opaque ledger/large numeric identity changed", string(actual))
		}
	}
	if !bytes.Equal(progress["inputs"], wantInput) || !bytes.Equal(progress["producer"], wantProducer) {
		t.Fatal("original input/output declarations changed")
	}
}

func TestTaskInputDriveRootRemainsAbsolute(t *testing.T) {
	f := newTaskInputFixture(t)
	f.base.taskRoot = `C:\`
	f.files.win = f.base.taskRoot
	f.service.WithInputFiles(func(_ context.Context, _ toolcontext.ComputerBinding, _ string, target computertarget.Target) (InputFileSystem, error) {
		if target.WorkDir != `C:\` {
			t.Fatal("selected drive root changed")
		}
		return f.files, nil
	})
	result, err := f.service.submit(f.ctx, f.base.binding, f.request())
	if err != nil || result.State != "submitted" || f.peer.writes.Load() != 1 || f.base.batch.runs != 1 {
		t.Fatal("drive root became drive-relative", result.Phase, err)
	}
	data, err := os.ReadFile(filepath.Join(f.root, filepath.FromSlash(result.Inputs.Files[0].Path)))
	if err != nil || !bytes.Equal(data, f.data) {
		t.Fatal("drive root file differs", err)
	}
}
