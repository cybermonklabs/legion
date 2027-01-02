//go:build testhooks

package search_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

// TestTheArmsSettingOnFindsAMessageAsOffDoes holds a search with DISPATCH_MEANING_VECTOR_ARMS on to
// the message that the same search finds with it off, by meaning alone and with the same rank, while
// the question beside it comes from meaning_vectors. The message has no copy there, so a search that
// reads messages from it misses this one, as the search with every arm on does.
func TestTheArmsSettingOnFindsAMessageAsOffDoes(t *testing.T) {
	t.Parallel()
	const project, query = "HOME", "brontalwick"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{query: apitest.QueryVector()}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder, ForceMeaningVectorWalk: true})
	issue := apitest.CreateInteractionIssue(t, handler, project, "Tide tables", "").Key
	ask := apitest.CreateSearchAsk(t, handler, issue, "Which harbour floods first?")
	message := searchIssueMessage(t, handler, issue, "alice", "The quay was dry.")
	apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+message, apitest.AngledVector(0.9, 3))
	apitest.ProcessAllPending(t, database, embedder)
	apitest.SeedExec(t, database, "the question near the query", `update embeddings set embedding = $1::vector where kind = 'ask_part'`,
		embed.Literal(apitest.AngledVector(0.9, 3)))
	buildWalkTwinGraphs(t, database, project)
	apitest.SeedExec(t, database, "the message without a copy", `delete from meaning_vectors where kind = 'message_block'`)
	deps := api.ServerDepsForTest(served)
	for _, scope := range []string{"", "&project=" + project} {
		find := func(arms core.MeaningVectorArms) (question, post *displaymodel.SearchResult, vectors bool) {
			t.Helper()
			deps.MeaningVectorArms = arms
			answer := apitest.SearchResponse(t, handler, "q="+query+scope)
			if answer.Degraded != "" {
				t.Fatalf("with the arms at %d the search is marked %q, want no mark", arms, answer.Degraded)
			}
			of := func(kind, id string) *displaymodel.SearchResult {
				if at := slices.IndexFunc(answer.Results, func(r displaymodel.SearchResult) bool { return r.Kind == kind && r.ID == id }); at >= 0 {
					return &answer.Results[at]
				}
				return nil
			}
			return of("ask", ask), of("message", message), strings.HasSuffix(searchShapeOf(t, served, database, answer.SearchID), core.SearchShapeVectorsForTest)
		}
		_, off, vectors := find(core.MeaningVectorArmsOff)
		if off == nil || vectors {
			t.Fatalf("with %q and the setting off the search finds the message: %t, over meaning_vectors: %t; want it found, and not there", scope, off != nil, vectors)
		}
		question, on, vectors := find(core.MeaningVectorArmsOn)
		if question == nil || !vectors {
			t.Errorf("with %q and the setting on the search finds the question: %t, over meaning_vectors: %t; want both", scope, question != nil, vectors)
		}
		if on == nil || on.Rank != off.Rank {
			t.Errorf("with %q and the setting on the search finds the message as %+v, want it as with the setting off, %+v", scope, on, off)
		}
		if _, all, _ := find(core.MeaningVectorArmsAll); all != nil {
			t.Errorf("control: with %q and every arm on the search finds the message %+v, which has no copy in meaning_vectors", scope, all)
		}
	}
}
