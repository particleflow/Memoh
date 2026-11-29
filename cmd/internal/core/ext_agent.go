package core

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	audiopkg "github.com/felinics/memoh/internal/audio"
	"github.com/felinics/memoh/internal/config"
	postgresstore "github.com/felinics/memoh/internal/db/postgres/store"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/models"
	"github.com/felinics/memoh/internal/providers"
	"github.com/felinics/memoh/internal/userruntime"
)

func provideAuthSessionStore(postgresStore *postgresstore.Store) (dbstore.AuthSessionStore, error) {
	if postgresStore == nil {
		return nil, errors.New("postgres auth session store not configured")
	}
	return postgresStore, nil
}

func provideUserRuntimeService(store dbstore.UserRuntimeStore, hub *userruntime.Hub, cfg config.Config) *userruntime.Service {
	svc := userruntime.NewService(store, hub)
	svc.SetWorkspaceStorage(cfg.Workspace.Storage.Root, cfg.Workspace.Storage.ShareRoot)
	return svc
}

func provideModelsService(log *slog.Logger, queries dbstore.Queries, cfg config.Config, providerService *providers.Service) *models.Service {
	return models.NewService(log, queries).WithLiveChatCatalog(func(ctx context.Context) (string, []string, error) {
		return providerService.RefreshMagpieChatCatalog(ctx, cfg.ModelCatalogSync.ProviderID)
	})
}

// provideAudioService installs the audio service and, when a data root and a
// database are available, the cross-session playback reuse store. Reuse is
// optional: without a store, playback synthesizes on every request as before.
func provideAudioService(log *slog.Logger, queries dbstore.Queries, registry *audiopkg.Registry, cfg config.Config) *audiopkg.Service {
	service := audiopkg.NewService(log, queries, registry)
	service.SetPlaybackReuse(audiopkg.NewPlaybackReuseStore(queries, audioDataRoot(cfg)))
	return service
}

func audioDataRoot(cfg config.Config) string {
	if root := strings.TrimSpace(cfg.Workspace.DataRoot); root != "" {
		return root
	}
	return config.DefaultDataRoot
}
