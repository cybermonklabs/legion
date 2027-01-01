package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheSearchItemsDrainSizesItsBatchesByTheirTime(t *testing.T) {
	t.Parallel()
	fast := SearchItemsQueueBatchTarget/2 - time.Millisecond
	for _, row := range []struct {
		name         string
		asked, taken int
		held         time.Duration
		want         int
	}{
		{"a fast full batch doubles", 1, 1, fast, 2},
		{"a fast full batch stops at the most", 300, 300, fast, SearchItemsQueueBatch},
		{"a full batch of ordinary rows keeps the most", SearchItemsQueueBatch, SearchItemsQueueBatch, fast, SearchItemsQueueBatch},
		{"a full batch near the target keeps its size", 40, 40, SearchItemsQueueBatchTarget, 40},
		{"a full batch past the target shrinks", 500, 500, 2 * SearchItemsQueueBatchTarget, 250},
		{"a fast short batch keeps the size", 64, 3, fast, 64},
		{"an empty batch keeps the size", 64, 0, 0, 64},
		{"a short batch past the target shrinks from what it took", 500, 100, 2 * SearchItemsQueueBatchTarget, 50},
		{"a single row past the target stays at one", 1, 1, 10 * SearchItemsQueueBatchTarget, 1},
		{"a single row past the target shrinks the most", 500, 1, 10 * SearchItemsQueueBatchTarget, 1},
	} {
		if next := nextSearchItemsQueueBatch(row.asked, row.taken, row.held); next != row.want {
			t.Errorf("%s: after a batch that asked for %d rows, took %d and held the lock for %s the next asks for %d, want %d",
				row.name, row.asked, row.taken, row.held, next, row.want)
		}
	}
}

func searchItemsTheLimitEnds(t *testing.T, most int, comments ...string) *Store {
	t.Helper()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedSearchItemsProject(t, database)
	seedSearchItemsIssue(t, database, 1, "The comments' issue")
	drainSearchItems(t, database)
	seedSearchItemsExec(t, database, "the limit", fmt.Sprintf(`
		create function limit_ends_a_batch() returns trigger language plpgsql as $$
		begin
			if (select count(*) from written where text like 'slow%%') > %d then
				raise exception 'canceling statement due to statement timeout' using errcode = 'query_canceled';
			end if;
			return null;
		end $$;
		create trigger limit_ends_a_batch after insert on search_items
			referencing new table as written for each statement execute function limit_ends_a_batch()`, most))
	seedSearchItemsExec(t, database, "the comments", `insert into comments (issue_key, author, body)
		select 'SRCH-1', $1, body from unnest($2::text[]) with ordinality as c (body, n) order by n`, searchItemsAlice, comments)
	return database
}

func queuedSearchItems(t *testing.T, store *Store) (texts []string) {
	t.Helper()
	if err := store.Pool.QueryRow(testwait.Context(t), `select coalesce(array_agg(c.body order by q.id), '{}')
		from search_items_queue q join comments c on q.kind = 'comment' and c.id::text = q.item_id`).Scan(&texts); err != nil {
		t.Fatalf("read the queue's comments: %v", err)
	}
	return texts
}

