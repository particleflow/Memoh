package transferclient

import (
	"bytes"
	"encoding/json"
	"errors"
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
	enqueue := func(records ...deliverymeta.Closed) (ProducerPageResult, error) {
		t.Helper()
		raw, err := json.Marshal(deliverymeta.ClosedPage{Version: 1, Files: records})
		if err != nil {
			t.Fatal(err)
		}
		return EnqueueProducerPage(t.Context(), getenv, "fixture", taskSourceLimits, bytes.NewReader(raw), nil, time.Now())
	}
	for _, ref := range []string{first.Artifact.SourceRef, "A/B/RESULT.TXT"} {
		duplicate := first
		duplicate.Artifact.SourceRef = ref
		if got, err := enqueue(first, second, duplicate); !errors.Is(err, ErrInvalid) || len(got.Files) != 0 {
			t.Fatalf("duplicate reference %q did not reject the page: %v, %v", ref, got, err)
		}
	}
	got, err := enqueue(first, second)
	if err != nil || len(got.Files) != 2 {
		t.Fatalf("register relative references: %v, %v", got, err)
	}
	if !got.Files[0].Registered || got.Files[0].DeliveryID != first.DeliveryID() || !got.Files[1].Registered || got.Files[1].DeliveryID != second.DeliveryID() {
		t.Fatalf("relative references lost their delivery IDs: %v", got)
	}
}
