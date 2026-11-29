package catalogsync

import "github.com/felinics/memoh/internal/reasoning"

// Thinking maps what a catalog entry says about reasoning onto the two model-row
// keys that describe it: the thinking mode and the declarable effort tiers.
//
// The catalog owns the facts. An entry that says nothing yields no declaration,
// so the sync never invents a mode for a model the catalog did not describe. An
// explicit false is the one "no thinking concept" a catalog can state. An
// explicit true needs at least one declarable tier to be usable; without one
// nothing is declared rather than a mode the row cannot act on. The mode comes
// from the existing bridge, so a model id the bridge reads as adaptive keeps
// that mode and its stored rows stay effective.
func Thinking(enabled *bool, levels []string, modelID string) (mode string, efforts []string) {
	if enabled == nil {
		return "", nil
	}
	if !*enabled {
		return reasoning.ModeNone, nil
	}
	// NormalizeAdvertised rewrites the legacy spelling of off and drops
	// duplicates in first-seen order.
	for _, effort := range reasoning.NormalizeAdvertised(levels) {
		if reasoning.IsDeclarable(effort) {
			efforts = append(efforts, effort)
		}
	}
	if len(efforts) == 0 {
		return "", nil
	}
	return reasoning.ResolveMode("", true, modelID), efforts
}
