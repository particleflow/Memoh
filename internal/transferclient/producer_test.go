package transferclient

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/felinics/memoh/internal/deliverymeta"
)

func producerFixture(t *testing.T, origin string) (func(string) string, deliverymeta.Closed, func(string, string, []byte)) {
	t.Helper()
	config, state, source := configFixtureRoot(t), configFixtureRoot(t), configFixtureRoot(t)
	write := func(root, name string, data []byte) {
		t.Helper()
		r, err := os.OpenRoot(root)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = r.Close() }()
		f, err := openPrivateFile(r, name, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if f.Truncate(0) != nil {
			t.Fatal("truncate")
		}
		if _, err = f.Write(data); err != nil {
			t.Fatal(err)
		}
		if f.Sync() != nil {
			t.Fatal("sync")
		}
	}
	raw, _ := json.Marshal(hostConfigWire{Version: 1, Origin: origin, SourceRoot: source})
	write(config, "transfer.json", raw)

	closed := deliverymeta.Closed{UploadToken: "mtr_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", Plan: deliverymeta.Plan{Version: 1, Task: deliverymeta.Task{OperationID: uuid.NewString(), BotID: uuid.NewString(), UserID: uuid.NewString(), SessionID: uuid.NewString(), TargetID: uuid.NewString(), RunID: "fixture-run", Attempt: strings.Repeat("a", 32), Generation: strings.Repeat("b", 32), RootHash: deliverymeta.RootHash(source)}, Artifact: deliverymeta.Artifact{SourceRef: "result-one", Mime: "text/plain"}}, Closed: true, SHA256: digest([]byte("fixture")), SizeBytes: 7}
	write(source, closed.Artifact.SourceRef, []byte("fixture"))
	getenv := func(key string) string {
		switch key {
		case "HERDR_PLUGIN_CONFIG_DIR":
			return config
		case "HERDR_PLUGIN_STATE_DIR":
			return state
		}
		return ""
	}
	return getenv, closed, func(root, name string, raw []byte) {
		if root == "source" {
			root = source
		}
		write(root, name, raw)
	}
}

// Runs against real private host storage on Unix and Windows NTFS. The HTTP
// service in THIS test is a protocol fixture, not the production Server or PG.
func TestProducerRelativeRefRestartAndLostAssociation(t *testing.T) {
	f := &fixture{calls: map[string]int{}}
	var committed atomic.Bool
	var commits atomic.Int64
	var closed deliverymeta.Closed
	https := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prefix := "/internal/computer-transfers/" + closed.Task.OperationID + "/" + closed.DeliveryID()
		if r.Header.Get("Authorization") != "Memoh-Transfer mtr_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" || !strings.HasPrefix(r.URL.Path, prefix+"/") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if strings.Contains(r.URL.Path, "/internal/computer-deliveries/") {
			outcome := "absent"
			if strings.HasSuffix(r.URL.Path, "/commit") {
				commits.Add(1)
				committed.Store(true)
				w.WriteHeader(499)
				return
			}
			if committed.Load() {
				outcome = "committed"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"version": 3, "revision": "1", "outcome": outcome})
			return
		}
		// Adapt this fixture's URL and auth only after checking the task transport.
		r.URL.Path = strings.TrimPrefix(r.URL.Path, prefix)
		r.Header.Set("Authorization", syntheticAuth)
		f.serve(w, r)
	}))
	defer https.Close()
	getenv, c, _ := producerFixture(t, https.URL)
	closed = c

	closed.Artifact.SourceRef = "a/b/result-one"
	cfg, err := OpenHostConfig(getenv)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(cfg.sourcePath, filepath.FromSlash(closed.Artifact.SourceRef))
	_ = cfg.Close()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	limits := QueueLimits{Jobs: 2, Bytes: 1 << 20, JournalBytes: 1 << 20, Workers: 1}
	raw, _ := json.Marshal(closed)
	now := time.Now()
	registered, err := EnqueueProducer(t.Context(), getenv, "fixture", limits, bytes.NewReader(raw), https.Client(), now)
	if err != nil || !registered.Registered || registered.Source == nil || registered.Source.Ref != closed.Artifact.SourceRef {
		t.Fatal("register relative reference:", err)
	}
	replayed, err := EnqueueProducer(t.Context(), getenv, "fixture", limits, bytes.NewReader(raw), https.Client(), now)
	if err != nil || !reflect.DeepEqual(registered, replayed) {
		t.Fatal("registration replay changed status:", err)
	}
	f.setDrop("PATCH /bots/" + closed.Task.BotID + "/media/uploads/receipt-1")
	status, err := AdvanceProducer(t.Context(), getenv, "fixture", limits, https.Client(), now)
	if err != nil || !status.Admitted || status.Job.ReceiptID == "" || status.Job.NextAttempt.IsZero() {
		t.Fatal("first finite action", status.Job.Phase, err)
	}
	receipt := status.Job.ReceiptID
	for range 6 {
		status, err = AdvanceProducer(t.Context(), getenv, "fixture", limits, https.Client(), time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal("restart", err)
		}
		if status.Associated {
			break
		}
	}
	if !status.Associated || status.Job.ReceiptID != receipt || status.Job.OperationID != closed.Task.OperationID || commits.Load() != 1 || f.count("POST /bots/"+closed.Task.BotID+"/media/uploads") != 1 || string(fixtureReady(f)) != "fixture" {
		t.Fatal("lost original delivery", status.AssociationState, commits.Load())
	}
	if _, err = AdvanceProducer(t.Context(), getenv, "fixture", limits, https.Client(), time.Now()); !errors.Is(err, ErrNoWork) {
		t.Fatal("completed job re-executed", err)
	}
}

