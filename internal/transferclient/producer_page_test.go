package transferclient

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/felinics/memoh/internal/deliverymeta"
)

func TestProducerPageRelativeRefs(t *testing.T) {
	getenv, first, _ := producerFixture(t, "https://fixture.invalid")
	cfg, err := OpenHostConfig(getenv)
	if err != nil {
		t.Fatal(err)
	}
	root := cfg.sourcePath
	_ = cfg.Close()
	second := first
	first.Artifact.SourceRef = "a/b/result.txt"
	second.Artifact.SourceRef = "a/c/result.txt"
	for _, record := range []deliverymeta.Closed{first, second} {
		path := filepath.Join(root, filepath.FromSlash(record.Artifact.SourceRef))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, record := range []deliverymeta.Closed{first, second} {
		raw, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		got, err := EnqueueProducer(t.Context(), getenv, "fixture", taskSourceLimits, bytes.NewReader(raw), nil, time.Now())
		if err != nil || !got.Registered || got.Job.DeliveryID != record.DeliveryID() {
			t.Fatal(got, err)
		}
	}
}