// The queue is almost empty most of the time, so a backlog can follow statistics that say one row.
// A batch then still reads each waiting row a few times at most, and not again for each row it takes.
// The queue holds and loses an earlier backlog before its statistics are taken, so that they say one
// row in the pages of many: with one page PostgreSQL hashes a list of the batch's ids and reads the
// queue twice, whichever way the batch takes its rows.
//
// Negative control: a batch that deletes the ids in (select id ... order by id limit n) reads the
// backlog again for each row it takes, far past the bound.
func TestABatchReadsABacklogOnceWhenTheQueueWasAnalyzedAlmostEmpty(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	const backlog, readsOfEachRow = 2_000, 4
	const fill = `insert into search_items_queue (kind, item_id) select 'comment', gen_random_uuid()::text from generate_series(1, $1::int)`
	seedSearchItemsExec(t, database, "no autovacuum of the queue", `alter table search_items_queue set (autovacuum_enabled = false)`)
	seedSearchItemsExec(t, database, "an earlier backlog", fill, backlog)
	seedSearchItemsExec(t, database, "its drain", `delete from search_items_queue`)
	seedSearchItemsExec(t, database, "one row", fill, 1)
	seedSearchItemsExec(t, database, "the queue's statistics", `vacuum analyze search_items_queue`)
	seedSearchItemsExec(t, database, "the backlog", fill, backlog)
	const oldestBehind = `select id from search_items_queue order by id offset $1 limit 1`
	var next, left int64
	if err := database.Pool.QueryRow(ctx, oldestBehind, SearchItemsQueueBatch).Scan(&next); err != nil {
		t.Fatalf("read the first row behind a batch: %v", err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	before := rowsReadOf(t, ctx, tx, "search_items_queue")
	batch, err := DrainSearchItemsQueueIn(ctx, tx, versions.HeadForm, true, SearchItemsAsk{Rows: SearchItemsQueueBatch})
	if err != nil || batch.Taken != SearchItemsQueueBatch {
		t.Fatalf("a batch took %d rows (%v), want %d", batch.Taken, err, SearchItemsQueueBatch)
	}
	read := rowsReadOf(t, ctx, tx, "search_items_queue") - before
	if read < SearchItemsQueueBatch || read > readsOfEachRow*backlog {
		t.Errorf("a batch of %d read %d rows of a queue of %d, want at least the batch and at most %d", SearchItemsQueueBatch, read, backlog+1, readsOfEachRow*backlog)
	}
	if err := tx.QueryRow(ctx, oldestBehind, 0).Scan(&left); err != nil {
		t.Fatalf("read the oldest row the batch left: %v", err)
	}
	if left != next {
		t.Errorf("the oldest row left is %d, want %d: a batch takes the oldest rows", left, next)
	}
}

// The limit ends a batch of twelve rows, and no batch of eight. A batch of the most rows fails however
// often it runs, and the drain that begins with such a batch empties the queue. A trigger raises the
// limit's error (searchItemsTheLimitEnds), since a real limit short enough for a test also ends other
// statements on a busy machine.
func TestTheSearchItemsDrainGoesOnWithFewerRowsAfterTheLimitEndedABatch(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := searchItemsTheLimitEnds(t, 8, strings.Split(strings.Repeat("slow,", 11)+"slow", ",")...)
	for attempt := range 2 {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		batch, err := DrainSearchItemsQueueIn(ctx, tx, versions.HeadForm, true, SearchItemsAsk{Rows: SearchItemsQueueBatch})
		_ = tx.Rollback(ctx)
		if err == nil || ReadCancellation(ctx, err) != TimedOut || batch.Taken != 12 {
			t.Fatalf("control: attempt %d of a full batch took %d rows and answered %v, want 12 rows and the statement_timeout", attempt+1, batch.Taken, err)
		}
	}
	if queued := queuedSearchItems(t, database); len(queued) != 12 {
		t.Fatalf("control: after two full batches the queue holds %d rows, want 12", len(queued))
	}

	database.searchItemsQueueRows.Store(SearchItemsQueueBatch)
	if drained, err := database.DrainSearchItemsQueue(ctx, versions.HeadForm); err != nil || drained != 12 {
		t.Fatalf("the drain took %d rows (%v), want 12", drained, err)
	}
	if queued := queuedSearchItems(t, database); len(queued) != 0 {
		t.Errorf("after the drain the queue holds %d rows, want none", len(queued))
	}
	requireSearchItems(t, storedSearchItems(t, database), expectedSearchItems(t, database))
}

// A row that the limit ends even alone moves behind the others, so they are written, and the error
// names its item. It leaves the size at one row, from the most too. Once it can be written, the next
// drain writes it.
func TestARowThatCannotBeWrittenAloneLetsTheRowsBehindItGo(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := searchItemsTheLimitEnds(t, 0, "slow", "first", "second")
	slow := searchItemsComment(t, database, "slow")
	for _, step := range []struct {
		drained int
		queue   []string
	}{{0, []string{"first", "second", "slow"}}, {2, []string{"slow"}}, {0, []string{"slow"}}} {
		drained, err := database.DrainSearchItemsQueue(ctx, versions.HeadForm)
		requireOnlySlowRowEnded(t, ctx, err, slow)
		if queued := queuedSearchItems(t, database); drained != step.drained || fmt.Sprint(queued) != fmt.Sprint(step.queue) {
			t.Fatalf("the drain took %d rows and left the queue %v, want %d and %v", drained, queued, step.drained, step.queue)
		}
		if size := database.searchItemsQueueRows.Load(); size != 1 {
			t.Errorf("after the limit ended the row alone the next batch asks for %d rows, want 1", size)
		}
		database.searchItemsQueueRows.Store(SearchItemsQueueBatch)
	}
	seedSearchItemsExec(t, database, "the end of the limit", `drop trigger limit_ends_a_batch on search_items`)
	if drained, err := database.DrainSearchItemsQueue(ctx, versions.HeadForm); err != nil || drained != 1 {
		t.Fatalf("once the row can be written the drain took %d rows (%v), want 1", drained, err)
	}
	requireSearchItems(t, storedSearchItems(t, database), expectedSearchItems(t, database))
}

func TestADrainWhoseCallerLeftLeavesTheQueueAndTheSizeAsTheyWere(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		asked int64
	}{
		{"a batch of every row", SearchItemsQueueBatch},
		{"a batch of the slow row alone", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, leave := context.WithCancel(testwait.Context(t))
			defer leave()
			database := searchItemsTheLimitEnds(t, 0, "slow", "first", "second")
			process := storeWithPool(t, database.Pool.Config().ConnString(), func(config *pgxpool.Config) {
				config.ConnConfig.Tracer = leavingCaller{leave}
			})
			process.searchItemsQueueRows.Store(row.asked)
			drained, err := process.DrainSearchItemsQueue(ctx, versions.HeadForm)
			if drained != 0 || ReadCancellation(ctx, err) != CallerLeft {
				t.Fatalf("the drain took %d rows and answered %v, want none and the cancelled statement's error", drained, err)
			}
			if size := process.searchItemsQueueRows.Load(); size != row.asked {
				t.Errorf("after its caller left the next batch asks for %d rows, want %d", size, row.asked)
			}
			if queued := queuedSearchItems(t, database); fmt.Sprint(queued) != "[slow first second]" {
				t.Errorf("after its caller left the queue holds %v, want [slow first second]", queued)
			}
		})
	}
}

