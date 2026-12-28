package api

// SCRATCH PLANT for INFRA-9347; never committed to the delivery branch.

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// scratchDropOwnerIndex is the dropped-index plant: no own window has an index on its owner key.
func scratchDropOwnerIndex(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), "drop index embeddings_window_owner"); err != nil {
		t.Fatalf("SCRATCH PLANT drop embeddings_window_owner: %v", err)
	}
	t.Log("SCRATCH PLANT dropped embeddings_window_owner")
}
