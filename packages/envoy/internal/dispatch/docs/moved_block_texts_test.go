package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// recordedProcess is blockIndexProcess with a logger of its own, whose records it answers.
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

// recordsAt is the records of records at level whose attribute key, where key is not empty, holds
// value.
func recordsAt(records *logtest.Recorder, level slog.Level, key, value string) []slog.Record {
	var found []slog.Record
	for _, record := range records.Records() {
		if record.Level != level {
			continue
		}
		holds := key == ""
		record.Attrs(func(attribute slog.Attr) bool {
			if attribute.Key == key && attribute.Value.Resolve().String() == value {
				holds = true
			}
			return !holds
		})
		if holds {
			found = append(found, record)
		}
	}
	return found
}

// queuedRevisions is the revisions comment_block_texts_owed holds of post, in order.
func queuedRevisions(t *testing.T, q store.Queryer, post string) []int {
	t.Helper()
	rows, err := q.Query(context.Background(), `select revision from comment_block_texts_owed where comment_id = $1 order by revision`, post)
	if err != nil {
		t.Fatalf("read the queued revisions of %s: %v", post, err)
	}
	revisions, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("read the queued revisions of %s: %v", post, err)
	}
	return revisions
}

// recordedTexts is how many block texts comment_block_texts records of post at revision: the
// queued revision the texts arm records, apart from the revisions the comment's own index records.
func recordedTexts(t *testing.T, q store.Queryer, post string, revision int) int {
	t.Helper()
	var recorded int
	if err := q.QueryRow(context.Background(), `
		select count(*) from comment_block_texts where comment_id = $1 and revision = $2`, post, revision).Scan(&recorded); err != nil {
		t.Fatalf("count the recorded block texts of %s at revision %d: %v", post, revision, err)
	}
	return recorded
}

// editBaseMessage edits message id to body as the base's message route does: the body it
// replaces kept in post_body_history, the new body written, and the message's blocks indexed in
// the route (indexBaseMessage, the base's own index).
func editBaseMessage(t *testing.T, database *store.Store, id, body string) {
	t.Helper()
	writeBaseEdit(t, database, id, body)
	indexBaseMessage(t, database, id, false)
}

// writeBaseEdit writes the edit of message id to body by SQL as the base writes it, the body it
// replaces kept in post_body_history, and indexes nothing: the edit leaves the message owed its
// block index, as an edit the base's route did not index does.
func writeBaseEdit(t *testing.T, database *store.Store, id, body string) {
	t.Helper()
	movedExec(t, database.Pool, `
		with kept as (
			insert into post_body_history (message_id, body, edited_by)
			select id, body, '{"kind":"user","id":"alice"}' from messages where id = $1
		)
		update messages set body = $2, edited_at = now() where id = $1`, id, body)
}

// deleteBaseMessage deletes message id as the base's message route does: the body it clears kept
// in post_body_history, the delete mark and the empty body written.
func deleteBaseMessage(t *testing.T, q movedExecer, id string) {
	t.Helper()
	movedExec(t, q, `
		with kept as (
			insert into post_body_history (message_id, body, edited_by)
			select id, body, '{"kind":"user","id":"alice"}' from messages where id = $1
		)
		update messages set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1`, id)
}

// blockAt is the text block of moved post post holds at revision, read as a pin reads it, and
// nil where the revision holds none.
func blockAt(t *testing.T, q store.Queryer, post, block string, revision int) *string {
	t.Helper()
	read, err := refs.ItemBlockAt(context.Background(), q, refs.ItemComment, post, block, revision)
	if err != nil {
		t.Fatalf("read block %s of %s at revision %d: %v", block, post, revision, err)
	}
	return read.Text
}

// reconcileMovedPosts runs one moved posts' tick of service, failing t on its error.
func reconcileMovedPosts(t *testing.T, service *Service) MovedPostsTick {
	t.Helper()
	tick, err := service.ReconcileMovedPosts(context.Background())
	if err != nil {
		t.Fatalf("moved posts' tick: %v", err)
	}
	return tick
}

