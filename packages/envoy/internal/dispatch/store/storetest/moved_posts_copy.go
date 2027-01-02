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
	if _, err := database.FileMovedPosts(ctx); err != nil {
		t.Fatalf("copy the moved posts: %v", err)
	}
	if err := store.MarkMovedPostsCopyDone(ctx, database.Pool); err != nil {
		t.Fatalf("copy the moved posts: %v", err)
	}
}
