package providers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/felinics/memoh/internal/db/postgres/sqlc"
	dbstore "github.com/felinics/memoh/internal/db/store"
)

type catalogQueries struct {
	dbstore.Queries // Any unexpected write/query panics: only this read is allowed.
	provider        sqlc.Provider
	err             error
	reads           int
}

func (q *catalogQueries) GetProviderByID(context.Context, pgtype.UUID) (sqlc.Provider, error) {
	q.reads++
	return q.provider, q.err
}

type catalogTransport func(*http.Request) (*http.Response, error)

func (f catalogTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func catalogFixture() sqlc.Provider {
	return sqlc.Provider{ID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true}, ClientType: "openai-completions", Enable: true, Config: []byte(`{"base_url":"https://catalog.example.test/v1","api_key":"synthetic-private-key"}`)}
}

func catalogReply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func TestMediaCatalogReadOnlyContract(t *testing.T) {
	q := &catalogQueries{provider: catalogFixture()}
	before := append([]byte(nil), q.provider.Config...)
	s := NewService(nil, q, "")
	calls := 0
	s.httpClient.Transport = catalogTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodGet || r.URL.String() != "https://catalog.example.test/v1/models" || r.Header.Get("Authorization") != "Bearer synthetic-private-key" || r.Header.Get("X-Magpie-Videomakers") != "1" || r.Header.Get("X-Magpie-Drawers") != "" || r.Body != http.NoBody {
			t.Fatalf("unexpected request contract")
		}
		return catalogReply(200, `{"data":[{"id":"studio/film-alpha","kind":"video","modalities":{"input":["text","image"],"output":["video"]},"api_key":"must-not-return","url":"https://private.example.test"},{"id":"studio/whisper-1"},{"id":"studio/voice-model","modalities":{"input":["audio"],"output":["text"]}}]}`), nil
	})
	result, err := s.DiscoverMediaCatalog(context.Background(), q.provider.ID.String())
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || q.reads != 1 || !reflect.DeepEqual(before, q.provider.Config) {
		t.Fatal("unexpected calls or mutation")
	}
	if len(result.Models) != 3 || result.Models[0].ID != "studio/film-alpha" || result.Models[0].CapabilitySource != "catalog_kind_and_modalities" || result.Models[1].CapabilitySource != "unspecified" || result.Models[2].CapabilitySource != "catalog_modalities" || result.TranscriptionStatus != "unverified" {
		t.Fatalf("unexpected catalog: %+v", result)
	}
	wire, _ := json.Marshal(result)
	for _, private := range []string{"synthetic-private-key", "catalog.example.test", "private.example.test", "must-not-return"} {
		if strings.Contains(string(wire), private) {
			t.Fatal("private data leaked")
		}
	}
}

// The catalog's capability fields are read for dispatch-time Pi configuration
// and must never reappear on the caller-visible response.
func TestMediaCatalogReadsCapabilityWithoutExposingIt(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		body                   string
		wantWindow, wantOutput *int
	}{
		{"stated", `{"data":[{"id":"vendor/wide","context_window":1048576,"max_output_tokens":32768}]}`, intPtr(1048576), intPtr(32768)},
		{"absent", `{"data":[{"id":"vendor/plain"}]}`, nil, nil},
		{"zero-is-unknown", `{"data":[{"id":"vendor/zero","context_window":0,"max_output_tokens":0}]}`, nil, nil},
		{"negative-is-unknown", `{"data":[{"id":"vendor/negative","context_window":-1,"max_output_tokens":-1}]}`, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := &catalogQueries{provider: catalogFixture()}
			s := NewService(nil, q, "")
			s.httpClient.Transport = catalogTransport(func(*http.Request) (*http.Response, error) {
				return catalogReply(200, tc.body), nil
			})
			result, err := s.DiscoverMediaCatalog(context.Background(), q.provider.ID.String())
			if err != nil || len(result.Models) != 1 {
				t.Fatalf("catalog: %+v %v", result, err)
			}
			got := result.Models[0]
			if !equalIntPtr(got.ContextWindow, tc.wantWindow) || !equalIntPtr(got.MaxOutputTokens, tc.wantOutput) {
				t.Fatalf("capability window=%v output=%v", got.ContextWindow, got.MaxOutputTokens)
			}
			wire, _ := json.Marshal(result)
			if strings.Contains(string(wire), "context_window") || strings.Contains(string(wire), "max_output_tokens") {
				t.Fatalf("capability leaked to the response body: %s", wire)
			}
		})
	}
}