// TestTheTextsArmFillsAMovedPostsBlockTexts migrates, over posts the base indexed, the copy that
// queues revision 1 of each, and drives the moved posts' tick's texts arm. A message the base
// deleted before the migration, and a moved post deleted on this release's comment route with its
// revision still queued, hold no queue row after one tick; a delete the base makes after the
// migration leaves none at its commit; a queued revision whose body matches none is dropped with
// no text and one WARN line; two base edits between ticks give two exact revisions, which one tick
// records beside the copy's, each read pinned to its revision giving that revision's text; the
// next tick is not full. Then, with more posts queued than its batch, the first tick leaves rows
// and is full, and the next drains them.
//
// Production change that fails it: the arm skipping a deleted post without deleting its rows (a
// row stays, and every tick is full), leaving a row whose body matches none (every later tick is
// full), reading the current body for every revision (the first edit's pin reads the second
// edit's text), or not running at all (no text is recorded); a mirrored base delete that keeps its
// post's queued revisions.
func TestTheTextsArmFillsAMovedPostsBlockTexts(t *testing.T) {
	t.Parallel()
	database := openMovedPostsBase(t)
	ctx := context.Background()
	gone, deleted, edited, unmatched, baseDeleted, third := movedID(61), movedID(62), movedID(63), movedID(64), movedID(65), movedID(66)
	const original = "# First\n\nThe body at the migration.\n\n# Second\n\nThe second section."
	for _, id := range []string{gone, deleted, edited, unmatched, baseDeleted, third} {
		writeIndexedBaseMessage(t, database, id, original)
	}
	deleteBaseMessage(t, database.Pool, gone)
	migrateMovedPosts(t, database)
	for _, id := range []string{deleted, edited, unmatched, baseDeleted} {
		if queued := queuedRevisions(t, database.Pool, id); !slices.Equal(queued, []int{1}) {
			t.Fatalf("the copy queued the revisions %v of the indexed moved post %s, want revision 1", queued, id)
		}
	}

	movedExec(t, database.Pool, `
		update comments set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1`, deleted)
	deleteBaseMessage(t, database.Pool, baseDeleted)
	if queued := queuedRevisions(t, database.Pool, baseDeleted); len(queued) != 0 {
		t.Errorf("the base's delete after the migration left the revisions %v of its post queued, want none", queued)
	}
	movedExec(t, database.Pool, `
		insert into comment_block_texts_owed (comment_id, revision, body_sha256, blocks)
		values ($1, 2, repeat('0', 64), '[{"block_id": "b2", "text_sha256": null}]')`, unmatched)
	const once, twice = "The second section, edited once.", "The second section, edited twice."
	editBaseMessage(t, database, edited, strings.Replace(original, "The second section.", once, 1))
	editBaseMessage(t, database, edited, strings.Replace(original, "The second section.", twice, 1))
	if queued := queuedRevisions(t, database.Pool, edited); !slices.Equal(queued, []int{1, 2, 3}) {
		t.Fatalf("the two base edits left the revisions %v of the edited post queued, want 1, 2 and 3", queued)
	}

	service, records := recordedProcess(t, database)
	reconcileMovedPosts(t, service)
	for _, id := range []string{gone, deleted, edited, unmatched, baseDeleted} {
		if queued := queuedRevisions(t, database.Pool, id); len(queued) != 0 {
			t.Errorf("after one tick the revisions %v of %s stay queued, want none", queued, id)
		}
	}
	if recorded := recordedTexts(t, database.Pool, deleted, 1); recorded != 0 {
		t.Errorf("the arm recorded %d texts of the post deleted on the comment route, want none", recorded)
	}
	var unmatchedTexts int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from comment_block_texts where comment_id = $1 and revision = 2`, unmatched).Scan(&unmatchedTexts); err != nil {
		t.Fatalf("count the texts at the unmatched revision: %v", err)
	}
	if unmatchedTexts != 0 {
		t.Errorf("the arm recorded %d texts at the revision whose body matches none, want none", unmatchedTexts)
	}
	if warned := recordsAt(records, slog.LevelWarn, "comment", unmatched); len(warned) != 1 {
		t.Errorf("the arm logged %d WARN lines naming the post of the unmatched revision, want one", len(warned))
	}
	var second string
	if err := database.Pool.QueryRow(ctx, `
		select block_id from comment_blocks where comment_id = $1 and position = 3`, edited).Scan(&second); err != nil {
		t.Fatalf("read the edited post's second section's block: %v", err)
	}
	for revision, want := range map[int]string{1: "The second section.", 2: once, 3: twice} {
		if got := blockAt(t, database.Pool, edited, second, revision); got == nil || *got != want {
			t.Errorf("block %s of the edited post pinned to revision %d reads %v, want %q", second, revision, got, want)
		}
	}
	if next := reconcileMovedPosts(t, service); next.Full || next.BlockTexts != 0 {
		t.Errorf("the tick after the arm drained the queue is full %t and drained %d revisions, want neither", next.Full, next.BlockTexts)
	}

	service.movedTextsPosts = 2
	for _, id := range []string{edited, unmatched, third} {
		editBaseMessage(t, database, id, original+"\n\n# Third\n\nA third section.")
	}
	first := reconcileMovedPosts(t, service)
	var left int
	if err := database.Pool.QueryRow(ctx, `select count(*) from comment_block_texts_owed`).Scan(&left); err != nil {
		t.Fatalf("count the queue: %v", err)
	}
	if !first.Full || left == 0 {
		t.Errorf("a tick over three queued posts with a batch of two is full %t and leaves %d rows, want full with rows left", first.Full, left)
	}
	reconcileMovedPosts(t, service)
	if err := database.Pool.QueryRow(ctx, `select count(*) from comment_block_texts_owed`).Scan(&left); err != nil {
		t.Fatalf("count the queue: %v", err)
	}
	if left != 0 {
		t.Errorf("the next tick leaves %d rows queued, want none", left)
	}
}

// TestTheTextsArmTakesADroppedQueueAsEmpty drops comment_block_texts_owed, as the build that
// deletes the message tables does once it is empty, between the texts arm's read of the catalog and
// its read of the queue: the tick logs no error and records no text. With the queue dropped before
// the tick, the tick's one statement that names the queue is the catalog's read.
//
// Production change that fails it: the arm's read without its undefined_table case (the tick logs
// the read's error), or an arm that reads the queue without the catalog's read.
func TestTheTextsArmTakesADroppedQueueAsEmpty(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	service, records := recordedProcess(t, database)
	movedExec(t, database.Pool, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U')`)
	const body = "A comment whose revision is queued."
	comment := createRawComment(t, database, body)
	blocks := itemblocks.Split(body)
	movedExec(t, database.Pool, `
		insert into comment_block_texts_owed (comment_id, revision, body_sha256, blocks)
		values ($1, 7, $2, jsonb_build_array(jsonb_build_object('block_id', 'b1', 'text_sha256', $3::text)))`,
		comment, itemblocks.BodySHA256(body), blocks[0].Hash)

	service.afterTextsQueueCheck = func() {
		if _, err := database.Pool.Exec(ctx, `drop table comment_block_texts_owed`); err != nil {
			t.Errorf("drop the queue between the arm's catalog read and its queue read: %v", err)
		}
	}
	if _, err := service.ReconcileMovedPosts(ctx); err != nil {
		t.Errorf("the tick over a queue dropped under it answered %v, want no error", err)
	}
	if failed := recordsAt(records, slog.LevelError, "", ""); len(failed) != 0 {
		t.Errorf("the tick over a queue dropped under it logged %d errors, want none: %v", len(failed), failed)
	}
	if recorded := recordedTexts(t, database.Pool, comment, 7); recorded != 0 {
		t.Errorf("the tick over a queue dropped under it recorded %d texts, want none", recorded)
	}

	recorder := &storetest.StatementRecorder{}
	traced := storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = recorder })
	tracedService, _ := recordedProcess(t, traced)
	if _, err := tracedService.ReconcileMovedPosts(ctx); err != nil {
		t.Fatalf("the tick over a dropped queue: %v", err)
	}
	var naming []string
	for _, statement := range recorder.Statements() {
		if strings.Contains(statement, "comment_block_texts_owed") {
			naming = append(naming, statement)
		}
	}
	if len(naming) != 1 || !strings.Contains(naming[0], "to_regclass") {
		t.Errorf("the tick over a dropped queue sent %q naming the queue, want only the catalog's read", naming)
	}
}

