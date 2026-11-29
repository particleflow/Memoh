package native

import (
	"fmt"
	"slices"
	"strings"

	sdk "github.com/felinics/twilight/sdk"

	contextfrag "github.com/felinics/memoh/internal/agent/context/fragment"
)

func (cfg RunConfig) backgroundSummaryForRun() *backgroundSummaryState {
	if cfg.BackgroundManager != nil && cfg.backgroundSummary == nil {
		return &backgroundSummaryState{}
	}
	return cfg.backgroundSummary
}

func backgroundSummaryMessage(summary string) sdk.Message {
	return sdk.UserMessage(contextfrag.BackgroundSummaryMessagePrefix + summary)
}

// The run carries this observation through retries and folded dispatches.
type backgroundSummaryState struct {
	started    bool
	ids        []string
	hasCarrier bool
}

func (s *backgroundSummaryState) update(cfg RunConfig, p *sdk.Request) {
	ids, summary := cfg.BackgroundManager.RunningTasksSnapshot(cfg.Identity.BotID, cfg.Identity.SessionID)
	if slices.Equal(ids, s.ids) {
		return
	}
	if len(ids) == 0 {
		summary = "No background tasks are running."
	}
	summary = strings.TrimSpace(summary)
	if s.hasCarrier {
		summary = "This update supersedes earlier background task updates.\n" + summary
	}
	s.hasCarrier = true
	cfg.ContextMutations.Record(contextfrag.MutationBackgroundSummary, fmt.Sprintf("bytes=%d", len(summary)))
	p.Messages = append(p.Messages, backgroundSummaryMessage(summary))
	s.ids = ids
}
