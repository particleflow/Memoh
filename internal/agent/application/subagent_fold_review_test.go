package application

import (
	"context"
	"strings"
	"testing"

	sdk "github.com/felinics/twilight/sdk"
	"github.com/google/uuid"

	"github.com/felinics/memoh/internal/agent/context/compaction"
	history "github.com/felinics/memoh/internal/agent/context/history"
	"github.com/felinics/memoh/internal/agent/runtime/native"
	tools "github.com/felinics/memoh/internal/agent/tool"
	"github.com/felinics/memoh/internal/agent/toolexec"
	"github.com/felinics/memoh/internal/agent/turn"
	"github.com/felinics/memoh/internal/apperror"
	"github.com/felinics/memoh/internal/chat/checkpoint"
	message "github.com/felinics/memoh/internal/chat/message"
	"github.com/felinics/memoh/internal/contextview"
	"github.com/felinics/memoh/internal/runtimefence"
)

type observedChildFold struct {
	*compaction.Service
	reason compaction.Reason
	passes int
}

func (o *observedChildFold) Fold(ctx context.Context, e compaction.Event) ([]compaction.Pass, error) {
	p, err := o.Service.Fold(ctx, e)
	o.reason = compaction.ReasonOf(err)
	o.passes += len(p)
	return p, err
}

func TestSubagentFoldNextTaskPostgres(t *testing.T) {
	claims, ctx, _ := presencePostgresFixture(t)
	h := claims.handle
	ctx = withSubagentRunHandle(runtimefence.WithContext(ctx, runtimefence.Fence{BotID: h.BotID, SessionID: h.SessionID, Token: h.FencingToken}), h)
	s, _ := newControllerPolicyService(t)
	ms := message.NewService(s.logger, claims.queries)
	s.messageService = ms
	s.checkpoints = checkpoint.NewStore(s.logger, claims.queries)
	observed := &observedChildFold{Service: compaction.NewService(s.logger, claims.queries)}
	s.compactionService = observed
	adapter := native.NewSpawnAdapter(native.New(native.Deps{ContextViewApplier: contextview.ProviderRunConfigApplier(s.logger)}))
	adapter.SetRunBinder(s.BindSubagentRun)
	adapter.SetFailureTranslator(s.SubagentFailure)
	write := func(text string) string {
		t.Helper()
		content, err := history.MarshalStoredSDKMessage(sdk.UserMessage(text))
		if err != nil {
			t.Fatal(err)
		}
		row, err := ms.Persist(ctx, message.PersistInput{BotID: h.BotID, SessionID: h.SessionID, Role: "user", Content: content})
		if err != nil {
			t.Fatal(err)
		}
		return row.ID
	}
	var previous string
	for task := 1; task <= 2; task++ {
		for i := 0; i < 12; i++ {
			write(strings.Repeat("long history ", 440))
		}
		id := write("current")
		cfg := tools.SpawnRunConfig{RunID: h.RunID, TurnRequestMessageID: id, Query: "current", Model: &sdk.Model{ID: "child", Provider: abortAlignmentProvider{complete: true}}, ContextBudgetMaxTokens: 4200, ModelMaxOutputTokens: 200, Identity: tools.SpawnIdentity{BotID: h.BotID, SessionID: h.SessionID, IsSubagent: true}}
		rows, err := s.LoadSubagentHistory(ctx, h.SessionID, id)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			cfg.Messages = append(cfg.Messages, row.Message)
			cfg.HistorySources = append(cfg.HistorySources, row.Source)
		}
		before := observed.passes
		result, err := adapter.GenerateWithWatchdog(ctx, cfg, func() {})
		if err != nil {
			t.Fatalf("task=%d public=%s reason=%s error=%v", task, apperror.CodeOf(err), observed.reason, err)
		}
		held, err := s.checkpoints.Active(ctx, h.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		if result.Text != "done" || observed.passes <= before || held.ID == "" || held.ID == previous {
			t.Fatalf("task=%d result=%q passes=%d checkpoint=%s", task, result.Text, observed.passes-before, held.ID)
		}
		previous = held.ID
		t.Logf("task=%d result=%q committed_passes=%d", task, result.Text, observed.passes-before)
	}
}

