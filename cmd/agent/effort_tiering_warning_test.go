package main

import (
	"bytes"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/fx"

	"github.com/felinics/memoh/internal/config"
	ctr "github.com/felinics/memoh/internal/container"
)

func TestUnknownEffortTieringStartupWarning(t *testing.T) {
	pool := openDiscussRecoveryPostgres(t, t.Context())
	c := pool.Config().ConnConfig
	cfg, err := config.Load(filepath.Join(t.TempDir(), "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Postgres = config.PostgresConfig{Host: c.Host, Port: int(c.Port), User: c.User, Password: c.Password, Database: c.Database, SSLMode: "disable"}
	if c.TLSConfig != nil {
		cfg.Postgres.SSLMode = "require"
	}
	cfg.Container.Backend = "docker"
	cfg.Workspace.DataRoot = t.TempDir()
	cfg.Files.OriginalsRoot = t.TempDir()
	cfg.Auth.JWTSecret = uuid.NewString()
	cfg.Admin.Password = uuid.NewString()
	cfg.PGVector.Enabled = false
	cfg.Agent.EffortTiering = "bogus"
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	app := fx.New(optionsFor(cfg), fx.Replace(cfg, logger), fx.Decorate(func() ctr.Service { return nil }), fx.NopLogger)
	if err := app.Err(); err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "level=WARN") && strings.Contains(line, "unrecognized agent.effort_tiering value; defaulting to active") && strings.Contains(line, "value=bogus") {
			return
		}
	}
	t.Fatal("missing startup warning for unknown effort tiering mode")
}
