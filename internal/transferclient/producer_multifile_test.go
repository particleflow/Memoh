package transferclient

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/felinics/memoh/internal/deliverymeta"
)

// Real host queue and repeated finite actions; HTTPS NAS/association endpoints
// here are synthetic. Aggregate task status has separate ledger/CAS tests.
func TestProducerMultiplePartialRestartAndDeniedFile(t *testing.T) {
	exerciseProducerDeniedPosition(t, 2, 1)
}

func exerciseProducerDeniedPosition(t *testing.T, deniedPosition, slots int) {
	t.Helper()
	type remote struct {
		upload    *fixture
		committed atomic.Bool
		commits   atomic.Int64
		denied    bool
	}
	remotes := map[string]*remote{}
	var operation string
	https := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/internal/computer-transfers/"), "/", 3)
		if len(parts) != 3 || parts[0] != operation || r.Header.Get("Authorization") != "Memoh-Transfer mtr_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		state := remotes[parts[1]]
		if state == nil || state.denied {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if strings.HasPrefix(parts[2], "internal/computer-deliveries/") {
			if strings.HasSuffix(parts[2], "/commit") {
				state.commits.Add(1)
				state.committed.Store(true)
				w.WriteHeader(499)
				return
			}
			outcome := "absent"
			if state.committed.Load() {
				outcome = "committed"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"version": 3, "revision": "1", "outcome": outcome})
			return
		}
		r.URL.Path = "/" + parts[2]
		r.Header.Set("Authorization", syntheticAuth)
		state.upload.serve(w, r)
	}))
	defer https.Close()
	getenv, one, write := producerFixture(t, https.URL)
	operation = one.Task.OperationID
	files := []deliverymeta.Closed{one, one, one}
	files[1].Artifact.SourceRef = "result-two"
	files[2].Artifact.SourceRef = "result-three"
	for i, file := range files {
		state := &remote{upload: &fixture{calls: map[string]int{}}, denied: i == deniedPosition}
		if i == 1 {
			state.upload.setDrop("PATCH /bots/" + file.Task.BotID + "/media/uploads/receipt-1")
		}
		remotes[file.DeliveryID()] = state
		write("source", file.Artifact.SourceRef, []byte("fixture"))
	}
	limits := QueueLimits{Jobs: slots, Bytes: int64(slots) * 16384, JournalBytes: 65536, Workers: 1}
	enqueue := func(file deliverymeta.Closed) QueueStatus {
		t.Helper()
		raw, _ := json.Marshal(file)
		status, err := EnqueueProducer(t.Context(), getenv, "fixture", limits, bytes.NewReader(raw), https.Client(), time.Now())
		if err != nil || !status.Registered || status.Job.DeliveryID != file.DeliveryID() {
			t.Fatal("enqueue", err)
		}
		return status
	}
	for _, file := range files {
		enqueue(file)
		for range 4 {
			_, err := AdvanceProducer(t.Context(), getenv, "fixture", limits, https.Client(), time.Now().Add(time.Hour))
			if errors.Is(err, ErrNoWork) {
				break
			}
			if err != nil {
				t.Fatal("finite advance", err)
			}
		}
	}
	q, err := OpenHerdrQueue(getenv, "fixture", limits)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = q.Close() }()
	for i, file := range files {
		r, err := q.Inspect(file.DeliveryID())
		if err != nil || r.Job.OperationID != operation {
			t.Fatal("original operation lost", err)
		}
		remote := remotes[file.DeliveryID()]
		if i == deniedPosition {
			if r.Associated || r.Job.Phase != "blocked" || r.PayloadState != "" || remote.upload.count("POST /bots/"+file.Task.BotID+"/media/uploads") != 0 {
				t.Fatal("denied file was delivered")
			}
			continue
		}
		if !r.Associated || r.PayloadState != PayloadReleased || remote.commits.Load() != 1 || remote.upload.count("POST /bots/"+file.Task.BotID+"/media/uploads") != 1 {
			t.Fatal("partial recovery duplicated upload")
		}
	}
	_ = q.Close()
	// A late duplicate keeps the same receipt after payload release.
	for i, file := range files {
		if i != deniedPosition {
			if status := enqueue(file); !status.Associated || status.Job.ReceiptID != "receipt-1" {
				t.Fatal("duplicate lost original receipt", status.Job.ReceiptID)
			}
		}
	}
	cfg, err := OpenHostConfig(getenv)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cfg.Close() }()
	for _, file := range files {
		source, err := cfg.OpenSource(file.Artifact.SourceRef)
		if err != nil {
			t.Fatal("user source deleted", err)
		}
		_ = source.Close()

	}
}