// Observe the provenance returned by the actual runtime splice as well as its input.
type childSourceSplice struct {
	switchRunner
	after []compaction.Source
}

func (r *childSourceSplice) Fold(ctx context.Context, event compaction.Event) ([]compaction.Pass, error) {
	apply := event.Apply
	event.Apply = func(pass compaction.Pass) (sdk.Request, []compaction.Source) {
		request, sources := apply(pass)
		r.after = sources
		return request, sources
	}
	return r.switchRunner.Fold(ctx, event)
}

func TestSubagentFoldSameContentSources(t *testing.T) {
	s, _ := newControllerPolicyService(t)
	s.messageService = &recordingStepPersister{recordingMessageService: &recordingMessageService{}}
	runner := &childSourceSplice{}
	s.compactionService = runner
	adapter := native.NewSpawnAdapter(native.New(native.Deps{ContextViewApplier: contextview.ProviderRunConfigApplier(s.logger)}))
	adapter.SetRunBinder(s.BindSubagentRun)
	bot, session := uuid.NewString(), uuid.NewString()
	ctx := subagentRunContext(bot, session, 1)
	h, _ := SubagentRunHandleFromContext(ctx)
	query := "same"
	user := sdk.UserMessage(query)
	call := sdk.Message{Role: sdk.MessageRoleAssistant, Content: []sdk.MessagePart{sdk.ToolCallPart{ToolCallID: "call", ToolName: "effect", Input: toolexec.ArgumentsFromValue(map[string]any{})}}}
	result := sdk.ToolMessage(sdk.ToolResultPart{ToolCallID: "call", ToolName: "effect", Result: toolexec.OutputFromValue("same")})
	ids := []string{"", "", "", uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()}
	input := uuid.NewString()
	cfg := tools.SpawnRunConfig{RunID: h.RunID, TurnRequestMessageID: input, Query: query, Messages: []sdk.Message{user, call, result, user, call, result, sdk.AssistantMessage(strings.Repeat("long ", 4000))}, HistorySources: childTestSources(ids), Model: &sdk.Model{ID: "child", Provider: abortAlignmentProvider{complete: true}}, ContextBudgetMaxTokens: 1200, ModelMaxOutputTokens: 100, Identity: tools.SpawnIdentity{BotID: bot, SessionID: session, IsSubagent: true}}
	runner.passes = []compaction.Pass{{SummaryID: uuid.NewString(), Summary: "summary", Order: []int{0, 1, 2, -1, 7}}}
	_, err := adapter.GenerateWithWatchdog(ctx, cfg, func() {})
	if err != nil {
		t.Errorf("dispatch: %v", err)
	}
	if len(runner.event.Sources) != 8 {
		t.Fatalf("sources=%+v", runner.event.Sources)
	}
	for i, want := range append(ids, input) {
		src := runner.event.Sources[i]
		got := ""
		if len(src.Sources) > 0 {
			got = src.Sources[0].ID
		}
		if got != want || src.Anchor != (i == 7) {
			t.Errorf("position=%d source=%q want=%q anchor=%t", i, got, want, src.Anchor)
		}
	}
	if len(runner.after) != 5 {
		t.Fatalf("after splice: %+v", runner.after)
	}
	for i, p := range runner.after[:3] {
		if len(p.Sources) != 0 || p.Anchor {
			t.Errorf("parent after splice position=%d sources=%+v", i, p)
		}
	}
	summary, anchor := runner.after[3], runner.after[4]
	if len(summary.Sources) != 1 || summary.Sources[0].Kind != "summary" || summary.Sources[0].ID != runner.passes[0].SummaryID || len(anchor.Sources) != 1 || anchor.Sources[0].ID != input || !anchor.Anchor {
		t.Fatalf("after splice summary=%+v input=%+v", summary, anchor)
	}
}

func childTestSources(ids []string) []turn.ContextMessageSource {
	sources := make([]turn.ContextMessageSource, len(ids))
	for i, id := range ids {
		if id != "" {
			sources[i] = turn.ContextMessageSource{Kind: "history", ID: id}
		}
	}
	return sources
}
