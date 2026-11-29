package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/felinics/memoh/internal/accounts"
	"github.com/felinics/memoh/internal/agent/application"
	"github.com/felinics/memoh/internal/agent/context/compaction"
	"github.com/felinics/memoh/internal/agent/runtime/native"
	sessionruntime "github.com/felinics/memoh/internal/agent/runtime/session"
	"github.com/felinics/memoh/internal/agent/runtime/session/ledger"
	"github.com/felinics/memoh/internal/channel"
	"github.com/felinics/memoh/internal/channel/discuss"
	messagepkg "github.com/felinics/memoh/internal/chat/message"
	"github.com/felinics/memoh/internal/chat/timeline"
	"github.com/felinics/memoh/internal/contextview"
	"github.com/felinics/memoh/internal/db/postgres/sqlc"
	postgresstore "github.com/felinics/memoh/internal/db/postgres/store"
	"github.com/felinics/memoh/internal/models"
	"github.com/felinics/memoh/internal/runtimefence"
	"github.com/felinics/memoh/internal/settings"
)

// summaryLimitPattern reads the summary bound the compaction prompt states.
var summaryLimitPattern = regexp.MustCompile(`must stay under (\d+) tokens`)

// summaryRequest reports whether a provider request asks for a summary: the
// compaction model's own request, which does not stream, or a fork of the
// run's request, which ends with the compaction instruction. stream is
// whether the answer is expected as a stream.
func summaryRequest(body []byte) (summarizes, stream bool, err error) {
	var request struct {
		Stream   bool              `json:"stream"`
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		return false, false, err
	}
	n := len(request.Messages)
	fork := n > 0 && bytes.Contains(request.Messages[n-1], []byte("[Context compaction]"))
	return !request.Stream || fork, request.Stream, nil
}

// writeAnswer answers a chat completion request with text that finishes
// naturally, as a stream when the request asked for one.
func writeAnswer(w http.ResponseWriter, stream bool, id, text string) {
	content, _ := json.Marshal(text)
	if stream {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, `data: {"id":%q,"object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":%s},"finish_reason":null}]}`+"\n\n"+
			`data: {"id":%q,"object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n", id, content, id)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"id":%q,"object":"chat.completion","model":"compact-model","choices":[{"index":0,"message":{"role":"assistant","content":%s},"finish_reason":"stop"}]}`, id, content)
}

type recordingFailureBroadcaster struct {
	failures chan string
}

func (b *recordingFailureBroadcaster) PublishEvent(_ string, event channel.StreamEvent) {
	if event.Type == channel.StreamEventError {
		b.failures <- event.ErrorCode
	}
}

// backlogFixture drives the real discuss driver against the real application
// service, PostgreSQL and a scripted provider: an 8000-token chat model behind
// a 16000-token Channel admission cap.
type backlogFixture struct {
	t           *testing.T
	ctx         context.Context
	pool        *pgxpool.Pool
	service     *application.Service
	botID       string
	sessionID   string
	chatModel   string
	providerURL string
	rc          timeline.RenderedContext
	base        time.Time
	messages    messagepkg.Service
	driver      *discuss.DiscussDriver
	cfg         discuss.DiscussSessionConfig
	cursor      *notifyingRecoveryCursor
	broadcaster *recordingFailureBroadcaster
	summaries   atomic.Int32
	failSummary atomic.Bool
	// failStatus is the status a failing summarizer answers with; zero is a
	// rejected request, which is not retried.
	failStatus  atomic.Int32
	longSummary atomic.Bool
	onSummary   func(body []byte)
	modelCalls  atomic.Int32
	lastRequest atomic.Value
	// stream answers chat requests when set; the default answers at once.
	stream      func(http.ResponseWriter, []byte)
	agent       *native.Agent
	manager     *sessionruntime.Manager
	ownerUserID string
}

