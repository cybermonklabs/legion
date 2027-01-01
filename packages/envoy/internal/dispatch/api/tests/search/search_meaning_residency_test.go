//go:build testhooks

package search_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// TestAnArmReadsAProjectOfManyCopiesWithNoWalkableGraphExactly holds the issue, ask and message
// arms to reading exactly a project whose partition may not be walked, however many copies of a
// kind it holds: the meaning vector fill is done, BIG's partition is attached with no graph built,
// and it holds more copies of message windows, the windows of one long message, than the server's
// bound of an exact read, so its message slice's reach is store.MeaningReachMissing. A search of
// every project and one of BIG run the arms over meaning_vectors, answer that message by its meaning
// alone and are not marked degraded. Its control is an arm that leaves such a project out, as the
// document and comment arms do: it misses the message.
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
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Embedder: embedder, MeaningVectorArms: true,
		MeaningVectorExactWindows: int64(searchkit.MeaningGraphKindForTest("message").OneProjectDepth),
	})
	issue := apitest.CreateInteractionIssue(t, handler, "BIG", "A thread of one long message", "Body text.")
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "A long message."}, "alice")
	apitest.ProcessAllPending(t, database, embedder)
	graph := searchkit.ServerMeaningGraphKindOfForTest(served.Server, searchkit.MeaningVectorMessageArmForTest)
	apitest.SeedExec(t, database, "drop the graph of embeddings that no arm over meaning_vectors reads", `drop index public.embeddings_cosine_message_block`)
	setTableTriggers(t, t.Context(), database, "embeddings", "disable", "meaning_vectors_insert")
	apitest.SeedExec(t, database, "the long message's windows", `insert into embeddings
		  (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		select 'message_block', 'message/' || $1 || '#w' || n, 'A long message, window ' || n,
		       md5('w' || n), md5('w' || n), $2, $3::vector, now(),
		       (select covers from embeddings where kind = 'message_block' and id like 'message/' || $1 || '#%' limit 1)
		  from generate_series(1, $4) n`, message.ID, embedder.Identity(), embed.Literal(apitest.AngledVector(0.9, 3)), graph.ExactBound+100)
	setTableTriggers(t, t.Context(), database, "embeddings", "enable", "meaning_vectors_insert")
	apitest.SeedExec(t, database, "the copies of the long message's windows", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select 'BIG', kind, id, $1, 'user', model, embedding::halfvec(1536) from embeddings where kind = 'message_block' and id like 'message/' || $1 || '#w%'`, message.ID)
	if err := database.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatalf("make the projects' meaning_vectors partitions: %v", err)
	}
	apitest.SeedExec(t, database, "count the windows in the statistics of embeddings", `analyze embeddings`)
	apitest.SeedExec(t, database, "count BIG's copies in its partition's statistics", `analyze `+meaningVectorPartitionOf(t, database, "BIG"))
	apitest.SeedExec(t, database, "the meaning vector fill done", `update meaning_vectors_fill set done = true, paused = false, backup_ref = 'test'`)
	reach, err := store.ReadMeaningReach(t.Context(), database.Pool, []string{"BIG"}, []store.MeaningGraphKind{graph})
	if err != nil {
		t.Fatalf("read how the message arm reaches BIG: %v", err)
	}
	slice := reach[graph.Key]["BIG"]
	if slice.State != store.MeaningReachMissing {
		t.Fatalf("the message arm reaches BIG as %+v; want more than the %d copies of an exact read and no graph", slice, graph.ExactBound)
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
			return result.Kind == "message" && result.ID == message.ID
		}) {
			t.Errorf("GET /api/v1/search?%s answers %+v; want the message of BIG, whose partition holds %d copies and no graph",
				search, response.Results, slice.Copies)
		}
	}
}
