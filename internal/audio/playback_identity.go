package audio

import (
	"context"
	"fmt"

	sdk "github.com/felinics/twilight/sdk"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/felinics/memoh/internal/audio/input"
)

// StreamPlayback exposes provider bytes immediately without buffering a file or
// overriding the configured model, voice or output format.
func (s *Service) StreamPlayback(ctx context.Context, modelID string, text string) (*sdk.SpeechStreamResult, error) {
	stream, _, err := s.StreamPlaybackWithIdentity(ctx, modelID, text)
	return stream, err
}

// PlaybackIdentity performs configuration reads only. It never synthesizes.
func (s *Service) PlaybackIdentity(ctx context.Context, modelID string) (string, error) {
	params, err := s.resolveSpeechParams(ctx, modelID, "", nil)
	if err != nil {
		return "", err
	}
	return params.identity, nil
}

// StreamPlaybackWithIdentity binds replay bytes to the exact resolved settings
// used for this request, including model, voice, format and provider identity.
func (s *Service) StreamPlaybackWithIdentity(ctx context.Context, modelID string, text string) (*sdk.SpeechStreamResult, string, error) {
	params, err := s.resolveSpeechParams(ctx, modelID, text, nil)
	if err != nil {
		return nil, "", err
	}
	stream, err := sdk.StreamSpeech(ctx, sdk.WithSpeechModel(params.model), sdk.WithText(text), sdk.WithSpeechConfig(params.config))
	return stream, params.identity, err
}

// PlaybackReuseKey derives the content-addressed identity for one utterance of
// one Bot. It reads configuration only; it never synthesizes and never dials.
//
// The key covers the speech model row and the opaque resolved configuration
// identity, which already includes voice, speed, format, provider credentials
// and every other synthesis parameter. Changing any of them therefore misses
// instead of replaying audio made under different settings.
func (s *Service) PlaybackReuseKey(ctx context.Context, botID, modelID, text string) (PlaybackReuseKey, error) {
	key, _, _, err := s.PlaybackReuseInfo(ctx, botID, modelID, text)
	return key, err
}

// PlaybackReuseInfo additionally reports the configured voice identity and the
// stream content type, so a reuse decision can be made without opening a task.
func (s *Service) PlaybackReuseInfo(ctx context.Context, botID, modelID, text string) (PlaybackReuseKey, string, string, error) {
	params, err := s.resolveSpeechParams(ctx, modelID, text, nil)
	if err != nil {
		return PlaybackReuseKey{}, "", "", err
	}
	if !params.providerEnabled || params.modelRowID == "" {
		return PlaybackReuseKey{}, "", "", fmt.Errorf("%w: provider disabled", input.ErrUnsupported)
	}
	contentType := ""
	if provider, ok := params.model.Provider.(input.Provider); ok {
		if resolved, ctErr := provider.InputContentType(sdk.SpeechParams{Model: params.model, Config: params.config}); ctErr == nil {
			contentType = resolved
		}
	}
	return PlaybackReusePrefixKey(botID, params.modelRowID, params.identity, text), params.identity, contentType, nil
}

// SetPlaybackReuse installs the durable reuse store. Without it, playback
// always synthesizes; reuse is an optimization and never a requirement.
func (s *Service) SetPlaybackReuse(store *PlaybackReuseStore) { s.playbackReuse = store }

// PlaybackReuse returns the installed store, or nil when reuse is disabled.
func (s *Service) PlaybackReuse() *PlaybackReuseStore { return s.playbackReuse }

// uuidString renders a pgtype.UUID the way the rest of the API does.
func uuidString(id pgtype.UUID) string {
	if !id.Valid {
		return ""
	}
	return id.String()
}

// PlaybackInputInfo only reads the configured provider's explicit input capability.
// Empty content type means fixed-text only; names/model strings never opt in.
func (s *Service) PlaybackInputInfo(ctx context.Context, modelID string) (identity, contentType string, err error) {
	params, err := s.resolveSpeechParams(ctx, modelID, "", nil)
	if err != nil {
		return "", "", err
	}
	if !params.providerEnabled {
		return params.identity, "", nil
	}
	provider, ok := params.model.Provider.(input.Provider)
	if !ok {
		return params.identity, "", nil
	}
	contentType, err = provider.InputContentType(sdk.SpeechParams{Model: params.model, Config: params.config})
	if err != nil {
		return params.identity, "", nil
	}
	return params.identity, contentType, nil
}

func (s *Service) OpenPlaybackInput(ctx context.Context, modelID string) (input.Session, string, error) {
	params, err := s.resolveSpeechParams(ctx, modelID, "", nil)
	if err != nil {
		return nil, "", err
	}
	if !params.providerEnabled {
		return nil, "", fmt.Errorf("%w: provider disabled", input.ErrUnsupported)
	}
	provider, ok := params.model.Provider.(input.Provider)
	if !ok {
		return nil, "", input.ErrUnsupported
	}
	if _, err = provider.InputContentType(sdk.SpeechParams{Model: params.model, Config: params.config}); err != nil {
		return nil, "", fmt.Errorf("%w: %w", input.ErrUnsupported, err)
	}
	session, err := provider.OpenInput(ctx, sdk.SpeechParams{Model: params.model, Config: params.config})
	return session, params.identity, err
}