func newBacklogFixture(t *testing.T) *backlogFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)
	f := &backlogFixture{t: t, ctx: ctx}
	f.pool = openDiscussRecoveryPostgres(t, ctx)
	f.botID, f.sessionID = createDiscussRecoveryFixture(t, ctx, f.pool)
	queries := postgresstore.NewQueriesWithPool(f.pool, sqlc.New(f.pool))
	var teamID string
	if err := f.pool.QueryRow(ctx, `SELECT team_id, owner_user_id FROM bots WHERE id=$1`, f.botID).Scan(&teamID, &f.ownerUserID); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		summarizes, stream, err := summaryRequest(body)
		if err != nil {
			t.Error(err)
			return
		}
		if !summarizes {
			f.modelCalls.Add(1)
			f.lastRequest.Store(string(body))
			if f.stream != nil {
				f.stream(w, body)
				return
			}
			writeAnswer(w, stream, "reply", "BACKLOG_OK")
			return
		}
		f.summaries.Add(1)
		if f.onSummary != nil {
			f.onSummary(body)
		}
		if f.failSummary.Load() {
			http.Error(w, "summarizer down", cmp.Or(int(f.failStatus.Load()), http.StatusBadRequest))
			return
		}
		summary := "Earlier backlog summarized."
		if stated := summaryLimitPattern.FindSubmatch(body); stated != nil && f.longSummary.Load() {
			limit, _ := strconv.Atoi(string(stated[1]))
			summary += strings.Repeat(" kept", limit*4/5-len(summary)/5)
		}
		writeAnswer(w, stream, "summary", summary)
	}))
	t.Cleanup(server.Close)
	f.providerURL = server.URL
	chatModel, providerID := uuid.NewString(), uuid.NewString()
	f.chatModel = chatModel
	providerConfig, _ := json.Marshal(map[string]string{"base_url": server.URL, "api_key": "test-key"})
	if _, err := f.pool.Exec(ctx, `INSERT INTO providers(id,name,client_type,config) VALUES($1,$2,'openai-completions',$3)`, providerID, providerID, providerConfig); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = f.pool.Exec(context.Background(), `DELETE FROM providers WHERE id=$1`, providerID) })
	config, _ := json.Marshal(map[string]any{"context_window": 8000, "compatibilities": []string{}})
	if _, err := f.pool.Exec(ctx, `INSERT INTO models(id,model_id,provider_id,config) VALUES($1,'chat-model',$2,$3)`, chatModel, providerID, config); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE bots SET chat_model_id=$2 WHERE id=$1`, f.botID, chatModel); err != nil {
		t.Fatal(err)
	}
	logger := slog.Default()
	f.messages = messagepkg.NewService(logger, queries)
	f.base = time.Now().Add(time.Minute).Truncate(time.Millisecond)
	manager := sessionruntime.NewManager(sessionruntime.NewMemoryBackend(), sessionruntime.Options{OwnerID: uuid.NewString(), Ledger: ledger.NewPostgres(sqlc.New(f.pool), f.pool), Fence: runtimefence.NewActivator(queries)})
	t.Cleanup(func() { _ = manager.Close() })
	// A reset closes the agent processes in its scope; the fixture runs none.
	manager.SetHistoryResetHandler(func(context.Context, sessionruntime.ResetScope) (func(), error) { return func() {}, nil })
	f.manager = manager
	f.agent = native.New(native.Deps{Logger: logger, ContextViewApplier: contextview.ProviderRunConfigApplier(logger)})
	accountStore, err := postgresstore.New(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	service := application.NewService(logger, models.NewService(logger, queries), queries, f.messages, settings.NewService(logger, queries, nil, nil), accounts.NewService(logger, accountStore), f.agent, time.UTC, time.Minute)
	service.SetSessionRuntime(manager)
	service.SetCompactionService(compaction.NewService(logger, queries))
	service.SetContextAbsoluteMaxTokens(16000)
	f.service = service
	f.cursor = &notifyingRecoveryCursor{EventStore: timeline.NewEventStore(logger, queries), advanced: make(chan timeline.DiscussCursorPosition, 4)}
	f.broadcaster = &recordingFailureBroadcaster{failures: make(chan string, 16)}
	f.startDriver()
	f.cfg = discuss.DiscussSessionConfig{BotID: f.botID, ThreadID: f.sessionID, TeamID: teamID}
	return f
}

func (f *backlogFixture) appendMessage(id, text string) {
	f.t.Helper()
	f.appendMessageAt(id, text, f.base.Add(time.Duration(len(f.rc)+1)*time.Second))
}

// appendMessageAt delivers text as received at created.
func (f *backlogFixture) appendMessageAt(id, text string, created time.Time) {
	f.t.Helper()
	segment, err := f.deliver(f.ctx, id, text, created)
	if err != nil {
		f.t.Fatal(err)
	}
	f.rc = append(f.rc, segment)
}

// deliver writes text as the message ingress stores it: an event received at
// created, and a history row written now. It returns the segment the
// timeline renders for it. It does not touch the fixture's rendered context,
// so a tool may call it while a run reads it.
func (f *backlogFixture) deliver(ctx context.Context, id, text string, created time.Time, attachments ...timeline.Attachment) (timeline.RenderedSegment, error) {
	eventID, event, err := f.cursor.PersistEvent(ctx, f.botID, f.sessionID, timeline.MessageEvent{SessionID: f.sessionID, MessageID: id, ReceivedAtMs: created.UnixMilli(), Attachments: attachments, Content: []timeline.ContentNode{{Type: "text", Text: text}}})
	if err != nil {
		return timeline.RenderedSegment{}, err
	}
	content, _ := json.Marshal(text)
	if _, err := f.messages.Persist(ctx, messagepkg.PersistInput{BotID: f.botID, SessionID: f.sessionID, ExternalMessageID: id, EventID: eventID, Role: "user", Content: content, SessionMode: "discuss"}); err != nil {
		return timeline.RenderedSegment{}, err
	}
	if len(attachments) > 0 {
		message := &timeline.ICMessage{MessageID: id, LastEventCursor: event.(timeline.MessageEvent).EventCursor, ReceivedAtMs: created.UnixMilli(), Content: []timeline.ContentNode{{Type: "text", Text: text}}, Attachments: attachments}
		rendered := timeline.Render(timeline.IntermediateContext{Nodes: []timeline.ICNode{{Message: message}}}, timeline.RenderParams{})
		return rendered[0], nil
	}
	return timeline.RenderedSegment{MessageID: id, LastEventCursor: event.(timeline.MessageEvent).EventCursor, ReceivedAtMs: created.UnixMilli(), Content: []timeline.RenderedContentPiece{{Type: "text", Text: text}}}, nil
}

// startDriver starts a Discuss driver that knows only what the cursor store
// and the history hold.
func (f *backlogFixture) startDriver() {
	checkpoints := timeline.NewCheckpointSource(slog.Default(), postgresstore.NewQueriesWithPool(f.pool, sqlc.New(f.pool)), f.messages)
	f.driver = discuss.NewDiscussDriver(discuss.DiscussDriverDeps{Turn: f.service, CursorStore: f.cursor, MessageService: f.messages, Checkpoints: checkpoints, Broadcaster: f.broadcaster, AdmissionMaxTokens: 16000, Logger: slog.Default()})
	f.t.Cleanup(f.driver.StopAll)
}

// restartDriver replaces the Discuss driver with a fresh one, the way a
// worker comes back after a restart or an idle eviction.
func (f *backlogFixture) restartDriver() {
	f.driver.StopAll()
	f.startDriver()
}

// trigger notifies the driver and reports the failure code, or "" when the
// batch was answered and consumed.
func (f *backlogFixture) trigger() string {
	f.t.Helper()
	f.driver.NotifyRC(f.ctx, f.sessionID, f.rc, f.cfg)
	select {
	case position := <-f.cursor.advanced:
		if position != timeline.ConsumedDiscussCursor(f.rc) {
			f.t.Fatalf("cursor did not consume the batch: %+v", position)
		}
		return ""
	case code := <-f.broadcaster.failures:
		return code
	case <-f.ctx.Done():
		f.t.Fatal("trigger did not finish")
		return ""
	}
}

// answer asserts one trigger ends answered by exactly one provider call that
// carries the newest input, and returns the provider request.
func (f *backlogFixture) answer(round, wantText string) string {
	f.t.Helper()
	callsBefore := f.modelCalls.Load()
	if code := f.trigger(); code != "" {
		f.t.Fatalf("%s: trigger failed with %s; summary_calls=%d provider_calls=%d", round, code, f.summaries.Load(), f.modelCalls.Load())
	}
	request, _ := f.lastRequest.Load().(string)
	if f.modelCalls.Load()-callsBefore != 1 || strings.Count(request, wantText) != 1 {
		f.t.Fatalf("%s: provider calls=%d, newest input multiplicity=%d", round, f.modelCalls.Load()-callsBefore, strings.Count(request, wantText))
	}
	return request
}

func (f *backlogFixture) appendBacklog(count, size int) {
	for i := range count {
		f.appendMessage(fmt.Sprintf("backlog-%d", i), fmt.Sprintf("backlog-%d ", i)+strings.Repeat("x", size))
	}
}

// historyRowsSQL lists the history rows of session $1, each with whether
// the session's active checkpoint folds it: a context row at or before the
// checkpoint's position that the checkpoint does not keep by reference.
const historyRowsSQL = `SELECT h.*, COALESCE(h.turn_visible
	  AND (h.turn_position, h.turn_message_seq) <= (c.turn_position, c.turn_message_seq)
	  AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements(c.items) item WHERE item->>'row' = h.id::text), false) AS folded
	FROM bot_history_messages h
	JOIN bot_sessions s ON s.id = h.session_id
	LEFT JOIN bot_history_checkpoints c ON c.id = s.history_checkpoint_id
	WHERE h.session_id = $1`

func (f *backlogFixture) backlogRows() (raw, compacted int) {
	return f.backlogRowsPrefixed("backlog-")
}

// backlogRowsPrefixed counts the rows of inbound messages named with prefix
// that the session's active checkpoint leaves raw and that it folds.
func (f *backlogFixture) backlogRowsPrefixed(prefix string) (raw, compacted int) {
	f.t.Helper()
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FILTER (WHERE NOT folded), count(*) FILTER (WHERE folded) FROM (`+historyRowsSQL+`) h WHERE h.source_message_id LIKE $2`, f.sessionID, prefix+"%").Scan(&raw, &compacted); err != nil {
		f.t.Fatal(err)
	}
	return raw, compacted
}