// secondSectionText is the text comment_block_texts records of the block at position 3 of moved
// post post, the second section's paragraph of the bodies these tests write, at revision, and nil
// where it records none.
func secondSectionText(t *testing.T, q store.Queryer, post string, revision int) *string {
	t.Helper()
	var text *string
	switch err := q.QueryRow(context.Background(), `
		select t.text from comment_blocks b
		join comment_block_texts t on t.comment_id = b.comment_id and t.block_id = b.block_id
		where b.comment_id = $1 and b.position = 3 and t.revision = $2`, post, revision).Scan(&text); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		t.Fatalf("read the recorded text of the second section of %s at revision %d: %v", post, revision, err)
	}
	return text
}

// liveBlocks is how many blocks moved post post holds.
func liveBlocks(t *testing.T, q store.Queryer, post string) int {
	t.Helper()
	var live int
	if err := q.QueryRow(context.Background(), `
		select count(*) from comment_blocks where comment_id = $1 and removed_at is null`, post).Scan(&live); err != nil {
		t.Fatalf("count the blocks of %s: %v", post, err)
	}
	return live
}

// TestTheMigrateStepsDrainRecordsTheCopiedRevisionAlone migrates, over moved posts the base
// indexed, the copy that queues revision 1 of each with no text recorded, and runs the migrate
// step's drain (DrainCopiedBlockTexts). Drained: with a base edit of one post after the copy,
// which queues its revision 2, the drain records each block's text at revision 1 of both posts,
// the edited one's from the body its edit kept, and leaves the edit's revision 2 queued with no
// text, which the texts arm's next tick records. Its context ended: the drain answers the
// context's error, records no text and leaves revision 1 queued, which the arm's next tick records.
//
// Production change that fails it: no drain (no text at revision 1), or a drain of every queued
// revision of a post, as the arm drains (the edit's revision 2 is drained by the migrate step).
func TestTheMigrateStepsDrainRecordsTheCopiedRevisionAlone(t *testing.T) {
	t.Parallel()
	const body = "# First\n\nThe body at the migration.\n\n# Second\n\nThe second section."
	t.Run("drained", func(t *testing.T) {
		t.Parallel()
		database := openMovedPostsBase(t)
		kept, edited := movedID(71), movedID(72)
		for _, id := range []string{kept, edited} {
			writeIndexedBaseMessage(t, database, id, body)
		}
		migrateMovedPosts(t, database)
		for _, id := range []string{kept, edited} {
			if queued, recorded := queuedRevisions(t, database.Pool, id), recordedTexts(t, database.Pool, id, 1); !slices.Equal(queued, []int{1}) || recorded != 0 {
				t.Fatalf("after the copy %s queues the revisions %v and records %d texts at revision 1, want revision 1 queued and no text", id, queued, recorded)
			}
		}
		const edit = "The second section, edited by the base."
		editBaseMessage(t, database, edited, strings.Replace(body, "The second section.", edit, 1))
		if queued := queuedRevisions(t, database.Pool, edited); !slices.Equal(queued, []int{1, 2}) {
			t.Fatalf("the base edit after the copy left the revisions %v of its post queued, want 1 and 2", queued)
		}

		drained, err := DrainCopiedBlockTexts(context.Background(), database.Pool)
		if err != nil || drained != 2 {
			t.Errorf("the drain answered %d revisions (%v), want the two posts' revision 1", drained, err)
		}
		for _, id := range []string{kept, edited} {
			if recorded, live := recordedTexts(t, database.Pool, id, 1), liveBlocks(t, database.Pool, id); recorded != live {
				t.Errorf("the drain recorded %d texts of %s at revision 1, want one for each of its %d blocks", recorded, id, live)
			}
			if got := secondSectionText(t, database.Pool, id, 1); got == nil || *got != "The second section." {
				t.Errorf("the second section of %s reads %v at revision 1, want the copied body's text", id, got)
			}
		}
		if queued := queuedRevisions(t, database.Pool, kept); len(queued) != 0 {
			t.Errorf("after the drain the revisions %v of the unedited post stay queued, want none", queued)
		}
		if queued, recorded := queuedRevisions(t, database.Pool, edited), recordedTexts(t, database.Pool, edited, 2); !slices.Equal(queued, []int{2}) || recorded != 0 {
			t.Errorf("after the drain the edited post queues the revisions %v and records %d texts at revision 2, want revision 2 left for the arm with no text", queued, recorded)
		}

		service, _ := recordedProcess(t, database)
		reconcileMovedPosts(t, service)
		if got := secondSectionText(t, database.Pool, edited, 2); got == nil || *got != edit {
			t.Errorf("after the arm's tick the second section of the edited post reads %v at revision 2, want the edit's text", got)
		}
	})
	t.Run("its context ended", func(t *testing.T) {
		t.Parallel()
		database := openMovedPostsBase(t)
		post := movedID(73)
		writeIndexedBaseMessage(t, database, post, body)
		migrateMovedPosts(t, database)

		ended, cancel := context.WithDeadline(context.Background(), time.Now())
		defer cancel()
		drained, err := DrainCopiedBlockTexts(ended, database.Pool)
		if !errors.Is(err, context.DeadlineExceeded) || drained != 0 {
			t.Fatalf("the drain under an ended context answered %d revisions (%v), want none and the context's error", drained, err)
		}
		if queued, recorded := queuedRevisions(t, database.Pool, post), recordedTexts(t, database.Pool, post, 1); !slices.Equal(queued, []int{1}) || recorded != 0 {
			t.Fatalf("after the drain under an ended context the post queues the revisions %v and records %d texts, want revision 1 left with no text", queued, recorded)
		}

		service, _ := recordedProcess(t, database)
		reconcileMovedPosts(t, service)
		if got := secondSectionText(t, database.Pool, post, 1); got == nil || *got != "The second section." {
			t.Errorf("after the arm's tick the second section reads %v at revision 1, want the copied body's text", got)
		}
	})
}

