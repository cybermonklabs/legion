// Package embedqueuetest holds what the tests of embedded text share: the search upkeep's pass over
// the committed texts, and the hold under which a test embeds what waits.
package embedqueuetest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ApplySearchUpkeep runs the search upkeep until it serves the queue and has applied every mark of
// its own sources, so each committed text that has no current vector waits in embedding_queue.
func ApplySearchUpkeep(t *testing.T, database *store.Store) {
	t.Helper()
	leases := storetest.RawLeases(t, database.Pool)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		upkeep.Run(ctx, upkeep.Config{Leases: leases})
	}()
	defer func() { cancel(); testwait.Receive(t, "the search upkeep worker to stop", done) }()
	testwait.Eventually(t, "committed texts to reach the embedding queue", func() bool {
		var ready bool
		if err := database.Pool.QueryRow(ctx, `select activated_at is not null
			and not exists (select from search_upkeep_marks where source=any($1)) from search_upkeep_state where id`,
			upkeep.OwnSources).Scan(&ready); err != nil {
			t.Fatal(err)
		}
		return ready
	})
}

// HeldSearchQueue takes the embedding queue's hold for deps and answers deps with its holder, which
// embedqueue.ProcessBatch runs with under the hold, and the function that gives the hold back, which
// also runs at the test's end.
func HeldSearchQueue(t *testing.T, deps embedqueue.Deps) (embedqueue.Deps, func()) {
	t.Helper()
	deps.Holder = uuid.New()
	hold, err := duty.TryHold(t.Context(), storetest.RawLeases(t, deps.Store.Pool), embedqueue.HoldName,
		deps.Holder, duty.HoldOptions{TTL: 15 * time.Second, Renew: 5 * time.Second, Margin: 2 * time.Second})
	if err != nil || hold == nil {
		t.Fatalf("take the test queue hold: %v", err)
	}
	release := sync.OnceFunc(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := hold.Release(ctx); err != nil {
			t.Errorf("release the test queue hold: %v", err)
		}
	})
	testcleanup.Add(t, release)
	return deps, release
}
