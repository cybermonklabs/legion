//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type movedWindowsProcess struct {
	database  *store.Store
	service   *Service
	embedding embedqueue.Deps
}

func newMovedWindowsProcess(t *testing.T, database *store.Store) movedWindowsProcess {
	t.Helper()
	return movedWindowsProcess{database, blockIndexProcess(t, database, ""), embedqueue.DevDepsForTest(database)}
}

func (p movedWindowsProcess) settle(t *testing.T) {
	t.Helper()
	for range 30 {
		embedded := 0
		for {
			batch := embedPendingBatch(t, p.embedding)
			if batch == 0 {
				break
			}
			embedded += batch
		}
		moved := reconcileMovedPosts(t, p.service).WindowsOwed
		index := reconcileBlockIndex(t, p.service, "")
		if embedded == 0 && moved == 0 && index.Windows == 0 && index.ItemBlocks == 0 && index.Items == 0 {
			return
		}
	}
	t.Fatal("30 rounds of the ticks and the queue left work")
}

func (p movedWindowsProcess) requireWindows(t *testing.T, what, kind, id, word string, suffixes ...string) {
	t.Helper()
	windows := postWindowsOf(t, p.database.Pool, kind, id)
	var held []string
	for _, window := range windows {
		held = append(held, window.Suffix)
		if !window.Embedded {
			t.Errorf("%s: %s window %s holds no vector of its text", what, kind, window.Suffix)
		}
	}
	if strings.Join(held, " ") != strings.Join(suffixes, " ") {
		t.Errorf("%s: the %s side holds the windows %v, want %v", what, kind, held, suffixes)
	} else if last := windows[len(windows)-1]; !strings.Contains(last.Text, word) {
		t.Errorf("%s: the last %s window reads %q, want it to hold %q", what, kind, last.Text, word)
	}
}

func (p movedWindowsProcess) owesWindows(t *testing.T, kind, id string) bool {
	t.Helper()
	var owed bool
	if err := p.database.Pool.QueryRow(context.Background(),
		`select windows_owed_at is not null from `+kind+`_block_state where `+kind+`_id = $1`, id).Scan(&owed); err != nil {
		t.Fatalf("read whether %s %s owes windows: %v", kind, id, err)
	}
	return owed
}

