package db_test

import (
	"database/sql"
	"os"
	"testing"

	_ "github.com/lib/pq"

	embedded "github.com/felinics/memoh/db"
)

// Contract 3.3, J-1. Green: 0172 closes both kinds of pending decision for
// every terminal state and preserves pending decisions on running runs.
func TestContract3_EndedRunDecisions(t *testing.T) {
	t.Parallel()
	dsn := os.Getenv("TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN required")
	}
	db, e := sql.Open("postgres", dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = db.Close() }()
	tx, e := db.BeginTx(t.Context(), nil)
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = tx.Rollback() }()
	exec := func(s string) {
		t.Helper()
		if _, err := tx.ExecContext(t.Context(), s); err != nil {
			t.Fatal(err)
		}
	}
	// Temporary fixture tables shadow all three unqualified migration targets.
	exec(`CREATE TEMP TABLE session_runs(team_id int,run_id int,state text); CREATE TEMP TABLE user_input_requests(team_id int,run_id int,status text,result_json jsonb,responded_at timestamptz,canceled_at timestamptz,updated_at timestamptz); CREATE TEMP TABLE tool_approval_requests(team_id int,run_id int,status text,decision_reason text,decided_at timestamptz); INSERT INTO session_runs VALUES(1,1,'completed'),(1,2,'aborted'),(1,3,'failed'),(1,4,'lost'),(1,5,'running'); INSERT INTO user_input_requests(team_id,run_id,status) SELECT team_id,run_id,'pending' FROM session_runs; INSERT INTO tool_approval_requests(team_id,run_id,status) SELECT team_id,run_id,'pending' FROM session_runs`)
	migration, e := embedded.MigrationsFS.ReadFile("postgres/migrations/0172_close_decisions_of_ended_runs.up.sql")
	if e != nil {
		t.Fatal(e)
	}
	exec(string(migration))
	for _, tc := range []struct{ table, closed string }{{"user_input_requests", "canceled"}, {"tool_approval_requests", "cancelled"}} {
		var closed, live int
		e = tx.QueryRowContext(t.Context(), `SELECT count(*) FILTER(WHERE run_id<=4 AND status=$1),count(*) FILTER(WHERE run_id=5 AND status='pending') FROM `+tc.table, tc.closed).Scan(&closed, &live)
		if e != nil {
			t.Fatal(e)
		}
		t.Logf("%s terminal_closed=%d live_pending=%d", tc.table, closed, live)
		if closed != 4 || live != 1 {
			t.Fail()
		}
	}
}