// TestTheTextsArmRunsWhileAnotherBuildServesTheBlockIndexLease records every period of the
// block-index lease for the next hour as served, as a process of the release before that comes
// first in each period leaves them, and starts this build's block-index loop over a moved post whose
// revision 1 the copy queued: within one interval the loop records that revision's texts, while its
// block-index pass skips every period and runs none.
//
// Production change that fails it: the texts arm run under the block-index lease, where the revision
// stays queued for as long as the release before serves each period first.
func TestTheTextsArmRunsWhileAnotherBuildServesTheBlockIndexLease(t *testing.T) {
	t.Parallel()
	database := openMovedPostsBase(t)
	post := movedID(81)
	writeIndexedBaseMessage(t, database, post, "# First\n\nThe body at the migration.\n\n# Second\n\nThe second section.")
	migrateMovedPosts(t, database)
	movedExec(t, database.Pool, `
		insert into duty_passes (lease, boundary, period_ns) values ($1, now() + interval '1 hour', $2)`,
		BlockIndexLease, BlockIndexReconcileInterval.Nanoseconds())

	service, records := recordedProcess(t, database)
	leases := storetest.Leases(t, database.Pool)
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		service.RunBlockIndexReconciliation(ctx, leases)
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the block-index loop to return once stopped", stopped)
	})
	started := time.Now()
	testwait.Until(t, "the loop to record the moved post's queued revision", func() ([]int, bool) {
		queued := queuedRevisions(t, database.Pool, post)
		if len(queued) > 0 && time.Since(started) > BlockIndexReconcileInterval {
			t.Fatalf("%s after the loop started, with every block-index period served by another build, the revisions %v of the moved post stay queued",
				BlockIndexReconcileInterval, queued)
		}
		return queued, len(queued) == 0
	})
	if got := secondSectionText(t, database.Pool, post, 1); got == nil || *got != "The second section." {
		t.Errorf("the second section of the moved post reads %v at revision 1, want the copied body's text", got)
	}
	var skipped, ran int
	for _, record := range recordsAt(records, slog.LevelInfo, "lease", BlockIndexLease) {
		switch record.Message {
		case "dispatch duty: leased pass skipped":
			skipped++
		case "dispatch duty: leased pass ran":
			ran++
		}
	}
	if skipped == 0 || ran != 0 {
		t.Errorf("the block-index pass skipped %d ticks and ran %d with every period served by another build, want ticks skipped and none run", skipped, ran)
	}
}