// A backlog of unconsumed input larger than the model budget must not stall
// the session: the trigger is answered after bounded recovery that summarizes
// the older input and keeps the newest fitting suffix raw, and the next small
// message is answered too.
func TestPostgresDiscussBacklogOverBudgetIsAnsweredAndNextRoundContinues(t *testing.T) {
	f := newBacklogFixture(t)
	f.appendBacklog(12, 2800)
	request := f.answer("backlog", "backlog-11 ")
	if f.summaries.Load() < 1 || f.summaries.Load() > 3 || !strings.Contains(request, "Earlier backlog summarized.") || strings.Contains(request, "backlog-0 ") {
		t.Fatalf("older input must be summarized within the recovery bound: summaries=%d", f.summaries.Load())
	}
	raw, compacted := f.backlogRows()
	if compacted == 0 || raw == 0 {
		t.Fatalf("backlog must be summarized behind a raw newest suffix: raw=%d compacted=%d", raw, compacted)
	}
	summaries := f.summaries.Load()
	f.appendMessage("next-round", "next-round small message")
	f.answer("next round", "next-round small message")
	if f.summaries.Load() != summaries {
		t.Fatalf("the round after recovery needed %d more summaries", f.summaries.Load()-summaries)
	}
	t.Logf("summary_calls=%d provider_calls=%d backlog_raw=%d backlog_compacted=%d", f.summaries.Load(), f.modelCalls.Load(), raw, compacted)
}

