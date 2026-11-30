package core

import "go.uber.org/fx"

func extFoundationOptions() fx.Option {
	return fx.Provide(provideAuthSessionStore)
}

func extServerOptions() fx.Option {
	return fx.Options(
		fx.Provide(
			provideUserRuntimeService,
			provideComputerTargetService,
			provideModelsService,
			provideAudioService,
			provideAlbumWritebackService,
			provideAlbumPairService,
			provideImageWorkflowService,
			provideBotDelegation,
			provideDurableFollowUps,
			provideComputerTaskSource,
		),
		fx.Invoke(setupComputerTargetService),
	)
}

func extServerBindings() fx.Option {
	return fx.Invoke(injectBotDelegation, injectSharedOutboundAttachments, injectComputerResultAssociator)
}
