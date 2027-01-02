package websearch

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
)

const guardKey = "the-search-key"

const guardQuestion = "What altitude does an astrolabe measure for a sailor"

func guardProvider(t *testing.T, kind, endpoint string, key func(context.Context) (string, error)) Provider {
	t.Helper()
	cfg := Config{Kind: kind, Endpoint: endpoint, Key: key}
	if kind == "model" {
		cfg = Config{Kind: kind, Model: agentloop.Model{ID: "the-deployment",
			Endpoint: agentloop.Endpoint{BaseURL: endpoint, Token: key}}}
	}
	provider, err := New(cfg)
	if err != nil {
		t.Fatalf("build the %s provider: %v", kind, err)
	}
	return provider
}

func keyOf(key string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return key, nil }
}

// TestNoProviderFollowsARedirect holds every provider to one rule of the registry's own client: a
// search that answers with a redirect is a failed search, and nothing follows it, so neither the
// key nor the person's question reaches the host the redirect names. The control is the same
// search answered directly, which the host serving it receives.
func TestNoProviderFollowsARedirect(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"parallel", "ceramic", "model"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			var elsewhere atomic.Int32
			var leaked atomic.Bool
			away := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				elsewhere.Add(1)
				body, _ := io.ReadAll(r.Body)
				if strings.Contains(r.Header.Get("x-api-key")+r.Header.Get("Authorization"), guardKey) ||
					strings.Contains(string(body), "astrolabe") {
					leaked.Store(true)
				}
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(away.Close)
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, away.URL+r.URL.Path, http.StatusTemporaryRedirect)
			}))
			t.Cleanup(origin.Close)
			found, err := guardProvider(t, kind, origin.URL, keyOf(guardKey)).Search(t.Context(), guardQuestion)
			if err == nil || found != nil {
				t.Errorf("a search answered with a redirect = %+v, %v; want a failed search", found, err)
			}
			if elsewhere.Load() != 0 || leaked.Load() {
				t.Fatalf("the host the redirect named was asked %d times (key or question carried: %t), want never",
					elsewhere.Load(), leaked.Load())
			}
			if _, err := guardProvider(t, kind, away.URL, keyOf(guardKey)).Search(t.Context(), guardQuestion); elsewhere.Load() != 1 {
				t.Fatalf("the control search reached its host %d times (%v), want once", elsewhere.Load(), err)
			}
		})
	}
}

// TestAProviderWithNoKeySendsNothing holds every provider to the registry's rule for its key: a
// key that is empty or blank, or that cannot be read, sends no search and answers ErrUnavailable,
// which the server reports as having no web search. The control is a provider with a key, whose
// search reaches its service.
func TestAProviderWithNoKeySendsNothing(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"parallel", "ceramic", "model"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			var asked atomic.Int32
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				asked.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
			}))
			t.Cleanup(service.Close)
			for name, key := range map[string]func(context.Context) (string, error){
				"empty":      keyOf(""),
				"blank":      keyOf(" \n\t"),
				"unreadable": func(context.Context) (string, error) { return "", errors.New("open the key file: permission denied") },
			} {
				_, err := guardProvider(t, kind, service.URL, key).Search(t.Context(), guardQuestion)
				if !errors.Is(err, ErrUnavailable) {
					t.Errorf("a %s key = %v, want ErrUnavailable", name, err)
				}
			}
			if asked.Load() != 0 {
				t.Fatalf("a provider with no key asked its service %d times, want never", asked.Load())
			}
			if _, err := guardProvider(t, kind, service.URL, keyOf(guardKey)).Search(t.Context(), guardQuestion); asked.Load() != 1 {
				t.Fatalf("the control search with a key reached its service %d times (%v), want once", asked.Load(), err)
			}
		})
	}
}

// TestAFailedSearchToolIsNotAnEmptySearch holds the model's own search to the Messages API's
// error result: an answer of 200 whose search tool result is an error object is a failed search,
// not a search that found nothing. The control is a tool result that found nothing, which is a
// valid empty search.
func TestAFailedSearchToolIsNotAnEmptySearch(t *testing.T) {
	t.Parallel()
	failed := &messagesStandIn{answer: `{"type":"message","role":"assistant","content":[
		{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"astrolabe altitude"}},
		{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1",
		 "content":{"type":"web_search_tool_result_error","error_code":"max_uses_exceeded"}},
		{"type":"text","text":"The search could not run."}]}`}
	found, err := modelProvider(t, failed).Search(t.Context(), "astrolabe altitude")
	if err == nil || found != nil {
		t.Fatalf("a search tool that failed = %+v, %v; want a failed search", found, err)
	}
	empty := &messagesStandIn{answer: `{"type":"message","role":"assistant","content":[
		{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[]},
		{"type":"text","text":"Nothing was found."}]}`}
	found, err = modelProvider(t, empty).Search(t.Context(), "astrolabe altitude")
	if err != nil || len(found) != 0 {
		t.Fatalf("a search tool that found nothing = %+v, %v; want an empty search", found, err)
	}
}
