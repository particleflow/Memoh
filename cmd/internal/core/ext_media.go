package core

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"go.uber.org/fx"

	"github.com/felinics/memoh/internal/config"
	"github.com/felinics/memoh/internal/media"
	storagepkg "github.com/felinics/memoh/internal/storage"
	"github.com/felinics/memoh/internal/storage/providers/fallback"
	"github.com/felinics/memoh/internal/storage/providers/localfs"
)

func mediaStorageForOriginals(primary, secondary storagepkg.Provider, cfg config.Config) storagepkg.Provider {
	if root := strings.TrimSpace(cfg.Files.OriginalsRoot); root != "" {
		return fallback.NewDurable(primary, localfs.NewOriginals(root), secondary)
	}
	return fallback.New(primary, secondary)
}

func configureMediaService(lc fx.Lifecycle, log *slog.Logger, service *media.Service, cfg config.Config) (*media.Service, error) {
	service.SetRequirePersistence(strings.TrimSpace(cfg.Files.OriginalsRoot) != "")
	service.SetMaxUploadBytes(cfg.Files.MaxUploadBytes)
	if err := service.SetTransferNetworkPolicy(cfg.Files.NetworkPolicy); err != nil {
		return nil, err
	}
	if root := strings.TrimSpace(cfg.Files.OriginalsRoot); root != "" {
		if err := service.EnableUploads(root); err != nil {
			return nil, err
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		lc.Append(fx.Hook{
			OnStart: func(context.Context) error {
				go func() {
					defer close(done)
					ticker := time.NewTicker(time.Hour)
					defer ticker.Stop()
					for {
						if err := service.Uploads().Sweep(ctx); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, media.ErrUploadBusy) {
							log.ErrorContext(ctx, "upload staging cleanup failed", slog.Any("error", err))
						}
						select {
						case <-ctx.Done():
							return
						case <-ticker.C:
						}
					}
				}()
				return nil
			},
			OnStop: func(context.Context) error { cancel(); <-done; return service.Uploads().Close() },
		})
	}
	return service, nil
}
