package handlers

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/felinics/memoh/internal/computertarget"
	"github.com/felinics/memoh/internal/computertask"
	"github.com/felinics/memoh/internal/db"
	dbstore "github.com/felinics/memoh/internal/db/store"
	"github.com/felinics/memoh/internal/media"
	"github.com/felinics/memoh/internal/server"
	"github.com/felinics/memoh/internal/storage/providers/localfs"
	"github.com/felinics/memoh/internal/toolcontext"
)

type deliveryHTTPFixture struct {
	dbstore.ComputerOperationStore
	r       dbstore.ComputerOperationRecord
	id      computertask.DeliveryIdentity
	target  computertarget.Target
	ref     computertask.DeliveryRequest
	trusted bool
	revoked bool
	lost    error
	calls   int
}

func (f *deliveryHTTPFixture) ReadComputerOperation(context.Context, dbstore.ComputerOperationRecord) (dbstore.ComputerOperationRecord, error) {
	return f.r, nil
}

func (f *deliveryHTTPFixture) ReadComputerDeliveryEntry(_ context.Context, _ dbstore.ComputerOperationRecord, id string) (dbstore.ComputerDeliveryEntry, error) {
	entry, ok := f.r.DeliveryEntries[id]
	if !ok {
		return entry, db.ErrNotFound
	}
	return entry, nil
}

func (f *deliveryHTTPFixture) SaveComputerDeliveryEntry(_ context.Context, r dbstore.ComputerOperationRecord, entry dbstore.ComputerDeliveryEntry) (dbstore.ComputerOperationRecord, error) {
	if r.Revision != f.r.Revision {
		return r, db.ErrNotFound
	}
	var d map[string]json.RawMessage
	_ = json.Unmarshal(r.Details, &d)
	d["delivery_ledger"] = json.RawMessage(`{"version":5,"storage":"rows"}`)
	r.Details, _ = json.Marshal(d)
	entry.Ordinal = r.DeliveryEntries[entry.DeliveryID].Ordinal
	if entry.Ordinal == 0 {
		entry.Ordinal = int64(len(r.DeliveryEntries) + 1)
	}
	r.DeliveryEntries = maps.Clone(r.DeliveryEntries)
	if r.DeliveryEntries == nil {
		r.DeliveryEntries = make(map[string]dbstore.ComputerDeliveryEntry)
	}
	r.DeliveryEntries[entry.DeliveryID] = entry
	r.Revision++
	f.r = r
	return r, nil
}

func (f *deliveryHTTPFixture) ListComputerDeliveryEntries(_ context.Context, _ dbstore.ComputerOperationRecord, after string, limit int) ([]dbstore.ComputerDeliveryEntry, error) {
	cursor, _ := strconv.ParseInt(after, 10, 64)
	var entries []dbstore.ComputerDeliveryEntry
	for _, entry := range f.r.DeliveryEntries {
		if entry.Ordinal > cursor {
			entries = append(entries, entry)
		}
	}
	slices.SortFunc(entries, func(a, b dbstore.ComputerDeliveryEntry) int { return cmp.Compare(a.Ordinal, b.Ordinal) })
	return entries[:min(len(entries), limit)], nil
}

func newDeliveryHTTPFixture() *deliveryHTTPFixture {
	f := &deliveryHTTPFixture{trusted: true}
	b := toolcontext.ComputerBinding{BotID: uuid.NewString(), UserID: uuid.NewString(), SessionID: uuid.NewString(), TargetID: uuid.NewString(), RunID: "fixture-run"}
	f.id = computertask.DeliveryIdentity{Binding: b, OperationID: uuid.NewString(), DeviceID: "fixture-device", InstanceID: "fixture-instance", Attempt: strings.Repeat("a", 32), Generation: strings.Repeat("b", 32)}
	f.target = computertarget.Target{ConnectionID: uuid.NewString(), DeviceID: f.id.DeviceID, InstanceID: f.id.InstanceID, Agent: computertarget.AgentProfile{ExecutionMode: "pi-json-v1"}}
	details, _ := json.Marshal(computertask.Details{Kind: "herdr_pi_task", Batch: &computertask.BatchDetails{Progress: computertarget.BatchProgress{Attempt: f.id.Attempt, Generation: f.id.Generation}}})
	f.r = dbstore.ComputerOperationRecord{ID: f.id.OperationID, BotID: b.BotID, SessionID: b.SessionID, UserID: b.UserID, TargetID: b.TargetID, RunID: b.RunID, TargetFingerprint: computertarget.TargetFingerprint(f.target), State: "submitted", Revision: 1, Details: details}
	return f
}

