package computertarget

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func batchFixtureProgress() BatchProgress {
	return BatchProgress{Attempt: strings.Repeat("a", 32), Generation: strings.Repeat("b", 32), RequestHash: strings.Repeat("c", 64), PiSessionID: strings.Repeat("d", 64), WorkspaceID: "w-synthetic", PaneID: "p-synthetic", TerminalID: "terminal-synthetic"}
}

func TestBatchLayoutRejectsUnsupportedVersionAndPaths(t *testing.T) {
	for _, modify := range []func(*BatchProgress){
		func(p *BatchProgress) { p.LayoutVersion = BatchLayoutVersion + 1 },
		func(p *BatchProgress) { p.LayoutVersion = -1 },
		func(p *BatchProgress) { p.Attempt = "../another-attempt" },
		func(p *BatchProgress) { p.PiSessionID = `..\another-session` },
	} {
		p := batchFixtureProgress()
		modify(&p)
		if p.valid() {
			t.Fatal("invalid layout accepted")
		}
		if _, err := resolveBatchLayout(p); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("resolver accepted unsupported layout: %v", err)
		}
		if _, err := batchReadScript(p, Target{}, "receipt.json", 0, batchReceiptBytes, strings.Repeat("1", 32)); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("reader accepted unsupported layout: %v", err)
		}
	}
	for _, name := range []string{"../receipt.json", `..\receipt.json`, "prompt.txt", "/stdout.jsonl"} {
		if _, err := batchReadScript(batchFixtureProgress(), Target{}, name, 0, 1, strings.Repeat("1", 32)); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("reader accepted a non-result file: %v", err)
		}
	}
}

func readBatchFixture(t *testing.T, path string) []byte {
	t.Helper()
	//nolint:gosec // Test-owned synthetic path below t.TempDir only.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
