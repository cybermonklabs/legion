//go:build testhooks

package search_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

const (
	relatedTreesOwnAnswer   = "We drop the **rendered page** cache first, and keep the index cache."
	relatedTreesOtherAnswer = "Empty the *page store* first; the index store costs more to rebuild."
)

func relatedTreesRequest(t *testing.T, handler http.Handler, project string, trees bool) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"title": apitest.CrossProjectQuestion})
	if err != nil {
		t.Fatalf("encode the related request: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/projects/"+project+"/related", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	if trees {
		request.Header.Set(texttrees.Header, "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("POST the related route of %s with trees=%t: status=%d body=%s",
			project, trees, response.Code, response.Body.String())
	}
	return response
}

func requireRelatedAsk(t *testing.T, items []displaymodel.WriteSuggestion, id string) {
	t.Helper()
	for _, item := range items {
		if item.ID != id {
			continue
		}
		if item.Kind != "ask" || item.Ask == nil || item.Ask.State != "answered" ||
			!bytes.HasSuffix([]byte(item.Href), []byte("/asks/"+id)) || item.Snippet != "" {
			t.Errorf("related ask %s: want answered state and its original link without a snippet", id)
		}
		return
	}
	t.Errorf("related check did not offer ask %s among %v", id, relatedItemIDs(items))
}

func relatedTreesFixture(t *testing.T, asking, other string) (http.Handler, string, string) {
	t.Helper()
	embedder := apitest.NewCrossProjectEmbedder()
	for _, text := range apitest.CrossProjectQueryTexts() {
		embedder.Vectors[text] = apitest.QueryVector()
	}
	var handler http.Handler
	var database *store.Store
	handler, database, _ = testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder, RelatedBound: apitest.MeaningVerdictBound(t)})

	apitest.CreateSuggestionProject(t, handler, asking)
	host := apitest.CreateSearchIssue(t, handler, asking, "Our own settled questions", "Questions this project settled itself.")
	own := testserver.SeedAnsweredQuestion(t, handler, database, embedder, host,
		"Which cache does this project drop first when the backlog grows?", relatedTreesOwnAnswer, 0.95, 10)

	apitest.CreateSuggestionProject(t, handler, other)
	owner := apitest.CreateSearchIssue(t, handler, other, "Backlog runbook", "What to do when the backlog grows.")
	offered := testserver.SeedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?", relatedTreesOtherAnswer, 0.9, 2)

	apitest.ProcessAllPending(t, database, embedder)
	return handler, own, offered
}

func TestRelatedRouteShowsAskStateAndLinkWithoutTheAnswer(t *testing.T) {
	t.Parallel()
	handler, own, offered := relatedTreesFixture(t, "XTRE", "XTRO")
	apitest.RequireAnsweredTree(t, apitest.TreesRequest(t, handler, "/api/v1/asks/"+own, true), "ask.answer.text_tree", relatedTreesOwnAnswer)
	apitest.RequireAnsweredTree(t, apitest.TreesRequest(t, handler, "/api/v1/asks/"+offered, true), "ask.answer.text_tree", relatedTreesOtherAnswer)

	for _, trees := range []bool{false, true} {
		response := relatedTreesRequest(t, handler, "XTRE", trees)
		suggestions := apitest.DecodeBody[*displaymodel.Suggestions](t, response)
		if suggestions.Search != searchkit.RelatedMeaningAndKeywordsForTest {
			t.Fatalf("trees=%t: want meaning and keywords to run both legs, got %s", trees, suggestions.Search)
		}
		if ids := apitest.CrossProjectItemIDs(suggestions.OtherProjects); !slices.Equal(ids, []string{offered}) {
			t.Errorf("trees=%t: offered %v of the other project, want %s", trees, ids, offered)
		}
		requireRelatedAsk(t, suggestions.Related, own)
		for _, item := range suggestions.OtherProjects {
			if item.Kind != "ask" || !bytes.HasSuffix([]byte(item.Href), []byte("/asks/"+offered)) || item.Snippet != "" {
				t.Errorf("trees=%t: want offered ask %s with its original link and no snippet", trees, offered)
			}
		}
		for _, field := range []string{`"answer":`, `"resolution":`, `"text_tree":`, relatedTreesOwnAnswer, relatedTreesOtherAnswer} {
			if bytes.Contains(response.Body.Bytes(), []byte(field)) {
				t.Errorf("trees=%t: related response contains answer content", trees)
			}
		}
	}
}
