//go:build testhooks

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

	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

func recordedTexts(t *testing.T, q store.Queryer, post string, revision int) int {
	t.Helper()
	var recorded int
	if err := q.QueryRow(context.Background(), `
		select count(*) from comment_block_texts where comment_id = $1 and revision = $2`, post, revision).Scan(&recorded); err != nil {
		t.Fatalf("count the recorded block texts of %s at revision %d: %v", post, revision, err)
	}
	return recorded
}

func editBaseMessage(t *testing.T, database *store.Store, id, body string) {
	t.Helper()
	writeBaseEdit(t, database, id, body)
	indexBaseMessage(t, database, id, false)
}

func writeBaseEdit(t *testing.T, database *store.Store, id, body string) {
	t.Helper()
	keepBaseBody(t, database.Pool, id)
	movedExec(t, database.Pool, `update messages set body = $2, edited_at = now() where id = $1`, id, body)
}

func keepBaseBody(t *testing.T, q movedExecer, id string) {
	t.Helper()
	movedExec(t, q, `
		insert into post_body_history (message_id, body, edited_by)
		select id, body, '{"kind":"user","id":"alice"}' from messages where id = $1`, id)
}

func deleteBaseMessage(t *testing.T, q movedExecer, id string) {
	t.Helper()
	keepBaseBody(t, q, id)
	movedExec(t, q, `
		update messages set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1`, id)
}

