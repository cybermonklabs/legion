//go:build testhooks

package search_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

// TestAMeaningArmFindsAnIssueWhoseVectorIsOnlyInEmbeddingsUntilTheFillIsDone holds the issue
// arm of a server with its vector arms on to the vectors the meaning vector fill has not copied
// yet. A vector written before meaning_vectors stood reaches that table only through the background
// fill, so until the fill's record reads done an arm that read meaning_vectors alone would miss it:
// the fixture's fill record reads not done from before the server's first read of it, the issue is
// embedded, and its copy is removed from meaning_vectors as a fill that has not reached it leaves
// it. A search of every project and one of the issue's project must still answer the issue by its
// meaning alone, and so run no arm over meaning_vectors (searchShapeVectors). Its control is the
// same searches of the same server once the record reads done: they run those arms, which miss the
// issue.
func TestAMeaningArmFindsAnIssueWhoseVectorIsOnlyInEmbeddingsUntilTheFillIsDone(t *testing.T) {
	t.Parallel()
	const query, title, spec = "pembrowdle", "A vector the fill has not copied", "Body text."
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		query:                                   apitest.QueryVector(),
		apitest.IssueEmbeddingText(title, spec): apitest.AngledVector(0.9, 2),
	}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder, MeaningVectorArms: true})
	apitest.SeedExec(t, database, "the meaning vector fill's record not done",
		`update meaning_vectors_fill set done = false, paused = false, backup_ref = 'test'`)
	issue := apitest.CreateInteractionIssue(t, handler, "FILL", title, spec)
	apitest.ProcessAllPending(t, database, embedder)
	ctx := context.Background()
	var vectors, copies int
	if err := database.Pool.QueryRow(ctx, `select
		(select count(*) from embeddings where kind = 'issue' and id = $1 and embedding is not null and model = $2),
		(select count(*) from meaning_vectors where kind = 'issue' and id = $1)`, issue.Key, embedder.Identity()).Scan(&vectors, &copies); err != nil {
		t.Fatalf("count the issue's vectors: %v", err)
	}
	if vectors != 1 || copies != 1 {
		t.Fatalf("the issue holds %d vectors in embeddings and %d copies in meaning_vectors, want one of each before the copy is removed", vectors, copies)
	}
	apitest.SeedExec(t, database, "the issue's copy a fill that has not reached it leaves out",
		`delete from meaning_vectors where kind = 'issue' and id = $1`, issue.Key)

	requireNoKeywordHit(t, handler, "q="+query)
	for _, filled := range []bool{false, true} {
		if filled {
			apitest.SeedExec(t, database, "the meaning vector fill's record done", `update meaning_vectors_fill set done = true`)
			api.ServerDetachedForTest(served).Wait()
			core.FillRecordReadRereadAtForTest(&served.MeaningVectorsFill).Store(0)
		}
		for _, search := range []string{"q=" + query, "q=" + query + "&project=FILL"} {
			response := apitest.SearchResponse(t, handler, search)
			if response.Degraded != "" {
				t.Fatalf("GET /api/v1/search?%s: Degraded = %q, want empty", search, response.Degraded)
			}
			if shape := searchShapeOf(t, served, database, response.SearchID); strings.HasSuffix(shape, searchkit.SearchShapeVectorsForTest) != filled {
				t.Errorf("GET /api/v1/search?%s ran as %q; want an arm over meaning_vectors run: %t, as the fill's record reads done", search, shape, filled)
			}
			found := slices.ContainsFunc(response.Results, func(result displaymodel.SearchResult) bool {
				return result.Kind == "issue" && result.ID == issue.Key
			})
			if found == filled {
				t.Errorf("GET /api/v1/search?%s answers %+v with the fill's record done: %t; want %s, whose vector is in embeddings alone, found only before it is",
					search, response.Results, filled, issue.Key)
			}
		}
	}
}
