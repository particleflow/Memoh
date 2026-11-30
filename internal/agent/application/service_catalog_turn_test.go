package application

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"

	tools "github.com/felinics/memoh/internal/agent/tool"
	"github.com/felinics/memoh/internal/agent/toolexec"
	"github.com/felinics/memoh/internal/db/postgres/sqlc"
	"github.com/felinics/memoh/internal/models"
	"github.com/felinics/memoh/internal/schedule"
)

type turnCatalogQueries struct{ *modelSelectionFakeQueries }

func (q turnCatalogQueries) ListModelsByProviderIDAndType(context.Context, sqlc.ListModelsByProviderIDAndTypeParams) ([]sqlc.Model, error) {
	return []sqlc.Model{q.models["first"], q.models["second"]}, nil
}

func (turnCatalogQueries) CreateSchedule(_ context.Context, p sqlc.CreateScheduleParams) (sqlc.Schedule, error) {
	return sqlc.Schedule{ModelID: p.ModelID}, nil
}

type catalogListOnlyAgent struct{ tools.SpawnAgent }

func TestNativeCatalogMembershipAcrossRequests(t *testing.T) {
	const botID = "00000000-0000-0000-0000-000000000601"
	provider := modelSelectionProviderRow(t, botID, "openai-completions", true)
	first := modelSelectionModelRow(t, "00000000-0000-0000-0000-000000000602", "first", provider.ID, models.ModelTypeChat, true)
	second := modelSelectionModelRow(t, "00000000-0000-0000-0000-000000000603", "second", provider.ID, models.ModelTypeChat, false)
	first.Config = []byte(`{"context_window":32000}`)
	second.Config = first.Config
	q := turnCatalogQueries{&modelSelectionFakeQueries{models: map[string]sqlc.Model{"first": first, "second": second}, provider: provider}}
	live, reads := "first", 0
	log := slog.New(slog.DiscardHandler)
	ms := models.NewService(log, q).WithLiveChatCatalog(func(context.Context) (string, []string, error) {
		reads++
		return provider.ID.String(), []string{live}, nil
	})
	s := &Service{queries: q, modelsService: ms}
	schedules := schedule.NewService(log, q, nil, nil, nil, nil)
	t.Cleanup(func() {
		if err := schedules.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	schedules.SetModels(ms)
	spawn := tools.NewSpawnProvider(log, nil, ms, q, nil, nil)
	spawn.SetAgent(catalogListOnlyAgent{})
	available, err := spawn.Tools(t.Context(), tools.SessionContext{})
	if err != nil {
		t.Fatal(err)
	}
	var list toolexec.Tool
	for _, item := range available {
		if item.Name == tools.ToolListModels().String() {
			list = item
		}
	}
	if list.Execute == nil {
		t.Fatal("subagent model list missing")
	}
	check := func(ctx context.Context, want, removed sqlc.Model) {
		t.Helper()
		id := want.ID.String()
		got, _, err := s.ReconcileSessionModelPreference(ctx, botID, id, "")
		if err != nil || got != id {
			t.Fatalf("session preference = %q, %v", got, err)
		}
		if _, _, err := s.ReconcileSessionModelPreference(ctx, botID, removed.ID.String(), ""); err == nil {
			t.Fatal("session accepted removed model")
		}
		out, err := list.Execute(&toolexec.ToolExecContext{Context: ctx}, toolexec.ArgumentsFromValue(map[string]any{}))
		var page struct {
			Models []struct {
				ID string `json:"model_uuid"`
			} `json:"models"`
		}
		if err != nil || json.Unmarshal(out.JSON, &page) != nil || len(page.Models) != 1 || page.Models[0].ID != id {
			t.Fatalf("subagent catalog = %s, %v", out.JSON, err)
		}
		resolved, err := models.ResolveCompactionModel(ctx, ms, q, id)
		if err != nil || resolved.Model.ID != id {
			t.Fatalf("compaction model = %q, %v", resolved.Model.ID, err)
		}
		if _, err := models.ResolveCompactionModel(ctx, ms, q, removed.ID.String()); !errors.Is(err, models.ErrCompactionModelDisabled) {
			t.Fatalf("removed compaction model = %v", err)
		}
		req := schedule.CreateRequest{Name: "fixture", Command: "fixture", Pattern: "0 0 * * *", ExecutionConfig: schedule.ExecutionConfig{ModelID: id}}
		if _, err := schedules.Create(ctx, botID, req); err != nil {
			t.Fatal(err)
		}
		req.ModelID = removed.ID.String()
		var invalid schedule.InvalidRequestError
		if _, err := schedules.Create(ctx, botID, req); !errors.As(err, &invalid) || invalid.Rule() != schedule.RuleModelUnusable {
			t.Fatalf("removed schedule model = %v", err)
		}
	}
	previous, err := s.RefreshChatCatalog(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	check(previous, first, second)
	live = "second"
	next, err := s.RefreshChatCatalog(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	check(next, second, first)
	check(previous, first, second)
	if reads != 2 {
		t.Fatalf("discovery calls = %d, want 2", reads)
	}
}
