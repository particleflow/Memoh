package db_test

import (
	"errors"
	"io/fs"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source/iofs"

	embedded "github.com/felinics/memoh/db"
)

// Contract 3.1 upstream half, J-1. Expected green for Up; the complete Down
// is also asserted, so an upstream rollback incompatibility stays observable.
func TestContract3_UpstreamRoundTrip(t *testing.T) {
	dsn := teamMigrationDSN(t)
	tree, e := fs.Sub(embedded.MigrationsFS, "postgres/migrations")
	if e != nil {
		t.Fatal(e)
	}
	source, e := iofs.New(tree, ".")
	if e != nil {
		t.Fatal(e)
	}
	m, e := migrate.NewWithSourceInstance("iofs", source, dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _, _ = m.Close() }()
	if _, _, e = m.Version(); !errors.Is(e, migrate.ErrNilVersion) {
		t.Fatalf("fixture journal must be empty, got %v", e)
	}
	if e = m.Up(); e != nil {
		t.Fatalf("upstream Up: %v", e)
	}
	v, d, e := m.Version()
	t.Logf("upstream version=%d dirty=%t", v, d)
	if e != nil || v != 173 || d {
		t.Fatalf("unexpected upstream head %d %t %v", v, d, e)
	}
	if e = m.Up(); !errors.Is(e, migrate.ErrNoChange) {
		t.Fatalf("second Up=%v", e)
	}
	if e = m.Down(); e != nil {
		v, d, _ = m.Version()
		t.Fatalf("upstream Down stopped at version=%d dirty=%t: %v", v, d, e)
	}
	if _, _, e = m.Version(); !errors.Is(e, migrate.ErrNilVersion) {
		t.Fatalf("after Down: %v", e)
	}
}
