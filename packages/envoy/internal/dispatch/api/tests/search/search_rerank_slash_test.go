//go:build testhooks

package search_test

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/rerank"
)

// TestARerankedSearchFindsATitleWordWrittenBetweenSlashes: a reranked search finds an issue by a word
// that its title holds only between slashes, as an unreranked search does, and the reranker gets that
// issue with its title.
func TestARerankedSearchFindsATitleWordWrittenBetweenSlashes(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	spec := apitest.CreateInteractionIssue(t, handler, "RSLASH", `Write "The Spec" for Dispatch/Legion/Envoy`,
		"One document that says what the three programs promise.").Key
	apitest.CreateSearchIssue(t, handler, "RSLASH", "Weekly crew log", "Nothing of note.")
	apitest.DrainSearchItems(t, t.Context(), database)

	var sent []rerank.Input
	api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{
		EverySearch: true,
		Timeout:     time.Minute,
		Client: rerankForTest(func(_ context.Context, _ string, inputs []rerank.Input) ([]int, error) {
			sent = slices.Clone(inputs)
			order := make([]int, len(inputs))
			for i := range order {
				order[i] = i
			}
			return order, nil
		}),
	}
	for _, q := range []string{"legion", "envoy"} {
		sent = nil
		page := apitest.SearchResponse(t, handler, url.Values{"q": {q}, "project": {"RSLASH"}}.Encode())
		if !slices.ContainsFunc(page.Results, func(result displaymodel.SearchResult) bool { return result.ID == spec }) {
			t.Fatalf("a search for %s with the reranker on answers no hit for %s: %+v", q, spec, page.Results)
		}
		if page.RerankFallback != "" || len(sent) == 0 {
			t.Fatalf("a search for %s was not reranked: fallback %q, %d inputs", q, page.RerankFallback, len(sent))
		}
		if !slices.ContainsFunc(sent, func(input rerank.Input) bool { return strings.Contains(input.Text, "Dispatch/Legion/Envoy") }) {
			t.Errorf("the reranker got no input that holds the title of %s for a search of %s: %+v", spec, q, sent)
		}
	}
}
