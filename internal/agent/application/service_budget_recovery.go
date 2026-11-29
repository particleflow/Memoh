package application

import (
	"context"
	"fmt"

	contextfrag "github.com/felinics/memoh/internal/agent/context/fragment"
	"github.com/felinics/memoh/internal/agent/runtime/native"
	"github.com/felinics/memoh/internal/agent/turn"
)

// pauseIdleDuringBudgetRecovery pauses the watchdog while the run recovers
// its context budget, work that owns its bound: a compaction fork request
// ends after as long a silence as the watchdog allows a model request.
func pauseIdleDuringBudgetRecovery(cfg native.RunConfig, idle *idleCancel) native.RunConfig {
	cfg.ModelIdleWindow = idle.modelWindow()
	if switchContext := cfg.SwitchContext; switchContext != nil {
		cfg.SwitchContext = func(ctx context.Context, sw native.ContextSwitch) (string, error) {
			idle.Pause()
			defer idle.Resume()
			return switchContext(ctx, sw)
		}
	}
	if recoverBudget := cfg.RecoverContextBudget; recoverBudget != nil {
		cfg.RecoverContextBudget = func(ctx context.Context, cfg native.RunConfig) (native.RunConfig, bool, error) {
			idle.Pause()
			defer idle.Resume()
			return recoverBudget(ctx, cfg)
		}
	}
	return cfg
}

func (s *Service) recoverDiscussContextBudget(ctx context.Context, cmd turn.StartTurnCommand, admitted []turn.DiscussMessage, modelID string, cfg native.RunConfig, compacted *bool) (native.RunConfig, bool, error) {
	plan := cfg.ContextManifest.BudgetPlan
	if plan == nil || ctx.Err() != nil {
		return cfg, false, nil
	}
	batch := make(map[string]turn.ContextMessageSource)
	newestTokens := 0
	for _, message := range admitted {
		if message.Source != nil && message.Source.Current {
			batch[message.Source.ID] = *message.Source
			newestTokens = discussMessageTokens(message)
		}
	}
	// An armed run folds its own request before its first step; only input
	// Channel left out of the request is compacted from rows first.
	if *compacted || cfg.SwitchContext != nil && len(cmd.DiscussOmittedSources) == 0 {
		return cfg, false, nil
	}
	// The batch stays where it is, newest first while it leaves the summary
	// room, and is priced with the rest of what the history renders.
	var protected []turn.ContextMessageSource
	available, pressure := plan.HistoryBudget, 0
	for _, frag := range cfg.ContextSourceFrags {
		source, inBatch := batch[frag.Provenance.SourceID]
		if inBatch {
			protected = append(protected, source)
		}
		switch {
		case frag.Slot == contextfrag.SlotSystem:
		case frag.Slot == contextfrag.SlotCurrentUser || frag.Kind == contextfrag.KindCurrentUserMessage:
			if inBatch {
				available += contextfrag.ResolveProviderBudgetFragTokens(frag)
			}
		case frag.Kind == contextfrag.KindConversationSummary || (frag.Slot == contextfrag.SlotHistory && frag.Kind == contextfrag.KindConversationEvent):
			pressure += contextfrag.ResolveProviderBudgetFragTokens(frag)
		default:
			available -= contextfrag.ResolveProviderBudgetFragTokens(frag)
		}
	}
	originalHistory := max(0, cmd.DiscussContextTokens-newestTokens)
	pressure = max(pressure, contextfrag.ProviderBudgetTokensFromBytes(int(contextfrag.BudgetBytesForTokens(originalHistory))))
	if pressure <= available && len(cmd.DiscussOmittedSources) == 0 {
		return cfg, false, nil
	}
	if available <= 0 {
		if len(cmd.DiscussOmittedSources) > 0 {
			return cfg, false, fmt.Errorf("%w: no history room for input Channel omitted", contextfrag.ErrBudgetUnsatisfied)
		}
		return cfg, false, nil
	}
	*compacted = true
	recovery := ChatRequest{BotID: cmd.BotID, ChatID: cmd.BotID, ThreadID: cmd.ThreadID, RunID: cfg.RunID, discussCurrentSources: protected}
	if err := s.compactForBudget(ctx, recovery, pressure, available, modelID); err != nil {
		return cfg, false, fmt.Errorf("%w: %w", contextfrag.ErrBudgetUnsatisfied, err)
	}
	return cfg, false, native.ErrContextRecompose
}
