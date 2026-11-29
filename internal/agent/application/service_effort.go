package application

import (
	"strings"

	"github.com/felinics/memoh/internal/models"
	"github.com/felinics/memoh/internal/reasoning"
)

// effortTieringModeOff is the only non-active wire value for effort tiering;
// the application keeps its own constant so the domain layer does not import
// the config package (same pattern as the sync compaction modes above).
const effortTieringModeOff = "off"

// SetEffortTiering arms or disarms the per-turn reasoning effort tiering.
// Anything other than the active mode leaves the ordinary resolution chain
// untouched.
func (s *Service) SetEffortTiering(mode string) {
	s.effortTieringMode = mode
}

// effortTieringEnabled resolves the rollout mode; the default (unset) is on.
func (s *Service) effortTieringEnabled() bool {
	return s.effortTieringMode != effortTieringModeOff
}

func (s *Service) applyRunEffortTier(reasoningConfig *models.ReasoningConfig, chatModel models.GetResponse, p baseRunConfigParams) *reasoning.TierDecision {
	// Per-turn effort tiering: decided here, once per run config, after the
	// ordinary chain has resolved the tier (which becomes the ceiling) and
	// before the SDK model captures the config. Explicit user choices — this
	// message's request or the session's remembered pair — are never touched.
	sessionEffortApplies := strings.TrimSpace(p.SessionPrefEffort) != "" &&
		strings.EqualFold(strings.TrimSpace(chatModel.ID), strings.TrimSpace(p.SessionPrefModelID))
	sessionEffort := ""
	if sessionEffortApplies {
		sessionEffort = p.SessionPrefEffort
	}
	tierDecision := applyEffortTiering(reasoningConfig, chatModel.Config.ReasoningEfforts(), effortTierInputs{
		Enabled:         s.effortTieringEnabled(),
		SessionType:     p.SessionType,
		InputText:       p.TurnInputText,
		Attachments:     p.TurnAttachments,
		RequestedEffort: p.ReasoningEffort,
		SessionEffort:   sessionEffort,
	})
	return tierDecision
}
