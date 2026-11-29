package computertask

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/felinics/memoh/internal/deliverymeta"
	"github.com/felinics/memoh/internal/media"
)

type testAssets struct {
	text        string
	failOpen    bool
	afterIngest func()
}

func (a *testAssets) Ingest(_ context.Context, in media.IngestInput) (media.Asset, error) {
	raw, err := io.ReadAll(in.Reader)
	if err != nil {
		return media.Asset{}, err
	}
	a.text = string(raw)
	sum := sha256.Sum256(raw)
	if a.afterIngest != nil {
		a.afterIngest()
	}
	return media.Asset{BotID: in.BotID, ContentHash: hex.EncodeToString(sum[:]), Mime: in.Mime, SizeBytes: int64(len(raw))}, nil
}

func (a *testAssets) Open(_ context.Context, bot, hash string) (io.ReadCloser, media.Asset, error) {
	if a.failOpen {
		return nil, media.Asset{}, errors.New("not ready")
	}
	return io.NopCloser(strings.NewReader(a.text)), media.Asset{BotID: bot, ContentHash: hash}, nil
}

func TestNativeTaskArtifactsPreserveDottedDeclaredNames(t *testing.T) {
	f, service, ctx := newNativeTaskFixture(t)
	submit := func(names ...string) (Result, error) {
		artifacts := make([]deliverymeta.Artifact, 0, len(names))
		for _, name := range names {
			artifacts = append(artifacts, deliverymeta.Artifact{SourceRef: name, Mime: "text/plain"})
		}
		return service.submit(ctx, f.binding, Submit{Kind: "herdr_pi_task", Model: "synthetic-model", Task: "write the declared dotted result files", WorkDir: ".", Artifacts: artifacts})
	}
	first, err := submit("report.txt", "summary.v2.md")
	if err != nil || first.State != "submitted" {
		t.Fatalf("dotted artifacts were rejected: state=%s err=%v", first.State, err)
	}
	f.store.mu.Lock()
	record := f.store.records[first.ID]
	f.store.mu.Unlock()
	var d Details
	if err := json.Unmarshal(record.Details, &d); err != nil || d.Batch == nil || d.Batch.Progress.Producer == nil {
		t.Fatalf("persisted delivery plan missing: %v", err)
	}
	producer := d.Batch.Progress.Producer
	if producer.Version != 2 || len(producer.Artifacts) != 2 {
		t.Fatalf("persisted delivery plan shape changed: %+v", producer)
	}
	for i, want := range []string{"report.txt", "summary.v2.md"} {
		if producer.Artifacts[i].SourceRef != want || producer.Artifacts[i].Mime != "text/plain" {
			t.Fatalf("persisted artifact %d = %+v, want %s", i, producer.Artifacts[i], want)
		}
	}
	acceptRecordedTestRound(t, ctx, service, f.binding, first.ID, f.invoke)
	ready, err := service.observe(ctx, f.binding, first.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if ready.PiResult == nil {
		t.Fatal("batch result never became ready")
	}
	read, err := service.artifactForObservation(ctx, f.binding, first.ID, "")
	if err != nil || read.Delivery == nil || len(read.Delivery.Files) != 2 {
		t.Fatalf("artifact read lost the delivery plan: %+v %v", read.Delivery, err)
	}
	for i, want := range []string{"report.txt", "summary.v2.md"} {
		if got := read.Delivery.Files[i]; got.SourceRef != want || got.State != "pending" {
			t.Fatalf("artifact read file %d = %+v, want %s pending", i, got, want)
		}
	}
	persisted := len(f.store.records)
	for _, bad := range []string{"..", "report."} {
		if _, err := submit(bad); err == nil {
			t.Fatalf("invalid artifact %q was accepted", bad)
		}
		if len(f.store.records) != persisted {
			t.Fatalf("rejected artifact %q was persisted", bad)
		}
	}
}

func TestStandardMCPArtifactRequiresReadyBytesAndCurrentGrant(t *testing.T) {
	for _, failure := range []string{"", "not-ready", "revoked"} {
		t.Run(failure, func(t *testing.T) {
			source, store, _ := setup(t)
			assets := &testAssets{failOpen: failure == "not-ready"}
			source.service.assets = assets
			c := standardClient(t, source, "pc-a", false)
			r := parseResult(t, invoke(t, c, "computer_task_submit", map[string]any{"kind": "foreground_bash", "task": "printf 42"}, false))
			if failure == "revoked" {
				assets.afterIngest = func() { store.revoked = true }
			}
			raw := invoke(t, c, "computer_task_artifact", map[string]any{"operation_id": r.ID}, failure != "")
			if failure == "" {
				got := parseResult(t, raw)
				sum := sha256.Sum256([]byte("42\n"))
				if got.ArtifactHash != hex.EncodeToString(sum[:]) {
					t.Fatal("artifact was not the stored terminal snapshot")
				}
			}
			if failure != "" && strings.Contains(string(raw), "artifact_hash") {
				t.Fatal("unready or revoked artifact reference disclosed")
			}
		})
	}
}
