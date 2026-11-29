package db_test

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/lib/pq"

	embedded "github.com/felinics/memoh/db"
	"github.com/felinics/memoh/internal/config"
	"github.com/felinics/memoh/internal/db"
)

// Destructive scenarios use a newly allocated database per test.
func contract3Empty(t *testing.T) (string, *sql.DB, fs.FS) {
	t.Helper()
	dsn := teamMigrationDSN(t)
	conn, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var empty bool
	if err = conn.QueryRowContext(t.Context(), `SELECT NOT EXISTS(SELECT FROM pg_tables WHERE schemaname='public')`).Scan(&empty); err != nil || !empty {
		t.Fatalf("empty database required: empty=%v err=%v", empty, err)
	}
	src, err := fs.Sub(embedded.MigrationsFS, "postgres/migrations")
	if err != nil {
		t.Fatal(err)
	}
	return dsn, conn, src
}

func contract3Chain(t *testing.T, dsn string, source fs.FS, table string) *migrate.Migrate {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("x-migrations-table", table)
	u.RawQuery = q.Encode()
	src, err := iofs.New(source, ".")
	if err != nil {
		t.Fatal(err)
	}
	m, err := migrate.NewWithSourceInstance("iofs", src, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.Close() })
	return m
}

func contract3Version(t *testing.T, m *migrate.Migrate, want uint) {
	t.Helper()
	v, d, e := m.Version()
	if e != nil || v != want || d {
		t.Fatalf("version=%d dirty=%v error=%v want=%d", v, d, e, want)
	}
}

func contract3OK(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}

// Contract 3.1, J-1. Independent journals and reversible migrations.
func TestContract3_EmptyDualChain(t *testing.T) {
	dsn, _, src := contract3Empty(t)
	ext, table := db.ExtensionMigrationSource()
	if table == "" || table == "schema_migrations" {
		t.Fatal("separate extension journal required")
	}
	up := contract3Chain(t, dsn, src, "schema_migrations")
	local := contract3Chain(t, dsn, ext, table)
	contract3OK(t, up.Up())
	contract3OK(t, local.Up())
	contract3Version(t, up, 173)
	contract3Version(t, local, 192)
	for _, m := range []*migrate.Migrate{up, local} {
		if err := m.Up(); !errors.Is(err, migrate.ErrNoChange) {
			t.Fatalf("second up: %v", err)
		}
	}
	contract3OK(t, local.Down())
	if _, _, e := local.Version(); !errors.Is(e, migrate.ErrNilVersion) {
		t.Fatalf("extension rollback: %v", e)
	}
	contract3Version(t, up, 173)
	contract3OK(t, up.Down())
	if _, _, e := up.Version(); !errors.Is(e, migrate.ErrNilVersion) {
		t.Fatalf("upstream rollback: %v", e)
	}
}

