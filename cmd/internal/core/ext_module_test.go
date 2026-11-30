package core

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.uber.org/fx"
	"go.uber.org/fx/fxevent"

	channelmodule "github.com/felinics/memoh/cmd/internal/channel"
	"github.com/felinics/memoh/internal/config"
	ctr "github.com/felinics/memoh/internal/container"
	"github.com/felinics/memoh/internal/db"
	"github.com/felinics/memoh/internal/db/dbtest"
	"github.com/felinics/memoh/internal/models"
	"github.com/felinics/memoh/internal/telemetry"
)

// A private database keeps the two startup recovery scans isolated from other suites.
func TestServerAssemblyRecoveryAndCatalog(t *testing.T) {
	dsn := os.Getenv("TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("PostgreSQL DSN not supplied")
	}
	ctx := t.Context()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(context.Background()) }()
	name := "core_host_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := admin.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	}()
	cfg, err := config.Load(filepath.Join(t.TempDir(), "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	c := admin.Config()
	cfg.Postgres = config.PostgresConfig{Host: c.Host, Port: int(c.Port), User: c.User, Password: c.Password, Database: name, SSLMode: "disable"}
	if c.TLSConfig != nil {
		cfg.Postgres.SSLMode = "require"
	}
	if err := dbtest.MigratePostgresUp(db.DSN(cfg.Postgres)); err != nil {
		t.Fatal(err)
	}
	cfg.Database.Driver = "postgres"
	cfg.Container.Backend = "docker"
	cfg.Auth.JWTSecret = uuid.NewString()
	cfg.Admin.Password = uuid.NewString()
	cfg.Workspace.DataRoot = t.TempDir()
	cfg.Files.OriginalsRoot = t.TempDir()
	cfg.WorkspaceDependencies.Offline = true
	cfg.PGVector.Enabled = false
	var first, second *models.Service
	var events coreAssemblyEvents
	app := fx.New(fx.Supply(cfg, telemetry.Service{Name: "core-test"}), FoundationModule(), channelmodule.FoundationModule(), ServerModule(), channelmodule.EmbeddedModule(), fx.Replace(slog.New(slog.DiscardHandler)), fx.Decorate(func() ctr.Service { return nil }), assertToolAssembly(t), fx.Populate(&first), fx.Populate(&second), fx.WithLogger(func() fxevent.Logger { return &events }))
	if err := app.Err(); err != nil {
		t.Fatal(err)
	}
	if first == nil || first != second || events.catalogRuns != 1 {
		t.Fatalf("catalog consumers %p and %p, constructor calls %d", first, second, events.catalogRuns)
	}
	start, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := app.Start(start); err != nil {
		t.Fatal(err)
	}
	stop, cancelStop := context.WithTimeout(ctx, 20*time.Second)
	defer cancelStop()
	if err := app.Stop(stop); err != nil {
		t.Fatal(err)
	}
	if want := []string{"injectToolProviders", "recoverDurableFollowUps", "startScheduleService", "startAudioTempStoreCleanup"}; !slices.Equal(events.starts, want) {
		t.Errorf("start order %v, want %v", events.starts, want)
	}
	if want := []string{"startAudioTempStoreCleanup", "startScheduleService"}; !slices.Equal(events.stops, want) {
		t.Errorf("stop order %v, want %v", events.stops, want)
	}
}

type coreAssemblyEvents struct {
	starts, stops []string
	catalogRuns   int
}

func (e *coreAssemblyEvents) LogEvent(event fxevent.Event) {
	var caller string
	var dst *[]string
	switch v := event.(type) {
	case *fxevent.Run:
		if strings.Contains(v.Name, "/core.provideModelsService(") {
			e.catalogRuns++
		}
		return
	case *fxevent.OnStartExecuted:
		caller, dst = v.CallerName, &e.starts
	case *fxevent.OnStopExecuted:
		caller, dst = v.CallerName, &e.stops
	default:
		return
	}
	for _, name := range []string{"injectToolProviders", "recoverDurableFollowUps", "startScheduleService", "startAudioTempStoreCleanup"} {
		if strings.HasSuffix(caller, "."+name) {
			*dst = append(*dst, name)
			return
		}
	}
}
