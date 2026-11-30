package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/felinics/memoh/internal/deliverymeta"
	"github.com/felinics/memoh/internal/transferclient"
)

type registeredResult struct {
	DeliveryID string `json:"delivery_id"`
	Registered bool   `json:"registered"`
}

func TestCLIProducerPageChild(_ *testing.T) {
	if os.Getenv("MEMOH_PAGE_CHILD") != "1" {
		return
	}
	os.Exit(runCommand([]string{"-action", "enqueue-result"}, os.Stdin, os.Stdout, os.Stderr, os.Getenv, nil, time.Now))
}

func TestCLIPathProducerPagesRestartAndPartialFailure(t *testing.T) {
	for _, missing := range []int{0, 7} {
		t.Run(strconv.Itoa(missing), func(t *testing.T) {
			root := cliPrivateRoot(t)
			config, state, source := filepath.Join(root, "config"), filepath.Join(root, "state"), filepath.Join(root, "source")
			for _, path := range []string{config, state, source} {
				if err := cliFixtureDir(path); err != nil {
					t.Fatal(err)
				}
			}
			write := func(path string, data []byte) {
				t.Helper()
				if err := cliFixtureWrite(path, data); err != nil {
					t.Fatal(err)
				}
			}
			settings, _ := json.Marshal(map[string]any{"version": 1, "origin": "https://fixture.invalid/api", "source_root": source})
			write(filepath.Join(config, "transfer.json"), settings)

			data := []byte("page-source")
			sum := sha256.Sum256(data)
			task := deliverymeta.Task{OperationID: uuid.NewString(), BotID: uuid.NewString(), UserID: uuid.NewString(), SessionID: uuid.NewString(), TargetID: uuid.NewString(), RunID: "fixture", Attempt: strings.Repeat("a", 32), Generation: strings.Repeat("b", 32), RootHash: deliverymeta.RootHash(source)}
			files := make([]deliverymeta.Closed, deliverymeta.MaxArtifacts+2)
			for i := range files {
				files[i] = deliverymeta.Closed{UploadToken: "mtr_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", Plan: deliverymeta.Plan{Version: 1, Task: task, Artifact: deliverymeta.Artifact{SourceRef: fmt.Sprintf("file_%02d", i), Mime: "text/plain"}}, Closed: true, SHA256: hex.EncodeToString(sum[:]), SizeBytes: int64(len(data))}
				if i != missing {
					write(filepath.Join(source, files[i].Artifact.SourceRef), data)
				}
			}
			invoke := func(page []deliverymeta.Closed, want int) []registeredResult {
				t.Helper()
				var result []registeredResult
				code := 0
				for _, file := range page {
					raw, _ := json.Marshal(file)
					cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCLIProducerPageChild$")
					cmd.Env = append(os.Environ(), "MEMOH_PAGE_CHILD=1", "HERDR_PLUGIN_CONFIG_DIR="+config, "HERDR_PLUGIN_STATE_DIR="+state)
					cmd.Stdin = bytes.NewReader(raw)
					var out, stderr bytes.Buffer
					cmd.Stdout, cmd.Stderr = &out, &stderr
					_ = cmd.Run()
					if cmd.ProcessState == nil {
						t.Fatal("result process did not start")
					}
					code = max(code, cmd.ProcessState.ExitCode())
					for _, private := range []string{source, "synthetic-page-device", "fixture.invalid"} {
						if bytes.Contains(out.Bytes(), []byte(private)) || bytes.Contains(stderr.Bytes(), []byte(private)) {
							t.Fatal("private metadata leaked")
						}
					}
					item := registeredResult{DeliveryID: file.DeliveryID()}
					if json.Unmarshal(out.Bytes(), &item) != nil {
						t.Fatal("invalid output")
					}
					result = append(result, item)
				}
				if code != want {
					t.Fatalf("result process exit: %d, want %d", code, want)
				}
				return result
			}
			first := invoke(files[:deliverymeta.MaxArtifacts], 1)
			if len(first) != deliverymeta.MaxArtifacts {
				t.Fatal("independent files were skipped")
			}
			for i, item := range first {
				if item.Registered != (i != missing) || item.DeliveryID != files[i].DeliveryID() {
					t.Fatal("partial page lost identity", i)
				}
			}
			second := invoke(files[deliverymeta.MaxArtifacts:], 0)
			if len(second) != 2 || !second[1].Registered {
				t.Fatal("second page blocked by total count")
			}
			write(filepath.Join(source, files[missing].Artifact.SourceRef), data)
			invoke(files[:deliverymeta.MaxArtifacts], 0)
			// A fresh process replays the same registered metadata even if a source
			// is now absent. Index/transfer will separately report source_missing.
			if err := os.Remove(filepath.Join(source, files[17].Artifact.SourceRef)); err != nil {
				t.Fatal(err)
			}
			replayed := invoke(files[deliverymeta.MaxArtifacts:], 0)
			if !replayed[1].Registered {
				t.Fatal("restart re-admitted missing source")
			}
			conflict := append([]deliverymeta.Closed(nil), files[:deliverymeta.MaxArtifacts]...)
			conflict[0].SHA256 = strings.Repeat("0", 64)
			invoke(conflict, 1)
			invoke(files[:deliverymeta.MaxArtifacts], 0)
			getenv := func(k string) string {
				if k == "HERDR_PLUGIN_CONFIG_DIR" {
					return config
				}
				if k == "HERDR_PLUGIN_STATE_DIR" {
					return state
				}
				return ""
			}
			limits, err := transferclient.LoadHostQueueLimits(getenv)
			if err != nil {
				t.Fatal(err)
			}
			q, err := transferclient.OpenHerdrQueue(getenv, "native-profile-v1", limits)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = q.Close() }()
			for _, file := range files {
				r, err := q.Inspect(file.DeliveryID())
				if err != nil || !r.Registered || r.Job.Spec.SHA256 != file.SHA256 || r.Admitted || r.Job.ReceiptID != "" {
					t.Fatal("page replay changed original journal", err)
				}
			}
		})
	}
}