func TestProducerAdmittedSnapshotAdvancesWithoutSource(t *testing.T) {
	f := &fixture{calls: map[string]int{}}
	var committed atomic.Bool
	var commits atomic.Int64
	var closed deliverymeta.Closed
	https := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prefix := "/internal/computer-transfers/" + closed.Task.OperationID + "/" + closed.DeliveryID()
		if r.Header.Get("Authorization") != "Memoh-Transfer mtr_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" || !strings.HasPrefix(r.URL.Path, prefix+"/") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if strings.Contains(r.URL.Path, "/internal/computer-deliveries/") {
			outcome := "absent"
			if strings.HasSuffix(r.URL.Path, "/commit") {
				commits.Add(1)
				committed.Store(true)
				w.WriteHeader(499)
				return
			}
			if committed.Load() {
				outcome = "committed"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"version": 3, "revision": "1", "outcome": outcome})
			return
		}
		// Adapt this fixture's URL and auth only after checking the task transport.
		r.URL.Path = strings.TrimPrefix(r.URL.Path, prefix)
		r.Header.Set("Authorization", syntheticAuth)
		f.serve(w, r)
	}))
	defer https.Close()
	getenv, c, _ := producerFixture(t, https.URL)
	closed = c
	limits := QueueLimits{Jobs: 2, Bytes: 1 << 20, JournalBytes: 1 << 20, Workers: 1}
	raw, _ := json.Marshal(closed)
	cfg, err := OpenHostConfig(getenv)
	if err != nil {
		t.Fatal(err)
	}
	q, err := OpenHerdrQueue(getenv, "fixture", limits)
	if err != nil {
		t.Fatal(err)
	}
	action, _, err := ProducerAdmission(bytes.NewReader(raw), "fixture")
	if err != nil {
		t.Fatal(err)
	}

	fsource, err := cfg.OpenSource(closed.Artifact.SourceRef)
	if err != nil {
		t.Fatal(err)
	}
	err = q.Admit(t.Context(), "upload", action.Job, fsource)
	_ = fsource.Close()
	_ = q.Close()
	_ = cfg.Close()
	if err != nil {
		t.Fatal(err)
	}
	f.setDrop("PATCH /bots/" + closed.Task.BotID + "/media/uploads/receipt-1")
	status, err := AdvanceProducer(t.Context(), getenv, "fixture", limits, https.Client(), time.Now())
	if err != nil || !status.Admitted || status.Job.ReceiptID == "" || status.Job.NextAttempt.IsZero() {
		t.Fatal("first finite action", status.Job.Phase, err)
	}
	receipt := status.Job.ReceiptID
	cfg, openErr := OpenHostConfig(getenv)
	if openErr != nil {
		t.Fatal(openErr)
	}
	path := cfg.sourcePath
	_ = cfg.Close()
	if removeErr := os.RemoveAll(path); removeErr != nil {
		t.Fatal(removeErr)
	} // Only the private test source, after snapshot admission.
	for range 6 {
		now := time.Now().Add(time.Hour)
		status, err = AdvanceProducer(t.Context(), getenv, "fixture", limits, https.Client(), now)
		if err != nil {
			t.Fatal("admitted snapshot could not advance without source", err)
		}
		if status.Associated {
			break
		}
	}
	if !status.Associated || status.Job.ReceiptID != receipt || status.Job.OperationID != closed.Task.OperationID || commits.Load() != 1 || f.count("POST /bots/"+closed.Task.BotID+"/media/uploads") != 1 || string(fixtureReady(f)) != "fixture" {
		t.Fatal("lost original delivery", status.AssociationState, commits.Load())
	}
	if _, err = AdvanceProducer(t.Context(), getenv, "fixture", limits, https.Client(), time.Now()); !errors.Is(err, ErrNoWork) {
		t.Fatal("completed job re-executed", err)
	}
}

