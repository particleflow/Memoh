package main

import (
	"log/slog"

	"github.com/labstack/echo/v4"
	"go.uber.org/fx"

	"github.com/felinics/memoh/internal/accounts"
	audiopkg "github.com/felinics/memoh/internal/audio"
	"github.com/felinics/memoh/internal/bots"
	"github.com/felinics/memoh/internal/channel/route"
	sessionpkg "github.com/felinics/memoh/internal/chat/thread"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/handlers"
	"github.com/felinics/memoh/internal/imageworkflow"
	"github.com/felinics/memoh/internal/settings"
)

// Keep the upstream session registration between transfers and session tasks.
func extMessageHTTPOptions(session any) fx.Option {
	return fx.Options(
		fx.Provide(
			provideMessageHandler,
			provideServerHandler(func(h *handlers.MessageHandler) *handlers.MessageHandler { return h }),
			provideTransferCredentials,
			provideServerHandler(provideComputerTransferHandler),
			provideServerHandler(handlers.NewRuntimeTransferCredentialHandler),
			session,
			provideServerHandler(provideSessionTaskHandler),
			provideServerHandler(handlers.NewBotDelegationHandler),
		),
		fx.Invoke(provisionTransferCredentials),
	)
}

func extAlbumHTTPOptions() fx.Option {
	return fx.Provide(
		provideServerHandler(handlers.NewPhoneAlbumWritebackHandler),
		provideServerHandler(handlers.NewAlbumPairHandler),
		provideServerHandler(provideImageWorkflowHandler),
	)
}

func extBotAudioHandler() any { return provideServerHandler(provideBotAudioHandler) }

func extDiscoveryHTTPOptions(ping any) fx.Option {
	return fx.Provide(provideCatalogTargetResolver, ping, provideServerHandler(handlers.NewClientNetReportHandler))
}

// provideImageWorkflowHandler wires the workflow surface and gives its trigger
// route the same Bot manage-access check POST /bots/{bot_id}/schedule applies:
// triggering a batch runs work on a Bot, so the caller must hold manage on it.
func provideImageWorkflowHandler(log *slog.Logger, service *imageworkflow.Service, botService *bots.Service, accountService *accounts.Service) *handlers.ImageWorkflowHandler {
	handler := handlers.NewImageWorkflowHandler(log, service)
	handler.SetBotAuthorizer(func(c echo.Context, userID, botID string) error {
		_, err := handlers.AuthorizeBotAccess(c.Request().Context(), botService, accountService, userID, botID)
		return err
	})
	return handler
}

func provideBotAudioHandler(log *slog.Logger, audioService *audiopkg.Service, settingsService *settings.Service, tempStore *audiopkg.TempStore, botService *bots.Service, accountService *accounts.Service) *handlers.BotAudioHandler {
	h := handlers.NewBotAudioHandler(log, audioService, settingsService, tempStore)
	h.SetPlaybackAccess(botService, accountService)
	return h
}

func configureSessionQueue(h *handlers.SessionQueueHandler, routes *route.DBService, sessions *sessionpkg.Service) *handlers.SessionQueueHandler {
	h.SetPrivateChatResolver(route.NewThreadCoordinator(nil, routes, sessions))
	return h
}

func configureSessionHTTP(h *handlers.SessionHandler, log *slog.Logger, routes *route.DBService, sessions *sessionpkg.Service, queries dbstore.Queries) {
	h.SetPrivateChatResolver(route.NewThreadCoordinator(log, routes, sessions))
	h.SetAbortObservationStore(queries)
}

func configureWebHTTP(h *handlers.LocalChannelHandler, routes *route.DBService, sessions *sessionpkg.Service, queries dbstore.Queries) {
	h.SetPrivateChatResolver(route.NewThreadCoordinator(nil, routes, sessions))
	h.SetAbortObservationStore(queries)
}
