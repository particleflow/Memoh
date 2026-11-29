//go:build integration

package db_test

import (
	"io/fs"
	"testing"
)

func TestProductTransferRemovalMigrationRoundTrip(t *testing.T) {
	pool := freshMigratedDB(t)
	apply := func(name string) {
		t.Helper()
		raw, err := fs.ReadFile(productMigrationsFS(), "0193_remove_runtime_transfer_credentials."+name+".sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(t.Context(), string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	check := func(present bool) {
		t.Helper()
		var count, requiredText, optionalExpiry int
		var index bool
		err := pool.QueryRow(t.Context(), `SELECT count(*),
			count(*) FILTER (WHERE column_name <> 'transfer_expires_at' AND data_type = 'text' AND is_nullable = 'NO' AND column_default = '''''::text'),
			count(*) FILTER (WHERE column_name = 'transfer_expires_at' AND data_type = 'timestamp with time zone' AND is_nullable = 'YES'),
			to_regclass('public.idx_user_runtimes_transfer_credential') IS NOT NULL
			FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'user_runtimes'
			AND column_name IN ('transfer_credential_id', 'transfer_credential_digest', 'transfer_target_digest', 'transfer_expires_at')`).Scan(&count, &requiredText, &optionalExpiry, &index)
		if err != nil {
			t.Fatal(err)
		}
		if present && (count != 4 || requiredText != 3 || optionalExpiry != 1 || !index) || !present && (count != 0 || index) {
			t.Fatalf("present=%t: columns=%d required text=%d optional expiry=%d index=%t", present, count, requiredText, optionalExpiry, index)
		}
	}
	apply("down")
	check(true)
	apply("up")
	check(false)
}
