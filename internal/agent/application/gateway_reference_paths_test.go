package application

import (
	"context"
	"errors"
	"testing"

	"github.com/felinics/memoh/internal/apperror"
	"github.com/felinics/memoh/internal/models"
	"github.com/felinics/memoh/internal/storage"
)

func TestGatewayReferencesRejectPathlessNativeAfterFallback(t *testing.T) {
	t.Parallel()

	cause := storage.ErrAccessPathUnavailable
	s := &Service{assetLoader: &fakeGatewayAssetLoader{
		accessPathFn: func(_ context.Context, botID, hash string) (string, error) {
			if botID != "bot-1" || hash != "native-version" {
				t.Fatalf("unexpected original lookup %q %q", botID, hash)
			}
			return "", cause
		},
	}}
	req := ChatRequest{
		BotID:            "bot-1",
		Attachments:      []ChatAttachment{{Type: "file", Mime: "application/zip", Path: "/workspace/ok.zip"}},
		ReplyAttachments: []ChatAttachment{{Type: "file", Mime: "text/plain", Base64: "aGk=", ContentHash: "native-version"}},
	}
	merged, err := s.routeAndMergeAttachments(t.Context(), models.GetResponse{}, req)
	if merged != nil || !errors.Is(apperror.CauseOf(err), cause) || apperror.CodeOf(err) != apperror.CodeMediaAttachmentUnreadable {
		t.Fatalf("merged %v, error %v, want only unreadable error wrapping lookup cause", merged, err)
	}
}
