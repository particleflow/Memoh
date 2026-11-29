package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/felinics/twilight/sdk"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/felinics/memoh/internal/accounts"
	"github.com/felinics/memoh/internal/agent/application"
	"github.com/felinics/memoh/internal/agent/background"
	"github.com/felinics/memoh/internal/agent/context/compaction"
	historyfrag "github.com/felinics/memoh/internal/agent/context/history"
	"github.com/felinics/memoh/internal/agent/runtime/native"
	sessionruntime "github.com/felinics/memoh/internal/agent/runtime/session"
	"github.com/felinics/memoh/internal/agent/runtime/session/ledger"
	tools "github.com/felinics/memoh/internal/agent/tool"
	"github.com/felinics/memoh/internal/agent/toolexec"
	"github.com/felinics/memoh/internal/agent/turn"
	messagepkg "github.com/felinics/memoh/internal/chat/message"
	"github.com/felinics/memoh/internal/chat/thread"
	"github.com/felinics/memoh/internal/contextview"
	dbpkg "github.com/felinics/memoh/internal/db"
	"github.com/felinics/memoh/internal/db/postgres/sqlc"
	postgresstore "github.com/felinics/memoh/internal/db/postgres/store"
	"github.com/felinics/memoh/internal/models"
	"github.com/felinics/memoh/internal/runtimefence"
	"github.com/felinics/memoh/internal/settings"
)

type slowFoldFixture struct {
	t                     *testing.T
	ctx                   context.Context
	pool                  *pgxpool.Pool
	botID, userID, parent string
	spawn                 *tools.SpawnProvider
	messages              messagepkg.Service
	slow                  atomic.Bool
}

func writeFoldEvent(w http.ResponseWriter, text string) {
	content, _ := json.Marshal(text)
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = fmt.Fprintf(w, "data: {\"id\":\"r\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%s},\"finish_reason\":null}]}\n\n"+
		"data: {\"id\":\"r\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", content)
}

