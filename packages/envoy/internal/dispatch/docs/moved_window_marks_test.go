//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
		moved := reconcileMovedPosts(t, p.service)
		index := reconcileBlockIndex(t, p.service, "")
		if embedded == 0 && moved == 0 && index.Windows == 0 && index.ItemBlocks == 0 && index.Items == 0 {
			return
		}
	}
	t.Fatal("30 rounds of the ticks and the queue left work")
}

func (p movedWindowsProcess) requireWindows(t *testing.T, what, id, word string, suffixes ...string) {
	t.Helper()
	windows := postWindowsOf(t, p.database, id)
	var held []string
	for _, window := range windows {
		held = append(held, window.Suffix)
		if !window.Embedded {
			t.Errorf("%s: window %s holds no vector of its text", what, window.Suffix)
		}
	}
	if strings.Join(held, " ") != strings.Join(suffixes, " ") {
		t.Errorf("%s: the post holds the windows %v, want %v", what, held, suffixes)
	} else if last := windows[len(windows)-1]; !strings.Contains(last.Text, word) {
		t.Errorf("%s: the last window reads %q, want it to hold %q", what, last.Text, word)
	}
}

func (p movedWindowsProcess) owesWindows(t *testing.T, id string) bool {
	t.Helper()
	var owed bool
	if err := p.database.Pool.QueryRow(context.Background(),
		`select windows_owed_at is not null from comment_block_state where comment_id = $1`, id).Scan(&owed); err != nil {
		t.Fatalf("read whether %s owes windows: %v", id, err)
	}
	return owed
}

func reconcileMovedPosts(t *testing.T, service *Service) int {
	t.Helper()
	owed, err := service.ReconcileMovedPosts(context.Background())
	if err != nil {
		t.Fatalf("moved posts' tick: %v", err)
	}
	return owed
}

func recordedProcess(t *testing.T, database *store.Store) (*Service, *logtest.Recorder) {
	t.Helper()
	records := &logtest.Recorder{}
	service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour, Logger: slog.New(records)})
	testcleanup.Add(t, func() {
		stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = service.Shutdown(stop)
	})
	return service, records
}

