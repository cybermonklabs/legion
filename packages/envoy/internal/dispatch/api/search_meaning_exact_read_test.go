package api

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// readMeaningArmsExactly drops embeddings_cosine, the HNSW index of embeddings.embedding, from the
// test's own database (storetest.Open clones one for each test), so every meaning arm takes its
// candidates by an exact sort of the rows its filters keep, nearest first. A window arm reads its
// candidates through that index or through such a sort, as the planner prices the two for the
// table it finds, and the index does not promise to reach every row (searchMeaningScan's comment,
// INFRA-988): an element of its graph that no edge leads into is never walked to, at any
// hnsw.ef_search. A test whose claim is how many candidates an arm takes, and what it keeps of
// them, reads that claim on every row only where no walk of the index stands between the rows and
// the arm. The statements search runs name no index, so they run unchanged.
func readMeaningArmsExactly(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `drop index embeddings_cosine`); err != nil {
		t.Fatalf("drop embeddings_cosine from the test's database: %v", err)
	}
}
