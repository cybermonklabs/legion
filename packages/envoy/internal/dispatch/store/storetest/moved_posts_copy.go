package storetest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CopyMovedPosts runs release 1's copy of the moved posts on database to its end
// (store.CopyMovedPosts), deletes the messages' rows of search_items
// (store.DeleteMessageSearchItems) and marks it done (store.MarkMovedPostsCopyDone), as the release
// pass moved-posts-copy does after the migrations, failing t on an error. It drains neither the block
// texts nor the search items that the copy queued, which the pass drains before the delete
// (docs.DrainCopiedBlockTexts, store.DrainSearchItemsQueue): they stay queued. A test that writes the
// base's rows and then migrates calls it where it reads what the copy carried.
func CopyMovedPosts(t testing.TB, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	done, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{})
	if err != nil {
		t.Fatalf("copy the moved posts: %v", err)
	}
	if done {
		return
	}
	if _, err := database.DeleteMessageSearchItems(ctx); err != nil {
		t.Fatalf("copy the moved posts: %v", err)
	}
	if err := store.MarkMovedPostsCopyDone(ctx, database.Pool); err != nil {
		t.Fatalf("copy the moved posts: %v", err)
	}
}

// CopyMovedPostsBatches runs the copy on database inside step: n of its batches, each of at most
// rows source rows (each step's own size where rows is zero), or to the step's end where it has
// fewer or n is zero; earlier steps run to their end first. A test writes between two committed
// batches.
func CopyMovedPostsBatches(t testing.TB, database *store.Store, step store.MovedPostsCopyStep, n, rows int) {
	t.Helper()
	if _, err := store.CopyMovedPosts(context.Background(), database.Pool, store.MovedPostsCopy{
		BatchRows: rows,
		StopAt:    store.MovedPostsCopyStop{Step: step, Batches: n},
	}); err != nil {
		t.Fatalf("copy the moved posts through %d batches of %s: %v", n, step, err)
	}
}
