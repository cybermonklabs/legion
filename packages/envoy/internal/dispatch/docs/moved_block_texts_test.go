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

	"github.com/sjawhar/envoy/internal/dispatch/events"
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
// one the copy queued, apart from the revisions the comment's own index records.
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
// replaces kept in post_body_history first, and indexes nothing: the edit leaves the message owed
// its block index, as an edit the base's route did not index does.
func writeBaseEdit(t *testing.T, database *store.Store, id, body string) {
	t.Helper()
	keepBaseBody(t, database.Pool, id)
	movedExec(t, database.Pool, `update messages set body = $2, edited_at = now() where id = $1`, id, body)
}

// keepBaseBody keeps the body message id has now in post_body_history. The base writes it in a
// statement of its own, before the one that changes the body, and the bridge reads the comment's
// body at that moment.
func keepBaseBody(t *testing.T, q movedExecer, id string) {
	t.Helper()
	movedExec(t, q, `
		insert into post_body_history (message_id, body, edited_by)
		select id, body, '{"kind":"user","id":"alice"}' from messages where id = $1`, id)
}

// deleteBaseMessage deletes message id as the base's message route does: the body it clears kept
// in post_body_history, the delete mark and the empty body written.
func deleteBaseMessage(t *testing.T, q movedExecer, id string) {
	t.Helper()
	keepBaseBody(t, q, id)
	movedExec(t, q, `
		update messages set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1`, id)
}