// If this test fails because it is brittle, delete it.
//
// TestAMovedPostIsWindowedAsAnyCommentIs holds that a moved post gets its windows from the ticks. The
// copy left it none and no mark, so a tick of the block index gives it none either; the moved posts'
// tick, that tick and the queue then window and embed it. An edit renews its windows, and a reply in
// its thread owes its own.
//
// Production changes that fail it: the moved posts' tick marking no post; an edit of a moved post
// that leaves its old windows standing.
func TestAMovedPostIsWindowedAsAnyCommentIs(t *testing.T) {
	t.Parallel()
	database := openMovedPosts(t)
	moved := movedID(71)
	writeMovedPost(t, database, moved, movedIssue, twoSections)
	process := newMovedWindowsProcess(t, database)
	if tick := reconcileBlockIndex(t, process.service, ""); tick.Windows != 0 || tick.ItemBlocks != 0 {
		t.Errorf("before the moved posts' tick the block index windowed %d owners and indexed %d, want none", tick.Windows, tick.ItemBlocks)
	}

	process.settle(t)
	process.requireWindows(t, "after the ticks", moved, "second section", "b1", "b3")

	movedExec(t, database, `update comments set body = $2, edited_at = now() where id = $1`, moved, "# One\n\nThis release rewrites it.")
	process.settle(t)
	process.requireWindows(t, "after an edit", moved, "rewrites", "b1")

	var reply string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into comments (issue_key, author, body, reply_to) values ($1, '{"kind":"user","id":"bob"}', 'A reply.', $2)
		returning id::text`, movedIssue, moved).Scan(&reply); err != nil {
		t.Fatalf("write a reply in the moved thread: %v", err)
	}
	if !process.owesWindows(t, reply) {
		t.Error("a reply in the moved thread owes no window")
	}
}

// If this test fails because it is brittle, delete it.
//
// TestNewTextGoesBeforeTheOldPostsWindows holds that the text written now waits behind one group of
// old posts at most. Over more moved posts than one call of the embedder takes, the ticks run three
// times while no embedding is made; a comment and an issue written then have their window and row
// within the next tick, and the queue's next batch embeds both. The ticks and the queue then window
// every old post and stop.
//
// It runs on the schema of this release and on the one after the older queue's columns are dropped
// (kepttriggers.DropSQL).
//
// Production change that fails it: marking the next group while the last one waits (movedWindowsNext
// without its tests of the queue and of the owed comments), every old post at once, or asking a
// dropped column whether text waits.
func TestNewTextGoesBeforeTheOldPostsWindows(t *testing.T) {
	t.Parallel()
	for _, schema := range []struct {
		name  string
		after func(*testing.T, *store.Store)
	}{
		{"with the older queue's columns", func(*testing.T, *store.Store) {}},
		{"without the older queue's columns", func(t *testing.T, database *store.Store) {
			movedExec(t, database, kepttriggers.DropSQL)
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
	database := openMovedPosts(t)
	process := newMovedWindowsProcess(t, database)
	old := process.embedding.Embedder.Limits().MaxBatchTexts + 8
	for n := range old {
		writeMovedPost(t, database, movedID(n+1), movedIssue, fmt.Sprintf("Old post %d.", n))
	}
	queueCommittedTexts(t, database)
	reshape(t, database)
	if owed := reconcileMovedPosts(t, process.service); owed != 0 {
		t.Errorf("a tick marked %d old posts while issue %s waits for its vector, want none", owed, movedIssue)
	}
	embedPendingBatch(t, process.embedding)
	for range 3 {
		reconcileMovedPosts(t, process.service)
		reconcileBlockIndex(t, process.service, "")
	}

	var comment string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"bob"}', 'A new comment.') returning id::text`,
		movedIssue).Scan(&comment); err != nil {
		t.Fatalf("write a new comment: %v", err)
	}
	movedExec(t, database, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('MOVED-2', 'MOVED', 2, 'A new issue', '{"kind":"user","id":"bob"}', 'U0002')`)
	reconcileBlockIndex(t, process.service, "")
	embedPendingBatch(t, process.embedding)
	process.requireWindows(t, "one tick and one batch after the write", comment, "A new comment.", "b1")
	var embedded bool
	if err := database.Pool.QueryRow(ctx, `select embedding is not null from embeddings where kind = 'issue' and id = 'MOVED-2'`).Scan(&embedded); err != nil {
		t.Fatalf("read the new issue's embedding: %v", err)
	}
	if !embedded {
		t.Error("the queue's next batch leaves the new issue without a vector, behind the old posts")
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
}

// If this test fails because it is brittle, delete it.
//
// TestTheMovedPostsTickEndsWithItsTable holds that the tick takes a dropped moved_posts_copy as work
// that has ended: it marks no post and logs no error, whether the table goes before the process starts
// or between two ticks. A post that a tick marked before the drop still gets its windows.
//
// Production change that fails it: the tick reading moved_posts_copy without asking whether it stands.
func TestTheMovedPostsTickEndsWithItsTable(t *testing.T) {
	t.Parallel()
	for _, drop := range []struct {
		when       string
		ticksFirst bool
	}{{"before the process starts", false}, {"between two ticks", true}} {
		t.Run(drop.when, func(t *testing.T) {
			t.Parallel()
			database := openMovedPosts(t)
			post := movedID(1)
			writeMovedPost(t, database, post, movedIssue, "An old post.")
			service, records := recordedProcess(t, database)
			process := movedWindowsProcess{database, service, embedqueue.DevDepsForTest(database)}
			embedPendingBatch(t, process.embedding)
			if drop.ticksFirst {
				service.movedPostsTick(t.Context())
			}
			movedExec(t, database, `
				drop table moved_posts_copy, comment_parties_cursor;
				alter table server_build_announcements drop column reads_no_message_table`)
			for range 2 {
				service.movedPostsTick(t.Context())
			}
			for _, record := range records.Records() {
				if record.Level >= slog.LevelWarn {
					record.Attrs(func(attribute slog.Attr) bool {
						t.Errorf("the ticks log %q with %s", record.Message, attribute)
						return true
					})
				}
			}
			if owed := process.owesWindows(t, post); owed != drop.ticksFirst {
				t.Errorf("the old post owes windows: %t, want %t", owed, drop.ticksFirst)
			}
			if drop.ticksFirst {
				process.settle(t)
				process.requireWindows(t, "after the drop", post, "An old post.", "b1")
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
//
// TestAPostOfNoIssueGetsNoWindow holds that a comment with no issue and no document has no window,
// no window stamp and no mark that would give it one: a moved direct message, a moved copy of a
// broadcast and a direct post of this release. It holds after the ticks and the queue, and after a
// rebuild, which marks every comment. A moved post of an issue beside them has its window.
//
// Production change that fails it: comment_block_state_owner (20261230200031) dropped.
func TestAPostOfNoIssueGetsNoWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMovedPosts(t)
	issuePost := movedID(9)
	writeMovedPost(t, database, issuePost, movedIssue, "A post of an issue.")
	posts := map[string]string{"a moved direct message": movedID(1), "a moved broadcast copy": movedID(2), "a direct post of this release": movedID(3)}
	movedExec(t, database, `
		insert into comments (id, direct_session_id, author, body, moved)
		values ($1, 's', '{"kind":"user","id":"alice"}', 'Hidden.', true)`, posts["a moved direct message"])
	movedExec(t, database, `
		with sent as (insert into broadcasts (author, body, delivery) values ('{"kind":"user","id":"alice"}', 'Hidden.', 'steer') returning id)
		insert into comments (id, direct_session_id, author, body, moved, broadcast_id, broadcast_position)
		select $1, 's', '{"kind":"user","id":"alice"}', 'Hidden.', true, id, 0 from sent`, posts["a moved broadcast copy"])
	movedExec(t, database, `
		insert into comments (id, direct_session_id, author, body)
		values ($1, 's', '{"kind":"user","id":"alice"}', 'Hidden.')`, posts["a direct post of this release"])
	for _, id := range posts {
		indexMovedPost(t, database, id)
	}

	process := newMovedWindowsProcess(t, database)
	require := func(when string) {
		t.Helper()
		process.settle(t)
		for what, id := range posts {
			var windows, stamps int
			if err := database.Pool.QueryRow(ctx, `
				select (select count(*) from embeddings where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1),
				       (select count(*) from embedding_window_states where kind = 'comment_block' and owner_key = 'comment/' || $1)`, id).
				Scan(&windows, &stamps); err != nil {
				t.Fatalf("read the windows of %s: %v", what, err)
			}
			if windows != 0 || stamps != 0 || process.owesWindows(t, id) {
				t.Errorf("%s, %s holds %d windows and %d stamps, owed %t, want none", when, what, windows, stamps, process.owesWindows(t, id))
			}
		}
		process.requireWindows(t, when, issuePost, "A post of an issue.", "b1")
	}
	require("after the ticks and the queue")
	if _, err := refs.RebuildAll(ctx, database.Pool, testOrigins); err != nil {
		t.Fatalf("rebuild the references: %v", err)
	}
	require("after a rebuild")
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
// TestADeletedMovedPostKeepsNoWindow holds that no window of a deleted post's text stays once the
// delete commits: a post that held its window has none then and owes none, and a post deleted before
// the moved posts' tick reached it gets none from the ticks.
//
// Production change that fails it: a delete that leaves the post's windows; the moved posts' tick
// taking a deleted post.
func TestADeletedMovedPostKeepsNoWindow(t *testing.T) {
	t.Parallel()
	database := openMovedPosts(t)
	before, after := movedID(1), movedID(2)
	for _, id := range []string{before, after} {
		writeMovedPost(t, database, id, movedIssue, "A post.")
	}
	deletePost := func(id string) {
		t.Helper()
		inMovedTransaction(t, database, func(ctx context.Context, tx pgx.Tx) error { return deleteMovedComment(ctx, tx, id) })
	}
	deletePost(before)
	process := newMovedWindowsProcess(t, database)
	process.settle(t)
	process.requireWindows(t, "before the delete", after, "A post.", "b1")

	deletePost(after)
	for _, post := range []struct{ when, id string }{{"before the ticks", before}, {"after them", after}} {
		if windows := postWindowsOf(t, database, post.id); len(windows) != 0 || process.owesWindows(t, post.id) {
			t.Errorf("a post deleted %s has the windows %v, owed %t, want none", post.when, windows, process.owesWindows(t, post.id))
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
	database := openMovedPosts(t)
	kept, deleted := movedID(1), movedID(2)
	for _, id := range []string{kept, deleted} {
		writeMovedPost(t, database, id, movedIssue, "A post.")
	}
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
	if !process.owesWindows(t, kept) || process.owesWindows(t, deleted) {
		t.Errorf("the post that stands owes windows %t and the deleted one %t, want the first alone",
			process.owesWindows(t, kept), process.owesWindows(t, deleted))
	}
}

// TestTheMovedWindowsTickLetsGoOfAnOwnerWhileAnotherIsHeld keeps the tick's last owner
// held until a writer on its first owner completes, then checks that both posts owe windows.
func TestTheMovedWindowsTickLetsGoOfAnOwnerWhileAnotherIsHeld(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMovedPosts(t)
	movedExec(t, database, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('MOVED-2', 'MOVED', 2, 'More moved posts', '{"kind":"user","id":"alice"}', 'U0002')`)
	posts := []string{movedID(91), movedID(92)}
	writeMovedPost(t, database, posts[0], movedIssue, twoSections)
	writeMovedPost(t, database, posts[1], "MOVED-2", twoSections)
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
		owed, err := process.service.oweMovedWindows(ctx)
		marked <- tick{owed, err}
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
		if !process.owesWindows(t, post) {
			t.Errorf("post %s owes no window", post)
		}
	}
}

