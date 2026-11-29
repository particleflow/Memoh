package core

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/felinics/memoh/internal/accounts"
	"github.com/felinics/memoh/internal/agent/application"
	"github.com/felinics/memoh/internal/agent/turn"
	"github.com/felinics/memoh/internal/botdelegation"
	"github.com/felinics/memoh/internal/bots"
	messagepkg "github.com/felinics/memoh/internal/chat/message"
	"github.com/felinics/memoh/internal/chat/thread"
	"github.com/felinics/memoh/internal/db"
	"github.com/felinics/memoh/internal/db/postgres/sqlc"
	postgresstore "github.com/felinics/memoh/internal/db/postgres/store"
	"github.com/felinics/memoh/internal/team"
)

// A batch reports once for all its items. The scan must publish exactly one
// aggregate turn after the batch completes, and the per-operation scan must not
// also publish one turn per batch-owned item.
func TestComputerBatchResultPublishesOncePostgres(t *testing.T) {
	dsn := os.Getenv("MEMOH_NATIVE_QUEUE_TEST_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL DSN not supplied")
	}
	ctx := context.Background()
	pool, err := db.OpenPostgresDSN(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	user, bot, session, target := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := pool.Exec(ctx, sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec(`INSERT INTO users(id,username,is_active) VALUES($1,$2,true)`, user, "computer-batch-"+user)
	exec(`INSERT INTO team_members(user_id,role) VALUES($1,'member')`, user)
	exec(`INSERT INTO bots(id,owner_user_id,name) VALUES($1,$2,'computer-batch')`, bot, user)
	exec(`INSERT INTO bot_sessions(id,bot_id,created_by_user_id,runtime_fencing_token) VALUES($1,$2,$3,1)`, session, bot, user)
	exec(`SELECT set_config('memoh.team_id',$1,false)`, team.DefaultTeamID)
	defer func() {
		exec(`DELETE FROM computer_task_batches WHERE bot_id=$1`, bot)
		exec(`DELETE FROM computer_operations WHERE bot_id=$1`, bot)
		exec(`DELETE FROM bots WHERE id=$1`, bot)
		exec(`DELETE FROM team_members WHERE user_id=$1`, user)
		exec(`DELETE FROM users WHERE id=$1`, user)
	}()

	batch := uuid.NewString()
	// One batch-owned operation that is already terminal: it must not produce
	// its own per-operation result turn.
	owned := uuid.NewString()
	eventID, delivery := computerBatchEndFixture(batch)
	items, _ := json.Marshal([]map[string]any{
		{"spec": map[string]any{"kind": "herdr_pi_task", "task": "synthetic first", "model": "synthetic-model"}, "state": "succeeded", "operation_id": owned, "outcome": "succeeded", "batch_end_id": eventID},
		{"spec": map[string]any{"kind": "herdr_pi_task", "task": "synthetic second", "model": "synthetic-model"}, "state": "failed", "operation_id": uuid.NewString(), "outcome": "failed", "error": "failed"},
	})
	exec(`INSERT INTO computer_task_batches(id,bot_id,session_id,user_id,target_id,run_id,label,fingerprint,state,items,result_delivery) VALUES($1,$2,$3,$4,$5,$6,$7,$8,'completed',$9,$10)`,
		batch, bot, session, user, target, "run-batch-report", "synthetic batch", "fp-"+batch, items, delivery)
	details, _ := json.Marshal(map[string]any{"kind": "herdr_pi_task", "batch_owner": batch, "batch": map[string]any{"progress": map[string]any{}, "result": map[string]any{"outcome": "succeeded"}}})
	exec(`INSERT INTO computer_operations(id,bot_id,session_id,user_id,target_id,run_id,fingerprint,target_fingerprint,state,details) VALUES($1,$2,$3,$4,$5,$6,$7,$8,'completed',$9)`,
		owned, bot, session, user, target, "run-item", "f-"+owned, "tf-"+owned, details)

	var received []turn.StartTurnCommand
	var mu sync.Mutex
	store := postgresstore.NewWithPool(pool, sqlc.New(pool))
	acc := accounts.NewService(nil, store)
	botsService := bots.NewService(nil, postgresstore.NewQueriesWithPool(pool, store.SQLC()))
	sessions := thread.NewService(nil, postgresstore.NewQueriesWithPool(pool, store.SQLC()), nil)
	h := &delegationHost{store: store, accounts: acc, permissions: &applicationBotPermissionChecker{bots: botsService, accounts: acc}, sessions: sessions, messages: messagepkg.NewService(nil, postgresstore.NewQueriesWithPool(pool, store.SQLC()))}
	h.service = botdelegation.NewService(&botdelegation.Authority{Permissions: h, Sessions: sessions, Workdirs: delegationWorkdirs{store}, Mounts: store, Assets: h}, botdelegation.NewPostgresLedger(store.SQLC()), nil, nil, time.Minute)
	h.service.Host = h
	t.Cleanup(h.service.Close)
	h.resultSubmit = func(_ context.Context, _ string, cmd turn.StartTurnCommand) error {
		mu.Lock()
		defer mu.Unlock()
		received = append(received, cmd)
		return nil
	}

	for range 3 {
		if err = h.scanResults(ctx); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	delivered := append([]turn.StartTurnCommand(nil), received...)
	mu.Unlock()
	if len(delivered) == 0 {
		t.Fatal("batch published no aggregate turn")
	}
	// The submit sink writes no publication row, so a scan can offer the same event again.
	events := map[string]bool{}
	for _, cmd := range delivered {
		if cmd.DelegationResultID != eventID || cmd.Query != computerRoundInput {
			t.Fatalf("expected only the batch end event: id=%q query=%q", cmd.DelegationResultID, cmd.Query)
		}
		if cmd.TaskResultReceipt != "" {
			t.Fatalf("batch-owned operation %s produced a task result receipt: %q", owned, cmd.TaskResultReceipt)
		}
		events[cmd.DelegationResultID] = true
	}
	if len(events) != 1 {
		t.Fatalf("batch produced %d distinct events, want one aggregate", len(events))
	}
}

func computerBatchEndFixture(batch string) (string, []byte) {
	id := computerRoundPrefix + "batch:" + batch + ":end"
	delivery, _ := json.Marshal(map[string]map[string]any{
		id: {"id": id, "kind": "end", "at": time.Now().UTC(), "state": "pending"},
	})
	return id, delivery
}

func TestComputerBatchRoundPrepareIsEventBoundPostgres(t *testing.T) {
	dsn := os.Getenv("MEMOH_NATIVE_QUEUE_TEST_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL DSN not supplied")
	}
	ctx := context.Background()
	pool, err := db.OpenPostgresDSN(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	user, bot, session, target := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := pool.Exec(ctx, sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec(`INSERT INTO users(id,username,is_active) VALUES($1,$2,true)`, user, "computer-batch-prepare-"+user)
	exec(`INSERT INTO team_members(user_id,role) VALUES($1,'member')`, user)
	exec(`INSERT INTO bots(id,owner_user_id,name) VALUES($1,$2,'computer-batch-prepare')`, bot, user)
	exec(`INSERT INTO bot_sessions(id,bot_id,created_by_user_id,runtime_fencing_token) VALUES($1,$2,$3,1)`, session, bot, user)
	exec(`SELECT set_config('memoh.team_id',$1,false)`, team.DefaultTeamID)
	defer func() {
		exec(`DELETE FROM computer_task_batches WHERE bot_id=$1`, bot)
		exec(`DELETE FROM bots WHERE id=$1`, bot)
		exec(`DELETE FROM team_members WHERE user_id=$1`, user)
		exec(`DELETE FROM users WHERE id=$1`, user)
	}()
	batch, runtimeID := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO user_runtimes(id,user_id,name,api_token,activated_at,pending_expires_at) VALUES($1,$2,'computer-batch-fixture',$3,now(),NULL)`, runtimeID, user, uuid.NewString())
	exec(`INSERT INTO bot_remote_runtime_bindings(id,bot_id,runtime_id) VALUES($1,$2,$3)`, target, bot, runtimeID)
	eventID, delivery := computerBatchEndFixture(batch)
	items, _ := json.Marshal([]map[string]any{
		{"spec": map[string]any{"kind": "herdr_pi_task", "task": "synthetic only", "model": "synthetic-model"}, "state": "succeeded", "operation_id": uuid.NewString(), "outcome": "succeeded", "batch_end_id": eventID},
	})
	exec(`INSERT INTO computer_task_batches(id,bot_id,session_id,user_id,target_id,run_id,fingerprint,state,items,result_delivery) VALUES($1,$2,$3,$4,$5,$6,$7,'completed',$8,$9)`,
		batch, bot, session, user, target, "run-batch-prepare", "fp-"+batch, items, delivery)

	var received []turn.StartTurnCommand
	var mu sync.Mutex
	store := postgresstore.NewWithPool(pool, sqlc.New(pool))
	acc := accounts.NewService(nil, store)
	botsService := bots.NewService(nil, postgresstore.NewQueriesWithPool(pool, store.SQLC()))
	sessions := thread.NewService(nil, postgresstore.NewQueriesWithPool(pool, store.SQLC()), nil)
	h := &delegationHost{store: store, accounts: acc, permissions: &applicationBotPermissionChecker{bots: botsService, accounts: acc}, sessions: sessions, messages: messagepkg.NewService(nil, postgresstore.NewQueriesWithPool(pool, store.SQLC()))}
	h.service = botdelegation.NewService(&botdelegation.Authority{Permissions: h, Sessions: sessions, Workdirs: delegationWorkdirs{store}, Mounts: store, Assets: h}, botdelegation.NewPostgresLedger(store.SQLC()), nil, nil, time.Minute)
	h.service.Host = h
	t.Cleanup(h.service.Close)
	h.resultSubmit = func(_ context.Context, _ string, cmd turn.StartTurnCommand) error {
		mu.Lock()
		defer mu.Unlock()
		received = append(received, cmd)
		return nil
	}
	if err = h.scanResults(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(received) == 0 {
		mu.Unlock()
		t.Fatal("batch published no aggregate turn")
	}
	first := received[0]
	mu.Unlock()
	if first.DelegationResultID != eventID {
		t.Fatalf("aggregate event ID=%q, want %q", first.DelegationResultID, eventID)
	}
	request := application.ChatRequest{
		BotID: first.BotID, ThreadID: first.ThreadID, UserID: first.UserID,
		DelegationResultID: first.DelegationResultID, TaskResultReceipt: first.TaskResultReceipt, Query: first.Query,
		CurrentChannel: first.CurrentChannel, ChatID: first.ChatID, RouteID: first.RouteID,
		ReplyTarget: first.ReplyTarget, ConversationType: first.ConversationType, WorkspaceTargetID: first.WorkspaceTargetID,
	}
	if _, prepared, err := h.prepare(ctx, request); err != nil {
		t.Fatalf("stored batch event refused: %v", err)
	} else if !strings.Contains(prepared.ModelQuery, "1 items, 1 succeeded") {
		t.Fatalf("prepared query=%q", prepared.ModelQuery)
	}
	forged := request
	forged.DelegationResultID = computerRoundPrefix + "batch:" + uuid.NewString() + ":end"
	if _, _, err = h.prepare(ctx, forged); err == nil {
		t.Fatal("event naming another batch accepted")
	}
	// Keep the batch and its identity valid while removing the recorded event.
	exec(`UPDATE computer_task_batches SET result_delivery = result_delivery - $2::text WHERE id = $1`, batch, eventID)
	if _, _, err = h.prepare(ctx, request); err == nil {
		t.Fatal("event missing from the batch delivery accepted")
	}
}