// If this test fails because it is brittle, delete it.
//
// TestAMovedPostIsWindowedAsAnyCommentIs holds that each side of a moved post has windows of its
// own. A post the base indexed, windowed and embedded gives its comment no window and no mark, also
// where a tick runs between two steps of the copy; the ticks and the queue then window and embed
// the comment under the message's block ids. An edit by the base, which windows its own side at
// once, leaves the comment owed and its windows renewed; an edit by this release renews the
// comment's and leaves the message's; and a reply this release writes in the moved thread owes its
// own.
//
// Production changes that fail it: the moved posts' tick marking no post; the bridge carrying the
// base's settle of its own windows, which leaves the comment's old ones standing; the copy marking a
// post it made, which a tick then windows before any text written now.
func TestAMovedPostIsWindowedAsAnyCommentIs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMovedPostsBase(t)
	moved := movedID(71)
	writeIndexedBaseMessage(t, database, moved, twoSections)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply this release's migrations: %v", err)
	}
	process := newMovedWindowsProcess(t, database)
	storetest.CopyMovedPostsBatches(t, database, store.MovedPostsCopyComments, 1, 0)
	if tick := reconcileBlockIndex(t, process.service, ""); tick.Windows != 0 || tick.ItemBlocks != 0 {
		t.Errorf("a tick between the copy's steps windowed %d owners and indexed %d, want none", tick.Windows, tick.ItemBlocks)
	}
	storetest.CopyMovedPosts(t, database)
	if windows := postWindowsOf(t, database.Pool, "comment", moved); len(windows) != 0 || process.owesWindows(t, "comment", moved) {
		t.Errorf("the copy left the comment the windows %v, owed %t, want none and no mark", windows, process.owesWindows(t, "comment", moved))
	}

	process.settle(t)
	process.requireWindows(t, "after the copy", "comment", moved, "second section", "b1", "b3")
	process.requireWindows(t, "after the copy", "message", moved, "second section", "b1", "b3")

	writeBaseEdit(t, database, moved, twoSections+"\n\n# Three\n\nThe base adds a third section.")
	indexBaseMessage(t, database, moved, true)
	if !process.owesWindows(t, "comment", moved) {
		t.Error("the base's edit, whose own windows it wrote, leaves the comment owed no window")
	}
	process.settle(t)
	process.requireWindows(t, "after the base's edit", "comment", moved, "third section", "b1", "b3", "b5")

	movedExec(t, database.Pool, `update comments set body = $2, edited_at = now() where id = $1`, moved, "# One\n\nThis release rewrites it.")
	process.settle(t)
	process.requireWindows(t, "after this release's edit", "comment", moved, "rewrites", "b1")
	if process.owesWindows(t, "message", moved) {
		t.Error("this release's edit leaves the message owed its windows, want the message as the base wrote it")
	}

	var reply string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body, reply_to) values ($1, '{"kind":"user","id":"bob"}', 'A reply.', $2)
		returning id::text`, movedIssue, moved).Scan(&reply); err != nil {
		t.Fatalf("write a reply in the moved thread: %v", err)
	}
	if !process.owesWindows(t, "comment", reply) {
		t.Error("a reply in the moved thread owes no window")
	}
}

// If this test fails because it is brittle, delete it.
//
// TestNewTextGoesBeforeTheOldPostsWindows holds the pace of the old posts and what a text written
// now waits for. Over 300 copied posts of two windows each, with an edit 24 seconds old in the queue
// and no embedding made, the first tick marks 160 posts and writes their windows, the second 96 and
// the third none, and each asks for the next tick 2 seconds later. A comment and an issue written
// then have their vectors once the queue has made six batches of 96 texts. The ticks and the queue
// then window every old post, the cursor ends at null, and the tick asks for no quick look again.
//
// It runs on the schema of this release and on the one after the older queue's columns are dropped
// (kepttriggers.DropSQL).
//
// Production change that fails it: a tick that waits for an empty queue, marks one group alone,
// leaves the windows to the block-index tick or asks for the next look half a minute later while
// posts are left; old posts marked however many texts wait; a cursor that stays at the last post; or
// asking a dropped column whether text waits.
func TestNewTextGoesBeforeTheOldPostsWindows(t *testing.T) {
	t.Parallel()
	for _, schema := range []struct {
		name  string
		after func(*testing.T, *store.Store)
	}{
		{"with the older queue's columns", func(*testing.T, *store.Store) {}},
		{"without the older queue's columns", func(t *testing.T, database *store.Store) {
			movedExec(t, database.Pool, kepttriggers.DropSQL)
		}},
	} {
		t.Run(schema.name, func(t *testing.T) {
			t.Parallel()
			newTextGoesBeforeTheOldPostsWindows(t, schema.after)
		})
	}
}

func newTextGoesBeforeTheOldPostsWindows(t *testing.T, reshape func(*testing.T, *store.Store)) {
	t.Helper()
	ctx := context.Background()
	database := openMovedPostsBase(t)
	process := newMovedWindowsProcess(t, database)
	const old = 300
	for n := range old {
		writeBaseMessage(t, database, movedID(n+1), twoSections)
		indexBaseMessage(t, database, movedID(n+1), false)
	}
	movedExec(t, database.Pool, `update messages set created_at = now() - interval '1 day'`)
	migrateMovedPosts(t, database)
	queueCommittedTexts(t, database)
	reshape(t, database)
	if tag, err := database.Pool.Exec(ctx, `update embedding_queue set pending_since = now() - interval '24 seconds'`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age the edit in the queue: %d texts wait (%v), want one", tag.RowsAffected(), err)
	}
	for look, want := range []MovedPostsTick{{160, blockIndexStep}, {96, blockIndexStep}, {0, blockIndexStep}} {
		if tick := reconcileMovedPosts(t, process.service); tick != want {
			t.Errorf("with an edit in the queue and no embedding made, tick %d marked %d old posts and asks for the next after %s, want %d and %s",
				look+1, tick.WindowsOwed, tick.Wait, want.WindowsOwed, want.Wait)
		}
	}

	var comment string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"bob"}', 'A new comment.') returning id::text`,
		movedIssue).Scan(&comment); err != nil {
		t.Fatalf("write a new comment: %v", err)
	}
	movedExec(t, database.Pool, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('MOVED-2', 'MOVED', 2, 'A new issue', '{"kind":"user","id":"bob"}', 'U0002')`)
	reconcileBlockIndex(t, process.service, "")
	for range 6 {
		embedPendingBatch(t, process.embedding)
	}
	process.requireWindows(t, "one block-index tick and six batches after the write", "comment", comment, "A new comment.", "b1")
	var embedded bool
	if err := database.Pool.QueryRow(ctx, `select embedding is not null from embeddings where kind = 'issue' and id = 'MOVED-2'`).Scan(&embedded); err != nil {
		t.Fatalf("read the new issue's embedding: %v", err)
	}
	if !embedded {
		t.Error("six batches leave the new issue without a vector, behind the old posts")
	}

	process.settle(t)
	var windowed int
	var reached bool
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from embeddings e join comments c on e.id = 'comment/' || c.id || '#b1'
		        where e.kind = 'comment_block' and c.moved and e.embedding is not null),
		       (select windows_cursor is null from moved_posts_copy)`).Scan(&windowed, &reached); err != nil {
		t.Fatalf("count the old posts' windows: %v", err)
	}
	if windowed != old || !reached {
		t.Errorf("the ticks windowed %d of %d old posts and ended %t, want every one", windowed, old, reached)
	}
	if tick, want := reconcileMovedPosts(t, process.service), (MovedPostsTick{0, BlockIndexReconcileInterval}); tick != want {
		t.Errorf("once every old post is reached a tick marks %d and asks for the next after %s, want %d and %s",
			tick.WindowsOwed, tick.Wait, want.WindowsOwed, want.Wait)
	}
}

