package api

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func TestASearchAnswersADocumentWhoseBlockPassesTheVectorLimit(t *testing.T) {
	t.Parallel()
	const word = "zygquxfluxdense"
	embedder := &fakeEmbedder{}
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "DENSE", "Filler", "Nothing here.").Key
	document := uploadSearchDocument(t, handler, issue, "pairs.md", "The "+word+" pairs.\n")
	windowOwedOwners(t, deps)
	processAllPending(t, database, embedder)
	seedExec(t, database, "a block whose text PostgreSQL holds in no vector", `update document_block_texts
		set text = text || ' ' || (select string_agg('w' || lpad(n::text, 6, '0'), ' ') from generate_series(1, 90000) n)
		where artifact_id = $1`, document.ID)

	for _, mode := range []string{"true", "false"} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search?"+url.Values{"q": {word}, "keywords_only": {mode}}.Encode(), nil, "alice")
		if response.Code != http.StatusOK {
			t.Errorf("keywords_only=%s answers %d %.300s, want 200", mode, response.Code, response.Body.String())
			continue
		}
		answer := decodeBody[displaymodel.SearchResponse](t, response)
		if answer.Degraded != "" || !slices.ContainsFunc(answer.Results, func(hit displaymodel.SearchResult) bool { return hit.Kind == "document" && hit.ID == document.ID }) {
			t.Errorf("keywords_only=%s answers %+v degraded %q, want the document %s, not degraded", mode, answer.Results, answer.Degraded, document.ID)
		}
	}
}