// Two processes drain one queue, and the second waits for the search items lock while the limit ends
// the first one's batch of the row that cannot be written. The first moves the row before it lets
// the lock go, so the second takes the rows behind it. The test holds that lock until both wait for
// it, and PostgreSQL gives it to them in the order they came. A move reaches the row 100 ms after it
// starts.
//
// Negative control: in those 100 ms of a move after the batch's transaction, the second process's
// batch takes the row that cannot be written, and that process writes neither row behind it.
func TestTheMoveOfARowThatCannotBeWrittenIsNotLostToAnotherProcess(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := searchItemsTheLimitEnds(t, 0, "slow", "first", "second")
	seedSearchItemsExec(t, database, "the slow move", `
		create function slow_queue_move() returns trigger language plpgsql as 'begin perform pg_sleep(0.1); return null; end';
		create trigger slow_queue_move before update on search_items_queue for each statement execute function slow_queue_move()`)
	slow := searchItemsComment(t, database, "slow")
	type drain struct {
		rows int
		err  error
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if err := lockSearchItems(ctx, holder); err != nil {
		t.Fatal(err)
	}
	startBehindTheLock := func() <-chan drain {
		t.Helper()
		process, pid := singleConnection(t, database)
		ended := make(chan drain, 1)
		go func() {
			rows, err := process.DrainSearchItemsQueue(ctx, versions.HeadForm)
			ended <- drain{rows, err}
		}()
		if early, answered := awaitBlockedBy(t, database, BackendPID(holder), pid, ended); answered {
			t.Fatalf("a drain answered %+v while another transaction held the search items lock", early)
		}
		return ended
	}
	first := startBehindTheLock()
	second := startBehindTheLock()
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	moved := testwait.Receive(t, "the first process's drain", first)
	requireOnlySlowRowEnded(t, ctx, moved.err, slow)
	passed := testwait.Receive(t, "the second process's drain", second)
	requireOnlySlowRowEnded(t, ctx, passed.err, slow)
	if moved.rows != 0 || passed.rows != 2 {
		t.Errorf("the two drains wrote %d and %d rows, want 0 and the 2 behind the one that cannot be written", moved.rows, passed.rows)
	}
	if queued := queuedSearchItems(t, database); fmt.Sprint(queued) != "[slow]" {
		t.Errorf("the queue holds %v, want the row that cannot be written alone", queued)
	}
}

func searchItemsComment(t *testing.T, store *Store, body string) (id string) {
	t.Helper()
	if err := store.Pool.QueryRow(testwait.Context(t), `select id::text from comments where body = $1`, body).Scan(&id); err != nil {
		t.Fatalf("read the comment %q: %v", body, err)
	}
	return id
}

func requireOnlySlowRowEnded(t *testing.T, ctx context.Context, err error, comment string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "comment "+comment+" alone, which now waits at the queue's end") || ReadCancellation(ctx, err) != TimedOut {
		t.Fatalf("the drain answered %v, want the statement_timeout, the name of the comment %s and its move", err, comment)
	}
}

