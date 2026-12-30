package main

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// endFirstCount gives the database what a server's search upkeep leaves once its first count ended.
func endFirstCount(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `update search_upkeep_state set marking = true,
		activated_at = coalesce(activated_at, now()), ages_filled_at = coalesce(ages_filled_at, now()) where id`); err != nil {
		t.Fatal(err)
	}
}

// heldEmbeddingQueue gives the server's embedding queue what a started server has before it embeds:
// the search upkeep's first count ended, and the queue's hold.
func heldEmbeddingQueue(t *testing.T, database *store.Store, embedder embed.Embedder) embedqueue.Deps {
	t.Helper()
	endFirstCount(t, database)
	deps := embedqueue.Deps{Store: database, Embedder: embedder, Holder: uuid.New()}
	hold, err := duty.TryHold(t.Context(), storetest.RawLeases(t, database.Pool), embedqueue.HoldName, deps.Holder,
		duty.HoldOptions{TTL: 15 * time.Second, Renew: 5 * time.Second, Margin: 2 * time.Second})
	if err != nil || hold == nil {
		t.Fatalf("take the embedding queue's hold: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := hold.Release(ctx); err != nil {
			t.Errorf("release the embedding queue's hold: %v", err)
		}
	})
	return deps
}