// baseIndexUnderOwnerLock opens the transaction of the base's block-index pass over message id,
// which the base's batch of the items owed a block index of their blocks opens for each item
// (refs.IndexOwedItemBlocks at the base): the post's owner lock first, then the index of the body
// the message holds (storetest.IndexBaseMessage). It answers the transaction open, for the caller
// to commit.
func baseIndexUnderOwnerLock(t *testing.T, database *store.Store, id string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the base's index of message %s: %v", id, err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if err := store.LockOwners(ctx, tx, store.IssueOwner(movedIssue)); err != nil {
		t.Fatalf("take the owner lock of message %s as the base's index does: %v", id, err)
	}
	if err := storetest.IndexBaseMessage(ctx, tx, id, time.Now(), testOrigins); err != nil {
		t.Fatal(err)
	}
	return tx
}

// windowBaseUnderOwnerLock writes the windows of message id as the base's window arm writes them
// after its index, in a transaction of its own under the post's owner lock.
func windowBaseUnderOwnerLock(t *testing.T, database *store.Store, id string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the base's window write of message %s: %v", id, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := store.LockOwners(ctx, tx, store.IssueOwner(movedIssue)); err != nil {
		t.Fatalf("take the owner lock of message %s as the base's window arm does: %v", id, err)
	}
	if err := storetest.WindowBaseMessage(ctx, tx, id); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the base's window write of message %s: %v", id, err)
	}
}

