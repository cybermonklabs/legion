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
	var dense string
	if err := database.Pool.QueryRow(t.Context(), `update document_block_text_store
		set kept_text = kept_text || ' ' || (select string_agg('w' || lpad(n::text, 6, '0'), ' ') from generate_series(1, 90000) n)
		where artifact_id = $1 returning block_id`, document.ID).Scan(&dense); err != nil {
		t.Fatalf("give the document a block whose text PostgreSQL holds in no vector: %v", err)
	}

	for _, mode := range []string{"true", "false"} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search?"+url.Values{"q": {word}, "keywords_only": {mode}}.Encode(), nil, "alice")
		if response.Code != http.StatusOK {
			t.Errorf("keywords_only=%s answers %d %.300s, want 200", mode, response.Code, response.Body.String())
			continue
		}
		answer := decodeBody[displaymodel.SearchResponse](t, response)
		at := slices.IndexFunc(answer.Results, func(hit displaymodel.SearchResult) bool { return hit.Kind == "document" && hit.ID == document.ID })
		if answer.Degraded != "" || at < 0 {
			t.Errorf("keywords_only=%s answers %+v degraded %q, want the document %s, not degraded", mode, answer.Results, answer.Degraded, document.ID)
			continue
		}
		if named := deref(answer.Results[at].BlockID); mode == "false" && named != dense {
			t.Errorf("the hit by meaning names the block %q, want the dense block %q", named, dense)
		}
	}
}
