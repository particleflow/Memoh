package deliverymeta

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestBoundedFilePlanIdentity(t *testing.T) {
	task := Task{OperationID: uuid.NewString(), BotID: uuid.NewString(), UserID: uuid.NewString(), SessionID: uuid.NewString(), TargetID: uuid.NewString(), RunID: "fixture", Attempt: strings.Repeat("a", 32), Generation: strings.Repeat("b", 32), RootHash: RootHash(`C:\Fixture`)}
	artifacts := []Artifact{{SourceRef: "one", Mime: "text/plain"}, {SourceRef: "two", Mime: "text/plain"}}
	p := Plan{Version: 2, Task: task, Artifacts: artifacts}
	if !p.Valid() || p.DeliveryID() != "" {
		t.Fatal("group treated as one upload")
	}
	files := p.FilePlans()
	p.Artifacts = []Artifact{artifacts[1], artifacts[0]}
	reordered := p.FilePlans()
	if len(files) != 2 || files[0].DeliveryID() != reordered[1].DeliveryID() || files[0].DeliveryID() == files[1].DeliveryID() {
		t.Fatal("unstable per-file identity")
	}
	if (Closed{Plan: p, Closed: true, SHA256: strings.Repeat("c", 64), SizeBytes: 7}).Valid() {
		t.Fatal("group accepted by single-file decoder")
	}
	for _, bad := range [][]Artifact{nil, {}, {artifacts[0], artifacts[0]}, {artifacts[0], {SourceRef: "ONE", Mime: "text/plain"}}} {
		if ValidArtifacts(bad) {
			t.Fatal("invalid group accepted")
		}
	}
	all := make([]Artifact, MaxArtifacts+1)
	for i := range all {
		all[i] = Artifact{SourceRef: fmt.Sprintf("file_%d", i), Mime: "text/plain"}
	}
	if !ValidArtifacts(all[:MaxArtifacts]) || ValidArtifacts(all) {
		t.Fatal("16/17 boundary")
	}
	p.Version = 1
	p.Artifact = artifacts[0]
	if p.Valid() {
		t.Fatal("ambiguous single/group accepted")
	}
}

func TestResultRef(t *testing.T) {
	task := Task{OperationID: uuid.NewString(), BotID: uuid.NewString(), UserID: uuid.NewString(), SessionID: uuid.NewString(), TargetID: uuid.NewString(), RunID: "fixture", Attempt: strings.Repeat("a", 32), Generation: strings.Repeat("b", 32), RootHash: RootHash(`C:\Fixture`)}
	for _, tt := range []struct {
		name  string
		ref   string
		valid bool
	}{
		{"flat", "a.txt", true},
		{"nested", task.BotID + "/" + task.TargetID + "/2026-11-29/result.txt", true},
		{"empty segment", "a//b", false},
		{"leading slash", "/a", false},
		{"trailing slash", "a/", false},
		{"backslash", `a\b`, false},
		{"dot", "a/./b", false},
		{"dot dot", "a/../b", false},
		{"device", "CON/x.txt", false},
		{"trailing dot", "x./y", false},
		{"segment too long", strings.Repeat("a", 65) + "/b", false},
		{"ref too long", strings.Repeat(strings.Repeat("a", 60)+"/", 3) + strings.Repeat("b", 58), false},
		{"too many segments", "a/b/c/d/e/f/g/h/i", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := ValidResultRef(tt.ref); got != tt.valid {
				t.Errorf("ValidResultRef(%q) = %t, want %t", tt.ref, got, tt.valid)
			}
			plan := Plan{Version: 1, Task: task, Artifact: Artifact{SourceRef: tt.ref, Mime: "text/plain"}}
			if got := plan.Valid(); got != tt.valid {
				t.Errorf("Plan.Valid() = %t, want %t", got, tt.valid)
			}
		})
	}
	artifacts := []Artifact{{SourceRef: "a/result.txt", Mime: "text/plain"}, {SourceRef: "b/result.txt", Mime: "text/plain"}, {SourceRef: "a/other.txt", Mime: "text/plain"}}
	plan := Plan{Version: 2, Task: task, Artifacts: artifacts}
	if !plan.Valid() {
		t.Error("relative-path group rejected")
	}
	artifacts[2].SourceRef = "A/RESULT.TXT"
	if plan.Valid() {
		t.Error("case alias in relative-path group accepted")
	}
	if got := InvalidArtifactsField([]Artifact{{SourceRef: "a/b", Mime: "text/plain"}}); got != "artifacts[0].source_ref" {
		t.Errorf("submission declaration mismatch: %q", got)
	}
}