func deliveryHTTPServer(t *testing.T) (*deliveryHTTPFixture, *echo.Echo) {
	t.Helper()
	f := newDeliveryHTTPFixture()
	b := f.id.Binding
	assets := media.NewService(nil, localfs.NewOriginals(t.TempDir()))
	assets.SetRequirePersistence(true)
	asset, err := assets.Ingest(t.Context(), media.IngestInput{BotID: b.BotID, Mime: "text/plain", Reader: strings.NewReader("fixture"), MaxBytes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	f.ref = computertask.DeliveryRequest{Version: 1, Direction: "upload", ContentHash: asset.ContentHash, SizeBytes: asset.SizeBytes, Mime: asset.Mime}
	s := computertask.NewDeliveryService(func(_ context.Context, fn func(computertask.DeliveryTransaction) error) error {
		f.calls++
		if f.revoked {
			return computertask.ErrDenied
		}
		if err := fn(computertask.DeliveryTransaction{Store: f, Authorize: func(context.Context, computertask.DeliveryIdentity) (computertarget.Target, error) {
			return f.target, nil
		}}); err != nil {
			return err
		}
		err := f.lost
		f.lost = nil
		return err
	}, assets)
	e := echo.New()
	e.HTTPErrorHandler = server.NewHTTPErrorHandler(slog.New(slog.DiscardHandler))
	NewComputerDeliveryHandler(s).Register(e)
	// Explicit fixture for the missing authenticated host adapter. Headers are
	// intentionally ignored; neither a JWT nor an operation ID binds a host.
	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if f.trusted {
				ctx, err := toolcontext.WithComputerBinding(c.Request().Context(), b)
				if err != nil {
					return err
				}
				ctx, err = computertask.WithDeliveryIdentity(ctx, f.id)
				if err != nil {
					return err
				}
				c.SetRequest(c.Request().WithContext(ctx))
			}
			return next(c)
		}
	})
	return f, e
}

func deliveryHTTPRequest(t *testing.T, e *echo.Echo, method, path, body string, want int) string {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer synthetic-not-authority")
	r.Header.Set("X-Operation-ID", taskOp)
	rr := httptest.NewRecorder()
	e.ServeHTTP(rr, r)
	if rr.Code != want || rr.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status/cache: %d %s body=%s", rr.Code, rr.Header().Get("Cache-Control"), rr.Body.String())
	}
	return rr.Body.String()
}

func TestComputerDeliveryHTTPUnknownThenCancel(t *testing.T) {
	for _, lost := range []error{context.DeadlineExceeded, context.Canceled} {
		t.Run(lost.Error(), func(t *testing.T) {
			f, e := deliveryHTTPServer(t)
			path := "/internal/computer-deliveries/" + f.id.OperationID + "/result/"
			body, _ := json.Marshal(f.ref)
			f.lost = lost
			deliveryHTTPRequest(t, e, "POST", path+"commit", string(body), 503)
			cancelBody := strings.TrimSuffix(string(body), "}") + `,"cancel":true}`
			response := deliveryHTTPRequest(t, e, "POST", path+"resolve", cancelBody, 200)
			if !strings.Contains(response, `"outcome":"committed"`) || f.r.Revision != 2 || f.r.CancelRequested {
				t.Fatalf("canceled a committed delivery: %s", response)
			}
			f.revoked = true
			response = deliveryHTTPRequest(t, e, "POST", path+"resolve", string(body), 403)
			if strings.Contains(response, "committed") || strings.Contains(response, f.ref.ContentHash) {
				t.Fatal("revoked outcome leaked")
			}
		})
	}
}

