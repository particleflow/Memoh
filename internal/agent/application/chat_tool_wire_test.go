package application

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	sdk "github.com/felinics/twilight/sdk"
	"github.com/google/jsonschema-go/jsonschema"

	"github.com/felinics/memoh/internal/agent/runtime/native"
	tools "github.com/felinics/memoh/internal/agent/tool"
	"github.com/felinics/memoh/internal/agent/toolexec"
	"github.com/felinics/memoh/internal/db/postgres/sqlc"
	"github.com/felinics/memoh/internal/models"
	"github.com/felinics/memoh/internal/settings"
)

type chatWireToolRegistry struct{}

func (chatWireToolRegistry) Tools(_ context.Context, session tools.SessionContext) ([]toolexec.Tool, error) {
	registered := []toolexec.Tool{{Name: "lookup", Description: "Look up an item.", Parameters: &jsonschema.Schema{Type: "object"}}}
	if session.UserID == "authorized" {
		registered = append(registered, toolexec.Tool{Name: "restricted_lookup", Description: "Look up a restricted item.", Parameters: &jsonschema.Schema{Type: "object"}})
	}
	return registered, nil
}

func TestChatToolWireDefinitionsIndependentOfModelCompatibility(t *testing.T) {
	type definition struct {
		Type     string `json:"type"`
		Function struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			Parameters  map[string]any `json:"parameters"`
		} `json:"function"`
	}
	type request struct {
		Model  string       `json:"model"`
		Stream bool         `json:"stream"`
		Tools  []definition `json:"tools"`
	}
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			requests := make(chan request, 16)
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
					http.NotFound(w, r)
					return
				}
				var got request
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				requests <- got
				if got.Stream {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprintf(w, "data: {\"id\":\"chat-test\",\"object\":\"chat.completion.chunk\",\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":null}]}\n\ndata: {\"id\":\"chat-test\",\"object\":\"chat.completion.chunk\",\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", got.Model, got.Model)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"id":"chat-test","object":"chat.completion","model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`, got.Model)
			}))
			defer gateway.Close()

			const bot = "00000000-0000-0000-0000-000000000001"
			provider := modelSelectionProviderRow(t, "00000000-0000-0000-0000-000000000002", "openai-completions", true)
			provider.Config = []byte(fmt.Sprintf(`{"base_url":%q,"api_key":"fixture"}`, gateway.URL+"/v1"))
			glm := modelSelectionModelRow(t, "00000000-0000-0000-0000-000000000003", "fixture/glm", provider.ID, models.ModelTypeChat, true)
			glm.Config = []byte(`{"compatibilities":["tool-call"]}`)
			carbon := modelSelectionModelRow(t, "00000000-0000-0000-0000-000000000004", "fixture/carbon", provider.ID, models.ModelTypeChat, true)
			rows := &missingModelQueries{modelSelectionFakeQueries{provider: provider, models: map[string]sqlc.Model{glm.ModelID: glm, carbon.ModelID: carbon}}}
			logger := slog.New(slog.DiscardHandler)
			svc := &Service{logger: logger, queries: rows, settingsService: settings.NewService(logger, rows, nil, nil), modelsService: models.NewService(logger, rows)}
			agent := native.New(native.Deps{})
			agent.SetToolProviders([]tools.ToolProvider{chatWireToolRegistry{}})
			turn := func(t *testing.T, modelID, userID string) []definition {
				t.Helper()
				cfg, _, _, _, err := svc.buildBaseRunConfig(t.Context(), baseRunConfigParams{BotID: bot, Model: modelID, UserID: userID, HTTPClient: gateway.Client()})
				if err != nil {
					t.Fatalf("resolve model %s: %v", modelID, err)
				}
				cfg.Messages = []sdk.Message{sdk.UserMessage("hello")}
				if stream {
					for event := range agent.Stream(t.Context(), cfg) {
						if event.Type == native.EventError {
							t.Fatalf("stream %s: %+v", modelID, event)
						}
					}
				} else if _, err := agent.Generate(t.Context(), cfg); err != nil {
					t.Fatalf("generate %s: %v", modelID, err)
				}
				select {
				case got := <-requests:
					if got.Model != modelID || got.Stream != stream {
						t.Fatalf("unexpected outbound request: %+v", got)
					}
					t.Logf("outbound model=%s tools=%d definitions=%+v", got.Model, len(got.Tools), got.Tools)
					return got.Tools
				default:
					t.Fatal("missing outbound request")
					return nil
				}
			}
			marked := turn(t, glm.ModelID, "authorized")
			t.Run("marked_model_unchanged", func(t *testing.T) {
				if len(marked) != 2 || marked[0].Function.Name != "lookup" || marked[1].Function.Name != "restricted_lookup" {
					t.Fatalf("unexpected marked model definitions: %+v", marked)
				}
			})
			t.Run("unmarked_model_matches_glm", func(t *testing.T) {
				if got := turn(t, carbon.ModelID, "authorized"); len(got) == 0 || !reflect.DeepEqual(got, marked) {
					t.Fatalf("unmarked model tools = %d, want %d identical definitions", len(got), len(marked))
				}
			})
			t.Run("newly_discovered_model", func(t *testing.T) {
				row := modelSelectionModelRow(t, "00000000-0000-0000-0000-000000000005", "fixture/just-discovered", provider.ID, models.ModelTypeChat, true)
				row.Config = []byte(`{"context_window":1048576,"max_output_tokens":262144}`)
				rows.models[row.ModelID] = row
				if got := turn(t, row.ModelID, "authorized"); len(got) == 0 || !reflect.DeepEqual(got, marked) {
					t.Fatalf("newly discovered model tools = %d, want %d identical definitions", len(got), len(marked))
				}
			})
			t.Run("unauthorized_tool_is_hidden", func(t *testing.T) {
				if got := turn(t, carbon.ModelID, "unprivileged"); len(got) != 1 || got[0].Function.Name != "lookup" {
					t.Fatalf("unexpected unprivileged definitions: %+v", got)
				}
			})
		})
	}
}
