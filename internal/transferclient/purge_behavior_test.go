package transferclient

import (
	"bytes"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	if _, err := EnqueueProducer(t.Context(), getenv, "fixture", limits, bytes.NewReader(raw), server.Client(), time.Now()); err != nil {
		t.Fatal(err)
	}
	status, err := AdvanceProducer(t.Context(), getenv, "fixture", limits, server.Client(), time.Now())
	if err != nil || !status.Associated || !committed.Load() {
		t.Fatalf("signed upload was not committed: %s, %v", status.Job.Phase, err)
	}
}
