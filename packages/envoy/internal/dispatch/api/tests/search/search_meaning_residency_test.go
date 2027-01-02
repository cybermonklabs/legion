//go:build testhooks

package search_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAnArmReadsAProjectOfManyCopiesWithNoWalkableGraphExactly holds the issue and ask arms
// to reading exactly a project whose partition may not be walked, however many copies of a
// kind it holds: the meaning vector fill is done, BIG's partition is attached with no graph built,
// and it holds more copies of ask windows, the windows of one long question, than the server's
// bound of an exact read, so its ask slice's reach is store.MeaningReachMissing. A search of
// every project and one of BIG run the arms over meaning_vectors, answer that question by its meaning
// alone and are not marked degraded. Its control is an arm that leaves such a project out, as the
// document and comment arms do: it misses the question.
//
// The server's bound here is 1,000 copies, the most that a search of one project takes from the
// message arm, so BIG still holds more than one search takes. The product's bound of 11,669 would
// need ten times the rows. The test copies the windows in one statement, since the trigger that
// copies each as it is written is slow. It also gathers the statistics of embeddings, as a server
// has them: without them each search reads all the windows again for each of its candidates.
func TestAnArmReadsAProjectOfManyCopiesWithNoWalkableGraphExactly(t *testing.T) {
	t.Parallel()
	const query = "brontalwick"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{query: apitest.QueryVector()}}
	options := residencyServer(residencyOptions{
		Embedder: embedder, MeaningVectorArms: true,
		MeaningVectorExactWindows: int64(searchkit.MeaningGraphKindForTest("message").OneProjectDepth),
	})
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	issue := apitest.CreateInteractionIssue(t, handler, "BIG", "A thread of one long question", "Body text.")
	ask := apitest.CreateSearchAsk(t, handler, issue.Key, "A long question?")
	apitest.ProcessAllPending(t, database, embedder)
	graph := searchkit.ServerMeaningGraphKindOfForTest(served.Server, searchkit.MeaningVectorAskArmForTest)
	apitest.SeedExec(t, database, "drop the graph of embeddings that no arm over meaning_vectors reads", `drop index public.embeddings_cosine_ask_part`)
	setTableTriggers(t, t.Context(), database, "embeddings", "disable", "meaning_vectors_insert")
	apitest.SeedExec(t, database, "the long question's windows", `insert into embeddings
		  (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		select 'ask_part', 'ask/' || $1 || '#w' || n, 'A long question, window ' || n,
		       md5('w' || n), md5('w' || n), $2, $3::vector, now(),
		       (select covers from embeddings where kind = 'ask_part' and id like 'ask/' || $1 || '#%' limit 1)
		  from generate_series(1, $4) n`, ask, embedder.Identity(), embed.Literal(apitest.AngledVector(0.9, 3)), graph.ExactBound+100)
	setTableTriggers(t, t.Context(), database, "embeddings", "enable", "meaning_vectors_insert")
	apitest.SeedExec(t, database, "the copies of the long question's windows", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select 'BIG', kind, id, $1, 'user', model, embedding::halfvec(1536) from embeddings where kind = 'ask_part' and id like 'ask/' || $1 || '#w%'`, ask)
	if err := database.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatalf("make the projects' meaning_vectors partitions: %v", err)
	}
	apitest.SeedExec(t, database, "count the windows in the statistics of embeddings", `analyze embeddings`)
	apitest.SeedExec(t, database, "count BIG's copies in its partition's statistics", `analyze `+meaningVectorPartitionOf(t, database, "BIG"))
	apitest.MarkMeaningVectorsFillDone(t, database)
	reach, err := store.ReadMeaningReach(t.Context(), database.Pool, []string{"BIG"}, []store.MeaningGraphKind{graph})
	if err != nil {
		t.Fatalf("read how the ask arm reaches BIG: %v", err)
	}
	slice := reach[graph.Key]["BIG"]
	if slice.State != store.MeaningReachMissing {
		t.Fatalf("the ask arm reaches BIG as %+v; want more than the %d copies of an exact read and no graph", slice, graph.ExactBound)
	}

	requireNoKeywordHit(t, handler, "q="+query)
	for _, search := range []string{"q=" + query, "q=" + query + "&project=BIG"} {
		response := apitest.SearchResponse(t, handler, search)
		if response.Degraded != "" {
			t.Errorf("GET /api/v1/search?%s: Degraded = %q, want empty: a project read exactly is no degraded answer", search, response.Degraded)
		}
		if shape := searchShapeOf(t, served, database, response.SearchID); !strings.HasSuffix(shape, searchkit.SearchShapeVectorsForTest) {
			t.Errorf("GET /api/v1/search?%s ran as %q, so no arm over meaning_vectors answered it", search, shape)
		}
		if !slices.ContainsFunc(response.Results, func(result displaymodel.SearchResult) bool {
			return result.Kind == "ask" && result.ID == ask
		}) {
			t.Errorf("GET /api/v1/search?%s answers %+v; want the question of BIG, whose partition holds %d copies and no graph",
				search, response.Results, slice.Copies)
		}
	}
}

type residencyOptions struct {
	Embedder                  *apitest.FakeEmbedder
	MeaningVectorArms         bool
	MeaningVectorExactWindows int64
}

func residencyServer(wanted residencyOptions) testserver.TestServerOptions {
	options := testserver.TestServerOptions{Embedder: wanted.Embedder, MeaningVectorExactWindows: wanted.MeaningVectorExactWindows}
	if wanted.MeaningVectorArms {
		options.MeaningVectorArms = core.MeaningVectorArmsOn
	}
	return options
}