// If this test fails because it is brittle, delete it.
//
// TestOldPostsWaitWhileATextHasWaitedForOverAMinute holds that no old post is marked while a newly
// written text of any kind has waited for its vector for over a minute, also one that a failed call
// put off to a later attempt, and that the next look then comes half a minute later. It holds that
// none of these holds the old posts back: a text that has waited for a minute, one that failed for
// good, and an old post's own text, however long it waits; an edit of an old post is newly written.
// It holds too that no old post is marked while 480 comments wait for their windows.
//
// Production change that fails it: marking whatever waits, asking when a text is tried next
// (next_attempt_at) in place of since when it waits (pending_since), counting a dead text or an old
// post's, leaving a kind out, or not counting the comments that wait for their windows.
func TestOldPostsWaitWhileATextHasWaitedForOverAMinute(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMovedPostsBase(t)
	for _, post := range []string{movedID(1), movedID(2)} {
		writeBaseMessage(t, database, post, "An old post.")
		indexBaseMessage(t, database, post, false)
	}
	movedExec(t, database.Pool, `update messages set created_at = now() - interval '1 day'`)
	migrateMovedPosts(t, database)
	movedExec(t, database.Pool, `update comments set body = 'Edited.', edited_at = now() where id = $1`, movedID(2))
	embedPendingBatch(t, embedqueue.DevDepsForTest(database))
	movedExec(t, database.Pool, `update comment_block_state set windows_owed_at = null`)

	look := func(t *testing.T, want int, wait time.Duration, setUp string, args ...any) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the look: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		movedExec(t, tx, setUp, args...)
		group, err := oweMovedWindowsOf(ctx, tx)
		if err != nil {
			t.Fatalf("mark the old posts: %v", err)
		}
		if len(group.marked) != want || group.wait != wait {
			t.Errorf("the look marked %d old posts and asks for the next after %s, want %d and %s", len(group.marked), group.wait, want, wait)
		}
	}
	const queueText = `
		insert into embedding_queue (kind, id, text_snapshot, content_hash, pending_since, next_attempt_at, dead)
		values ($1, $2, 'A text.', 'a hash', now() - $3::interval, now() + $4::interval, $5)`
	waiting := map[string]string{
		"issue": "MOVED-9", "document_block": movedID(99) + "#b1", "comment_block": "comment/" + movedID(99) + "#b1",
		"message_block": "message/" + movedID(99) + "#b1", "ask_part": "ask/" + movedID(99) + "#question",
	}
	for _, text := range []struct {
		name        string
		waited, due time.Duration
		dead        bool
		marked      int
	}{
		{"has waited for a minute", time.Minute, -time.Minute, false, 2},
		{"has waited for 61 seconds", 61 * time.Second, -61 * time.Second, false, 0},
		{"has waited for 61 seconds and is tried again in a minute", 61 * time.Second, time.Minute, false, 0},
		{"failed for good an hour ago", time.Hour, -time.Hour, true, 2},
	} {
		for kind, id := range waiting {
			t.Run(kind+" "+text.name, func(t *testing.T) {
				look(t, text.marked, BlockIndexReconcileInterval, queueText, kind, id, text.waited, text.due, text.dead)
			})
		}
	}
	t.Run("an old post's text has waited for an hour", func(t *testing.T) {
		look(t, 2, BlockIndexReconcileInterval, queueText, "comment_block", "comment/"+movedID(1)+"#b1", time.Hour, -time.Hour, false)
	})
	t.Run("an old post's new text has waited for 61 seconds", func(t *testing.T) {
		look(t, 0, BlockIndexReconcileInterval, queueText, "comment_block", "comment/"+movedID(2)+"#b1", 61*time.Second, -61*time.Second, false)
	})
	for waits, marked := range map[int]int{479: 2, 480: 0} {
		t.Run(fmt.Sprintf("%d comments wait for their windows", waits), func(t *testing.T) {
			wait := BlockIndexReconcileInterval
			if marked == 0 {
				wait = blockIndexStep
			}
			look(t, marked, wait, `
				insert into comments (issue_key, author, body)
				select 'MOVED-1', '{"kind":"user","id":"bob"}', 'A comment.' from generate_series(1, $1::int)`, waits)
		})
	}
}