// currentBlockTexts is the text comment_block_texts records of each current block of moved post
// post at the revision that last changed it, in body order, nil where it records none.
func currentBlockTexts(t *testing.T, q store.Queryer, post string) []*string {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select t.text from comment_blocks b
		left join comment_block_texts t on t.comment_id = b.comment_id and t.block_id = b.block_id and t.revision = b.changed_revision
		where b.comment_id = $1 and b.position is not null
		order by b.position`, post)
	if err != nil {
		t.Fatalf("read the recorded texts of %s: %v", post, err)
	}
	texts, err := pgx.CollectRows(rows, pgx.RowTo[*string])
	if err != nil {
		t.Fatalf("read the recorded texts of %s: %v", post, err)
	}
	return texts
}

// movedPostIndex is what a block index of moved post post leaves beside its texts, its own id and
// every time left out: both sides' block state, with each owed mark read as set or clear, the
// comment's blocks, and both sides' windows.
func movedPostIndex(t *testing.T, q store.Queryer, post string) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select 'comment state ' || s.revision || ' ' || s.next_block || ' ' || coalesce(s.body_sha256, '') ||
		       ' owed ' || (s.owed_at is not null) || ' windows owed ' || (s.windows_owed_at is not null)
		from comment_block_state s where s.comment_id = $1
		union all
		select 'message state ' || coalesce(s.body_sha256, '') ||
		       ' owed ' || (s.owed_at is not null) || ' windows owed ' || (s.windows_owed_at is not null)
		from message_block_state s where s.message_id = $1
		union all
		select 'block ' || b.block_id || ' ' || coalesce(b.position::text, 'removed') || ' ' || b.type || ' ' ||
		       b.text_sha256 || ' ' || b.changed_revision
		from comment_blocks b where b.comment_id = $1
		union all
		select 'window ' || e.kind || ' ' || split_part(e.id, '#', 2) || ' ' || e.content_hash || ' ' ||
		       (e.embedding is not null) || ' ' || e.text_snapshot
		from embeddings e
		where e.kind in ('message_block', 'comment_block') and split_part(e.id, '#', 1) in ('message/' || $1, 'comment/' || $1)
		order by 1`, post)
	if err != nil {
		t.Fatalf("read the index of %s: %v", post, err)
	}
	index, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the index of %s: %v", post, err)
	}
	return index
}