// A target fingerprint refusal answers 403 with the machine-readable cause
// token; a credential refusal answers 403 with no token. Both stay generic
// Problems in the body.
func TestComputerDeliveryHTTPTargetDriftHeader(t *testing.T) {
	f, e := deliveryHTTPServer(t)
	path := "/internal/computer-deliveries/" + f.id.OperationID + "/result/"
	body, _ := json.Marshal(f.ref)
	f.target.WorkDir = `C:\Synthetic\moved` // fingerprint drift, identity tuple intact
	request := func() *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path+"commit", strings.NewReader(string(body)))
		r.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		e.ServeHTTP(rr, r)
		return rr
	}
	rr := request()
	if rr.Code != http.StatusForbidden || rr.Header().Get("Memoh-Transfer-Error") != RefusalTokenTargetFingerprint {
		t.Fatalf("drift refusal: %d token=%q body=%s", rr.Code, rr.Header().Get("Memoh-Transfer-Error"), rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "fingerprint") || strings.Contains(rr.Body.String(), f.ref.ContentHash) {
		t.Fatalf("drift refusal leaked cause details: %s", rr.Body.String())
	}
	f2, e2 := deliveryHTTPServer(t)
	f2.revoked = true
	body2, _ := json.Marshal(f2.ref)
	r2 := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/internal/computer-deliveries/"+f2.id.OperationID+"/result/commit", strings.NewReader(string(body2)))
	r2.Header.Set("Content-Type", "application/json")
	rr2 := httptest.NewRecorder()
	e2.ServeHTTP(rr2, r2)
	if rr2.Code != http.StatusForbidden || rr2.Header().Get("Memoh-Transfer-Error") != "" {
		t.Fatalf("credential refusal must carry no token: %d token=%q", rr2.Code, rr2.Header().Get("Memoh-Transfer-Error"))
	}
}

// HTTP mapping of the drift refusal without the media store (the media-backed
// fixture cannot run on hosts that deny drive-root directory sync).
func TestComputerDeliveryHTTPDriftRefusalHeaderMapping(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		code  int
		token string
	}{
		{"drift", computertask.ErrDeliveryTargetDrift, http.StatusForbidden, RefusalTokenTargetFingerprint},
		{"credential", computertask.ErrDenied, http.StatusForbidden, ""},
		{"binding", computertask.ErrDeliveryBinding, http.StatusForbidden, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := echo.New()
			e.HTTPErrorHandler = server.NewHTTPErrorHandler(slog.New(slog.DiscardHandler))
			s := computertask.NewDeliveryService(func(context.Context, func(computertask.DeliveryTransaction) error) error {
				return tc.err
			}, nil)
			NewComputerDeliveryHandler(s).Register(e)
			b := toolcontext.ComputerBinding{BotID: uuid.NewString(), UserID: uuid.NewString(), SessionID: uuid.NewString(), TargetID: uuid.NewString(), RunID: "fixture-run"}
			id := computertask.DeliveryIdentity{Binding: b, OperationID: uuid.NewString(), DeviceID: "fixture-device", InstanceID: "fixture-instance", Attempt: strings.Repeat("a", 32), Generation: strings.Repeat("b", 32)}
			e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
				return func(c echo.Context) error {
					ctx, err := toolcontext.WithComputerBinding(c.Request().Context(), b)
					if err != nil {
						return err
					}
					ctx, err = computertask.WithDeliveryIdentity(ctx, id)
					if err != nil {
						return err
					}
					c.SetRequest(c.Request().WithContext(ctx))
					return next(c)
				}
			})
			body, _ := json.Marshal(computertask.DeliveryRequest{Version: 1, Direction: "upload", ContentHash: strings.Repeat("c", 64), SizeBytes: 1, Mime: "text/plain"})
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/internal/computer-deliveries/"+id.OperationID+"/result/commit", strings.NewReader(string(body)))
			r.Header.Set("Content-Type", "application/json")
			rr := httptest.NewRecorder()
			e.ServeHTTP(rr, r)
			if rr.Code != tc.code || rr.Header().Get("Memoh-Transfer-Error") != tc.token {
				t.Fatalf("%s: status=%d token=%q body=%s", tc.name, rr.Code, rr.Header().Get("Memoh-Transfer-Error"), rr.Body.String())
			}
			if strings.Contains(rr.Body.String(), "fingerprint") {
				t.Fatalf("%s: body leaked cause: %s", tc.name, rr.Body.String())
			}
		})
	}
}

