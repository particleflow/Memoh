package tools

import (
	"bytes"
	"context"

	"github.com/felinics/memoh/internal/media"
)

// Persist through the same content-addressed file service used by attachments.
// A storage failure never sends inline image bytes back to the model.
func (p *ImageGenProvider) persistGeneratedImage(ctx context.Context, session SessionContext, toolCallID string, image generatedImage) (any, error) {
	asset, err := p.media.Ingest(ctx, media.IngestInput{BotID: session.BotID, Mime: image.MediaType, Reader: bytes.NewReader(image.Data), MaxBytes: maxGeneratedImageBytes})
	if err != nil {
		return map[string]any{"note": "Image generation finished, but the file could not be saved. Do not repeat generation to retry file delivery."}, nil
	}
	result := map[string]any{"content_hash": asset.ContentHash, "media_type": asset.Mime, "size_bytes": asset.SizeBytes}
	accessPath := p.media.AccessPath(ctx, asset)
	if accessPath != "" {
		result["path"] = accessPath
	}
	if p.deliverGeneratedImage(session, toolCallID, Attachment{Type: "image", Path: accessPath, ContentHash: asset.ContentHash, Mime: asset.Mime, Size: asset.SizeBytes, Name: "image"}) {
		result["delivered"] = "current_conversation"
	}
	return result, nil
}

// Non-interactive runs return the same ready reference for the existing send tool.
func (*ImageGenProvider) deliverGeneratedImage(session SessionContext, toolCallID string, att Attachment) bool {
	if !session.CanUseLocalMessagingShortcut() {
		return false
	}
	session.Emitter(ToolStreamEvent{Type: StreamEventAttachment, ToolCallID: toolCallID, Attachments: []Attachment{att}})
	return true
}