// A backlog the summarizer cannot reduce fails explicitly without a provider
// call or consuming the batch; once the summarizer is back, the next message
// is answered.
func TestPostgresDiscussBacklogSummarizerFailureFailsExplicitly(t *testing.T) {
	f := newBacklogFixture(t)
	f.failSummary.Store(true)
	f.appendBacklog(12, 2800)
	if code := f.trigger(); code != "context.budget_unsatisfied" || f.modelCalls.Load() != 0 {
		t.Fatalf("code=%q provider_calls=%d, want budget_unsatisfied before any provider call", code, f.modelCalls.Load())
	}
	if raw, compacted := f.backlogRows(); raw != 12 || compacted != 0 {
		t.Fatalf("failed summaries changed history: raw=%d compacted=%d", raw, compacted)
	}
	f.failSummary.Store(false)
	f.appendMessage("next-round", "next-round small message")
	request := f.answer("next round", "next-round small message")
	if !strings.Contains(request, "Earlier backlog summarized.") {
		t.Fatal("the recovered round did not summarize the backlog")
	}
}

// A newest input that cannot fit even alone fails once, without consuming the
// batch. Demoted to history, it is more than the summarizer can read in one
// call, so the next round folds it by its head and tail and answers.
func TestPostgresDiscussOversizedInputFoldsByItsHeadAndTail(t *testing.T) {
	for _, size := range []int{70_000, 600_000} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			f := newBacklogFixture(t)
			f.appendMessage("oversized", "oversized "+strings.Repeat("y", size))
			if code := f.trigger(); code != "context.protected_overflow" || f.modelCalls.Load() != 0 {
				t.Fatalf("oversized newest input: code=%q provider_calls=%d, want one bounded protected_overflow", code, f.modelCalls.Load())
			}
			f.appendMessage("next-round", "next-round small message")
			request := f.answer("next round", "next-round small message")
			if f.summaries.Load() == 0 || !strings.Contains(request, "Earlier backlog summarized.") || strings.Contains(request, strings.Repeat("y", 1000)) {
				t.Fatalf("next round: summaries=%d, want the oversized input folded into the summary it renders", f.summaries.Load())
			}
			if _, compacted := f.backlogRowsPrefixed("oversized"); compacted != 1 {
				t.Fatal("the oversized input was not folded")
			}
		})
	}
}