func newSlowFoldFixture(t *testing.T) *slowFoldFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	t.Cleanup(cancel)
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("set TEST_POSTGRES_DSN to run the slow-fold watchdog test")
	}
	pool, err := dbpkg.OpenPostgresDSN(ctx, dsn)
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	t.Cleanup(pool.Close)
	f := &slowFoldFixture{t: t, ctx: ctx, pool: pool}
	f.userID, f.botID, f.parent = uuid.NewString(), uuid.NewString(), uuid.NewString()
	name := "review-g-" + uuid.NewString()
	for _, fixture := range []struct {
		sql  string
		args []any
	}{
		{`WITH u AS (INSERT INTO users (id, username, is_active) VALUES ($1::uuid, $1::text, true) RETURNING id)
			INSERT INTO team_members (user_id, role) SELECT id, 'admin' FROM u`, []any{f.userID}},
		{`INSERT INTO bots (id, owner_user_id, name) VALUES ($1::uuid, $2, $3)`, []any{f.botID, f.userID, name}},
		{`INSERT INTO bot_sessions (id, bot_id, channel_type, runtime_type, type) VALUES ($1, $2, 'local', 'model', 'chat')`, []any{f.parent, f.botID}},
	} {
		if _, err := pool.Exec(ctx, fixture.sql, fixture.args...); err != nil {
			t.Fatalf("fixture: %v", err)
		}
	}
	var providerID, chatModel string
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM bots WHERE id=$1`, f.botID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, f.userID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM models WHERE id=$1`, chatModel)
		_, _ = pool.Exec(context.Background(), `DELETE FROM providers WHERE id=$1`, providerID)
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		var request struct {
			Stream   bool              `json:"stream"`
			Messages []json.RawMessage `json:"messages"`
		}
		if err := json.Unmarshal(body, &request); err != nil {
			t.Error(err)
			return
		}
		n := len(request.Messages)
		summary := n > 0 && bytes.Contains(request.Messages[n-1], []byte("[Context compaction]"))
		if summary {
			if f.slow.Load() {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(1500 * time.Millisecond):
				}
			}
			writeFoldEvent(w, "Earlier backlog summarized.")
			return
		}
		writeFoldEvent(w, "CHILD_DONE")
	}))
	t.Cleanup(server.Close)
	providerID, chatModel = uuid.NewString(), uuid.NewString()
	providerConfig, _ := json.Marshal(map[string]string{"base_url": server.URL, "api_key": "test-key"})
	if _, err := pool.Exec(ctx, `INSERT INTO providers(id,name,client_type,config) VALUES($1,$2,'openai-completions',$3)`, providerID, providerID, providerConfig); err != nil {
		t.Fatal(err)
	}
	config, _ := json.Marshal(map[string]any{"context_window": 16000, "max_output_tokens": 2000, "compatibilities": []string{}})
	if _, err := pool.Exec(ctx, `INSERT INTO models(id,model_id,provider_id,config) VALUES($1,'chat-model',$2,$3)`, chatModel, providerID, config); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE bots SET chat_model_id=$2 WHERE id=$1`, f.botID, chatModel); err != nil {
		t.Fatal(err)
	}
	logger := slog.Default()
	queries := postgresstore.NewQueriesWithPool(pool, sqlc.New(pool))
	f.messages = messagepkg.NewService(logger, queries)
	manager := sessionruntime.NewManager(sessionruntime.NewMemoryBackend(), sessionruntime.Options{OwnerID: uuid.NewString(), Ledger: ledger.NewPostgres(sqlc.New(pool), pool), Fence: runtimefence.NewActivator(queries)})
	t.Cleanup(func() { _ = manager.Close() })
	manager.SetHistoryResetHandler(func(context.Context, sessionruntime.ResetScope) (func(), error) { return func() {}, nil })
	agent := native.New(native.Deps{Logger: logger, ContextViewApplier: contextview.ProviderRunConfigApplier(logger)})
	accountStore, err := postgresstore.New(pool)
	if err != nil {
		t.Fatal(err)
	}
	settingsSvc, modelsSvc := settings.NewService(logger, queries, nil, nil), models.NewService(logger, queries)
	sessions := thread.NewService(logger, queries, nil)
	service := application.NewService(logger, modelsSvc, queries, f.messages, settingsSvc, accounts.NewService(logger, accountStore), agent, time.UTC, time.Minute)
	service.SetSessionRuntime(manager)
	service.SetSessionService(sessions)
	service.SetCompactionService(compaction.NewService(logger, queries))
	bg := background.New(logger)
	service.SetBackgroundManager(bg)
	// The same wiring injectToolProviders installs in production.
	spawn := tools.NewSpawnProvider(logger, settingsSvc, modelsSvc, queries, sessions, bg)
	adapter := native.NewSpawnAdapter(agent)
	adapter.SetRunBinder(service.BindSubagentRun)
	adapter.SetRunObserverFactory(service.SubagentRunObserver)
	adapter.SetFailureTranslator(service.SubagentFailure)
	spawn.SetAgent(sourceSpawnAgent{adapter})
	spawn.SetSubagentAdmitter(service)
	spawn.SetMessageService(sourceSpawnMessages{f.messages})
	// Same as production injectToolProviders on this tree.
	spawn.SetHistoryLoader(service.LoadSubagentHistory)
	spawn.SetSystemPromptFunc(native.SpawnSystemPrompt)
	spawn.SetWatchdogTimeout(time.Second)
	f.spawn = spawn
	return f
}

func (f *slowFoldFixture) call(ctx context.Context, name, args string) (string, error) {
	f.t.Helper()
	session := tools.SessionContext{BotID: f.botID, SessionID: f.parent, UserID: f.userID, CurrentPlatform: "local"}
	list, err := f.spawn.Tools(ctx, session)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, tool := range list {
		if tool.Name != name {
			continue
		}
		output, err := tool.Execute(&toolexec.ToolExecContext{Context: ctx, ToolCallID: "call-" + uuid.NewString(), ToolName: tool.Name}, sdk.ParseToolArguments(args))
		if err != nil {
			return "", err
		}
		raw, _ := json.Marshal(toolexec.OutputValue(output))
		return string(raw), nil
	}
	f.t.Fatalf("tool %s not offered", name)
	return "", nil
}

// agent creates the sub-agent through the real spawn tool (its warm-up task
// answers at once) and returns the sub-agent session id.
func (f *slowFoldFixture) agent(id string) string {
	f.t.Helper()
	args := fmt.Sprintf(`{"id":%q,"task":"warm up","run_in_background":false}`, id)
	out, err := f.call(f.ctx, tools.ToolSpawnAgent().String(), args)
	if err != nil {
		f.t.Fatalf("spawn %s: %v", id, err)
	}
	var result struct {
		Status    string `json:"status"`
		Text      string `json:"text"`
		Error     string `json:"error"`
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal([]byte(out), &result)
	if result.Status != "completed" || result.Text != "CHILD_DONE" {
		f.t.Fatalf("warm-up of %s: %s", id, out)
	}
	return result.SessionID
}

// loadHistory writes rows of about 330 bytes each, alternating user and
// assistant, as earlier tasks of the sub-agent would have left them.
func (f *slowFoldFixture) loadHistory(sessionID string, rows int) {
	f.t.Helper()
	for i := range rows {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		text := fmt.Sprintf("history %04d ", i) + strings.Repeat("lorem ipsum dolor ", 17)
		content, err := historyfrag.MarshalStoredModelMessage(turn.ModelMessage{Role: role, Content: turn.NewTextContent(text)})
		if err != nil {
			f.t.Fatal(err)
		}
		if _, err := f.messages.Persist(f.ctx, messagepkg.PersistInput{BotID: f.botID, SessionID: sessionID, Role: role, Content: content}); err != nil {
			f.t.Fatalf("persist row %d: %v", i, err)
		}
	}
}

func TestSubagentWatchdogDuringSlowFold(t *testing.T) {
	f := newSlowFoldFixture(t)
	sub := f.agent("slow_fold")
	f.loadHistory(sub, 300)
	f.slow.Store(true)
	out, err := f.call(f.ctx, tools.ToolSendMessage().String(), `{"id":"slow_fold","message":"second task"}`)
	if err != nil {
		t.Fatal(err)
	}
	var result struct{ Status, Text, Code string }
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	var ok, other int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FILTER (WHERE status='ok'), count(*) FILTER (WHERE status<>'ok') FROM bot_history_message_compacts WHERE session_id=$1`, sub).Scan(&ok, &other); err != nil {
		t.Fatal(err)
	}
	t.Logf("status=%s code=%s compaction_ok=%d compaction_other=%d", result.Status, result.Code, ok, other)
	if result.Status != "completed" || result.Text != "CHILD_DONE" || ok == 0 || other != 0 {
		t.Fail()
	}
}