// If this test fails because it is brittle, delete it.
//
// TestAPostOfNoIssueGetsNoWindow holds that a comment with no issue and no document has no window,
// and no mark that would give it one, whichever build's pass runs, since both list a
// comment by that mark: a direct message and a broadcast's copy, each written
// by the base before the copy and after it, and a direct post of this release. It holds after the
// ticks and the queue, and after a rebuild, which marks every comment. A post of an issue beside
// them has its window. The window the base made of its own direct message stays.
//
// Production change that fails it: comment_block_state_owner (20261230200031) dropped.
func TestAPostOfNoIssueGetsNoWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMovedPostsBase(t)
	posts := map[string]string{}
	base := func(what string, n int) {
		t.Helper()
		movedExec(t, database.Pool, `insert into messages (id, author, body, target) values ($1, '{"kind":"user","id":"alice"}', 'Hidden.', 'session:s')`, movedID(n))
		movedExec(t, database.Pool, `
			with sent as (insert into broadcasts (author, body, delivery) values ('{"kind":"user","id":"alice"}', 'Hidden.', 'steer') returning id)
			insert into messages (id, author, body, target, broadcast_id, broadcast_position)
			select $1, '{"kind":"user","id":"alice"}', 'Hidden.', 'session:s', id, 0 from sent`, movedID(n+1))
		posts[what+" direct message"], posts[what+" broadcast copy"] = movedID(n), movedID(n+1)
		for _, id := range []string{movedID(n), movedID(n + 1)} {
			indexBaseMessage(t, database, id, true)
		}
	}
	base("an old", 1)
	issuePost := movedID(9)
	writeBaseMessage(t, database, issuePost, "A post of an issue.")
	migrateMovedPosts(t, database)
	base("a new", 11)
	posts["a direct post of this release"] = movedID(21)
	movedExec(t, database.Pool, `
		insert into comments (id, direct_session_id, author, body)
		values ($1, 's', '{"kind":"user","id":"alice"}', 'Hidden.')`, movedID(21))

	process := newMovedWindowsProcess(t, database)
	require := func(when string) {
		t.Helper()
		process.settle(t)
		for what, id := range posts {
			var windows int
			if err := database.Pool.QueryRow(ctx, `
				select count(*) from embeddings where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1`, id).
				Scan(&windows); err != nil {
				t.Fatalf("read the windows of %s: %v", what, err)
			}
			if windows != 0 || process.owesWindows(t, "comment", id) {
				t.Errorf("%s, %s holds %d windows, owed %t, want none", when, what, windows, process.owesWindows(t, "comment", id))
			}
		}
		process.requireWindows(t, when, "comment", issuePost, "A post of an issue.", "b1")
	}
	require("after the ticks and the queue")
	if _, err := refs.RebuildAll(ctx, database.Pool, testOrigins); err != nil {
		t.Fatalf("rebuild the references: %v", err)
	}
	require("after a rebuild")
	process.requireWindows(t, "the base's own window", "message", posts["an old direct message"], "Hidden.", "b1")
}

