package application

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"strings"

	"github.com/felinics/memoh/internal/apperror"
	"github.com/felinics/memoh/internal/media"
	"github.com/felinics/memoh/internal/storage"
)

func (s *Service) mergeGatewayReferences(ctx context.Context, routed capabilityRouteResult) ([]any, error) {
	for i := range routed.Fallback {
		fallbackPath := strings.TrimSpace(routed.Fallback[i].FallbackPath)
		if fallbackPath == "" {
			// The attachment passed admission, and now neither a payload nor a
			// path can reach the model. Answering without it would tell the
			// model the user sent an empty message; the turn fails instead.
			if err := routed.Fallback[i].Unreachable; err != nil {
				return nil, attachmentUnreachableError(err)
			}
			if s != nil && s.logger != nil {
				s.logger.WarnContext(ctx,
					"drop attachment without fallback path",
					slog.String("type", strings.TrimSpace(routed.Fallback[i].Type)),
					slog.String("transport", strings.TrimSpace(routed.Fallback[i].Transport)),
					slog.String("content_hash", strings.TrimSpace(routed.Fallback[i].ContentHash)),
					slog.Bool("has_payload", strings.TrimSpace(routed.Fallback[i].Payload) != ""),
				)
			}
			routed.Fallback[i] = gatewayAttachment{}
			continue
		}
		routed.Fallback[i].Type = "file"
		routed.Fallback[i].Transport = gatewayTransportToolFileRef
		routed.Fallback[i].Payload = fallbackPath
	}
	// With the inline content channels closed, the header reference row is the
	// only lane that reaches the model. A natively-routed attachment without a
	// resolvable access path therefore has no lane at all: fail the turn the
	// same way the fallback lane does instead of silently dropping it.
	for i := range routed.Native {
		if strings.TrimSpace(routed.Native[i].FallbackPath) != "" {
			continue
		}
		if err := routed.Native[i].Unreachable; err != nil {
			return nil, attachmentUnreachableError(err)
		}
		if s != nil && s.logger != nil {
			s.logger.WarnContext(ctx,
				"drop attachment without any reference path",
				slog.String("type", strings.TrimSpace(routed.Native[i].Type)),
				slog.String("transport", strings.TrimSpace(routed.Native[i].Transport)),
				slog.String("content_hash", strings.TrimSpace(routed.Native[i].ContentHash)),
				slog.Bool("has_payload", strings.TrimSpace(routed.Native[i].Payload) != ""),
			)
		}
		routed.Native[i] = gatewayAttachment{}
	}
	merged := make([]any, 0, len(routed.Native)+len(routed.Fallback))
	for _, att := range routed.Native {
		if att.Type == "" || strings.TrimSpace(att.Transport) == "" {
			continue
		}
		merged = append(merged, att)
	}
	for _, fb := range routed.Fallback {
		if fb.Type == "" || strings.TrimSpace(fb.Transport) == "" || strings.TrimSpace(fb.Payload) == "" {
			continue
		}
		merged = append(merged, fb)
	}
	if len(merged) == 0 {
		return []any{}, nil
	}
	return merged, nil
}

func (s *Service) resolveGatewayReferencePath(ctx context.Context, req ChatRequest, item gatewayAttachment) gatewayAttachment {
	if item.ContentHash != "" && strings.TrimSpace(item.FallbackPath) == "" {
		accessPath, err := s.assetAccessPath(ctx, strings.TrimSpace(req.BotID), item.ContentHash)
		if err != nil {
			if s != nil && s.logger != nil {
				s.logger.WarnContext(ctx,
					"resolve gateway attachment access path failed",
					slog.Any("error", err),
					slog.String("bot_id", strings.TrimSpace(req.BotID)),
					slog.String("content_hash", item.ContentHash),
				)
			}
			// A path is only one carrier. Whether this attachment reaches
			// the model at all is decided once every carrier has been tried.
			item.Unreachable = err
		} else {
			item.FallbackPath = accessPath
		}
	}
	return item
}

// attachmentUnreachableError names why an admitted attachment can no longer be
// read, so the client learns whether to resend the file or retry the turn. The
// distinction comes from the read itself: bytes that are gone, bytes this
// process may not read, and any other read failure are three different answers.
func attachmentUnreachableError(err error) error {
	switch {
	case errors.Is(err, media.ErrAssetNotFound), errors.Is(err, fs.ErrNotExist):
		return apperror.Wrap(apperror.CodeMediaAttachmentGone, err, nil)
	case errors.Is(err, storage.ErrAccessPathUnavailable):
		return apperror.Wrap(apperror.CodeMediaAttachmentUnreadable, err, nil)
	default:
		return apperror.Wrap(apperror.CodeMediaAttachmentUnavailable, err, nil)
	}
}
