package tools

import (
	"strings"

	"github.com/felinics/memoh/internal/reasoning"
)

// SetEffortTiering arms or disarms per-turn effort tiering for subagent
// spawns. Unarmed (the zero value on a bare struct), spawns keep the ordinary
// resolution; the server wires this from the same agent config as the chat
// path.
func (p *SpawnProvider) SetEffortTiering(enabled bool) {
	p.effortTiering = enabled
}

// applyEffortTieringForSubagent is the spawn-path slice of the turn-type
// tiering table: subagent turns always select low. The clamp never raises the
// resolved effort, and models that cannot express a weaker tier are untouched.
func applyEffortTieringForSubagent(resolved *reasoning.Config, advertised []string) {
	if resolved == nil || !resolved.Active {
		return
	}
	ceiling := strings.TrimSpace(resolved.Effort)
	if ceiling == "" {
		return
	}
	if sent, ok := reasoning.DownshiftTier(reasoning.EffortLow, ceiling, advertised); ok {
		resolved.Effort = sent
	}
}
