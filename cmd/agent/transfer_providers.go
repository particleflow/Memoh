package main

import (
	"context"
	"log/slog"

	"go.uber.org/fx"

	coremodule "github.com/felinics/memoh/cmd/internal/core"
	"github.com/felinics/memoh/internal/albumwriteback"
	"github.com/felinics/memoh/internal/botdelegation"
	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/computertask"
	"github.com/felinics/memoh/internal/config"
	postgresstore "github.com/felinics/memoh/internal/db/postgres/store"
	"github.com/felinics/memoh/internal/deliverymeta"
	"github.com/felinics/memoh/internal/handlers"
	"github.com/felinics/memoh/internal/imageworkflow"
	"github.com/felinics/memoh/internal/media"
)

func provideComputerTransferHandler(lc fx.Lifecycle, cfg config.Config, store *postgresstore.Store, assets *media.Service, files *handlers.MessageHandler, delegations *botdelegation.Service, workflows *imageworkflow.Service, writebacks *albumwriteback.Service, log *slog.Logger) (*handlers.ComputerTransferHandler, error) {
	if cfg.Files.OriginalsRoot == "" {
		return handlers.NewDeviceComputerTransferHandler(context.Background(), nil, nil, nil, log)
	}
	ctx, cancel := context.WithCancel(context.Background())
	// A verified endpoint delivery commit wakes the result scan.
	// The sink is the one place a finished product is queued for the
	// user's designated phone album, resolved from the delivery's execution
	// lineage and falling back to the bare target, and it never changes the
	// commit result.
	deliveries := computertask.NewPostgresDeliveryService(store, assets).
		WithCommitObserver(coremodule.ComputerDeliveryCommitWake(delegations)).
		WithDeliverySink(coremodule.ImageWorkflowDeliveryCommitSink(log, workflows, writebacks))
	h, err := handlers.NewDeviceComputerTransferHandler(ctx, deliveries, files, handlers.UploadTokenVerifier{
		Tokens: deliverymeta.NewUploadTokens(cfg.Auth.JWTSecret),
		Resolve: func(ctx context.Context, id computertask.DeliveryIdentity) (computertask.VerifiedTransferDevice, error) {
			mount, err := store.ReadRuntimeTransferMount(ctx, id.Binding.UserID, id.Binding.BotID, id.Binding.TargetID)
			if err != nil || !computertarget.MountMatchesOwner(mount, id.Binding.BotID, id.Binding.TargetID) || mount.RuntimeProvider != "memoh" {
				return computertask.VerifiedTransferDevice{}, computertask.ErrDenied
			}
			target, err := computertarget.DecodeNativeTarget(mount.RuntimeID, mount.RuntimeProviderConfig)
			if err != nil {
				return computertask.VerifiedTransferDevice{}, err
			}
			return computertask.VerifiedTransferDevice{ConnectionID: target.ConnectionID, DeviceID: target.DeviceID, InstanceID: target.InstanceID}, nil
		},
	}, log)
	if err != nil {
		cancel()
		return nil, err
	}
	lc.Append(fx.Hook{OnStop: func(context.Context) error { cancel(); h.Close(); return nil }})
	return h, nil
}