func deleteMovedComment(ctx context.Context, tx pgx.Tx, id string) error {
	if _, err := tx.Exec(ctx, `
		update comments set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1`, id); err != nil {
		return err
	}
	if _, err := refs.IndexItem(ctx, tx, refs.ItemComment, id, "", testOrigins, time.Now(), nil, nil); err != nil {
		return err
	}
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error { return refs.TombstoneItem(b, refs.ItemComment, id) })
}

// If this test fails because it is brittle, delete it.
//
// TestADeleteOnEitherSideLeavesNoWindowOfThePost holds that no window of a deleted post's text
// stays, on either side, once the delete commits. Both sides of two posts hold their windows, whose
// text is the posts': the base deletes one and this release the other. Neither side then holds a
// window or owes one, and the side the delete was carried to holds no stamp of them either. The base
// stamps the windows of a message, and the release before this one those of a comment, which the test
// plants. A post the base deleted before the copy gets no window from the ticks.
//
// Production change that fails it: the bridge carrying a delete and leaving the other side's
// windows, or marking a carried index of a deleted post; the moved posts' tick taking a deleted post.
func TestADeleteOnEitherSideLeavesNoWindowOfThePost(t *testing.T) {
	t.Parallel()
	database := openMovedPostsBase(t)
	before, byBase, byThisRelease := movedID(1), movedID(2), movedID(3)
	for _, id := range []string{before, byBase, byThisRelease} {
		writeIndexedBaseMessage(t, database, id, "A post.")
	}
	deleteOnTheBase := func(id string) {
		t.Helper()
		inMovedTransaction(t, database, func(ctx context.Context, tx pgx.Tx) error {
			deleteBaseMessage(t, tx, id)
			if err := storetest.IndexBaseMessage(ctx, tx, id, time.Now(), testOrigins); err != nil {
				return err
			}
			return storetest.TombstoneBaseMessage(ctx, tx, id)
		})
	}
	deleteOnTheBase(before)
	migrateMovedPosts(t, database)
	process := newMovedWindowsProcess(t, database)
	process.settle(t)
	for _, id := range []string{byBase, byThisRelease} {
		for _, side := range []string{"comment", "message"} {
			process.requireWindows(t, "before the delete", side, id, "A post.", "b1")
		}
	}
	movedExec(t, database.Pool, `
		insert into embedding_window_states (kind, owner_key, block_state) values ('comment_block', 'comment/' || $1, 'a state')`, byBase)

	deleteOnTheBase(byBase)
	inMovedTransaction(t, database, func(ctx context.Context, tx pgx.Tx) error {
		return deleteMovedComment(ctx, tx, byThisRelease)
	})
	for _, post := range []struct{ what, id, carriedTo string }{
		{"before the copy", before, "comment"},
		{"by the base", byBase, "comment"},
		{"by this release", byThisRelease, "message"},
	} {
		for _, side := range []string{"comment", "message"} {
			if windows := postWindowsOf(t, database.Pool, side, post.id); len(windows) != 0 || process.owesWindows(t, side, post.id) {
				t.Errorf("a post deleted %s has the %s windows %v, owed %t, want none", post.what, side, windows, process.owesWindows(t, side, post.id))
			}
		}
		var stamped bool
		if err := database.Pool.QueryRow(context.Background(), `
			select exists (select from embedding_window_states where kind = $1 || '_block' and owner_key = $1 || '/' || $2)`,
			post.carriedTo, post.id).Scan(&stamped); err != nil {
			t.Fatalf("read the window stamp of the post deleted %s: %v", post.what, err)
		}
		if stamped {
			t.Errorf("a post deleted %s keeps the stamp of its %s windows", post.what, post.carriedTo)
		}
	}
}