func TestProducerInputAndRootFailClosed(t *testing.T) {
	getenv, closed, _ := producerFixture(t, "https://fixture.invalid")
	limits := QueueLimits{Jobs: 1, Bytes: 1 << 20, JournalBytes: 1 << 20, Workers: 1}
	raw, _ := json.Marshal(closed)
	if _, _, err := ProducerAdmission(bytes.NewReader(append(raw, raw...)), "fixture"); !errors.Is(err, ErrInvalid) {
		t.Fatal("trailing document")
	}
	if _, _, err := ProducerAdmission(strings.NewReader(strings.Repeat(" ", 16385)), "fixture"); !errors.Is(err, ErrInvalid) {
		t.Fatal("unbounded input")
	}
	closed.Task.RootHash = strings.Repeat("0", 64)
	raw, _ = json.Marshal(closed)
	if _, err := EnqueueProducer(t.Context(), getenv, "fixture", limits, bytes.NewReader(raw), nil, time.Now()); !errors.Is(err, ErrBinding) {
		t.Fatal("root mismatch", err)
	}
	closed.Artifact.SourceRef = "../transfer.json"
	raw, _ = json.Marshal(closed)
	if _, _, err := ProducerAdmission(bytes.NewReader(raw), "fixture"); !errors.Is(err, ErrInvalid) {
		t.Fatal("traversal")
	}
}

func TestProducerAdmissionUsesCheckedConfiguration(t *testing.T) {
	getenv, closed, write := producerFixture(t, "https://fixture.invalid")
	raw, _ := json.Marshal(closed)
	stateReads := 0
	changing := func(key string) string {
		if key == "HERDR_PLUGIN_STATE_DIR" {
			stateReads++
			if stateReads == 2 {
				// The consistency check has returned. Change the resolved export location
				// just before the existing queue/admission boundary rereads configuration.
				changed, _ := json.Marshal(hostConfigWire{Version: 1, Origin: "https://fixture.invalid", SourceRoot: configFixtureRoot(t)})
				write(getenv("HERDR_PLUGIN_CONFIG_DIR"), "transfer.json", changed)
			}
		}
		return getenv(key)
	}
	status, err := EnqueueProducer(t.Context(), changing, "fixture", QueueLimits{Jobs: 1, Bytes: 1 << 20, JournalBytes: 1 << 20, Workers: 1}, bytes.NewReader(raw), nil, time.Now())
	if err != nil || !status.Registered {
		t.Fatal("admission did not use the checked config", err)
	}
}
