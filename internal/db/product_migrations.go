package db

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"log/slog"
	"net/url"

	embedded "github.com/felinics/memoh/db"
)

const productJournal = "schema_migrations_product"

func ExtensionMigrationSource() (fs.FS, string) {
	source, err := fs.Sub(embedded.MigrationsFS, "postgres/migrations-product")
	if err != nil {
		panic(err)
	}
	return source, productJournal
}

// RunPostgresChains orders dependent DDL and keeps force scoped to one journal.
func RunPostgresChains(logger *slog.Logger, target MigrationTarget, upstream fs.FS, command string, args []string) error {
	product, table := ExtensionMigrationSource()
	u, err := url.Parse(target.DSN)
	if err != nil {
		return errors.New("invalid migration DSN")
	}
	q := u.Query()
	q.Set("x-migrations-table", table)
	u.RawQuery = q.Encode()
	ext := target
	ext.DSN = u.String()
	runUpstream := func() error { return RunMigrateTarget(logger, target, upstream, command, args) }
	runProduct := func() error { return RunMigrateTarget(logger, ext, product, command, args) }
	switch command {
	case "down":
		if err := runProduct(); err != nil {
			return err
		}
		return runUpstream()
	case "force":
		if len(args) == 2 && args[0] == "product" {
			args = args[1:]
			return runProduct()
		}
		if len(args) == 2 && args[0] == "upstream" {
			args = args[1:]
		}
		return runUpstream()
	default:
		if err := runUpstream(); err != nil {
			return err
		}
		return runProduct()
	}
}

// SwitchLegacyJournal atomically separates a clean legacy version 191. It is
// an explicit offline upgrade step, never invoked by normal startup.
func SwitchLegacyJournal(dsn string) error {
	conn, err := sql.Open("postgres", dsn)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	ctx := context.Background()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, `LOCK TABLE schema_migrations IN ACCESS EXCLUSIVE MODE`); err != nil {
		return err
	}
	var legacy bool
	if err = tx.QueryRowContext(ctx, `SELECT count(*)=1 AND coalesce(bool_and(version=191 AND NOT dirty),false) FROM schema_migrations`).Scan(&legacy); err != nil {
		return err
	}
	if !legacy {
		return errors.New("expected clean single legacy journal at version 191")
	}
	if _, err = tx.ExecContext(ctx, `CREATE TABLE schema_migrations_product(version bigint PRIMARY KEY, dirty boolean NOT NULL); INSERT INTO schema_migrations_product VALUES(191,false); UPDATE schema_migrations SET version=168`); err != nil {
		return err
	}
	return tx.Commit()
}
