//go:build integration

package core

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/computertask"
	"github.com/felinics/memoh/internal/db"
	"github.com/felinics/memoh/internal/db/postgres/sqlc"
	postgresstore "github.com/felinics/memoh/internal/db/postgres/store"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/toolcontext"
)

type roundCleanupMount struct {
	record dbstore.BotRemoteRuntimeBindingRecord
}

func (m roundCleanupMount) GetMount(context.Context, string, string) (dbstore.BotRemoteRuntimeBindingRecord, error) {
	return m.record, nil
}

func (m roundCleanupMount) HasBotPermission(_ context.Context, bot, user, permission string) (bool, error) {
	return bot == m.record.BotID && user == m.record.BotOwnerUserID && permission == "workspace_exec", nil
}

func TestRoundScanFinishesPendingCleanup(t *testing.T) {
	dsn := os.Getenv("MEMOH_NATIVE_QUEUE_TEST_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL DSN not supplied")
	}
	ctx := t.Context()
	pool, err := db.OpenPostgresDSN(ctx, dsn)
	if err != nil {
		t.Fatal("open isolated PostgreSQL failed")
	}
	defer pool.Close()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(context.WithoutCancel(ctx), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	id, user, bot, session, target := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO users(id,username,is_active) VALUES($1,$2,true)`, user, "round-cleanup-"+user)
	exec(`INSERT INTO team_members(user_id,role) VALUES($1,'member')`, user)
	exec(`INSERT INTO bots(id,owner_user_id,name) VALUES($1,$2,'round-cleanup')`, bot, user)
	exec(`INSERT INTO bot_sessions(id,bot_id,created_by_user_id) VALUES($1,$2,$3)`, session, bot, user)
	defer func() {
		exec(`DELETE FROM computer_operations WHERE id=$1`, id)
		exec(`DELETE FROM bots WHERE id=$1`, bot)
		exec(`DELETE FROM users WHERE id=$1`, user)
	}()

	profile := computertarget.NativeHerdrProfile{
		InstanceID: "synthetic", Session: "synthetic", BashPath: `C:\Synthetic\bash.exe`,
		HerdrCLI: `C:\Synthetic\herdr.exe`, HerdrConfigRoot: `C:\Synthetic\herdr`,
	}
	config, err := json.Marshal(map[string]any{"herdr": profile})
	if err != nil {
		t.Fatal(err)
	}
	mount := roundCleanupMount{dbstore.BotRemoteRuntimeBindingRecord{
		ID: target, BotID: bot, RuntimeID: uuid.NewString(), RuntimeUserID: user, BotOwnerUserID: user,
		RuntimeProvider: "memoh", RuntimeProviderConfig: config,
	}}
	relay := computertarget.NewService(mount, mount, func(_ context.Context, _ computertarget.Scope, _ computertarget.Target, method string, _ map[string]any) (computertarget.Receipt, error) {
		var body json.RawMessage
		switch method {
		case "workspace.list":
			body = json.RawMessage(`{"result":{"workspaces":[]}}`)
		case "agent.list":
			body = json.RawMessage(`{"result":{"agents":[]}}`)
		default:
			t.Fatalf("unexpected remote method %q", method)
		}
		return computertarget.Receipt{Execution: "accepted", RequestID: "synthetic-request", Result: body}, nil
	})
	resolved, err := relay.ResolveTarget(ctx, computertarget.Scope{BotID: bot, UserID: user, TargetID: target})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	d := computertask.Details{Kind: "herdr_pi_task", Phase: "pi_round_accepted", Batch: &computertask.BatchDetails{
		Progress: computertarget.BatchProgress{WorkspaceID: "closed-workspace", Attempt: "synthetic"},
		Rounds: []computertask.PiRound{{Number: 1, AcceptedAt: at, Cleanup: "pending", End: &computertask.PiRoundEnd{StopReason: "stop"},
			Events: []computertask.PiRoundEvent{{ID: "synthetic-end", Kind: "end", At: at, State: "woken"}}}},
	}}
	exec(`INSERT INTO computer_operations(id,bot_id,session_id,user_id,target_id,run_id,fingerprint,target_fingerprint,state,details)
		VALUES($1,$2,$3,$4,$5,$6,'fixture',$7,'submitted',$8)`, id, bot, session, user, target, uuid.NewString(), computertarget.TargetFingerprint(resolved), d)
	store := postgresstore.NewWithPool(pool, sqlc.New(pool))
	host := &delegationHost{
		store:                store,
		computerRoundService: computertask.NewService(store, nil, relay, nil, nil),
		computerResume: func(ctx context.Context, _ toolcontext.ComputerBinding) (context.Context, error) {
			return ctx, nil
		},
	}
	if err := host.scanComputerRounds(ctx); err != nil {
		t.Fatal(err)
	}
	var state, cleanup string
	if err := pool.QueryRow(ctx, `SELECT state,details->'batch'->'rounds'->-1->>'cleanup' FROM computer_operations WHERE id=$1`, id).Scan(&state, &cleanup); err != nil {
		t.Fatal(err)
	}
	if state != "completed" || cleanup != "closed" {
		t.Fatalf("scan state=%q cleanup=%q, want completed/closed", state, cleanup)
	}
}
