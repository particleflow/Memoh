package catalogsync

import (
	"reflect"
	"testing"
)

func TestThinkingMapsCatalogReasoningDeclaration(t *testing.T) {
	for _, tc := range []struct {
		name        string
		reasoning   *bool
		levels      []string
		modelID     string
		wantMode    string
		wantEfforts []string
	}{
		{"unstated declares nothing", nil, []string{"low"}, "group/fast-iteration-response", "", nil},
		{"false is none and carries no tiers", boolPtr(false), []string{"low"}, "group/fast-iteration-response", "none", nil},
		{"true with tiers is toggle", boolPtr(true), []string{"low", "high", "max"}, "group/fast-iteration-response", "toggle", []string{"low", "high", "max"}},
		{"legacy none normalizes to disable", boolPtr(true), []string{"none", "low"}, "vendor/model", "toggle", []string{"disable", "low"}},
		{"none and disable collapse", boolPtr(true), []string{"none", "disable"}, "vendor/model", "toggle", []string{"disable"}},
		{"undeclarable tiers are dropped, order and duplicates kept", boolPtr(true), []string{"max", "ultra", "low", "low", "high", "enabled"}, "vendor/model", "toggle", []string{"max", "low", "high", "enabled"}},
		{"true without tiers declares nothing", boolPtr(true), nil, "vendor/model", "", nil},
		{"true with empty tiers declares nothing", boolPtr(true), []string{}, "vendor/model", "", nil},
		{"true with only undeclarable tiers declares nothing", boolPtr(true), []string{"ultra"}, "vendor/model", "", nil},
		{"adaptive id keeps adaptive", boolPtr(true), []string{"low"}, "anthropic/claude-sonnet-5", "adaptive", []string{"low"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mode, efforts := Thinking(tc.reasoning, tc.levels, tc.modelID)
			if mode != tc.wantMode || !reflect.DeepEqual(efforts, tc.wantEfforts) {
				t.Fatalf("Thinking(%v, %v, %q) = (%q, %v), want (%q, %v)", tc.reasoning, tc.levels, tc.modelID, mode, efforts, tc.wantMode, tc.wantEfforts)
			}
		})
	}
}

func boolPtr(v bool) *bool { return &v }