// TestTheMarkOfOldPostsPassesOverAPostThatHoldsItsWindows holds that the moved posts' tick marks only
// a post without a window. An edit by this release gives a moved post its windows before the tick
// reaches it. Those of one post have their vectors and stand in embeddings. The queue gave up the
// window of another, which stays in embedding_queue alone once the older queue's columns are dropped
// (kepttriggers.DropSQL).
//
// Production change that fails it: movedWindowsOwed asking one of the two tables alone, or neither.
func TestTheMarkOfOldPostsPassesOverAPostThatHoldsItsWindows(t *testing.T) {
	t.Parallel()
	database := openMovedPostsBase(t)
	embedded, givenUp, bare := movedID(1), movedID(2), movedID(3)
	for _, id := range []string{embedded, givenUp, bare} {
		writeBaseMessage(t, database, id, "A post.")
		indexBaseMessage(t, database, id, false)
	}
	migrateMovedPosts(t, database)
	queueCommittedTexts(t, database)
	movedExec(t, database.Pool, kepttriggers.DropSQL)
	process := newMovedWindowsProcess(t, database)
	edit := func(id string) {
		t.Helper()
		movedExec(t, database.Pool, `update comments set body = 'An edited post.', edited_at = now() where id = $1`, id)
		for range 2 {
			reconcileBlockIndex(t, process.service, "")
		}
	}
	edit(embedded)
	embedPendingBatch(t, process.embedding)
	if windows := postWindowsOf(t, database.Pool, "comment", embedded); len(windows) != 1 || !windows[0].Embedded {
		t.Fatalf("the edited post holds the windows %v, want one with its vector", windows)
	}
	edit(givenUp)
	var gaveUp int
	if err := database.Pool.QueryRow(context.Background(), `
		with gone as (
			update embedding_queue set dead = true
			where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1 returning 1
		) select count(*) from gone`, givenUp).Scan(&gaveUp); err != nil {
		t.Fatalf("give up the window of an edited post: %v", err)
	}
	if windows := postWindowsOf(t, database.Pool, "comment", givenUp); gaveUp != 1 || len(windows) != 0 {
		t.Fatalf("the post holds %d windows in the queue and %v in embeddings, want one in the queue alone", gaveUp, windows)
	}

	if passed := reconcileMovedPosts(t, process.service); passed != 3 {
		t.Fatalf("the tick passed %d old posts, want 3", passed)
	}
	for _, post := range []struct {
		what, id string
		owes     bool
	}{{"with a vector", embedded, false}, {"whose window the queue gave up", givenUp, false}, {"without a window", bare, true}} {
		if owes := process.owesWindows(t, "comment", post.id); owes != post.owes {
			t.Errorf("after the tick the post %s owes its windows: %t, want %t", post.what, owes, post.owes)
		}
	}
}

