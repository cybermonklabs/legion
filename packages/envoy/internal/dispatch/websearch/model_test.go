package websearch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
)

// messagesStandIn answers the Messages API as a service that runs the search tool itself, and
// keeps the request it was asked.
type messagesStandIn struct {
	path    string
	key     string
	version string
	body    map[string]any
	status  int
	answer  string
}

func (s *messagesStandIn) serve(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.path, s.key, s.version = r.URL.Path, r.Header.Get("x-api-key"), r.Header.Get("anthropic-version")
		if err := json.NewDecoder(r.Body).Decode(&s.body); err != nil {
			t.Errorf("the request's body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		if s.status != 0 {
			w.WriteHeader(s.status)
		}
		answer := s.answer
		if answer == "" {
			answer = `{"type":"message","role":"assistant","content":[
				{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"astrolabe altitude"}},
				{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[
					{"type":"web_search_result","url":"https://example.com/astrolabe","title":"The astrolabe"},
					{"type":"web_search_result","url":"https://example.com/sextant","title":"The sextant"}]},
				{"type":"text","text":"An astrolabe measures altitude.","citations":[
					{"type":"web_search_result_location","url":"https://example.com/astrolabe","title":"The astrolabe",
					 "cited_text":"An astrolabe measures the altitude of a star."}]}]}`
		}
		if _, err := w.Write([]byte(answer)); err != nil {
			t.Errorf("write the answer: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func modelProvider(t *testing.T, stand *messagesStandIn) Provider {
	t.Helper()
	provider, err := New(Config{Kind: "model", Model: agentloop.Model{
		ID:       "the-deployment",
		Endpoint: agentloop.Endpoint{BaseURL: stand.serve(t), Token: func(context.Context) (string, error) { return "the-key", nil }},
	}})
	if err != nil {
		t.Fatalf("build the provider: %v", err)
	}
	return provider
}

// TestTheModelSearchSendsTheMessagesSearchTool holds the provider to the Messages API as any
// service serving it answers: the request carries the search tool and the group's own model,
// endpoint and key, and the pages come back out of the tool's results, each with the text the
// model cited from it.
func TestTheModelSearchSendsTheMessagesSearchTool(t *testing.T) {
	t.Parallel()
	stand := &messagesStandIn{}
	provider := modelProvider(t, stand)
	found, err := provider.Search(t.Context(), "What altitude does an astrolabe measure?")
	if err != nil {
		t.Fatalf("the search: %v", err)
	}
	if stand.path != "/v1/messages" || stand.key != "the-key" || stand.version == "" {
		t.Errorf("the endpoint was asked %s with the key %q and the version %q, want the Messages path, the group's key and a version",
			stand.path, stand.key, stand.version)
	}
	if stand.body["model"] != "the-deployment" {
		t.Errorf("the request named the model %v, want the group's own deployment", stand.body["model"])
	}
	tools, _ := stand.body["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("the request carried the tools %v, want the one search tool", tools)
	}
	tool, _ := tools[0].(map[string]any)
	if tool["type"] != modelSearchTool || tool["name"] != "web_search" || tool["max_uses"] != float64(modelSearchUses) {
		t.Errorf("the tool was %v, want the %s tool with %d use", tool, modelSearchTool, modelSearchUses)
	}
	want := []Result{
		{Title: "The astrolabe", URL: "https://example.com/astrolabe", Text: "An astrolabe measures the altitude of a star."},
		{Title: "The sextant", URL: "https://example.com/sextant"},
	}
	if len(found) != len(want) {
		t.Fatalf("the search found %+v, want %+v", found, want)
	}
	for i, page := range want {
		if found[i] != page {
			t.Errorf("result %d = %+v, want %+v", i, found[i], page)
		}
	}
}

// TestAnEndpointThatRefusesTheToolHasNoWebSearch is the rule for an endpoint that serves the
// Messages API without the search tool: the provider says the search is unavailable, which the
// server reports as having no web search, and it keeps working. The control is an endpoint that
// fails for another reason, which is a failure of one search and not the end of the search.
func TestAnEndpointThatRefusesTheToolHasNoWebSearch(t *testing.T) {
	t.Parallel()
	refuses := &messagesStandIn{status: http.StatusBadRequest,
		answer: `{"type":"error","error":{"type":"invalid_request_error","message":"tools.0.type: Input tag '` +
			modelSearchTool + `' found using 'type' does not match any of the expected tags"}}`}
	if _, err := modelProvider(t, refuses).Search(t.Context(), "astrolabe altitude"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("an endpoint that refuses the tool = %v, want ErrUnavailable", err)
	}
	broken := &messagesStandIn{status: http.StatusInternalServerError, answer: `{"type":"error","error":{"type":"api_error"}}`}
	_, err := modelProvider(t, broken).Search(t.Context(), "astrolabe altitude")
	if errors.Is(err, ErrUnavailable) {
		t.Fatalf("an endpoint that failed = %v, want a failure of this search alone", err)
	}
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("an endpoint that failed = %v, want a failure saying what it answered", err)
	}
}
