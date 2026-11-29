package core

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"

	"github.com/felinics/memoh/internal/computertask"
	"github.com/felinics/memoh/internal/db"
	"github.com/felinics/memoh/internal/db/postgres/sqlc"
	postgresstore "github.com/felinics/memoh/internal/db/postgres/store"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/toolcontext"
)

func TestPeriodicScanFindsRunningRoundAssertionPostgres(t *testing.T) {
	dsn := os.Getenv("MEMOH_NATIVE_QUEUE_TEST_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL DSN not supplied")
	}
	ctx := t.Context()
	pool, err := db.OpenPostgresDSN(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(context.WithoutCancel(ctx), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	user, bot, session, target := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO users(id,username,is_active) VALUES($1,$2,true)`, user, "round-assertion-"+user)
	exec(`INSERT INTO team_members(user_id,role) VALUES($1,'member')`, user)
	exec(`INSERT INTO bots(id,owner_user_id,name) VALUES($1,$2,'round-assertion')`, bot, user)
	exec(`INSERT INTO bot_sessions(id,bot_id,created_by_user_id) VALUES($1,$2,$3)`, session, bot, user)
	defer func() {
		exec(`DELETE FROM computer_operations WHERE bot_id=$1`, bot)
		exec(`DELETE FROM bots WHERE id=$1`, bot)
		exec(`DELETE FROM users WHERE id=$1`, user)
	}()
	exec(`INSERT INTO computer_operations(id,bot_id,session_id,user_id,target_id,run_id,fingerprint,target_fingerprint,state,details)
		VALUES($1,$2,$3,$4,$5,$6,'fixture','fixture','submitted',
		'{"kind":"herdr_pi_task","target_snapshot":{"native_runtime_id":"periodic-scan-runtime"},"batch":{"rounds":[{"number":1,"end":{"stop_reason":"stop"},"assertion":{"state":"running","command":"true","work_dir":"fixture","expected":1}}]}}')`,
		uuid.NewString(), bot, session, user, target, uuid.NewString())
	attempts := 0
	h := &delegationHost{
		store:                postgresstore.NewWithPool(pool, sqlc.New(pool)),
		computerRoundService: &computertask.Service{},
		computerResume: func(_ context.Context, b toolcontext.ComputerBinding) (context.Context, error) {
			if b.TargetID == target {
				attempts++
			}
			return nil, computertask.ErrDenied
		},
	}
	for want := 1; want <= 2; want++ {
		if err := h.scanResults(ctx); err != nil {
			t.Fatal(err)
		}
		if attempts != want {
			t.Fatalf("periodic scan %d: recovery attempts=%d, want %d", want, attempts, want)
		}
	}
}

func TestHerdrAlignRearmClaimedWakeOncePostgres(t *testing.T) {
	dsn := os.Getenv("MEMOH_NATIVE_QUEUE_TEST_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL DSN not supplied")
	}
	ctx := t.Context()
	pool, err := db.OpenPostgresDSN(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(text string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, text, args...); err != nil {
			t.Fatal(err)
		}
	}
	user, bot, session, run, turn := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO users(id,username,is_active) VALUES($1,$2,true)`, user, "herdr-align-"+user)
	exec(`INSERT INTO team_members(user_id,role) VALUES($1,'member')`, user)
	exec(`INSERT INTO bots(id,owner_user_id,name) VALUES($1,$2,'herdr-align')`, bot, user)
	exec(`INSERT INTO bot_sessions(id,bot_id,created_by_user_id,runtime_fencing_token) VALUES($1,$2,$3,42)`, session, bot, user)
	defer func() { exec(`DELETE FROM bots WHERE id=$1`, bot); exec(`DELETE FROM users WHERE id=$1`, user) }()
	key := "follow-up:" + uuid.NewString()
	exec(`INSERT INTO session_runs(run_id,bot_id,session_id,invocation_id,turn_id,turn_position,state,input_json,input_fingerprint,owner_id,owner_since,fencing_token,error_code)
	VALUES($1,$2,$3,$4,$5,1,'lost',jsonb_build_object('query',$6::text),'example','dead-owner',now(),42,'runtime_owner_lease_expired')`, run, bot, session, key, turn, computerRoundInput)
	h := &delegationHost{store: postgresstore.NewWithPool(pool, sqlc.New(pool))}
	op := dbstore.ComputerOperationRecord{BotID: bot, SessionID: session, UserID: user}
	for attempt, want := range []bool{true, false} {
		got, err := h.rearmComputerRound(ctx, op, key)
		if err != nil || got != want {
			t.Fatalf("rearm %d: got %v, want %v, err=%v", attempt, got, want, err)
		}
	}
	var gotID, state string
	if err := pool.QueryRow(context.WithoutCancel(ctx), `SELECT run_id::text,state FROM session_runs WHERE session_id=$1 AND invocation_id=$2`, session, key).Scan(&gotID, &state); err != nil || gotID != run || state != "accepted" {
		t.Fatalf("id=%s state=%s err=%v", gotID, state, err)
	}
}
