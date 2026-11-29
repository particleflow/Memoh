package main

import (
	"log/slog"
	"testing"

	"github.com/felinics/memoh/internal/config"
)

func TestRemoteMediaPersistenceAssembly(t *testing.T) {
	for _, root := range []string{"  ", t.TempDir()} {
		var cfg config.Config
		cfg.Files.OriginalsRoot = root
		svc := provideRemoteMediaService(nil, slog.Default(), cfg)
		if svc.RequiresPersistence() != (root != "  ") || svc.Uploads() != nil {
			t.Fatalf("remote media policy for %q", root)
		}
	}
}
