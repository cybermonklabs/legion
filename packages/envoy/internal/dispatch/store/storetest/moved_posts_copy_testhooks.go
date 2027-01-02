//go:build testhooks

package storetest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CopyMovedPostsBatches runs the copy on database inside step: n of its batches, each of at most
// rows source rows (each step's own size where rows is zero), or to the step's end where it has
// fewer or n is zero; earlier steps run to their end first. A test writes between two committed
// batches.
func CopyMovedPostsBatches(t testing.TB, database *store.Store, step store.MovedPostsCopyStep, n, rows int) {
	t.Helper()
	if _, err := store.CopyMovedPosts(context.Background(), database.Pool, store.MovedPostsCopy{
		BatchRows: rows,
		Hooks: store.MovedPostsCopyHooks{
			StopAt: store.MovedPostsCopyStop{Step: step, Batches: n},
		},
	}); err != nil {
		t.Fatalf("copy the moved posts through %d batches of %s: %v", n, step, err)
	}
}
