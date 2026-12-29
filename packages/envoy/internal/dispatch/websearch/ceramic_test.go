package websearch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// ceramicStandIn answers the shape the service's own documentation records
// (https://docs.ceramic.ai/api-reference/search), and keeps the request it was asked.
type ceramicStandIn struct {
	path   string
	bearer string
	query  string
	answer string
}

func (s *ceramicStandIn) serve(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.path, s.bearer = r.URL.Path, r.Header.Get("Authorization")
		var body struct {
			Query string `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("the request's body: %v", err)
		}
		s.query = body.Query
		w.Header().Set("Content-Type", "application/json")
		answer := s.answer
		if answer == "" {
			answer = `{"requestId":"8d7ca3c5","totalResults":2,"executionTime":0.4,"results":[
				{"title":"The astrolabe","url":"https://example.com/astrolabe","description":"An astrolabe measures altitude."},
				{"title":"The sextant","url":"https://example.com/sextant","description":"A sextant measures angles."}]}`
		}
		if _, err := w.Write([]byte(answer)); err != nil {
			t.Errorf("write the answer: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func ceramicProvider(t *testing.T, stand *ceramicStandIn) Provider {
	t.Helper()
	provider, err := New(Config{Kind: "ceramic", Endpoint: stand.serve(t),
		Key: func(context.Context) (string, error) { return "the-key", nil }})
	if err != nil {
		t.Fatalf("build the provider: %v", err)
	}
	return provider
}

// TestTheCeramicSearchSendsKeywordsAndNeverTheSentence holds the provider to what a keyword
// engine answers: the question's keywords, with the filler of the sentence gone, since the
// service matches the words it is given and nothing else.
func TestTheCeramicSearchSendsKeywordsAndNeverTheSentence(t *testing.T) {
	t.Parallel()
	stand := &ceramicStandIn{}
	provider := ceramicProvider(t, stand)
	const question = "What is the altitude that an astrolabe measures for a sailor at sea?"
	found, err := provider.Search(t.Context(), question)
	if err != nil {
		t.Fatalf("the search: %v", err)
	}
	if stand.path != "/search" || stand.bearer != "Bearer the-key" {
		t.Errorf("the service was asked %s as %q, want /search with the configured key", stand.path, stand.bearer)
	}
	if stand.query == question {
		t.Fatalf("the query was the person's sentence, want its keywords alone")
	}
	words := strings.Fields(stand.query)
	if len(words) == 0 || len(words) > keywordsMost {
		t.Fatalf("the query %q holds %d words, want one to %d", stand.query, len(words), keywordsMost)
	}
	for _, word := range words {
		if searchFiller[strings.ToLower(word)] {
			t.Errorf("the query %q carries the filler word %q", stand.query, word)
		}
	}
	want := []Result{
		{Title: "The astrolabe", URL: "https://example.com/astrolabe", Text: "An astrolabe measures altitude."},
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

// TestTheCeramicSearchReadsThePagesUnderAResult is the service's other recorded answer, which
// carries its pages under a result of the request rather than beside it.
func TestTheCeramicSearchReadsThePagesUnderAResult(t *testing.T) {
	t.Parallel()
	stand := &ceramicStandIn{answer: `{"requestId":"8d7ca3c5","result":{"results":[
		{"title":"The astrolabe","url":"https://example.com/astrolabe","description":"An astrolabe measures altitude."}]}}`}
	provider := ceramicProvider(t, stand)
	found, err := provider.Search(t.Context(), "astrolabe altitude measure")
	if err != nil || len(found) != 1 || found[0].URL != "https://example.com/astrolabe" {
		t.Fatalf("the search found %+v, %v; want the one page under the result", found, err)
	}
}
