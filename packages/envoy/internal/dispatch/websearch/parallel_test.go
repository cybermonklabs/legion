package websearch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// parallelStandIn answers the shape the service's own documentation records
// (https://docs.parallel.ai/api-reference/search/search), and keeps the request it was asked.
type parallelStandIn struct {
	path   string
	key    string
	body   map[string]any
	status int
	answer string
}

func (s *parallelStandIn) serve(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.path, s.key = r.URL.Path, r.Header.Get("x-api-key")
		if err := json.NewDecoder(r.Body).Decode(&s.body); err != nil {
			t.Errorf("the request's body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		if s.status != 0 {
			w.WriteHeader(s.status)
		}
		answer := s.answer
		if answer == "" {
			answer = `{"search_id":"search_1","session_id":"session_1","results":[
				{"url":"https://example.com/astrolabe","title":"The astrolabe",
				 "publish_date":"2024-01-15","excerpts":["An astrolabe measures altitude.","Sailors carried one."]},
				{"url":"https://example.com/sextant","title":"The sextant","excerpts":["A sextant measures angles."]}]}`
		}
		if _, err := w.Write([]byte(answer)); err != nil {
			t.Errorf("write the answer: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func parallelProvider(t *testing.T, stand *parallelStandIn) Provider {
	t.Helper()
	provider, err := New(Config{Kind: "parallel", Endpoint: stand.serve(t),
		Key: func(context.Context) (string, error) { return "the-key", nil }})
	if err != nil {
		t.Fatalf("build the provider: %v", err)
	}
	return provider
}

// TestTheParallelSearchSendsKeywordQueriesBesideItsObjective holds the provider to the service's
// recorded request: the person's question as the objective, short keyword queries beside it,
// never the objective as the only query, and the fast mode every one of the service's addresses
// serves. The answer's pages come back with their excerpts as their text.
func TestTheParallelSearchSendsKeywordQueriesBesideItsObjective(t *testing.T) {
	t.Parallel()
	stand := &parallelStandIn{}
	provider := parallelProvider(t, stand)
	const question = "What is the altitude an astrolabe measures for a sailor at sea?"
	found, err := provider.Search(t.Context(), question)
	if err != nil {
		t.Fatalf("the search: %v", err)
	}
	if stand.path != "/v1/search" || stand.key != "the-key" {
		t.Errorf("the service was asked %s with the key %q, want /v1/search with the configured key", stand.path, stand.key)
	}
	if stand.body["objective"] != question {
		t.Errorf("the objective was %q, want the person's question", stand.body["objective"])
	}
	if stand.body["mode"] != parallelMode {
		t.Errorf("the mode was %v, want %s, the mode every address of the service serves", stand.body["mode"], parallelMode)
	}
	queries, _ := stand.body["search_queries"].([]any)
	if len(queries) == 0 || len(queries) > parallelQueries {
		t.Fatalf("the queries were %v, want one to %d of them", queries, parallelQueries)
	}
	for _, query := range queries {
		words := strings.Fields(query.(string))
		if query == question || len(words) > keywordsMost {
			t.Errorf("the query %q is the sentence or longer than %d words, want a short keyword query", query, keywordsMost)
		}
		for _, word := range words {
			if searchFiller[strings.ToLower(word)] {
				t.Errorf("the query %q carries the filler word %q", query, word)
			}
		}
	}
	want := []Result{
		{Title: "The astrolabe", URL: "https://example.com/astrolabe", Text: "An astrolabe measures altitude.\n\nSailors carried one."},
		{Title: "The sextant", URL: "https://example.com/sextant", Text: "A sextant measures angles."},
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

// TestTheParallelSearchSaysWhenTheServiceRefuses is the control of the search above: a service
// that refuses the call is a failure the server reports, not an empty answer, and it is not the
// unavailable the model's own search answers, which turns the search off.
func TestTheParallelSearchSaysWhenTheServiceRefuses(t *testing.T) {
	t.Parallel()
	stand := &parallelStandIn{status: http.StatusUnauthorized, answer: `{"code":16,"message":"Invalid API key"}`}
	provider := parallelProvider(t, stand)
	found, err := provider.Search(t.Context(), "astrolabe altitude")
	if err == nil || found != nil {
		t.Fatalf("a refused search = %+v, %v; want a failure and no pages", found, err)
	}
	if !strings.Contains(err.Error(), "401") {
		t.Errorf("the failure %q does not say what the service answered", err)
	}
}
