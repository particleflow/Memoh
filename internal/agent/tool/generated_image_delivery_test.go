package tools

import (
	"bytes"
	"io"
	"testing"

	"github.com/felinics/memoh/internal/media"
	"github.com/felinics/memoh/internal/storage/providers/localfs"
)

func TestGeneratedImageIsReadableWhenDeliveryEmits(t *testing.T) {
	t.Parallel()

	store := media.NewService(nil, localfs.New(t.TempDir()))
	provider := &ImageGenProvider{media: store}
	image := generatedImage{Data: []byte("generated original"), MediaType: "image/png"}
	var sent Attachment
	session := liveShortcutSession(func(event ToolStreamEvent) {
		if len(event.Attachments) != 1 || event.ToolCallID != "call-1" {
			t.Fatalf("unexpected delivery %#v", event)
		}
		sent = event.Attachments[0]
		r, asset, err := store.Open(t.Context(), "bot-1", sent.ContentHash)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = r.Close() }()
		data, err := io.ReadAll(r)
		if err != nil || !bytes.Equal(data, image.Data) || sent.Path == "" || sent.Path != store.AccessPath(t.Context(), asset) || sent.Base64 != "" {
			t.Fatalf("original not ready at delivery: attachment %#v, read error %v", sent, err)
		}
	})
	session.BotID = "bot-1"
	value, err := provider.persistGeneratedImage(t.Context(), session, "call-1", image)
	result, ok := value.(map[string]any)
	if err != nil || !ok || sent.Path == "" || result["path"] != sent.Path || result["content_hash"] != sent.ContentHash || result["delivered"] != "current_conversation" {
		t.Fatalf("unexpected published result %#v, error %v", value, err)
	}
}
