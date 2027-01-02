package storetest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CopyMovedPosts runs release 1's copy of the moved posts on database to its end
// (store.CopyMovedPosts), gives the messages' rows of search_items to their comments
// (store.FileMovedPosts) and marks it done (store.MarkMovedPostsCopyDone), as the release pass
// moved-posts-copy does after the migrations, failing t on an error. It drains none of the block
// texts the copy queued, which the pass drains before it marks the copy done: they stay queued
// (docs.DrainCopiedBlockTexts). A test that writes the base's rows and then migrates calls it where
// it reads what the copy carried.
//
// Then it gives each attempt its place in the queue (store.CopyAttemptSends), also where the copy was done before, as the release
// pass attempt-sends-copy does next: the relay reads the attempts alone, so without it a base's post that waits would never go out.
func CopyMovedPosts(t testing.TB, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	done, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{})
	if err != nil {
		t.Fatalf("copy the moved posts: %v", err)
	}
	if !done {
		if _, err := database.FileMovedPosts(ctx); err != nil {
			t.Fatalf("copy the moved posts: %v", err)
		}
		if err := store.MarkMovedPostsCopyDone(ctx, database.Pool); err != nil {
			t.Fatalf("copy the moved posts: %v", err)
		}
	}
	if _, err := store.CopyAttemptSends(ctx, database.Pool); err != nil {
		t.Fatalf("copy the places in the queue: %v", err)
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
