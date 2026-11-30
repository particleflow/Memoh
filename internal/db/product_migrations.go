package db

import (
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
