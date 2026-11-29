package main

import (
	"context"
	"errors"
	"log/slog"

	"go.uber.org/fx"

	coremodule "github.com/felinics/memoh/cmd/internal/core"
	"github.com/felinics/memoh/internal/albumwriteback"
	"github.com/felinics/memoh/internal/botdelegation"
	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/computertask"
	"github.com/felinics/memoh/internal/config"
	postgresstore "github.com/felinics/memoh/internal/db/postgres/store"
	"github.com/felinics/memoh/internal/handlers"
	"github.com/felinics/memoh/internal/imageworkflow"
	"github.com/felinics/memoh/internal/media"
	"github.com/felinics/memoh/internal/userruntime"
)

func provideTransferCredentials(store *postgresstore.Store, cfg config.Config) *userruntime.TransferCredentials {
	return userruntime.NewTransferCredentials(store, cfg.Files.DeviceTransfersEnabled)
}

// provisionTransferCredentials enrolls only runtimes without a credential.
// The authorized result registration writes the new credential on the endpoint.
func provisionTransferCredentials(targets *computertarget.Service, credentials *userruntime.TransferCredentials) {
	targets.SetTransferCredentialEnroller(func(ctx context.Context, scope computertarget.Scope, target computertarget.Target) (string, string, func(context.Context, string) error, error) {
		enrollment, err := enrollTransferCredential(ctx, credentials, scope, target)
		if err != nil || enrollment.CredentialID == "" {
			return "", "", nil, err
		}
		return enrollment.Credential, enrollment.CredentialID, func(ctx context.Context, expected string) error {
			return credentials.Revoke(ctx, scope.UserID, target.NativeRuntimeID, expected)
		}, nil
	})
}

func enrollTransferCredential(ctx context.Context, credentials *userruntime.TransferCredentials, scope computertarget.Scope, target computertarget.Target) (userruntime.TransferCredentialEnrollment, error) {
	status, err := credentials.Status(ctx, scope.UserID, target.NativeRuntimeID)
	if err != nil || status.CredentialID != "" {
		return userruntime.TransferCredentialEnrollment{}, err
	}
	return credentials.Enroll(ctx, scope.UserID, target.NativeRuntimeID, userruntime.ChangeTransferCredentialRequest{})
}

func provideComputerTransferHandler(lc fx.Lifecycle, cfg config.Config, store *postgresstore.Store, assets *media.Service, files *handlers.MessageHandler, verifier *userruntime.TransferCredentials, delegations *botdelegation.Service, workflows *imageworkflow.Service, writebacks *albumwriteback.Service, log *slog.Logger) (*handlers.ComputerTransferHandler, error) {
	if !cfg.Files.DeviceTransfersEnabled {
		return handlers.NewDeviceComputerTransferHandler(context.Background(), nil, nil, nil, log)
	}
	if cfg.Files.OriginalsRoot == "" {
		return nil, errors.New("device transfers require configured file originals storage")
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
	h, err := handlers.NewDeviceComputerTransferHandler(ctx, deliveries, files, handlers.RuntimeDeviceTransferVerifier{Credentials: verifier}, log)
	if err != nil {
		cancel()
		return nil, err
	}
	lc.Append(fx.Hook{OnStop: func(context.Context) error { cancel(); h.Close(); return nil }})
	return h, nil
}