// reconcileMovedPosts runs one moved posts' tick of service, failing t on its error, and answers how
// many copied posts it marked owed their windows.
func reconcileMovedPosts(t *testing.T, service *Service) int {
	t.Helper()
	owed, err := service.ReconcileMovedPosts(context.Background())
	if err != nil {
		t.Fatalf("moved posts' tick: %v", err)
	}
	return owed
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

// TestTheDrainRecordsTheTextsTheCopyQueued: the copy queues revision 1 of each post the base
// indexed, and the drain records each block's text of it: of a post the base edits after the copy
// from the text its edit kept, none of a post deleted since, and none, with one WARN line, of a post
// whose stored texts give no body of the queued sum. It leaves the queue empty, and a write of the
// base after the copy queues nothing. A drain whose context ended records nothing and leaves the
// posts to the next run.
//
// If this test fails because it is brittle, delete it.
func TestTheDrainRecordsTheTextsTheCopyQueued(t *testing.T) { //nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
	const body = "# First\n\nThe body at the migration.\n\n# Second\n\nThe second section."
	database := openMovedPostsBase(t)
	kept, edited, deleted, unmatched := movedID(71), movedID(72), movedID(73), movedID(74)
	for _, id := range []string{kept, edited, deleted, unmatched} {
		writeIndexedBaseMessage(t, database, id, body)
	}
	migrateMovedPosts(t, database)
	for _, id := range []string{kept, edited, deleted, unmatched} {
		if queued, recorded := queuedRevisions(t, database.Pool, id), recordedTexts(t, database.Pool, id, 1); !slices.Equal(queued, []int{1}) || recorded != 0 {
			t.Fatalf("after the copy %s queues the revisions %v and records %d texts, want revision 1 queued and no text", id, queued, recorded)
		}
	}
	editBaseMessage(t, database, edited, strings.Replace(body, "The second section.", "The second section, edited by the base.", 1))
	deleteBaseMessage(t, database.Pool, deleted)
	movedExec(t, database.Pool, `update comment_block_texts_owed set body_sha256 = repeat('0', 64) where comment_id = $1`, unmatched)
	for id, want := range map[string][]int{edited: {1}, deleted: nil} {
		if queued := queuedRevisions(t, database.Pool, id); !slices.Equal(queued, want) {
			t.Errorf("the base's write after the copy leaves the revisions %v of %s queued, want %v", queued, id, want)
		}
	}

	ended, cancel := context.WithDeadline(context.Background(), time.Now())
	defer cancel()
	if drained, err := DrainCopiedBlockTexts(ended, database.Pool); !errors.Is(err, context.DeadlineExceeded) || drained != 0 {
		t.Errorf("the drain under an ended context answered %d revisions (%v), want none and the context's error", drained, err)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	if drained, err := DrainCopiedBlockTexts(context.Background(), database.Pool); err != nil || drained != 3 {
		t.Errorf("the drain answered %d revisions (%v), want the three queued", drained, err)
	}
	for _, id := range []string{kept, edited, deleted, unmatched} {
		if queued := queuedRevisions(t, database.Pool, id); len(queued) != 0 {
			t.Errorf("after the drain the revisions %v of %s stay queued, want none", queued, id)
		}
	}
	for _, id := range []string{kept, edited} {
		if recorded := recordedTexts(t, database.Pool, id, 1); recorded != 4 {
			t.Errorf("the drain recorded %d texts of %s, want one for each of its 4 blocks", recorded, id)
		}
		if got := secondSectionText(t, database.Pool, id, 1); got == nil || *got != "The second section." {
			t.Errorf("the second section of %s reads %v at revision 1, want the copied body's text", id, got)
		}
	}
	for _, id := range []string{deleted, unmatched} {
		if recorded := recordedTexts(t, database.Pool, id, 1); recorded != 0 {
			t.Errorf("the drain recorded %d texts of %s, want none", recorded, id)
		}
	}
	if warned := recordsAt(records, slog.LevelWarn, "comment", unmatched); len(warned) != 1 {
		t.Errorf("the drain logged %d WARN lines naming the post it found no body of, want one", len(warned))
	}
}

// TestTheDrainLetsGoOfAnIssueWhileAnotherOfItsBatchIsHeld covers one held owner and four
// staggered holders. The writer on the first owner finishes within one second, and the drain
// records every queued post after the holders release their locks.
func TestTheDrainLetsGoOfAnIssueWhileAnotherOfItsBatchIsHeld(t *testing.T) {
	t.Parallel()
	for _, releases := range [][]time.Duration{{1460 * time.Millisecond}, {
		370 * time.Millisecond, 760 * time.Millisecond, 1090 * time.Millisecond, 1460 * time.Millisecond,
	}} {
		t.Run(fmt.Sprintf("%d holders", len(releases)), func(t *testing.T) {
			ctx := testwait.Context(t)
			database := openMovedPostsBase(t)
			var posts []string
			for index := 0; index <= len(releases); index++ {
				issue := fmt.Sprintf("MOVED-%d", index+1)
				if index > 0 {
					movedExec(t, database.Pool, `
						insert into issues (key, project_key, number, title, created_by, rank)
						values ($1, 'MOVED', $2, 'More moved posts', '{"kind":"user","id":"alice"}', $3)`,
						issue, index+1, fmt.Sprintf("U%04d", index+1))
				}
				post := movedID(91 + index)
				posts = append(posts, post)
				movedExec(t, database.Pool, `
					insert into messages (id, issue_key, author, body)
					values ($1, $2, '{"kind":"user","id":"alice"}', $3)`, post, issue, twoSections)
				indexBaseMessage(t, database, post, true)
			}
			migrateMovedPosts(t, database)
			var order []string
			if err := database.Pool.QueryRow(ctx, `
				select array_agg(key order by hashtext('issue:' || key)) from issues where project_key = 'MOVED'`).Scan(&order); err != nil {
				t.Fatal(err)
			}
			holders := make([]pgx.Tx, len(releases))
			for index := range holders {
				holder, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = holder.Rollback(ctx) }()
				if err := store.LockOwner(ctx, holder, store.IssueOwner(order[index+1])); err != nil {
					t.Fatal(err)
				}
				holders[index] = holder
			}
			type drain struct {
				revisions int
				err       error
			}
			drained := make(chan drain, 1)
			go func() {
				revisions, err := DrainCopiedBlockTexts(ctx, database.Pool)
				drained <- drain{revisions, err}
			}()
			storetest.WaitForLockWaiters(t, holders[0], 1)
			released := make(chan error, len(holders))
			began := time.Now()
			for index, holder := range holders {
				go func() {
					time.Sleep(time.Until(began.Add(releases[index])))
					released <- holder.Rollback(ctx)
				}()
			}
			err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `set local lock_timeout = '1s'`); err != nil {
					return err
				}
				return store.LockOwner(ctx, tx, store.IssueOwner(order[0]))
			})
			waited := time.Since(began)
			t.Logf("the first owner's writer waited %s with %d holders", waited, len(holders))
			if err != nil || waited >= time.Second {
				t.Errorf("the first owner's writer waited %s (%v), want less than one second", waited, err)
			}
			for range holders {
				if err := testwait.Receive(t, "a holder to release its owner", released); err != nil {
					t.Fatal(err)
				}
			}
			if got := testwait.Receive(t, "the drain to end", drained); got.err != nil || got.revisions != len(posts) {
				t.Errorf("the drain answered %d revisions (%v), want %d", got.revisions, got.err, len(posts))
			}
			for _, post := range posts {
				if recorded := recordedTexts(t, database.Pool, post, 1); recorded != 4 {
					t.Errorf("the drain recorded %d texts of %s, want 4", recorded, post)
				}
			}
		})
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
	database := openMovedPostsBase(t)
	post := movedID(81)
	writeIndexedBaseMessage(t, database, post, twoSections)
	migrateMovedPosts(t, database)
	// The tick marks no old post while an embedding waits, and the issue of these posts has one.
	embedPendingBatch(t, database, &countedEmbedder{texts: map[string]int{}})
	movedExec(t, database.Pool, `
		insert into duty_passes (lease, boundary, period_ns) values ($1, now() + interval '1 hour', $2)`,
		BlockIndexLease, BlockIndexReconcileInterval.Nanoseconds())

	service, records := recordedProcess(t, database)
	leases := storetest.Leases(t, database.Pool)
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		service.RunBlockIndexReconciliation(ctx, leases, 0)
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