func reconcileMovedPosts(t *testing.T, service *Service) int {
	t.Helper()
	owed, err := service.ReconcileMovedPosts(context.Background())
	if err != nil {
		t.Fatalf("moved posts' tick: %v", err)
	}
	return owed
}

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
// from the text its edit kept, none of a post deleted since, none of a post whose stored texts give
// no body of the queued sum, and none of a block whose stored hash fits no block of the body. One
// WARN line counts the blocks of the last two, and a drain that records every text logs none. It
// leaves the queue empty, and a write of the base after the copy queues nothing. A drain whose
// context ended records nothing and leaves the posts to the next run.
//
// If this test fails because it is brittle, delete it.
func TestTheDrainRecordsTheTextsTheCopyQueued(t *testing.T) { //nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
	const body = "# First\n\nThe body at the migration.\n\n# Second\n\nThe second section."
	database := openMovedPostsBase(t)
	kept, edited, deleted, unmatched, recut := movedID(71), movedID(72), movedID(73), movedID(74), movedID(75)
	for _, id := range []string{kept, edited, deleted, unmatched, recut} {
		writeIndexedBaseMessage(t, database, id, body)
	}
	migrateMovedPosts(t, database)
	for _, id := range []string{kept, edited, deleted, unmatched, recut} {
		if queued, recorded := queuedRevisions(t, database.Pool, id), recordedTexts(t, database.Pool, id, 1); !slices.Equal(queued, []int{1}) || recorded != 0 {
			t.Fatalf("after the copy %s queues the revisions %v and records %d texts, want revision 1 queued and no text", id, queued, recorded)
		}
	}
	editBaseMessage(t, database, edited, strings.Replace(body, "The second section.", "The second section, edited by the base.", 1))
	deleteBaseMessage(t, database.Pool, deleted)
	movedExec(t, database.Pool, `update comment_block_texts_owed set body_sha256 = repeat('0', 64) where comment_id = $1`, unmatched)
	movedExec(t, database.Pool, `
		update comment_block_texts_owed set blocks = jsonb_set(blocks, '{0,text_sha256}', to_jsonb(repeat('0', 64))) where comment_id = $1`, recut)
	movedExec(t, database.Pool, `create table queued_again as select * from comment_block_texts_owed where comment_id = $1`, kept)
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
	if drained, err := DrainCopiedBlockTexts(context.Background(), database.Pool); err != nil || drained != 4 {
		t.Errorf("the drain answered %d revisions (%v), want the four queued", drained, err)
	}
	for _, id := range []string{kept, edited, deleted, unmatched, recut} {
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
	if recorded := recordedTexts(t, database.Pool, recut, 1); recorded != 3 {
		t.Errorf("the drain recorded %d texts of %s, want its 3 blocks whose hash fits", recorded, recut)
	}
	warned := recordsAt(records, slog.LevelWarn, "comments", fmt.Sprint([]string{unmatched, recut}))
	if all := recordsAt(records, slog.LevelWarn, "", ""); len(all) != 1 || len(warned) != 1 {
		t.Fatalf("the drain logged %d WARN lines, %d of them naming the two posts, want one line for both", len(all), len(warned))
	}
	for key, want := range map[string]string{"blocks": "5", "posts": "2"} {
		if len(recordsAt(records, slog.LevelWarn, key, want)) != 1 {
			t.Errorf("the WARN line does not say %s=%s", key, want)
		}
	}
	movedExec(t, database.Pool, `insert into comment_block_texts_owed select * from queued_again`)
	if drained, err := DrainCopiedBlockTexts(context.Background(), database.Pool); err != nil || drained != 1 {
		t.Errorf("the drain of a post that fits answered %d revisions (%v), want one", drained, err)
	}
	if all := recordsAt(records, slog.LevelWarn, "", ""); len(all) != 1 {
		t.Errorf("a drain that recorded every text logged %d more WARN lines, want none", len(all)-1)
	}
}

// copiedPostsOfIssues copies count queued posts, each of an issue of its own.
func copiedPostsOfIssues(t *testing.T, count int) (*store.Store, []string) {
	t.Helper()
	database := openMovedPostsBase(t)
	var posts []string
	for index := range count {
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
	return database, posts
}

func requireDrained(t *testing.T, database *store.Store, posts []string, revisions int, err error) {
	t.Helper()
	if err != nil || revisions != len(posts) {
		t.Errorf("the drain answered %d revisions (%v), want %d", revisions, err, len(posts))
	}
	for _, post := range posts {
		if recorded := recordedTexts(t, database.Pool, post, 1); recorded != 4 {
			t.Errorf("the drain recorded %d texts of %s, want 4", recorded, post)
		}
	}
}

// TestTheDrainLetsGoOfAnIssueWhileAnotherOfItsBatchIsHeld covers one held owner and four holders. A
// writer on the free owner of the batch ends while each of them still holds its own, and the drain
// records every queued post once they let go, each when the drain waits for it.
func TestTheDrainLetsGoOfAnIssueWhileAnotherOfItsBatchIsHeld(t *testing.T) {
	t.Parallel()
	for _, count := range []int{1, 4} {
		t.Run(fmt.Sprintf("%d holders", count), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database, posts := copiedPostsOfIssues(t, count+1)
			var order []string
			if err := database.Pool.QueryRow(ctx, `
				select array_agg(key order by hashtext('issue:' || key)) from issues where project_key = 'MOVED'`).Scan(&order); err != nil {
				t.Fatal(err)
			}
			var held []pgx.Tx
			for _, issue := range order[1:] {
				holder, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = holder.Rollback(ctx) }()
				if err := store.LockOwner(ctx, holder, store.IssueOwner(issue)); err != nil {
					t.Fatal(err)
				}
				held = append(held, holder)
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
			for first := true; len(held) > 0; first = false {
				waited := testwait.Until(t, "the drain to wait for an owner that is held", func() (int, bool) {
					for index, holder := range held {
						waiting, err := storetest.LockWaiters(ctx, holder)
						if err != nil {
							t.Fatal(err)
						}
						if waiting > 0 {
							return index, true
						}
					}
					return 0, false
				})
				if first {
					if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
						return store.LockOwner(ctx, tx, store.IssueOwner(order[0]))
					}); err != nil {
						t.Errorf("the writer on the free owner: %v", err)
					}
				}
				if err := held[waited].Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				held = slices.Delete(held, waited, waited+1)
			}
			got := testwait.Receive(t, "the drain to end", drained)
			requireDrained(t, database, posts, got.revisions, got.err)
		})
	}
}

// TestTheDrainTakesFewerPostsAfterABatchThatWasStopped makes each text cost so much that five posts do
// not fit in the time that a step may keep its locks, and one does. A server with no migrate step of its
// own does not start where the drain gives up.
func TestTheDrainTakesFewerPostsAfterABatchThatWasStopped(t *testing.T) {
	t.Parallel()
	database, posts := copiedPostsOfIssues(t, 5)
	movedExec(t, database.Pool, `
		create function slow_text() returns trigger language plpgsql as $$
		begin
			perform pg_sleep(0.04);
			return new;
		end $$;
		create trigger slow_text before insert on comment_block_texts for each row execute function slow_text()`)
	limits := database.Pool.TurnLimits()
	limits.Hold = quickHold
	database.Pool.SetTurnLimitsForTest(limits)
	revisions, err := DrainCopiedBlockTexts(testwait.Context(t), database.Pool)
	requireDrained(t, database, posts, revisions, err)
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
	embedPendingBatch(t, embedqueue.DevDepsForTest(database))
	movedExec(t, database.Pool, `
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
