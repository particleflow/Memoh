package db_test

import (
	"database/sql"
	"os"
	"strings"
	"testing"

	"github.com/felinics/memoh/internal/db"
)

// Compare public object identities and table/view column types in a freshly
// migrated database against a separately migrated legacy product database.
// 0169 retires bot compaction settings; 0170 replaces old summary references
// with checkpoints. All other legacy objects must still exist.
func TestProductSchemaContainsLegacyObjects(t *testing.T) {
	legacyDSN := os.Getenv("TEST_LEGACY_POSTGRES_DSN")
	if legacyDSN == "" {
		t.Skip("requires legacy product database at version 191")
	}
	currentDSN, _, upstream := contract3Empty(t)
	product, table := db.ExtensionMigrationSource()
	up := contract3Chain(t, currentDSN, upstream, "schema_migrations")
	local := contract3Chain(t, currentDSN, product, table)
	contract3OK(t, up.Up())
	contract3OK(t, local.Up())
	const inventory = `SELECT 'relation:'||relkind::text||':'||relname FROM pg_class WHERE relnamespace='public'::regnamespace UNION ALL SELECT 'column:'||c.relname||'.'||a.attname||':'||format_type(a.atttypid,a.atttypmod) FROM pg_attribute a JOIN pg_class c ON c.oid=a.attrelid WHERE c.relnamespace='public'::regnamespace AND c.relkind IN ('r','v','m','p') AND a.attnum>0 AND NOT a.attisdropped UNION ALL SELECT 'constraint:'||conrelid::regclass||'.'||conname FROM pg_constraint WHERE connamespace='public'::regnamespace UNION ALL SELECT 'policy:'||tablename||'.'||policyname FROM pg_policies WHERE schemaname='public' UNION ALL SELECT 'function:'||oid::regprocedure FROM pg_proc WHERE pronamespace='public'::regnamespace UNION ALL SELECT 'trigger:'||tgrelid::regclass||'.'||tgname FROM pg_trigger WHERE NOT tgisinternal AND tgrelid IN (SELECT oid FROM pg_class WHERE relnamespace='public'::regnamespace)`
	read := func(dsn string, version int) map[string]bool {
		conn, err := sql.Open("postgres", dsn)
		contract3OK(t, err)
		defer func() { _ = conn.Close() }()
		var valid bool
		contract3OK(t, conn.QueryRowContext(t.Context(), `SELECT version=$1 AND NOT dirty FROM schema_migrations`, version).Scan(&valid))
		if !valid {
			t.Fatal("unexpected comparison database version")
		}
		rows, err := conn.QueryContext(t.Context(), inventory)
		contract3OK(t, err)
		defer func() { _ = rows.Close() }()
		objects := map[string]bool{}
		for rows.Next() {
			var key string
			contract3OK(t, rows.Scan(&key))
			objects[key] = true
		}
		contract3OK(t, rows.Err())
		return objects
	}
	current := read(currentDSN, 173)
	for k := range read(legacyDSN, 191) {
		if !current[k] && !retiredLegacySchemaObject(k) {
			t.Errorf("missing legacy object %s", k)
		}
	}
}

func retiredLegacySchemaObject(key string) bool {
	if rest, ok := strings.CutPrefix(key, "constraint:"); ok {
		table, name, found := strings.Cut(rest, ".")
		column, owned := strings.CutPrefix(name, table+"_")
		column, notNull := strings.CutSuffix(column, "_not_null")
		if found && owned && notNull {
			return retiredLegacySchemaObject("column:" + table + "." + column + ":")
		}
	}
	if strings.HasPrefix(key, "column:") {
		location, _, _ := strings.Cut(strings.TrimPrefix(key, "column:"), ":")
		switch location {
		case "user_runtimes.transfer_credential_id", "user_runtimes.transfer_credential_digest", "user_runtimes.transfer_target_digest", "user_runtimes.transfer_expires_at", "bots.compaction_enabled", "bots.compaction_model_id", "bots.compaction_target_percent", "bots.compaction_threshold", "bot_history_message_compacts.anchor_end_ms", "bot_history_message_compacts.anchor_start_ms", "bot_history_message_compacts.artifact_level", "bot_history_message_compacts.artifact_version", "bot_history_message_compacts.compaction_epoch", "bot_history_message_compacts.coverage", "bot_history_message_compacts.parent_ids", "bot_history_message_compacts.superseded_at", "bot_history_message_compacts.superseded_by", "bot_history_messages.compact_id", "bot_sessions.compaction_epoch", "bot_visible_history_messages.compact_id":
			return true
		}
	}
	switch key {
	case "relation:i:idx_user_runtimes_transfer_credential", "relation:i:idx_bot_history_messages_compact", "relation:i:idx_compacts_active_session", "relation:i:idx_compacts_owner_epoch", "constraint:bot_history_message_compacts.bot_history_message_compacts_superseded_by_fkey", "constraint:bot_history_messages.fk_compact_id", "constraint:bots.bots_compaction_model_id_fkey":
		return true
	}
	return false
}
