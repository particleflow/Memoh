package application

import (
	"context"
	"log/slog"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/felinics/memoh/internal/chat/checkpoint"
	messagepkg "github.com/felinics/memoh/internal/chat/message"
	"github.com/felinics/memoh/internal/db/postgres/sqlc"
	"github.com/felinics/memoh/internal/models"
	"github.com/felinics/memoh/internal/settings"
)

type catalogOrderQueries struct {
	missingModelQueries
	calls []string
}

func (q *catalogOrderQueries) GetActiveHistoryCheckpoint(context.Context, pgtype.UUID) (sqlc.BotHistoryCheckpoint, error) {
	q.calls = append(q.calls, "checkpoint")
	return sqlc.BotHistoryCheckpoint{}, pgx.ErrNoRows
}

type catalogOrderHistory struct {
	messagepkg.Service
	q *catalogOrderQueries
}

func (h catalogOrderHistory) ListHistoryWithinBytes(context.Context, string, messagepkg.HistoryWindow) (messagepkg.HistoryLoad, error) {
	h.q.calls = append(h.q.calls, "history")
	return messagepkg.HistoryLoad{}, nil
}

func TestResolveCatalogCheckpointHistoryAndReceipt(t *testing.T) {
	const id = "00000000-0000-0000-0000-000000000601"
	provider := modelSelectionProviderRow(t, id, "openai-completions", true)
	provider.Config = []byte(`{"api_key":"fixture"}`)
	row := modelSelectionModelRow(t, "00000000-0000-0000-0000-000000000602", "fixture/chat", provider.ID, models.ModelTypeChat, true)
	q := &catalogOrderQueries{missingModelQueries: missingModelQueries{modelSelectionFakeQueries{provider: provider, models: map[string]sqlc.Model{row.ModelID: row}}}}
	log := slog.New(slog.DiscardHandler)
	s := &Service{logger: log, queries: q, settingsService: settings.NewService(log, q, nil, nil), checkpoints: checkpoint.NewStore(log, q), messageService: catalogOrderHistory{q: q}}
	s.modelsService = models.NewService(log, q).WithLiveChatCatalog(func(context.Context) (string, []string, error) {
		q.calls = append(q.calls, "catalog")
		return id, []string{row.ModelID}, nil
	})
	for _, receipt := range []string{"", "receipt", " "} {
		q.calls = nil
		req := ChatRequest{BotID: id, ChatID: id, ThreadID: id, Model: row.ID.String(), Query: "hello", TaskResultReceipt: receipt, OnModelPreferenceSettled: func() { q.calls = append(q.calls, "settled") }}
		resolved, _, err := s.resolve(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		if resolved.runConfig.SupportsToolCall != (receipt == "") || !slices.Equal(q.calls, []string{"catalog", "settled", "checkpoint", "history"}) {
			t.Fatalf("receipt %q: tools=%v, calls=%v", receipt, resolved.runConfig.SupportsToolCall, q.calls)
		}
	}
}