func TestComputerDeliveryHTTPRejectsUntrustedAndMalformedRequests(t *testing.T) {
	f, e := deliveryHTTPServer(t)
	path := "/internal/computer-deliveries/" + f.id.OperationID + "/result/"
	body, _ := json.Marshal(f.ref)
	f.trusted = false
	deliveryHTTPRequest(t, e, "POST", path+"commit", string(body), 403)
	if f.calls != 0 {
		t.Fatal("forged transport identity reached store")
	}
	f.trusted = true
	for _, bad := range []string{`{}`, string(body) + `{}`, strings.TrimSuffix(string(body), "}") + `,"operation_id":"forged"}`, strings.Repeat(" ", 5000) + string(body)} {
		deliveryHTTPRequest(t, e, "POST", path+"commit", bad, 400)
	}
	deliveryHTTPRequest(t, e, "GET", path+"commit", "", 405)
	deliveryHTTPRequest(t, e, "POST", path+"unknown", "{}", 404)
	deliveryHTTPRequest(t, e, "POST", strings.Replace(path, f.id.OperationID, uuid.NewString(), 1)+"resolve", string(body), 403)
	e.Use(func(echo.HandlerFunc) echo.HandlerFunc {
		return func(echo.Context) error { return echo.ErrUnauthorized }
	})
	deliveryHTTPRequest(t, e, "POST", path+"commit", string(body), 401)
}

func TestComputerDeliveryHTTPSFixture(t *testing.T) {
	f, e := deliveryHTTPServer(t)
	ts := httptest.NewTLSServer(e)
	defer ts.Close()
	body, _ := json.Marshal(f.ref)
	// Client trusts only the isolated fixture certificate; verification remains on.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/internal/computer-deliveries/"+f.id.OperationID+"/tls-result/commit", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := ts.Client().Do(req) //nolint:gosec // URL is the isolated httptest TLS server, never caller input.
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK || resp.TLS == nil || resp.Header.Get("Cache-Control") != "no-store" || !strings.Contains(string(data), `"committed"`) {
		t.Fatalf("TLS fixture: %d %s %v", resp.StatusCode, data, err)
	}
}

func TestAsyncComputerDeliveryHTTPRequiresBoundBot(t *testing.T) {
	f, e := deliveryHTTPServer(t)
	assets := media.NewService(nil, localfs.NewOriginals(t.TempDir()))
	base := computertask.NewDeliveryService(func(context.Context, func(computertask.DeliveryTransaction) error) error {
		f.calls++
		return computertask.ErrDenied
	}, assets)
	async, err := computertask.NewAsyncDeliveryService(t.Context(), base, func(context.Context, computertask.DeliveryIdentity) error { return nil }, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer async.Close()
	NewAsyncComputerDeliveryHandler(async).Register(e)
	path := "/internal/computer-deliveries/" + f.id.OperationID + "/bound/"
	body, _ := json.Marshal(f.ref)
	for _, bot := range []string{"", uuid.NewString(), f.id.Binding.BotID} {
		request := strings.TrimSuffix(string(body), "}") + `,"bot_id":"` + bot + `"}`
		before := f.calls
		deliveryHTTPRequest(t, e, "POST", path+"commit", request, 403)
		if (f.calls > before) != (bot == f.id.Binding.BotID) {
			t.Fatal("mismatched Bot reached store")
		}
	}
}
