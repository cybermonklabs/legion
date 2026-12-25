package api

import (
	"context"
	"testing"
)

// TestAMeaningArmFindsAnIssueWhoseVectorIsOnlyInEmbeddingsUntilTheFillIsDone holds the issue
// arm to the vectors the meaning vector fill has not copied yet. A vector written before
// meaning_vectors stood reaches that table only through the background fill, so until the fill's
// record reads done an arm that read meaning_vectors alone would miss it: the fixture's fill
// record reads not done from before the server's first read of it, the issue is embedded, and its
// copy is removed from meaning_vectors as a fill that has not reached it leaves it. A search of
// every project and one of the issue's project must still answer the issue by its meaning alone.
// Its control is an arm that reads meaning_vectors whatever the fill's record says: it misses the
// issue.
func TestAMeaningArmFindsAnIssueWhoseVectorIsOnlyInEmbeddingsUntilTheFillIsDone(t *testing.T) {
	t.Parallel()
	const query, title, spec = "pembrowdle", "A vector the fill has not copied", "Body text."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		query:                           queryVector(),
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	// A server keeps a done read of the record for its life, as nothing sets a finished fill back,
	// and the issue's create runs the related-item check, which reads it; so the record reads not
	// done before that create, as a deployment's whose fill has not finished does.
	seedExec(t, database, "the meaning vector fill's record not done",
		`update meaning_vectors_fill set done = false, paused = false, backup_ref = 'test'`)
	issue := createInteractionIssue(t, handler, "FILL", title, spec)
	processAllPending(t, database, embedder)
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
	seedExec(t, database, "the issue's copy a fill that has not reached it leaves out",
		`delete from meaning_vectors where kind = 'issue' and id = $1`, issue.Key)

	requireNoKeywordHit(t, handler, "q="+query)
	for _, search := range []string{"q=" + query, "q=" + query + "&project=FILL"} {
		response := searchResponse(t, handler, search)
		if response.Degraded != "" {
			t.Fatalf("GET /api/v1/search?%s: Degraded = %q, want empty", search, response.Degraded)
		}
		found := false
		for _, result := range response.Results {
			found = found || result.Kind == "issue" && result.ID == issue.Key
		}
		if !found {
			t.Errorf("GET /api/v1/search?%s answers %+v; want %s, whose vector is in embeddings alone while the fill is not done",
				search, response.Results, issue.Key)
		}
	}
}
