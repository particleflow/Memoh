package transferclient

import (
	"bytes"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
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
)

func TestConfiguredQueueAdvancesAfterConfigurationEdit(t *testing.T) {
	var requested atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested.Store(true)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	getenv, closed, write := producerFixture(t, server.URL)
	action := producerAction(closed, "fixture")
	job := action.Job
	// A version-one stdin envelope carries the caller-provided token.
	raw, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw[:len(raw)-1], []byte(`,"upload_token":"mtr_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}`)...)
	if err := json.Unmarshal(raw, &action.Job); err != nil {
		t.Fatal(err)
	}
	limits := DefaultHostQueueLimits()
	if _, err := InvokeConfiguredHerdr(t.Context(), getenv, "fixture", limits, action, server.Client(), time.Now()); err != nil {
		t.Fatal(err)
	}
	config := getenv("HERDR_PLUGIN_CONFIG_DIR")
	wire, err := os.ReadFile(filepath.Join(config, "transfer.json"))
	if err != nil {
		t.Fatal(err)
	}
	write(config, "transfer.json", append(wire, '\n'))
	status, err := AdvanceProducer(t.Context(), getenv, "fixture", limits, server.Client(), time.Now())
	if !requested.Load() {
		t.Fatalf("existing record did not reach current endpoint: %s, %v", status.Job.Phase, err)
	}
}

func TestLegacyHistoryFrameRoundTripAndRecovery(t *testing.T) {
	q, base, _ := terminalFixture(t)
	r := historicalCopy(base, "legacy-frame")
	frame := legacyTestFrame(t, r)
	if !bytes.Contains(frame[36:], []byte(`"host_binding":"fixture-host"`)) {
		t.Fatal("fixture lacks the legacy field")
	}
	decoded, err := q.decodeHistory(r.Job.DeliveryID, frame)
	if err != nil {
		t.Fatalf("legacy frame decode: %v", err)
	}
	name := queueName(r.Job.DeliveryID + ".journal")
	file, err := q.file(r.Job.DeliveryID+".journal", os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.Write(frame)
	_ = file.Close()
	if err != nil {
		t.Fatal(err)
	}
	active, activeFile, err := q.loadActive(r.Job.DeliveryID)
	if err != nil {
		t.Fatal(err)
	}
	_ = activeFile.Close()
	if !reflect.DeepEqual(active, decoded) {
		t.Fatal("legacy active and history records differ")
	}
	rebuilt, err := historyFrame(active)
	if err != nil || !bytes.Equal(rebuilt, frame) {
		t.Fatalf("legacy frame changed: %v", err)
	}
	root, closeRoot, err := q.historyBucket(r.Job.DeliveryID, true)
	if err != nil {
		t.Fatal(err)
	}
	defer closeRoot()
	f, err := openPrivateFile(root, name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.Write(frame[:len(frame)-1])
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := q.ReleaseConfirmed(t.Context(), r.Job.DeliveryID); err != nil {
		t.Fatal(err)
	}
	final, err := root.ReadFile(name)
	if err != nil || !bytes.Equal(final, frame) {
		t.Fatalf("legacy archive recovery: %v", err)
	}
}

func TestProducerUploadsAndCommitsWithSelectionToken(t *testing.T) {
	const secret = "test-signing-key"
	key, err := hkdf.Key(sha256.New, []byte(secret), nil, "memoh/computer-transfers/v1", 32)
	if err != nil {
		t.Fatal(err)
	}
	sign := func(raw []byte) string {
		mac := hmac.New(sha256.New, key)
		_, _ = mac.Write(raw)
		return "mtr_" + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	}
	f := &fixture{calls: map[string]int{}}
	var prefix string
	var committed atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := base64.RawURLEncoding.DecodeString(r.Header.Get("Memoh-Transfer-Context"))
		if err != nil || !hmac.Equal([]byte(r.Header.Get("Authorization")), []byte("Memoh-Transfer "+sign(raw))) || !strings.HasPrefix(r.URL.Path, prefix+"/") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if strings.Contains(r.URL.Path, "/internal/computer-deliveries/") {
			if strings.HasSuffix(r.URL.Path, "/commit") && string(fixtureReady(f)) == "fixture" {
				committed.Store(true)
			}
			outcome := "absent"
			if committed.Load() {
				outcome = "committed"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"version": 3, "revision": "1", "outcome": outcome})
			return
		}
		r.URL.Path = strings.TrimPrefix(r.URL.Path, prefix)
		r.Header.Set("Authorization", syntheticAuth)
		f.serve(w, r)
	}))
	defer server.Close()
	getenv, closed, _ := producerFixture(t, server.URL)
	prefix = "/internal/computer-transfers/" + closed.Task.OperationID + "/" + closed.DeliveryID()
	selection, err := json.Marshal(map[string]any{
		"identity": map[string]any{
			"Binding":     map[string]string{"BotID": closed.Task.BotID, "UserID": closed.Task.UserID, "SessionID": closed.Task.SessionID, "TargetID": closed.Task.TargetID, "RunID": closed.Task.RunID},
			"OperationID": closed.Task.OperationID, "Attempt": closed.Task.Attempt, "Generation": closed.Task.Generation,
		},
		"reference": map[string]any{"version": 1, "direction": "upload", "content_hash": closed.SHA256, "size_bytes": closed.SizeBytes, "mime": closed.Artifact.Mime},
	})
	if err != nil {
		t.Fatal(err)
	}
	closed.UploadToken = sign(selection)
	raw, err := json.Marshal(closed)
	if err != nil {
		t.Fatal(err)
	}
	limits := DefaultHostQueueLimits()
	action := producerAction(closed, "fixture")
	action.Job.UploadToken = ""
	cfg, err := OpenHostConfig(getenv)
	if err != nil {
		t.Fatal(err)
	}
	q, err := OpenHerdrQueue(getenv, "fixture", limits)
	if err != nil {
		_ = cfg.Close()
		t.Fatal(err)
	}
	old, err := q.RegisterUpload(t.Context(), action.Job, action.SourceRef, cfg.OpenSource)
	_ = q.Close()
	_ = cfg.Close()
	if err != nil || old.Job.UploadToken != "" {
		t.Fatalf("seed legacy record: %v", err)
	}
	if _, err := AdvanceProducer(t.Context(), getenv, "fixture", limits, server.Client(), time.Now()); !errors.Is(err, ErrNoWork) {
		t.Fatalf("legacy record was selected before registration replay: %v", err)
	}
	registered, err := EnqueueProducer(t.Context(), getenv, "fixture", limits, bytes.NewReader(raw), server.Client(), time.Now())
	old.Job.UploadToken = closed.UploadToken
	if err != nil || !reflect.DeepEqual(registered, old) {
		t.Fatalf("re-registration changed fields beyond the token: %v", err)
	}
	status, err := AdvanceProducer(t.Context(), getenv, "fixture", limits, server.Client(), time.Now())
	if err != nil || !status.Associated || !committed.Load() {
		t.Fatalf("signed upload was not committed: %s, %v", status.Job.Phase, err)
	}
}

func legacyTestFrame(t *testing.T, r QueueStatus) []byte {
	t.Helper()
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	raw = bytes.Replace(raw, []byte(`"version":1,"delivery_id"`), []byte(`"host_binding":"fixture-host","version":1,"delivery_id"`), 1)
	frame := make([]byte, 36+len(raw))
	binary.BigEndian.PutUint32(frame[:4], uint32(len(raw)))
	sum := sha256.Sum256(raw)
	copy(frame[4:36], sum[:])
	copy(frame[36:], raw)
	return frame
}
