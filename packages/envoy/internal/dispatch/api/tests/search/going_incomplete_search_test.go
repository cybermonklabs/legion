//go:build testhooks

package search_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/searchorigin"
)

func TestTheAnswerersSearchSaysWhetherItWasIncomplete(t *testing.T) {
	t.Parallel()
	const refused = "lighthouse roster"
	embedder := apitest.RefusingQueryEmbedder{FakeEmbedder: &apitest.FakeEmbedder{}, Refused: refused}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder})
	dropSearchIndex(t, database, searchkit.SearchBM25CountIndexForTest)
	issue := apitest.CreateInteractionIssue(t, handler, "GAPS", "Lighthouse keeper roster", "The keeper logs the tide at dawn.").Key
	asking := httptest.NewRequest(http.MethodPost, "/api/v2/going-requests", nil)
	search := api.ServerGoingSearchForTest(served, searchorigin.ForAnswerRun(asking), "GAPS", model.Actor{}, model.BrowserActor("alice"))

	if found, err := search(t.Context(), "lighthouse"); err != nil || !found.Incomplete {
		t.Errorf("with %s missing, the answerer's search answers %+v, %v; want it incomplete", searchkit.SearchBM25CountIndexForTest, found, err)
	}
	if _, err := database.BuildSearchIndexes(t.Context()); err != nil {
		t.Fatalf("build the search indexes: %v", err)
	}
	found, err := search(t.Context(), "lighthouse")
	if err != nil || found.Incomplete || !slices.ContainsFunc(found.Hits, func(hit going.Hit) bool { return hit.ID == issue }) {
		t.Errorf("with every index built, the answerer's search answers %+v, %v; want %s, and a complete search", found, err, issue)
	}
	for _, c := range []struct {
		words      int
		incomplete bool
	}{{150, false}, {151, true}} {
		if found, err := search(t.Context(), strings.Join(apitest.ManyWords(c.words), " ")); err != nil || found.Incomplete != c.incomplete {
			t.Errorf("for %d different words, the answerer's search answers %+v, %v; want it incomplete %t", c.words, found, err, c.incomplete)
		}
	}
	if found, err := search(t.Context(), refused); err != nil || !found.Incomplete {
		t.Errorf("with no meaning half, the answerer's search answers %+v, %v; want it incomplete", found, err)
	}
}