// TestMediaCatalogReadsReasoningDeclarationWithoutExposingIt covers the
// reasoning declaration the same way as the token facts: read for the catalog
// sync, never returned to the caller. The response shape of a model stays the
// four keys it had before the declaration was read.
func TestMediaCatalogReadsReasoningDeclarationWithoutExposingIt(t *testing.T) {
	for _, tc := range []struct {
		name          string
		body          string
		wantReasoning *bool
		wantLevels    []string
	}{
		{"stated", `{"data":[{"id":"group/fast-iteration-response","reasoning":true,"reasoning_levels":["low","high","max"]}]}`, boolPtr(true), []string{"low", "high", "max"}},
		{"false", `{"data":[{"id":"vendor/plain","reasoning":false}]}`, boolPtr(false), nil},
		{"absent", `{"data":[{"id":"vendor/plain"}]}`, nil, nil},
		{"reasoning_absent_levels_present", `{"data":[{"id":"vendor/plain","reasoning_levels":["low"]}]}`, nil, []string{"low"}},
		{"null", `{"data":[{"id":"vendor/plain","reasoning":null,"reasoning_levels":null}]}`, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := &catalogQueries{provider: catalogFixture()}
			s := NewService(nil, q, "")
			s.httpClient.Transport = catalogTransport(func(*http.Request) (*http.Response, error) {
				return catalogReply(200, tc.body), nil
			})
			result, err := s.DiscoverMediaCatalog(context.Background(), q.provider.ID.String())
			if err != nil || len(result.Models) != 1 {
				t.Fatalf("catalog: %+v %v", result, err)
			}
			got := result.Models[0]
			if (got.Reasoning == nil) != (tc.wantReasoning == nil) || (got.Reasoning != nil && *got.Reasoning != *tc.wantReasoning) || !reflect.DeepEqual(got.ReasoningLevels, tc.wantLevels) {
				t.Fatalf("reasoning=%v levels=%v", got.Reasoning, got.ReasoningLevels)
			}
			wire, _ := json.Marshal(result)
			if strings.Contains(string(wire), "reasoning") {
				t.Fatalf("reasoning declaration leaked to the response body: %s", wire)
			}
			var shape struct {
				Models []map[string]json.RawMessage `json:"models"`
			}
			if err = json.Unmarshal(wire, &shape); err != nil || len(shape.Models) != 1 {
				t.Fatalf("response: %s %v", wire, err)
			}
			if len(shape.Models[0]) != 4 {
				t.Fatalf("model response shape changed: %s", shape.Models[0])
			}
			for _, key := range []string{"id", "input", "output", "capability_source"} {
				if _, ok := shape.Models[0][key]; !ok {
					t.Fatalf("model response lost %q: %s", key, wire)
				}
			}
		})
	}
}

