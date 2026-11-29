package computertask

import (
	"context"
	"strings"

	"github.com/felinics/memoh/internal/toolcontext"
)

// ModelSelectionError is returned before any durable claim or dispatch when a
// herdr_pi_task request carries no model id or an id absent from the live
// Magpie catalog. The current catalog travels with the error; the server never
// selects, defaults or substitutes a model on the caller's behalf.
type ModelSelectionError struct {
	Models []PiModel
}

func (e *ModelSelectionError) Error() string {
	ids := make([]string, 0, len(e.Models))
	for _, m := range e.Models {
		ids = append(ids, m.ID)
	}
	return "model selection required: pass model with one id from the current available model list: [" + strings.Join(ids, ", ") + "]"
}

// WithPiModelList injects the live Magpie catalog reader. It reuses the
// server's existing saved-provider wiring; no new provider or key surface.
func (s *Service) WithPiModelList(list PiModelList) *Service {
	s.piModelList = list
	return s
}

// piModelSnapshot validates the requested model against the live catalog.
// It never substitutes a model.
func (s *Service) piModelSnapshot(ctx context.Context, requested string) (PiModel, error) {
	if s.piModelList == nil {
		return PiModel{}, &ModelSelectionError{}
	}
	models, err := s.piModelList(ctx)
	if err != nil {
		return PiModel{}, err
	}
	if m, ok := findPiModel(models, requested); ok {
		return m, nil
	}
	return PiModel{}, &ModelSelectionError{Models: models}
}

func findPiModel(catalog []PiModel, requested string) (PiModel, bool) {
	for _, m := range catalog {
		if m.ID == requested {
			return m, true
		}
	}
	return PiModel{}, false
}

// listedTargets is the computer_targets view: the capability listing plus the
// live model catalog on agent-task-capable targets. A catalog that cannot be
// read is omitted, not guessed; submission itself still requires a readable
// catalog.
func (s *Service) listedTargets(ctx context.Context, b toolcontext.ComputerBinding) ([]Target, error) {
	items, err := s.targets(ctx, b)
	if err != nil || s.piModelList == nil {
		return items, err
	}
	need := false
	for _, item := range items {
		for _, capability := range item.Capabilities {
			if capability == "herdr_pi_task" {
				need = true
			}
		}
	}
	if !need {
		return items, nil
	}
	models, err := s.piModelList(ctx)
	if err != nil {
		return items, nil
	}
	for i := range items {
		for _, capability := range items[i].Capabilities {
			if capability == "herdr_pi_task" {
				items[i].AvailableModels = models
			}
		}
	}
	return items, nil
}
