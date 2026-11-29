package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"github.com/felinics/memoh/internal/storage"
)

// SetMaxUploadBytes configures an optional operator-chosen HTTP attachment
// bound. Zero keeps the protocol-ceiling default; there is no built-in
// artificial upload cap.
func (s *Service) SetMaxUploadBytes(limit int64) { s.maxUploadBytes = limit }

func (s *Service) MaxUploadBytes() int64 {
	if s.maxUploadBytes > 0 {
		return s.maxUploadBytes
	}
	return MaxUploadCeilingBytes
}

// SetRequirePersistence makes attachment admission fail if an original cannot
// be persisted or resolved. It also applies when storage is reached over RPC.
func (s *Service) SetRequirePersistence(required bool) { s.requirePersistence = required }

func (s *Service) RequiresPersistence() bool { return s != nil && s.requirePersistence }

func (s *Service) persist(ctx context.Context, input IngestInput, contentHash string, sizeBytes int64, reader io.Reader) (Asset, error) {
	mime := coalesce(input.Mime, "application/octet-stream")
	ext := extensionFromMime(mime)
	if ext == ".bin" && input.OriginalExt != "" {
		ext = input.OriginalExt
	}
	if !validPathComponent(ext) || !strings.HasPrefix(ext, ".") || strings.Count(ext, ".") != 1 {
		return Asset{}, errors.New("invalid file extension")
	}
	storageKey := path.Join(contentHash[:2], contentHash+ext)
	routingKey := path.Join(input.BotID, storageKey)

	// Filesystem dedup: if the file already exists, skip write.
	if existing, openErr := s.provider.Open(ctx, routingKey); openErr == nil {
		_ = existing.Close()
		if ensurer, ok := s.provider.(storage.DurabilityEnsurer); ok {
			if err := ensurer.EnsureDurable(ctx, routingKey); err != nil {
				return Asset{}, fmt.Errorf("confirm existing media durability: %w", err)
			}
		} else if s.requirePersistence {
			// Providers reached over a transport may not expose a repair barrier.
			// Republish through their successful-Put contract instead of treating
			// readability alone as a durable acknowledgement.
			if err := s.provider.Put(ctx, routingKey, reader); err != nil {
				return Asset{}, fmt.Errorf("republish existing media: %w", err)
			}
		}
		if err := ctx.Err(); err != nil {
			return Asset{}, err
		}
		return Asset{
			ContentHash: contentHash,
			BotID:       input.BotID,
			Mime:        mime,
			SizeBytes:   sizeBytes,
			StorageKey:  storageKey,
		}, nil
	}

	// Cross-Bot dedup: identical bytes already have exactly one owner. The
	// second ingest becomes a reference to that owner's original instead of a
	// second canonical copy; a Bot that truly needs its own bytes (editing
	// produces new content, a new hash) still writes below.
	if owner, ownerErr := s.resolveOwnerByHash(ctx, contentHash); ownerErr == nil && owner.BotID != input.BotID && validStorageKey(owner.StorageKey) {
		ownerRoutingKey := path.Join(owner.BotID, owner.StorageKey)
		if ensurer, ok := s.provider.(storage.DurabilityEnsurer); ok {
			if err := ensurer.EnsureDurable(ctx, ownerRoutingKey); err != nil {
				return Asset{}, fmt.Errorf("confirm existing media durability: %w", err)
			}
		} else if s.requirePersistence {
			if err := s.provider.Put(ctx, ownerRoutingKey, reader); err != nil {
				return Asset{}, fmt.Errorf("republish existing media: %w", err)
			}
		}
		if err := ctx.Err(); err != nil {
			return Asset{}, err
		}
		return Asset{
			ContentHash: contentHash,
			BotID:       owner.BotID,
			Mime:        owner.Mime,
			SizeBytes:   sizeBytes,
			StorageKey:  owner.StorageKey,
		}, nil
	}

	if err := s.provider.Put(ctx, routingKey, reader); err != nil {
		return Asset{}, fmt.Errorf("store media: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return Asset{}, err
	}

	return Asset{
		ContentHash: contentHash,
		BotID:       input.BotID,
		Mime:        mime,
		SizeBytes:   sizeBytes,
		StorageKey:  storageKey,
	}, nil
}

func validPathComponent(value string) bool {
	return strings.TrimSpace(value) != "" && value != "." && value != ".." &&
		!strings.ContainsAny(value, "/\\\x00")
}

func validStorageKey(value string) bool {
	parts := strings.Split(value, "/")
	return len(parts) == 2 && validPathComponent(parts[0]) && validPathComponent(parts[1])
}

type contextReader struct {
	ctx context.Context
	io.Reader
}

func (r contextReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(b)
}

func (s *Service) lookupOriginal(ctx context.Context, botID, contentHash, prefix string) (Asset, bool, error) {
	// Canonical originals use lowercase SHA-256 keys. Classify malformed
	// references before provider validation can turn them into storage errors.
	if len(contentHash) != hex.EncodedLen(sha256.Size) || contentHash != strings.ToLower(contentHash) {
		return Asset{}, true, ErrAssetNotFound
	}
	if _, err := hex.DecodeString(contentHash); err != nil {
		return Asset{}, true, ErrAssetNotFound
	}
	if lister, ok := s.provider.(storage.PrefixLister); ok {
		keys, err := lister.ListPrefix(ctx, path.Join(botID, prefix, contentHash))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return Asset{}, true, ErrAssetNotFound
			}
			return Asset{}, true, fmt.Errorf("find original: %w", err)
		}
		for _, key := range keys {
			owner, storageKey := splitFirst(key, '/')
			asset := deriveAssetFromKey(botID, storageKey)
			if owner == botID && validStorageKey(storageKey) && asset.ContentHash == contentHash {
				return asset, true, nil
			}
		}
		return Asset{}, true, ErrAssetNotFound
	}
	return Asset{}, false, nil
}
