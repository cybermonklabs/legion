package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

// meaningResidencyCopies is one more than the copies of a kind a project's partition holds before
// the residency rule leaves a project with no walkable graph out of a document or comment arm
// (store/meaning_vectors_residency.go).
const meaningResidencyCopies = 10001

// TestAnArmReadsAProjectOfManyCopiesWithNoWalkableGraphExactly holds the issue, ask and message
// arms to reading exactly a project whose partition may not be walked, however many copies of a
// kind it holds: the meaning vector fill is done, BIG's partition is attached with no graph built,
// and it holds meaningResidencyCopies copies of message windows, the windows of one long message.
// A search of every project and one of BIG answer that message by its meaning alone and are not
// marked degraded. Its control is an arm that leaves such a project out, as the document and
// comment arms do: it misses the message.
func TestAnArmReadsAProjectOfManyCopiesWithNoWalkableGraphExactly(t *testing.T) {
	t.Parallel()
	const query = "brontalwick"
	embedder := &fakeEmbedder{vectors: map[string][]float32{query: queryVector()}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "BIG", "A thread of one long message", "Body text.")
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "A long message."}, "alice")
	processAllPending(t, database, embedder)
	seedExec(t, database, "the long message's windows", `insert into embeddings
		  (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		select 'message_block', 'message/' || $1 || '#w' || n, 'A long message, window ' || n,
		       md5('w' || n), md5('w' || n), $2, $3::vector, now(),
		       (select covers from embeddings where kind = 'message_block' and id like 'message/' || $1 || '#%' limit 1)
		  from generate_series(1, $4) n`, message.ID, embedder.Identity(), embed.Literal(angledVector(0.9, 3)), meaningResidencyCopies)
	if err := database.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatalf("make the projects' meaning_vectors partitions: %v", err)
	}
	seedExec(t, database, "the meaning vector fill done", `update meaning_vectors_fill set done = true, paused = false, backup_ref = 'test'`)
	var copies int
	var graph bool
	if err := database.Pool.QueryRow(t.Context(), `select
		(select count(*) from meaning_vectors where project_key = 'BIG' and kind = 'message_block'),
		to_regclass('public.' || public.meaning_vectors_partition_name('BIG') || '_hnsw') is not null`).Scan(&copies, &graph); err != nil {
		t.Fatalf("read BIG's copies and graph: %v", err)
	}
	if copies < meaningResidencyCopies || graph {
		t.Fatalf("BIG's partition holds %d message copies and a graph %t; want at least %d and none", copies, graph, meaningResidencyCopies)
	}

	requireNoKeywordHit(t, handler, "q="+query)
	for _, search := range []string{"q=" + query, "q=" + query + "&project=BIG"} {
		response := searchResponse(t, handler, search)
		if response.Degraded != "" {
			t.Errorf("GET /api/v1/search?%s: Degraded = %q, want empty: a project read exactly is no degraded answer", search, response.Degraded)
		}
		found := false
		for _, result := range response.Results {
			found = found || result.Kind == "message" && result.ID == message.ID
		}
		if !found {
			t.Errorf("GET /api/v1/search?%s answers %+v; want the message of BIG, whose partition holds %d copies and no graph",
				search, response.Results, copies)
		}
	}
}
