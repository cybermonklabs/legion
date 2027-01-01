//go:build testhooks

package search_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func embedderCalls(embedder *apitest.FakeEmbedder) int {
	embedder.CallsMu.Lock()
	defer embedder.CallsMu.Unlock()
	return embedder.Calls
}

func TestSearchRefusesAnUnreadableKeywordsOnly(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateInteractionIssue(t, handler, "KWBA", "Astrolabe calibration guide", "Keyword body text.")

	for name, query := range map[string]url.Values{
		"a word that is neither": {"q": {"astrolabe"}, "keywords_only": {"yes"}},
		"an empty value":         {"q": {"astrolabe"}, "keywords_only": {""}},
		"the number one":         {"q": {"astrolabe"}, "keywords_only": {"1"}},
		"repeated":               {"q": {"astrolabe"}, "keywords_only": {"true", "false"}},
	} {
		t.Run(name, func(t *testing.T) {
			response := apitest.SearchRequest(t, handler, query.Encode())
			if response.Code != http.StatusBadRequest {
				t.Fatalf("search with %s keywords_only: status=%d body=%s", name, response.Code, response.Body.String())
			}
			body := apitest.DecodeBody[struct {
				Code string `json:"code"`
			}](t, response)
			if body.Code != "INVALID_KEYWORDS_ONLY" {
				t.Fatalf("code = %q, want INVALID_KEYWORDS_ONLY", body.Code)
			}
		})
	}
}

func TestSearchKeywordsOnlyKeepsTheFiltersAndThePage(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	open := apitest.CreateInteractionIssue(t, handler, "KWFI", "Astrolabe calibration guide", "Keyword body text.")
	closed := apitest.CreateSearchIssue(t, handler, "KWFI", "Astrolabe mounting bracket", "Keyword body text.")
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+closed,
		map[string]string{"status": "done"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close %s: status=%d body=%s", closed, response.Code, response.Body.String())
	}

	response := apitest.SearchResponse(t, handler, url.Values{
		"q": {"astrolabe"}, "keywords_only": {"true"}, "status": {"done"}, "limit": {"5"},
	}.Encode())
	if response.Limit != 5 || response.Offset != 0 {
		t.Fatalf("page = {limit %d, offset %d}, want {5, 0}", response.Limit, response.Offset)
	}
	if (response.Filters != model.SearchFilters{Status: "done"}) {
		t.Fatalf("filters = %#v, want the status chip alone echoed", response.Filters)
	}
	if len(response.Results) == 0 {
		t.Fatalf("results = %#v, want the rows of %s, the one closed issue", response.Results, closed)
	}
	for _, result := range response.Results {
		if result.Owner.Kind != "issue" || result.Owner.Key != closed {
			t.Fatalf("result = %#v, want only rows of %s; %s is open and the filter leaves it out",
				result, closed, open.Key)
		}
	}
}