// TestTheTextsArmBesideTheBasesIndexOfAMovedPost runs over moved post P the base's block-index pass
// of an edit the base's route left owed - its index of the message in a transaction that takes the
// post's owner lock first, then its window arm's write - and this build's texts arm at once: the arm
// starts while the base's index holds the lock and has queued the revision it makes, uncommitted.
// Post Q, written and edited as P is, takes the base's pass and then the arm, each alone. P's
// queued revisions are all drained, the text recorded of each of its blocks at the revision that
// last changed it is that block's in the split of its body, and its block state, owed marks, blocks
// and windows on both sides end as Q's do.
//
// Production change that fails it: the arm without the post's owner lock (drainMovedPostTexts),
// which reads the queue before the base's index commits and leaves the revision that index made
// queued, with no text of the block it changed.
func TestTheTextsArmBesideTheBasesIndexOfAMovedPost(t *testing.T) {
	t.Parallel()
	database := openMovedPostsBase(t)
	ctx := context.Background()
	atOnce, alone := movedID(91), movedID(92)
	const original = "# First\n\nThe body at the migration.\n\n# Second\n\nThe second section."
	edited := strings.Replace(original, "The second section.", "The second section, edited on the base.", 1)
	for _, id := range []string{atOnce, alone} {
		writeIndexedBaseMessage(t, database, id, original)
	}
	migrateMovedPosts(t, database)
	for _, id := range []string{atOnce, alone} {
		writeBaseEdit(t, database, id, edited)
	}
	service, _ := recordedProcess(t, database)

	if err := baseIndexUnderOwnerLock(t, database, alone).Commit(ctx); err != nil {
		t.Fatalf("commit the base's index of %s: %v", alone, err)
	}
	windowBaseUnderOwnerLock(t, database, alone)
	if _, err := service.drainMovedPostTexts(ctx, alone); err != nil {
		t.Fatalf("the texts arm's drain of %s alone: %v", alone, err)
	}

	index := baseIndexUnderOwnerLock(t, database, atOnce)
	if queued := queuedRevisions(t, database.Pool, atOnce); !slices.Equal(queued, []int{1}) {
		t.Fatalf("beside the base's open index %s queues the committed revisions %v, want the copy's revision 1", atOnce, queued)
	}
	drained := make(chan error, 1)
	go func() {
		var tick MovedPostsTick
		_, err := service.drainMovedBlockTexts(ctx, &tick)
		drained <- err
	}()
	returned := false
	testwait.Until(t, "the texts arm to wait on the post's owner lock, or to return", func() (string, bool) {
		select {
		case err := <-drained:
			if err != nil {
				t.Fatalf("the texts arm beside the base's index: %v", err)
			}
			returned = true
			return "the arm returned", true
		default:
		}
		waiting := lockWaits(t, ctx, database, "%owner_lock%")
		return fmt.Sprintf("%d sessions waiting on an owner lock", waiting), waiting > 0
	})
	if err := index.Commit(ctx); err != nil {
		t.Fatalf("commit the base's index of %s: %v", atOnce, err)
	}
	if !returned {
		if err := testwait.Receive(t, "the texts arm to return once the base's index commits", drained); err != nil {
			t.Fatalf("the texts arm beside the base's index: %v", err)
		}
	}
	windowBaseUnderOwnerLock(t, database, atOnce)

	if queued := queuedRevisions(t, database.Pool, atOnce); len(queued) != 0 {
		t.Errorf("after the base's index and the arm ran at once the revisions %v of %s stay queued, want none", queued, atOnce)
	}
	split := itemblocks.Split(edited)
	for _, id := range []string{atOnce, alone} {
		texts := currentBlockTexts(t, database.Pool, id)
		if len(texts) != len(split) {
			t.Fatalf("%s holds %d current blocks, want the %d of its body's split", id, len(texts), len(split))
		}
		for position, text := range texts {
			if text == nil || *text != split[position].Text {
				t.Errorf("block %d of %s records %v at the revision that last changed it, want its body's split's %q", position, id, text, split[position].Text)
			}
		}
	}
	if got, want := movedPostIndex(t, database.Pool, atOnce), movedPostIndex(t, database.Pool, alone); !slices.Equal(got, want) {
		t.Errorf("the base's index and the arm at once leave %s with the index\n%s\nwhere each alone leaves %s with\n%s",
			atOnce, strings.Join(got, "\n"), alone, strings.Join(want, "\n"))
	}
}