// The store's clock stands still, so each batch holds the lock for no time, however slow the machine.
func TestTheSearchItemsDrainKeepsItsSizeForShortRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	database.locking.Clock = clocktest.New(time.Unix(0, 0).UTC())
	seedSearchItemsProject(t, database)
	seedSearchItemsIssue(t, database, 1, "The comments' issue")
	comments := func(count int) {
		t.Helper()
		seedSearchItemsExec(t, database, "the comments", `insert into comments (issue_key, author, body) select 'SRCH-1', $1, 'comment ' || n from generate_series(1, $2::int) n`, searchItemsAlice, count)
	}
	drain := func(rows, batches int) {
		t.Helper()
		var before, after int
		transactions := `select count(distinct xmin::text) from search_items`
		if err := database.Pool.QueryRow(ctx, transactions).Scan(&before); err != nil {
			t.Fatal(err)
		}
		drained, err := database.DrainSearchItemsQueue(ctx, versions.HeadForm)
		if err != nil || drained != rows {
			t.Fatalf("the drain took %d rows (%v), want %d", drained, err, rows)
		}
		if err := database.Pool.QueryRow(ctx, transactions).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if after-before != batches {
			t.Errorf("%d short rows drained in %d batches, want %d", rows, after-before, batches)
		}
	}
	comments(510)
	drain(511, 9)
	comments(600)
	drain(600, 2)
}

// A batch's time starts once it holds the search items lock, so a wait behind another writer leaves
// the size to grow. The store's clock moves only while the batch waits.
//
// Negative control: a time that starts before the lock reads a minute, and the next batch asks for
// one row.
func TestAWaitForTheSearchItemsLockIsNoPartOfABatchsTime(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedSearchItemsProject(t, database)
	seedSearchItemsIssue(t, database, 1, "The comments' issue")
	drainSearchItems(t, database)
	seedSearchItemsExec(t, database, "the comments", `insert into comments (issue_key, author, body) select 'SRCH-1', $1, 'comment ' || n from generate_series(1, 8) n`, searchItemsAlice)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if err := lockSearchItems(ctx, holder); err != nil {
		t.Fatal(err)
	}
	worker, pid := singleConnection(t, database)
	fake := clocktest.New(time.Unix(0, 0).UTC())
	worker.locking.Clock = fake
	worker.searchItemsQueueRows.Store(8)
	type batch struct {
		taken      int
		more, held bool
		err        error
	}
	ended := make(chan batch, 1)
	go func() {
		taken, more, held, err := worker.TryDrainSearchItemsQueue(ctx, versions.HeadForm)
		ended <- batch{taken, more, held, err}
	}()
	if early, answered := awaitBlockedBy(t, database, BackendPID(holder), pid, ended); answered {
		t.Fatalf("the batch answered %+v while another transaction held the search items lock", early)
	}
	fake.Advance(time.Minute)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := testwait.Receive(t, "the batch behind the lock", ended), (batch{taken: 8, more: true, held: true}); got != want {
		t.Fatalf("the batch answered %+v, want %+v", got, want)
	}
	if size := worker.searchItemsQueueRows.Load(); size != 16 {
		t.Errorf("after a batch of 8 rows that waited a minute for the lock the next asks for %d, want 16", size)
	}
}
