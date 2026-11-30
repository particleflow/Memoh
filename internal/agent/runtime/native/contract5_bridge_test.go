package native

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

type contractBridge struct {
	sent                            []string
	mismatch, drop, sessions, folds int
	diffs                           []contractDiff
}
type contractDiff struct {
	index, offset, old, new int
	field                   string
}

// Keep an independent copy of the dispatched rows. A fold is recognized by
// its fresh summary and the unchanged suffix, independently of runtime events.
func (b *contractBridge) dispatch(rows []string) {
	defer func() { b.sent = slices.Clone(rows) }()
	if b.sent == nil {
		b.sessions++
		return
	}
	for i, row := range rows {
		if !strings.Contains(row, "[Compressed conversation section]") || slices.Contains(b.sent, row) {
			continue
		}
		for n := 0; n <= len(b.sent); n++ {
			suffix := b.sent[n:]
			if len(suffix) > 0 && len(rows)-i-1 >= len(suffix) && slices.Equal(suffix, rows[i+1:i+1+len(suffix)]) {
				b.folds++
				return
			}
		}
	}
	for i, old := range b.sent {
		var next string
		if i < len(rows) {
			next = rows[i]
			if old == next {
				continue
			}
		}
		off := 0
		for off < min(len(old), len(next)) && old[off] == next[off] {
			off++
		}
		field := "content"
		if i >= len(rows) {
			field = "missing_actual"
		}
		b.diffs = append(b.diffs, contractDiff{i, off, len(old), len(next), field})
		b.mismatch++
		b.drop++
		b.sessions++
		return
	}
}

func contractBridgeRun(tr contractTrace) contractBridge {
	var b contractBridge
	for _, req := range tr.requests {
		b.dispatch(req)
	}
	return b
}

func contractNoDiff(t *testing.T, b contractBridge) {
	t.Helper()
	if len(b.diffs) > 0 {
		d := b.diffs[0]
		t.Fatalf("first_diff index=%d field=%q offset=%d expected_len=%d actual_len=%d", d.index, d.field, d.offset, d.old, d.new)
	}
}

// Contract 5.1; FINAL-ROOT-CAUSE. Ordinary and background steps preserve the live session.
func TestContract5_LiveEvents(t *testing.T) {
	for _, scene := range []string{"ordinary", "background"} {
		t.Run(scene, func(t *testing.T) {
			contractModes(t, func(t *testing.T, m string) {
				b := contractBridgeRun(contractRun(t, m, scene))
				if b.mismatch != 0 || b.drop != 0 || b.sessions != 1 {
					t.Fatalf("history_mismatch=%d drop_live=%d session_new_after_first=%d", b.mismatch, b.drop, b.sessions-1)
				}
			})
		})
	}
}

// Contract 5.2; acceptance.py lines 16-21. Green: independent sent-history snapshots remain byte-identical across ordinary dispatches.
func TestContract5_FirstDiff(t *testing.T) {
	contractModes(t, func(t *testing.T, m string) { contractNoDiff(t, contractBridgeRun(contractRun(t, m, "ordinary"))) })
}

// Contract 5.3; T2 and FINAL-ROOT-CAUSE. Green: bridge recognizes the explicit summary and subsequent requests append to its new prefix.
func TestContract5_Fold(t *testing.T) {
	contractModes(t, func(t *testing.T, m string) {
		tr := contractRun(t, m, "fold")
		var b contractBridge
		for i, req := range tr.requests {
			before := b.folds
			b.dispatch(req)
			if (b.folds > before) != slices.Contains(tr.folds, i) {
				t.Fatalf("bridge fold at request %d disagrees with runtime event %v", i+1, tr.folds)
			}
		}
		if b.folds != 1 || b.sessions != 1 {
			t.Fatalf("folds=%d sessions=%d", b.folds, b.sessions)
		}
		contractNoDiff(t, b)
	})
}

// Bridge fixture self-check: feed synthetic rewrites into the fixture and verify each recorded difference and session drop.
func TestContract5_IncidentRewrite(t *testing.T) {
	data, err := os.ReadFile("testdata/contract5_first_diff.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Step, Index, Offset     int
		Old                     int `json:"expected_len"`
		New                     int `json:"actual_len"`
		Stub, Tool, Role, Field string
		Block                   string `json:"block_type"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) != 17 {
		t.Fatalf("incident cases=%d", len(cases))
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("step_%02d_%s", c.Step, c.Tool), func(t *testing.T) {
			wrap := func(text string) string {
				data, _ := json.Marshal([]map[string]string{{"text": text, "type": "text"}})
				return string(data)
			}
			if c.Role != "user" || c.Block != "tool_result" || c.Field != "content" {
				t.Fatalf("unexpected evidence shape: %s/%s/%s", c.Role, c.Block, c.Field)
			}
			rows := make([]string, c.Index+8)
			for i := range rows {
				rows[i] = fmt.Sprintf("stable row %d", i)
			}
			rows[c.Index] = wrap(strings.Repeat("x", c.Old-len(wrap(""))))
			var b contractBridge
			b.dispatch(rows)
			rows[c.Index] = wrap(c.Stub)
			b.dispatch(rows)
			want := contractDiff{c.Index, c.Offset, c.Old, c.New, c.Field}
			if len(b.diffs) != 1 || b.diffs[0] != want {
				t.Fatalf("fixture failed to reproduce evidence: got %+v want %+v", b.diffs, want)
			}
			if b.mismatch != 1 || b.drop != 1 || b.sessions != 2 {
				t.Fatalf("rewrite events: %+v", b)
			}
		})
	}
}