// TestMediaCatalogRejectsNonStringReasoningLevels pins the strictness shared
// with the token facts: a reasoning declaration of an unexpected shape fails
// the whole read with ErrMediaCatalogResponse. No model is produced, not even
// for the well-formed entries in the same response.
func TestMediaCatalogRejectsNonStringReasoningLevels(t *testing.T) {
	for _, tc := range []struct {
		name   string
		levels string
	}{
		{"objects", `[{"effort":"low"},{"effort":"high"}]`},
		{"string", `"low"`},
		{"numbers", `[1,2]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := &catalogQueries{provider: catalogFixture()}
			s := NewService(nil, q, "")
			calls := 0
			s.httpClient.Transport = catalogTransport(func(*http.Request) (*http.Response, error) {
				calls++
				return catalogReply(200, `{"data":[{"id":"vendor/plain"},{"id":"vendor/malformed","reasoning":true,"reasoning_levels":`+tc.levels+`}]}`), nil
			})
			result, err := s.DiscoverMediaCatalog(context.Background(), q.provider.ID.String())
			if !errors.Is(err, ErrMediaCatalogResponse) || calls != 1 || len(result.Models) != 0 {
				t.Fatalf("malformed reasoning declaration: models=%d calls=%d err=%v", len(result.Models), calls, err)
			}
		})
	}
}

func intPtr(v int) *int    { return &v }
func boolPtr(v bool) *bool { return &v }

func equalIntPtr(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func TestMediaCatalogFailuresAreNotEmptySuccess(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		transport bool
	}{
		{"auth", 401, "PRIVATE", false},
		{"forbidden", 403, "PRIVATE", false},
		{"not_found", 404, "PRIVATE", false},
		{"server", 500, "PRIVATE", false},
		{"redirect", 302, "", false},
		{"html", 200, "<html>PRIVATE</html>", false},
		{"missing_data", 200, "{}", false},
		{"null_data", 200, `{"data":null}`, false},
		{"wrong_shape", 200, `{"data":"PRIVATE"}`, false},
		{"trailing_json", 200, `{"data":[]}{}`, false},
		{"transport", 0, "", true},
		{"oversized", 200, strings.Repeat("x", remoteModelsResponseLimit+1), false},
		{"key_echo", 200, `{"data":[{"id":"synthetic-private-key"}]}`, false},
		{"address_echo", 200, `{"data":[{"id":"catalog.example.test/private"}]}`, false},
		{"url_id", 200, `{"data":[{"id":"https://elsewhere.test/model"}]}`, false},
		{"duplicate", 200, `{"data":[{"id":"same"},{"id":"same"}]}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := &catalogQueries{provider: catalogFixture()}
			s := NewService(nil, q, "")
			calls := 0
			s.httpClient.Transport = catalogTransport(func(*http.Request) (*http.Response, error) {
				calls++
				if tc.transport {
					return nil, errors.New("PRIVATE https://catalog.example.test synthetic-private-key")
				}
				r := catalogReply(tc.status, tc.body)
				r.Header.Set("Location", "https://other.test/models")
				return r, nil
			})
			_, err := s.DiscoverMediaCatalog(context.Background(), q.provider.ID.String())
			if err == nil || calls != 1 {
				t.Fatalf("want one failed request; calls=%d err=%v", calls, err)
			}
			for _, value := range []string{"PRIVATE", "catalog.example.test", "synthetic-private-key", "other.test"} {
				if strings.Contains(err.Error(), value) {
					t.Fatal("private error leaked")
				}
			}
		})
	}
}

func TestMediaCatalogValidEmptyAndDisabledOrForeignProvider(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		q := &catalogQueries{provider: catalogFixture()}
		s := NewService(nil, q, "")
		s.httpClient.Transport = catalogTransport(func(*http.Request) (*http.Response, error) { return catalogReply(200, `{"data":[]}`), nil })
		r, e := s.DiscoverMediaCatalog(context.Background(), q.provider.ID.String())
		if e != nil || r.Models == nil || len(r.Models) != 0 || r.TranscriptionStatus != "unverified" {
			t.Fatal(r, e)
		}
	})
	for _, mode := range []string{"disabled", "oauth", "missing", "url_userinfo", "query", "fragment", "relative", "empty", "scheme"} {
		t.Run(mode, func(t *testing.T) {
			q := &catalogQueries{provider: catalogFixture()}
			switch mode {
			case "disabled":
				q.provider.Enable = false
			case "oauth":
				q.provider.ClientType = "openai-codex"
			case "missing":
				q.err = pgx.ErrNoRows
			default:
				urls := map[string]string{"url_userinfo": "https://user@host.test/v1", "query": "https://host.test/v1?token=secret", "fragment": "https://host.test/v1#fragment", "relative": "/v1", "empty": "", "scheme": "file:///private"}
				q.provider.Config, _ = json.Marshal(map[string]string{"base_url": urls[mode]})
			}
			s := NewService(nil, q, "")
			s.httpClient.Transport = catalogTransport(func(*http.Request) (*http.Response, error) { t.Fatal("must reject before transport"); return nil, nil })
			if _, err := s.DiscoverMediaCatalog(context.Background(), q.provider.ID.String()); err == nil {
				t.Fatal("expected rejection")
			}
		})
	}
}
