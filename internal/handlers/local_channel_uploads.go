package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"strings"

	"github.com/felinics/memoh/internal/agent/turn"
	"github.com/felinics/memoh/internal/apperror"
	attachmentpkg "github.com/felinics/memoh/internal/attachment"
	"github.com/felinics/memoh/internal/errs"
	"github.com/felinics/memoh/internal/media"
	"github.com/felinics/memoh/internal/server"
)

// wsIngestAttachments persists attachment data (container paths / data URLs)
// and rewrites them with content_hash so the web frontend can resolve them.
func (h *LocalChannelHandler) wsIngestAttachments(ctx context.Context, botID string, original json.RawMessage) []json.RawMessage {
	if h.mediaService == nil {
		return []json.RawMessage{original}
	}

	var event map[string]any
	if err := json.Unmarshal(original, &event); err != nil {
		return []json.RawMessage{original}
	}

	rawItems, _ := event["attachments"].([]any)
	if len(rawItems) == 0 {
		return []json.RawMessage{original}
	}
	if h.mediaService.RequiresPersistence() {
		attachments := make([]turn.Attachment, 0, len(rawItems))
		originalItems := make([]map[string]any, 0, len(rawItems))
		for _, raw := range rawItems {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			attachments = append(attachments, turn.AttachmentFromBundle(attachmentpkg.BundleFromMap(item)))
			originalItems = append(originalItems, item)
		}
		prepared, err := h.ingestWSInboundAttachments(ctx, botID, attachments)
		if err != nil {
			frame, _ := server.NewStreamError(ctx, err, "")
			encoded, _ := json.Marshal(frame)
			return []json.RawMessage{encoded}
		}
		items := make([]map[string]any, 0, len(prepared))
		for i, att := range prepared {
			items = append(items, applyBundleToItemMap(maps.Clone(originalItems[i]), att.Bundle()))
		}
		event["attachments"] = items
		encoded, err := json.Marshal(event)
		if err != nil {
			return nil
		}
		return []json.RawMessage{encoded}
	}

	changed := false
	for i, raw := range rawItems {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		bundle := attachmentpkg.BundleFromMap(item)
		if strings.TrimSpace(bundle.ContentHash) != "" {
			continue
		}
		if bundle.Path == "" && bundle.Base64 == "" {
			continue
		}
		if ingested, ok := h.ingestSingleAttachment(ctx, botID, bundle); ok {
			rawItems[i] = applyBundleToItemMap(maps.Clone(item), ingested)
			changed = true
		}
	}

	if !changed {
		h.logger.DebugContext(ctx, "ws attachment_delta: no items needed ingestion", slog.String("bot_id", botID))
		return []json.RawMessage{original}
	}

	h.logger.InfoContext(ctx, "ws attachment_delta: ingested attachments", slog.String("bot_id", botID), slog.Int("count", len(rawItems)))

	out, err := json.Marshal(event)
	if err != nil {
		return []json.RawMessage{original}
	}
	return []json.RawMessage{out}
}

func (h *LocalChannelHandler) ingestSingleAttachment(ctx context.Context, botID string, bundle attachmentpkg.Bundle) (attachmentpkg.Bundle, bool) {
	value, err := h.persistSingleAttachment(ctx, botID, bundle)
	return value, err == nil
}

func (h *LocalChannelHandler) persistSingleAttachment(ctx context.Context, botID string, bundle attachmentpkg.Bundle) (attachmentpkg.Bundle, error) {
	bundle = bundle.Normalize()
	if bundle.Path != "" {
		asset, err := h.mediaService.IngestContainerFile(ctx, botID, bundle.Path)
		if err != nil {
			return attachmentpkg.Bundle{}, apperror.Wrap(apperror.CodeMediaIngestFailed, err, nil)
		}
		return bundle.WithAsset(botID, asset), nil
	}
	if bundle.Base64 != "" {
		mimeType := bundle.Mime
		if mimeType == "" {
			mimeType = attachmentpkg.MimeFromDataURL(bundle.Base64)
		}
		decoded, err := attachmentpkg.DecodeBase64(bundle.Base64, media.MaxAssetBytes)
		if err != nil {
			return attachmentpkg.Bundle{}, apperror.Wrap(apperror.CodeMediaIngestFailed, err, nil)
		}
		asset, err := h.mediaService.Ingest(ctx, media.IngestInput{
			BotID: botID, Mime: mimeType, Reader: decoded, MaxBytes: media.MaxAssetBytes,
		})
		if err != nil {
			return attachmentpkg.Bundle{}, apperror.Wrap(apperror.CodeMediaIngestFailed, err, nil)
		}
		return bundle.WithAsset(botID, asset), nil
	}
	return attachmentpkg.Bundle{}, apperror.Wrap(apperror.CodeMediaIngestFailed, errors.New("attachment has no persistable content"), nil)
}

func (h *LocalChannelHandler) ingestWSInboundAttachments(ctx context.Context, botID string, attachments []turn.Attachment) ([]turn.Attachment, error) {
	if len(attachments) == 0 || h.mediaService == nil || strings.TrimSpace(botID) == "" {
		return attachments, nil
	}
	result := make([]turn.Attachment, 0, len(attachments))
	for _, att := range attachments {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if strings.TrimSpace(att.ContentHash) != "" {
			// HTTP pre-uploads and legacy hash references must both resolve in
			// the authorized Bot, even when independent originals are disabled.
			reader, asset, err := h.mediaService.Open(ctx, botID, att.ContentHash)
			if err != nil {
				return nil, errs.Wrap(err, "resolve attachment original")
			}
			_ = reader.Close()
			att = turn.AttachmentFromBundle(att.Bundle().WithAsset(botID, asset))
			result = append(result, att)
			continue
		}
		bundle := att.Bundle()
		if strings.TrimSpace(bundle.Base64) == "" && strings.TrimSpace(bundle.Path) == "" {
			if h.mediaService.RequiresPersistence() {
				return nil, errs.Wrap(errors.New("attachment has no persistable content"), "persist attachment")
			}
			result = append(result, att)
			continue
		}
		ingested, err := h.persistSingleAttachment(ctx, botID, bundle)
		if err != nil {
			if h.mediaService.RequiresPersistence() || ctx.Err() != nil {
				return nil, errs.Wrap(err, "persist attachment original")
			}
			// Preserve legacy inline fallback only when durable storage is disabled.
			result = append(result, att)
			continue
		}
		result = append(result, turn.AttachmentFromBundle(ingested))
	}
	return result, nil
}