func TestPostgresDiscussBacklogKeepsImageReferencesOnTheirMessages(t *testing.T) {
	f := newBacklogFixture(t)
	if _, err := f.pool.Exec(f.ctx, `UPDATE models SET config = config || '{"compatibilities":["vision"]}'::jsonb WHERE id=$1`, f.chatModel); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"photo-one", "photo-two"} {
		segment, err := f.deliver(f.ctx, id, "look at "+id, f.base.Add(time.Duration(len(f.rc)+1)*time.Second), timeline.Attachment{Type: "image", MimeType: "image/png", FilePath: "/data/" + id + ".png"})
		if err != nil {
			t.Fatal(err)
		}
		f.rc = append(f.rc, segment)
	}
	request := f.answer("image backlog", "look at photo-two")
	var body struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(request), &body); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"photo-one", "photo-two"} {
		found := false
		for _, message := range body.Messages {
			if bytes.Contains(message.Content, []byte("look at "+id)) && bytes.Contains(message.Content, []byte("/data/"+id+".png")) {
				found = true
			}
			for _, kind := range []string{`"image_url"`, `"input_image"`, "data:image/"} {
				if bytes.Contains(message.Content, []byte(kind)) {
					t.Fatalf("provider received inline image in %s", id)
				}
			}
		}
		if !found {
			t.Fatalf("missing attachment reference for %s", id)
		}
	}
	f.appendMessage("next-round", "next-round small message")
	f.answer("next round", "next-round small message")
}