// TestTheMovedPostsTickRunsWhileAnotherBuildServesTheBlockIndexLease records every period of the
// block-index lease for the next hour as served, as a process of the release before that comes
// first in each period leaves them, and starts this build's block-index loop over a copied post:
// within one interval the loop marks the post owed its windows, while its block-index pass skips
// every period and runs none.
//
// Production change that fails it: the moved posts' tick run under the block-index lease, where no
// copied post is marked for as long as the release before serves each period first.
func TestTheMovedPostsTickRunsWhileAnotherBuildServesTheBlockIndexLease(t *testing.T) {
	t.Parallel()
	database := openMovedPosts(t)
	post := movedID(81)
	writeMovedPost(t, database, post, movedIssue, twoSections)
	embedPendingBatch(t, embedqueue.DevDepsForTest(database))
	movedExec(t, database, `
		insert into duty_passes (lease, boundary, period_ns) values ($1, now() + interval '1 hour', $2)`,
		BlockIndexLease, BlockIndexReconcileInterval.Nanoseconds())

	service, records := recordedProcess(t, database)
	leases := storetest.Leases(t, database.Pool)
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		service.RunBlockIndexReconciliation(ctx, leases, nil, 0)
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the block-index loop to return once stopped", stopped)
	})
	started := time.Now()
	testwait.Until(t, "the loop to mark the copied post owed its windows", func() (bool, bool) {
		var owed bool
		if err := database.Pool.QueryRow(context.Background(),
			`select windows_owed_at is not null from comment_block_state where comment_id = $1`, post).Scan(&owed); err != nil {
			t.Fatalf("read whether the copied post owes its windows: %v", err)
		}
		if !owed && time.Since(started) > BlockIndexReconcileInterval {
			t.Fatalf("%s after the loop started, with every block-index period served by another build, the copied post is not marked", BlockIndexReconcileInterval)
		}
		return owed, owed
	})
	var skipped, ran int
	for _, record := range records.Records() {
		record.Attrs(func(attribute slog.Attr) bool {
			if attribute.Key != "lease" || attribute.Value.Resolve().String() != BlockIndexLease {
				return true
			}
			switch record.Message {
			case "dispatch duty: leased pass skipped":
				skipped++
			case "dispatch duty: leased pass ran":
				ran++
			}
			return false
		})
	}
	if skipped == 0 || ran != 0 {
		t.Errorf("the block-index pass skipped %d ticks and ran %d with every period served by another build, want ticks skipped and none run", skipped, ran)
	}
}
