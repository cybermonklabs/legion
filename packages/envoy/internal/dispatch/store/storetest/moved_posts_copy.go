package storetest

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const questionNodesSQL = `
	select by_hand.write('ask', a.id::text, a.created_at, a.author,
		('ask', a.id::text, owned.project, owned.members)::by_hand.node || author.nodes,
		by_hand.documents_of(a.anchor, a.artifact_id, a.block_artifact_id) || author.facts, author.links)
	from asks a
	cross join lateral by_hand.owner_of(a.issue_key, a.artifact_id, a.block_artifact_id) owned
	cross join lateral by_hand.author_of(a.author) author
	where a.node_kind is null`

func giveOpenQuestionsNodes(ctx context.Context, tx pgx.Tx) error {
	takeBack, err := facts.LendHandWrittenRows(ctx, tx)
	if err != nil {
		return err
	}
	for _, statement := range []string{questionNodesSQL, `update asks set node_kind = 'ask', node_address = id::text where node_kind is null`} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return takeBack(ctx)
}

// MigrateOverMessages applies every embedded migration to a database that holds messages without a comment.
// Migration 20270101000000 refuses such a database: the release before it copies the messages and gives each
// comment its node. A test of that copy runs it after the migrations. So the record of the copy says that it
// is done while they run, and afterwards a comment can stand without its node. An open question gets its node
// before them, as the server's fill of older questions gives it.
func MigrateOverMessages(t testing.TB, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	var done bool
	if err := MigrateThrough(ctx, database, MigrationBefore(t, 20270101000000)); err != nil {
		t.Fatalf("apply the migrations up to the guards of a comment: %v", err)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error { return giveOpenQuestionsNodes(ctx, tx) }); err != nil {
		t.Fatalf("give the older questions their nodes: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `select done from moved_posts_copy`).Scan(&done); err != nil {
		t.Fatalf("read whether the copy is done: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update moved_posts_copy set done = true`); err != nil {
		t.Fatalf("record the copy as done: %v", err)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply the migrations over the messages: %v", err)
	}
	facts.LetRowsDiffer(t, database.Pool)
	if _, err := database.Pool.Exec(ctx, `update moved_posts_copy set done = $1`, done); err != nil {
		t.Fatalf("record the copy as it was: %v", err)
	}
}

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

// BeforeTheBridge lets t write to database, which has every migration, as the build before release 1
// wrote before that release's migrations: until carry, the message bridge (20261230200104) writes no
// comments row for a message. carry puts the bridge back and runs CopyMovedPosts over what t wrote.
//
// No migration after the bridge changes a message that is stored already, so these rows stand as if
// t had written them on the base and migrated it (OpenThrough, MovedPostsBaseMigration). That way
// runs each later migration in t and takes longer with every new one. It is for a test of the copy
// or of the migrations themselves. Only messages and what hangs on them stand so: an ask that t
// writes gets its node and person rows from today's triggers, and a migrated one lacks them. A comment that
// the copy makes can stand without its node (facts.LetRowsDiffer).
func BeforeTheBridge(t testing.TB, database *store.Store) (carry func()) {
	t.Helper()
	bridge := func(state string) {
		t.Helper()
		for _, trigger := range bridgeTriggers {
			changeState(t, database, fmt.Sprintf("alter table %s %s trigger %s", trigger.table, state, trigger.name))
		}
	}
	facts.LetRowsDiffer(t, database.Pool)
	bridge("disable")
	return func() {
		t.Helper()
		bridge("enable")
		changeState(t, database, `update moved_posts_copy set step = '', cursor = null, done = false`)
		CopyMovedPosts(t, database)
	}
}
