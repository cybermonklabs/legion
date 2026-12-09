package api

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A binary document walk keeps no place in its pool for a window whose artifact is gone or is no
// document (searchMeaningWindowDocumentVisible). The corpus holds the windows of three real
// documents and, nearer the query than any of them, more windows than the walk's pool
// (store.MeaningGraphPool) of owners no artifact is: a document's removal deletes its artifact and
// leaves its windows (artifact_removal.go), and refs.VisibleKind answers visible for a node the
// store holds no row of. A search of every project over the binary graphs still answers the three
// documents. The control is the walk with the visibility test alone below its limit: the pool is
// all orphans, the join above it drops every one, and the search answers none of the documents.
func TestABinaryDocumentWalkKeepsNoPlaceForAWindowOfNoDocument(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{"wibbleflorp": queryVector()}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "ORPHAN", "Orphaned windows", "Body text.")
	var documents []string
	for _, name := range []string{"one.md", "two.md", "three.md"} {
		documents = append(documents, uploadSearchDocument(t, handler, issue.Key, name, "A short note.\n").ID)
	}
	// Each vector is drawn per row around the query's axis (dimension 0): the orphans' at 20 to
	// unit noise, a cosine of about 0.87, and the real windows' at 8, about 0.58, so every orphan
	// is nearer and each row's bits are its own.
	if _, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
		select 'document_block', owner || '#w' || n, 'a window', md5(owner || n), md5(owner || n), $1, v.vector, now(), array['b1'], 'ORPHAN'
		  from (select gen_random_uuid()::text as owner, 20.0 as axis, 1 as n from generate_series(1, $2)
		        union all select d, 8.0, n from unnest($3::text[]) d, generate_series(1, 5) n) w
		 cross join lateral (select array_agg(case when g = 1 then w.axis else random() - 0.5 end + 0 * w.n)::vector(1536) as vector
		                       from generate_series(1, 1536) g) v
	`, embedder.Identity(), store.MeaningGraphPool+100, documents); err != nil {
		t.Fatalf("write the windows: %v", err)
	}
	if walk := meaningWalkOf(t, database); walk != meaningWalkBinary {
		t.Fatal("the test database holds no binary graphs, so the search would not walk them")
	}
	response := searchResponse(t, handler, "q=wibbleflorp")
	found := map[string]bool{}
	for _, result := range response.Results {
		if result.Kind == "document" {
			found[result.ID] = true
		}
	}
	for _, id := range documents {
		if !found[id] {
			t.Errorf("the search answered %+v; want each of the three documents, %s among them", response.Results, id)
		}
	}
}