// If this test fails because it is brittle, delete it.
//
// TestTheMarkOfOldPostsWaitsForTheirOwners holds that the moved posts' tick marks a post under its
// owner's lock and reads it after: while a writer holds the lock of the posts' issue and deletes one
// of them, the tick waits with no transaction id, and then marks the other post alone.
//
// Production change that fails it: marking the posts without refs.LockCommentOwners, or from what the
// tick read before the lock.
func TestTheMarkOfOldPostsWaitsForTheirOwners(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMovedPostsBase(t)
	kept, deleted := movedID(1), movedID(2)
	for _, id := range []string{kept, deleted} {
		writeIndexedBaseMessage(t, database, id, "A post.")
	}
	migrateMovedPosts(t, database)
	process := newMovedWindowsProcess(t, database)
	embedPendingBatch(t, process.embedding)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(movedIssue)); err != nil {
		t.Fatalf("hold the posts' owner lock: %v", err)
	}
	ticked := make(chan error, 1)
	go func() {
		_, err := process.service.oweMovedWindows(ctx)
		ticked <- err
	}()
	if err, early, holdingXid := storetest.AwaitOwnerLockWaiter(t, database, "the mark of the old posts", ticked); early {
		t.Fatalf("the tick answered (%v) while a writer held the posts' owner lock", err)
	} else if holdingXid != 0 {
		t.Errorf("%d backends wait on the owner lock holding a transaction id, want none", holdingXid)
	}
	if err := deleteMovedComment(ctx, holder, deleted); err != nil {
		t.Fatalf("delete a post under its owner lock: %v", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the delete: %v", err)
	}
	if err := testwait.Receive(t, "the tick to mark the posts once the owner lock is released", ticked); err != nil {
		t.Fatalf("mark the old posts: %v", err)
	}
	if !process.owesWindows(t, "comment", kept) || process.owesWindows(t, "comment", deleted) {
		t.Errorf("the post that stands owes windows %t and the deleted one %t, want the first alone",
			process.owesWindows(t, "comment", kept), process.owesWindows(t, "comment", deleted))
	}
}

// TestTheMovedWindowsTickLetsGoOfAnOwnerWhileAnotherIsHeld keeps the tick's last owner
// held until a writer on its first owner completes, then checks that both posts owe windows.
func TestTheMovedWindowsTickLetsGoOfAnOwnerWhileAnotherIsHeld(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMovedPostsBase(t)
	movedExec(t, database.Pool, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('MOVED-2', 'MOVED', 2, 'More moved posts', '{"kind":"user","id":"alice"}', 'U0002')`)
	posts := []string{movedID(91), movedID(92)}
	writeBaseMessage(t, database, posts[0], twoSections)
	movedExec(t, database.Pool, `
		insert into messages (id, issue_key, author, body)
		values ($1, 'MOVED-2', '{"kind":"user","id":"alice"}', $2)`, posts[1], twoSections)
	migrateMovedPosts(t, database)
	process := newMovedWindowsProcess(t, database)
	embedPendingBatch(t, process.embedding)
	var order []string
	if err := database.Pool.QueryRow(ctx, `
		select array_agg(key order by hashtext('issue:' || key)) from issues where project_key = 'MOVED'`).Scan(&order); err != nil {
		t.Fatal(err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(order[1])); err != nil {
		t.Fatal(err)
	}
	type tick struct {
		owed int
		err  error
	}
	marked := make(chan tick, 1)
	go func() {
		group, err := process.service.oweMovedWindows(ctx)
		marked <- tick{len(group.marked), err}
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner(order[0]))
	}); err != nil {
		t.Errorf("the writer behind the tick's first owner, while the last is held: %v", err)
	}
	if len(marked) != 0 {
		t.Fatalf("the tick ended while the last owner was held: %+v", <-marked)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the tick to mark both posts", marked); got.err != nil || got.owed != 2 {
		t.Errorf("the tick marked %d posts (%v), want both", got.owed, got.err)
	}
	for _, post := range posts {
		if !process.owesWindows(t, "comment", post) {
			t.Errorf("post %s owes no window", post)
		}
	}
}
