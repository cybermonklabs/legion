//go:build testhooks

package delivery

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A move takes the link-read keys of its two repositories in one statement, in the order of the
// keys, as the walk of stored pull requests takes its pairs (lockStoredPullRequestHeads), so the
// two never wait on each other in a cycle: while another transaction holds the lower key, the move
// waits for it holding neither, and while another holds the higher key, the move waits for it
// holding the lower one, which it took first.
func TestAMoveTakesTheLinkReadKeysOfBothRepositoriesInTheirOrder(t *testing.T) {
	t.Parallel()
	const number = 91
	for _, holdsLower := range []bool{true, false} {
		name := "the higher key held"
		if holdsLower {
			name = "the lower key held"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			var forkFirst bool
			if err := pool.QueryRow(ctx, `select hashtextextended('pull-request-link-read:' || lower($1) || '#' || $3::bigint::text, 0)
				< hashtextextended('pull-request-link-read:' || lower($2) || '#' || $3::bigint::text, 0)`, forkRepo, parentRepo, number).Scan(&forkFirst); err != nil {
				t.Fatal(err)
			}
			lower, higher := parentRepo, forkRepo
			if forkFirst {
				lower, higher = forkRepo, parentRepo
			}
			held, other := higher, lower
			if holdsLower {
				held, other = lower, higher
			}
			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if _, err := advisorystore.LockPullRequestLinkReads(held, []int64{int64(number)}).Exec(ctx, holder); err != nil {
				t.Fatalf("hold the link-read key of %s#%d: %v", held, number, err)
			}
			reconcile := NewReconcile(pool, nil, events.NewBroker(), NewAttributor())
			done := make(chan error, 1)
			go func() {
				_, err := reconcile.moveParentRow(ctx, parentRowCandidate{repo: higher, number: number, urlRepo: lower})
				done <- err
			}()
			testwait.Eventually(t, "the move to wait for the held key", func() bool { return advisoryWaiter(t, ctx, pool) })
			free, err := advisorystore.TryPullRequestLinkReadShared(other, number).Try(ctx, holder)
			if err != nil {
				t.Fatal(err)
			}
			if holdsLower && !free {
				t.Errorf("the move holds the link-read key of %s#%d while it waits for %s#%d's", higher, number, lower, number)
			}
			if !holdsLower && free {
				t.Errorf("the move waits for the link-read key of %s#%d without the lower key of %s#%d, want it taken first", higher, number, lower, number)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatalf("move (%s, %d): %v", higher, number, err)
			}
		})
	}
}
