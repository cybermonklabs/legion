package storetest

import (
	"context"
	"fmt"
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

var bridgeTriggers = []struct{ table, name string }{
	{"messages", "write_comment_of_message"},
	{"post_body_history", "write_comment_history_of_message"},
	{"item_person_mentions", "write_comment_person_of_message"},
	{"message_deliveries", "write_comment_attempt_of_message"},
	{"user_agent_thread_dismissed", "write_comment_dismissal_of_message"},
	{"message_send_request_keys", "write_comment_send_key_of_message"},
	{"going_request_posts", "write_comment_source_of_message"},
	{"ask_rewrites", "name_question_comment_of_message"},
}

// BeforeTheCopy lets t write to database, which has every migration, as the build before release 1
// wrote before that release's migrations: until owe, the message bridge (20261230200104) writes no
// comments row for a message. owe puts the bridge back and leaves the whole copy of the moved posts
// (CopyMovedPosts) owed, as the migrations leave it on a database that holds messages.
//
// No migration after the bridge changes a message that is stored already, so these rows stand as if
// t had written them on the base and migrated it (OpenThrough, MovedPostsBaseMigration). That way
// runs each later migration in t and takes longer with every new one. It is for a test of the
// migrations themselves. Only messages and what hangs on them stand so: an ask that t writes gets
// its node and person rows from today's triggers, and a migrated one lacks them.
func BeforeTheCopy(t testing.TB, database *store.Store) (owe func()) {
	t.Helper()
	bridge := func(state string) {
		t.Helper()
		for _, trigger := range bridgeTriggers {
			changeState(t, database, fmt.Sprintf("alter table %s %s trigger %s", trigger.table, state, trigger.name))
		}
	}
	bridge("disable")
	return func() {
		t.Helper()
		bridge("enable")
		changeState(t, database, `update moved_posts_copy set step = '', cursor = null, done = false`)
	}
}

// BeforeTheBridge is BeforeTheCopy for a test that reads the comments: carry runs CopyMovedPosts too.
func BeforeTheBridge(t testing.TB, database *store.Store) (carry func()) {
	t.Helper()
	owe := BeforeTheCopy(t, database)
	return func() {
		t.Helper()
		owe()
		CopyMovedPosts(t, database)
	}
}
