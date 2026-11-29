package core

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/fx"

	"github.com/felinics/memoh/internal/config"
	"github.com/felinics/memoh/internal/followupqueue"
	"github.com/felinics/memoh/internal/storage/providers/fallback"
)

type assemblyHooks []fx.Hook

func (h *assemblyHooks) Append(v fx.Hook) { *h = append(*h, v) }

func TestMediaAssemblySweepLifecycle(t *testing.T) {
	for _, required := range []bool{false, true} {
		var cfg config.Config
		cfg.Files.MaxUploadBytes = 1234
		cfg.Files.OriginalsRoot = " "
		root := t.TempDir()
		if required {
			cfg.Files.OriginalsRoot = " " + root + " "
		}
		var hooks assemblyHooks
		store := provideMediaStorage(nil, cfg)
		_, durable := store.(*fallback.Durable)
		svc, err := provideMediaService(&hooks, slog.Default(), store, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if durable != required || svc.RequiresPersistence() != required || svc.MaxUploadBytes() != 1234 || (svc.Uploads() != nil) != required {
			t.Fatal("media configuration", required)
		}
		if !required {
			if len(hooks) != 0 {
				t.Fatal(hooks)
			}
			continue
		}
		if len(hooks) != 1 {
			t.Fatal(hooks)
		}
		marker := filepath.Join(root, ".uploads", "e1e16f99-c80f-47aa-9d61-c8a0518d5dba.tmp")
		if err := os.WriteFile(marker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := hooks[0].OnStart(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := hooks[0].OnStop(t.Context()); err != nil {
				t.Error(err)
			}
			if err := svc.Uploads().Sweep(t.Context()); err == nil {
				t.Error("upload store still open")
			}
		})
		deadline := time.Now().Add(5 * time.Second)
		for {
			_, err := os.Stat(marker)
			if errors.Is(err, os.ErrNotExist) {
				break
			}
			if err != nil || time.Now().After(deadline) {
				t.Fatalf("startup sweep: %v", err)
			}
			time.Sleep(time.Millisecond * 10)
		}
	}
}

func TestSessionRuntimeAssemblyConstructor(t *testing.T) {
	for _, tc := range []struct {
		name    string
		durable *followupqueue.Backend
		cfg     config.SessionRuntimeConfig
		invalid string
	}{
		{"native", nil, config.SessionRuntimeConfig{}, ""},
		{"native-backend-selection", nil, config.SessionRuntimeConfig{Backend: "redis", Redis: config.SessionRuntimeRedisConfig{URL: "http://localhost"}}, "scheme"},
		{"durable", new(followupqueue.Backend), config.SessionRuntimeConfig{Backend: "redis", Redis: config.SessionRuntimeRedisConfig{URL: "http://localhost"}}, ""},
		{"state", new(followupqueue.Backend), config.SessionRuntimeConfig{StateTTL: "bad-state"}, "bad-state"},
		{"lease", new(followupqueue.Backend), config.SessionRuntimeConfig{OwnerLeaseTTL: "bad-lease"}, "bad-lease"},
		{"grace", new(followupqueue.Backend), config.SessionRuntimeConfig{BackendLossGrace: "bad-grace"}, "bad-grace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hooks assemblyHooks
			cfg := config.Config{SessionRuntime: tc.cfg}
			m, err := provideSessionRuntimeManager(&hooks, slog.Default(), cfg, nil, nil, nil, tc.durable)
			if tc.invalid != "" {
				if err == nil || !strings.Contains(err.Error(), tc.invalid) || m != nil || len(hooks) != 0 {
					t.Fatal(m, err, hooks)
				}
				return
			}
			if err != nil || m == nil || len(hooks) != 1 || hooks[0].OnStart == nil || hooks[0].OnStop == nil {
				t.Fatal(m, err, hooks)
			}
		})
	}
}