// Contract 3.2, J-1. Legacy journal cutover preserves product records.
func TestContract3_Legacy191Cutover(t *testing.T) {
	dsn, conn, src := contract3Empty(t)
	ext, table := db.ExtensionMigrationSource()
	up := contract3Chain(t, dsn, src, "schema_migrations")
	contract3OK(t, up.Migrate(168))
	legacy := contract3Chain(t, dsn, ext, "schema_migrations") // The standalone source starts at 169; run it against a fresh journal, retaining all upstream objects.
	_, e := conn.ExecContext(t.Context(), `DELETE FROM schema_migrations WHERE version=168 AND NOT dirty`)
	contract3OK(t, e)
	contract3OK(t, legacy.Migrate(191))
	contract3Version(t, legacy, 191)
	_, e = conn.ExecContext(t.Context(), `SELECT set_config('memoh.team_id','00000000-0000-0000-0000-000000000001',true); INSERT INTO users(id,username,is_active) VALUES('00000000-0000-4000-a000-000000000011','r0-user',true); INSERT INTO team_members(user_id,role) VALUES('00000000-0000-4000-a000-000000000011','admin');INSERT INTO bots(id,owner_user_id,name) VALUES('00000000-0000-4000-a000-000000000012','00000000-0000-4000-a000-000000000011','r0-bot');INSERT INTO bot_sessions(id,bot_id) VALUES('00000000-0000-4000-a000-000000000013','00000000-0000-4000-a000-000000000012');INSERT INTO bot_history_message_compacts(bot_id,session_id,status,summary,compaction_epoch,completed_at) VALUES('00000000-0000-4000-a000-000000000012','00000000-0000-4000-a000-000000000013','ok','active',0,now())`)
	contract3OK(t, e)
	var active int
	contract3OK(t, conn.QueryRowContext(t.Context(), `SELECT count(*) FROM bot_history_message_compacts WHERE status='ok' AND superseded_by IS NULL`).Scan(&active))
	if active != 1 {
		t.Fatalf("active fixture summaries=%d", active)
	}
	contract3OK(t, db.SwitchLegacyJournal(dsn))
	contract3Version(t, up, 168)
	local := contract3Chain(t, dsn, ext, table)
	contract3Version(t, local, 191)
	contract3OK(t, local.Up())
	contract3OK(t, up.Up())
	contract3Version(t, up, 173)
	for _, m := range []*migrate.Migrate{up, local} {
		if e := m.Up(); !errors.Is(e, migrate.ErrNoChange) {
			t.Fatalf("second up=%v", e)
		}
	}
	var rows int
	var objects bool
	contract3OK(t, conn.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM bot_history_checkpoints),to_regclass('public.session_reads') IS NOT NULL AND (SELECT count(*)=2 FROM information_schema.columns WHERE table_schema='public' AND table_name='schedule' AND column_name IN ('notify_policy','contact_via_channels'))`).Scan(&rows, &objects))
	if rows != active || !objects {
		t.Fatalf("checkpoints=%d active=%d objects=%v", rows, active, objects)
	}
	var v int
	contract3OK(t, conn.QueryRowContext(t.Context(), "SELECT version FROM "+pq.QuoteIdentifier(table)+" WHERE NOT dirty").Scan(&v))
	if v != 192 {
		t.Fatalf("extension journal=%d", v)
	}
}

var (
	teamTestDBSeq atomic.Uint64
	teamTestDBs   sync.Map
)

// teamMigrationDSN creates a database dedicated to the current test. Team
// migration tests drop schemas and step migrations backward, so they must not
// share TEST_POSTGRES_DSN with other integration packages.
func teamMigrationDSN(t *testing.T) string {
	t.Helper()
	if dsn, ok := teamTestDBs.Load(t.Name()); ok {
		return dsn.(string)
	}

	baseDSN := os.Getenv("TEST_POSTGRES_DSN")
	if baseDSN == "" {
		t.Skip("TEST_POSTGRES_DSN is not set")
	}
	cfg, err := pgxpool.ParseConfig(baseDSN)
	if err != nil {
		t.Fatalf("parse TEST_POSTGRES_DSN: %v", err)
	}
	admin, err := pgxpool.NewWithConfig(context.Background(), cfg.Copy())
	if err != nil {
		t.Fatalf("connect admin database: %v", err)
	}
	defer admin.Close()

	dbName := "memoh_team_test_" + strconv.Itoa(os.Getpid()) + "_" + strconv.FormatUint(teamTestDBSeq.Add(1), 10)
	if _, err := admin.Exec(context.Background(), "CREATE DATABASE "+dbName); err != nil {
		t.Fatalf("create isolated test database: %v", err)
	}
	testCfg := cfg.Copy()
	testCfg.ConnConfig.Database = dbName
	sslMode := "disable"
	if testCfg.ConnConfig.TLSConfig != nil {
		sslMode = "require"
	}
	testDSN := db.DSN(config.PostgresConfig{
		Host:     testCfg.ConnConfig.Host,
		Port:     int(testCfg.ConnConfig.Port),
		User:     testCfg.ConnConfig.User,
		Password: testCfg.ConnConfig.Password,
		Database: dbName,
		SSLMode:  sslMode,
	})
	teamTestDBs.Store(t.Name(), testDSN)
	t.Cleanup(func() {
		teamTestDBs.Delete(t.Name())
		cleanup, err := pgxpool.NewWithConfig(context.Background(), cfg.Copy())
		if err != nil {
			return
		}
		defer cleanup.Close()
		_, _ = cleanup.Exec(context.Background(), "DROP DATABASE IF EXISTS "+dbName+" WITH (FORCE)")
	})
	return testDSN
}
