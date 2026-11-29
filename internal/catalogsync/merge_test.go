package catalogsync

import (
	"encoding/json"
	"testing"
)

func TestMergeDiscoveryPreservesUserChangesAndUnknowns(t *testing.T) {
	current, err := NewConfig([]byte(`{"context_window":100,"compatibilities":["vision"]}`))
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]json.RawMessage
	if err = json.Unmarshal(current, &values); err != nil {
		t.Fatal(err)
	}
	values["context_window"] = json.RawMessage("222")
	delete(values, "compatibilities") // user explicitly removed this flag
	values["description"] = json.RawMessage(`"custom"`)
	current, err = json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	merged, err := Merge(current, []byte(`{"context_window":300,"compatibilities":["vision","reasoning"],"max_output_tokens":64}`))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(merged, &values); err != nil {
		t.Fatal(err)
	}
	if string(values["context_window"]) != "222" || values["compatibilities"] != nil || string(values["description"]) != `"custom"` || string(values["max_output_tokens"]) != "64" {
		t.Fatalf("merged = %s", merged)
	}
}

func TestMergeLeavesLegacyConfigurationAndUnknownFactsAlone(t *testing.T) {
	got, err := Merge([]byte(`{"description":"legacy","context_window":123}`), []byte(`{"context_window":456,"compatibilities":["vision"]}`))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err = json.Unmarshal(got, &m); err != nil {
		t.Fatal(err)
	}
	if string(m["context_window"]) != "123" || m["compatibilities"] != nil || m["catalog_discovered"] != nil {
		t.Fatalf("legacy changed: %s", got)
	}
}

func TestUserEditRemainsOwnedEvenWhenRestoredToEarlierValue(t *testing.T) {
	current, err := NewConfig([]byte(`{"context_window":100}`))
	if err != nil {
		t.Fatal(err)
	}
	edited, err := RecordUserEdits(current, []byte(`{"context_window":222}`))
	if err != nil {
		t.Fatal(err)
	}
	restored, err := RecordUserEdits(edited, []byte(`{"context_window":100}`))
	if err != nil {
		t.Fatal(err)
	}
	merged, err := Merge(restored, []byte(`{"context_window":300}`))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err = json.Unmarshal(merged, &m); err != nil {
		t.Fatal(err)
	}
	if string(m["context_window"]) != "100" {
		t.Fatalf("explicit user setting overwritten: %s", merged)
	}
}

// TestMergeKeepsExistingThinkingDeclaration covers the two keys the catalog
// sync carries for a reasoning model. A row that already declares its thinking
// mode and efforts — a hand-configured model such as zcode/GLM-5.3-Flash — keeps
// them through a sync whatever the catalog reports; only a declaration the
// catalog itself wrote follows the catalog.
func TestMergeKeepsExistingThinkingDeclaration(t *testing.T) {
	discovered := []byte(`{"context_window":200000,"thinking_mode":"toggle","reasoning_efforts":["low","high","max"]}`)
	catalogRow, err := NewConfig([]byte(`{"context_window":128000,"thinking_mode":"toggle","reasoning_efforts":["low"]}`))
	if err != nil {
		t.Fatal(err)
	}
	edited, err := RecordUserEdits(catalogRow, []byte(`{"context_window":128000,"thinking_mode":"adaptive","reasoning_efforts":["low","high"]}`))
	if err != nil {
		t.Fatal(err)
	}
	// A catalog-created row that carries a thinking declaration neither the
	// catalog wrote nor model editing recorded.
	bare, err := NewConfig([]byte(`{"context_window":128000}`))
	if err != nil {
		t.Fatal(err)
	}
	var outOfBand map[string]json.RawMessage
	if err = json.Unmarshal(bare, &outOfBand); err != nil {
		t.Fatal(err)
	}
	outOfBand["thinking_mode"] = json.RawMessage(`"adaptive"`)
	outOfBand["reasoning_efforts"] = json.RawMessage(`["low","high"]`)
	outOfBandRow, err := json.Marshal(outOfBand)
	if err != nil {
		t.Fatal(err)
	}
	kept := []struct {
		name       string
		current    []byte
		wantWindow string
	}{
		{"hand_configured_row_outside_the_catalog", []byte(`{"context_window":128000,"thinking_mode":"adaptive","reasoning_efforts":["low","high"]}`), "128000"},
		{"catalog_row_edited_by_the_user", edited, "200000"},
		{"catalog_row_with_a_declaration_the_catalog_never_wrote", outOfBandRow, "200000"},
	}
	for _, tc := range kept {
		t.Run(tc.name, func(t *testing.T) {
			merged, err := Merge(tc.current, discovered)
			if err != nil {
				t.Fatal(err)
			}
			var m map[string]json.RawMessage
			if err = json.Unmarshal(merged, &m); err != nil {
				t.Fatal(err)
			}
			if string(m["thinking_mode"]) != `"adaptive"` || string(m["reasoning_efforts"]) != `["low","high"]` || string(m["context_window"]) != tc.wantWindow {
				t.Fatalf("sync changed the stored thinking declaration: %s", merged)
			}
		})
	}
	t.Run("catalog_owned_declaration_follows_the_catalog", func(t *testing.T) {
		merged, err := Merge(catalogRow, discovered)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]json.RawMessage
		if err = json.Unmarshal(merged, &m); err != nil {
			t.Fatal(err)
		}
		if string(m["thinking_mode"]) != `"toggle"` || string(m["reasoning_efforts"]) != `["low","high","max"]` {
			t.Fatalf("catalog-owned declaration was not refreshed: %s", merged)
		}
	})
}

// TestMergeLeavesLegacyRowWithoutThinkingDeclarationAlone is the other side of
// that rule: a row the catalog never managed (no catalog_discovered) and that
// declares no thinking mode gains no declaration from a sync. The only key the
// sync writes is catalog_available.
func TestMergeLeavesLegacyRowWithoutThinkingDeclarationAlone(t *testing.T) {
	discovered := []byte(`{"context_window":200000,"thinking_mode":"toggle","reasoning_efforts":["low","high","max"]}`)
	merged, err := Merge([]byte(`{"description":"legacy","context_window":128000}`), discovered)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err = json.Unmarshal(merged, &m); err != nil {
		t.Fatal(err)
	}
	if m["thinking_mode"] != nil || m["reasoning_efforts"] != nil {
		t.Fatalf("sync added a thinking declaration to an unmanaged row: %s", merged)
	}
	if len(m) != 3 || string(m["description"]) != `"legacy"` || string(m["context_window"]) != "128000" || string(m["catalog_available"]) != "true" {
		t.Fatalf("unmanaged row must only gain catalog_available: %s", merged)
	}
}
