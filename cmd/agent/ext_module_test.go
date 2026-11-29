package main

import (
	"context"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"go.uber.org/fx"
	"go.uber.org/fx/fxevent"

	"github.com/felinics/memoh/internal/config"
	ctr "github.com/felinics/memoh/internal/container"
	"github.com/felinics/memoh/internal/db"
	"github.com/felinics/memoh/internal/db/dbtest"
	"github.com/felinics/memoh/internal/handlers"
)

// Keep recovery and background workers away from concurrent suites' runs.
func TestHTTPAssemblyHost(t *testing.T) {
	pool := openDiscussRecoveryPostgres(t, t.Context())
	name := "http_host_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := pool.Exec(t.Context(), "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})
	c := pool.Config().ConnConfig
	pg := config.PostgresConfig{Host: c.Host, Port: int(c.Port), User: c.User, Password: c.Password, Database: name, SSLMode: "disable"}
	if c.TLSConfig != nil {
		pg.SSLMode = "require"
	}
	if err := dbtest.MigratePostgresUp(db.DSN(pg)); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"embedded", "split"} {
		t.Run(mode, func(t *testing.T) {
			cfg, err := config.Load(filepath.Join(t.TempDir(), "config.toml"))
			if err != nil {
				t.Fatal(err)
			}
			cfg.Postgres = pg
			cfg.Database.Driver = "postgres"
			cfg.Container.Backend = "docker"

			cfg.Workspace.DataRoot = t.TempDir()
			cfg.Files.OriginalsRoot = t.TempDir()
			cfg.Auth.JWTSecret = uuid.NewString()
			cfg.Admin.Password = uuid.NewString()
			cfg.Server.Addr = "127.0.0.1:0"
			cfg.Server.RPCListenAddr = "127.0.0.1:0"
			cfg.WorkspaceDependencies.Offline = true
			cfg.PGVector.Enabled = false
			if mode == "split" {
				cfg.InternalRPC.SharedSecret = uuid.NewString()
			}
			var p serverParams
			var message *handlers.MessageHandler
			var events httpHookEvents
			app := fx.New(optionsFor(cfg), fx.Replace(cfg, slog.New(slog.DiscardHandler)), fx.Decorate(func() ctr.Service { return nil }), fx.Populate(&p, &message), fx.WithLogger(func() fxevent.Logger { return &events }))
			if err := app.Err(); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			if err := app.Start(ctx); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				if err := app.Stop(ctx); err != nil {
					t.Error(err)
				}
				want := []string{"startServer", "installCatalogSyncLifecycle"}
				if mode == "split" {
					want = append(want, "startServerRPC")
				}
				want = append(want, "startSessionResume")
				if !slices.Equal(events.starts, want) {
					t.Errorf("start order %v, want %v", events.starts, want)
				}
				slices.Reverse(want)
				if !slices.Equal(events.stops, want) {
					t.Errorf("stop order %v, want %v", events.stops, want)
				}
			})
			routes := map[string]int{}
			e := echo.New()
			e.OnAddRouteHandler = func(_ string, r echo.Route, _ echo.HandlerFunc, _ []echo.MiddlewareFunc) {
				routes[r.Method+" "+r.Path]++
			}
			messages := 0
			for _, h := range p.ServerHandlers {
				if m, ok := h.(*handlers.MessageHandler); ok {
					messages++
					if m != message {
						t.Error("HTTP and concrete MessageHandler differ")
					}
				}
				h.Register(e)
			}
			if messages != 1 {
				t.Errorf("got %d message handlers", messages)
			}
			for _, key := range []string{"GET /bots/:bot_id/messages", "POST /client/net-report", "POST /bots/:bot_id/tts/playback", "POST /bots/:bot_id/image-workflows/:workflow_id/trigger"} {
				if routes[key] != 1 {
					t.Errorf("%s registered %d times", key, routes[key])
				}
			}
			wantQR := 0
			if mode == "embedded" {
				wantQR = 1
			}
			if n := routes["POST /bots/:id/channel/weixin/qr/start"]; n != wantQR {
				t.Errorf("QR route registered %d times, want %d", n, wantQR)
			}
		})
	}
}

type httpHookEvents struct{ starts, stops []string }

func (e *httpHookEvents) LogEvent(event fxevent.Event) {
	var caller string
	var dst *[]string
	switch v := event.(type) {
	case *fxevent.OnStartExecuted:
		caller, dst = v.CallerName, &e.starts
	case *fxevent.OnStopExecuted:
		caller, dst = v.CallerName, &e.stops
	default:
		return
	}
	for _, name := range []string{"startServer", "installCatalogSyncLifecycle", "startServerRPC", "startSessionResume"} {
		if strings.HasSuffix(caller, "."+name) {
			*dst = append(*dst, name)
			return
		}
	}
}
