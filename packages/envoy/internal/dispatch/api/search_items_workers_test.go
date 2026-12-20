package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/envoy/poolguard"
)

// searchWorkerStatements counts the worker-key tries and shared-lock takes sent by one
// process's pool, so a skipped tick cannot conceal a statement queued behind another worker.
type searchWorkerStatements struct {
	tries, takes atomic.Int64
}

func (s *searchWorkerStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	switch {
	case strings.Contains(data.SQL, "pg_try_advisory_xact_lock"):
		s.tries.Add(1)
	case strings.Contains(data.SQL, "hashtext('dispatch-search-items')"):
		s.takes.Add(1)
	}
	return ctx
}

func (s *searchWorkerStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// searchWorkerProcess is one server process's search items worker on a test's database: a pool
// of its own, as a second server process has one (storetest.SecondProcess), whose backends
// pg_stat_activity names by application, and whose statements statements counts.
type searchWorkerProcess struct {
	application string
	database    *store.Store
	statements  *searchWorkerStatements
	stop        func()
}

func newSearchWorkerProcess(t *testing.T, database *store.Store, application string) *searchWorkerProcess {
	t.Helper()
	statements := &searchWorkerStatements{}
	process := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, statements)
		config.ConnConfig.RuntimeParams["application_name"] = application
	})
	return &searchWorkerProcess{application: application, database: process, statements: statements}
}

// start runs run, the worker loop or one drain of its, until stop is called or the test ends
// (startSearchItemsWorker). A held batch runs as one drain, so that once its backend is ended the
// same process's next tick does not take its place.
func (p *searchWorkerProcess) start(t *testing.T, run func(context.Context, *store.Store)) {
	p.stop = startSearchItemsWorker(t, p.database, run)
}

// blockedSearchWorkerBackend is the backend of application's pool that queues behind holder's,
// or 0 while none does. pg_blocking_pids reads the lock queue pg_locks reads (lockwaittest).
func blockedSearchWorkerBackend(t *testing.T, database *store.Store, application string, holder int32) int32 {
	t.Helper()
	var pid int32
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(max(pid), 0)::int from pg_stat_activity
		 where datname = current_database() and application_name = $1 and $2::int = any(pg_blocking_pids(pid))`,
		application, holder).Scan(&pid); err != nil {
		t.Fatalf("read which backend of %s queues behind backend %d: %v", application, holder, err)
	}
	return pid
}

// waitingSearchWorkerBackends is how many backends of application's pool meet waiting, a
// condition of lockwaittest (Waiting, or WaitingOn one kind of lock).
func waitingSearchWorkerBackends(t *testing.T, database *store.Store, application, waiting string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from pg_stat_activity
		 where datname = current_database() and application_name = $1 and `+waiting, application).Scan(&count); err != nil {
		t.Fatalf("count the backends of %s that wait on a lock: %v", application, err)
	}
	return count
}

// searchWorkerWaits is how many backends of application's pool wait on a lock, and how many of
// them on an advisory lock, both counted in one statement from one read of pg_locks: two
// statements would read the lock queue at two moments, and a backend that began to wait between
// them would count as waiting on some lock and on no advisory lock.
func searchWorkerWaits(t *testing.T, database *store.Store, application string) (advisory, all int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select (count(distinct a.pid) filter (where l.locktype = 'advisory'))::int, count(distinct a.pid)::int
		  from pg_stat_activity a
		  join pg_locks l on l.pid = a.pid and not l.granted
		 where a.datname = current_database() and a.application_name = $1`, application).Scan(&advisory, &all); err != nil {
		t.Fatalf("count the backends of %s that wait on a lock: %v", application, err)
	}
	return advisory, all
}

// heldSearchItemsBatch is one process's worker batch held inside its write: it holds what a
// batch holds to its commit, the worker key and the search items lock, and its backend queues
// behind the test's transaction, which holds the row of the comment the batch writes.
type heldSearchItemsBatch struct {
	key       searchItemKey
	holder    pgx.Tx
	holderPID int32
	first     *searchWorkerProcess
	firstPID  int32
}

// holdASearchItemsBatch stores a comment and its row, holds that row for update in a transaction
// of the test's, changes the comment, and starts one process's worker. Its first batch takes the
// change's queue row, reads the comment and queues behind the test's transaction to write the
// row. It answers once that batch's backend queues there.
func holdASearchItemsBatch(t *testing.T, database *store.Store) *heldSearchItemsBatch {
	t.Helper()
	ctx := context.Background()
	key := searchItemKey{"comment", uuid.NewString()}
	searchItemsCommit(t, database, "store the comment whose row the test holds",
		[]searchItemsStatement{insertSearchComment(key.id, "A comment whose row the test holds.")})
	drainSearchItems(t, ctx, database)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the comment's row: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	var holderPID int32
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
		t.Fatalf("read the holding transaction's backend: %v", err)
	}
	locked, err := holder.Exec(ctx, `select 1 from search_items where kind = $1 and id = $2 for update`, key.kind, key.id)
	if err != nil || locked.RowsAffected() != 1 {
		t.Fatalf("hold the comment's row of search_items: locked %d rows, %v; want 1", locked.RowsAffected(), err)
	}
	searchItemsCommit(t, database, "change the comment whose row the test holds", []searchItemsStatement{
		searchItemsSQL(`update comments set body = $2, edited_at = now() where id = $1`, key.id, "A comment whose row the test holds, changed."),
	})
	first := newSearchWorkerProcess(t, database, "search-worker-first")
	first.start(t, drainSearchItemsQueue)
	firstPID := testwait.Until(t, "the first process's worker batch to queue behind the test's hold of the comment's row", func() (int32, bool) {
		pid := blockedSearchWorkerBackend(t, database, first.application, holderPID)
		return pid, pid != 0
	})
	return &heldSearchItemsBatch{key: key, holder: holder, holderPID: holderPID, first: first, firstPID: firstPID}
}

// release commits the test's transaction, so the comment's row is free.
func (h *heldSearchItemsBatch) release(t *testing.T) {
	t.Helper()
	if err := h.holder.Commit(context.Background()); err != nil {
		t.Fatalf("let the comment's row go: %v", err)
	}
}

// Two processes' search items workers on one database never queue on each other. One process's
// batch holds the worker key and the search items lock and stands inside its write
// (holdASearchItemsBatch). The other process's worker, started then, tries for the worker key at
// each tick, finds it taken and ends the tick: it sends three tries, so two of its ticks have
// ended, it never sends the take of the search items lock, and none of its backends waits on a
// lock, all while the first batch still stands behind the test's hold. Once the hold goes, that
// batch writes the comment's row.
//
// Negative control: the worker as it was, each batch taking the search items lock alone and
// blocking (store.DrainSearchItemsQueue in drainSearchItemsQueue), fails here: the second
// process's first batch sends the take and queues on the lock behind the first's.
func TestASecondProcesssSearchWorkerSkipsItsTickWhileAnotherProcesssBatchRuns(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	held := holdASearchItemsBatch(t, database)
	// Unblock the held pass before its worker and pool cleanups wait for it after a failure.
	defer held.holder.Rollback(context.Background())

	second := newSearchWorkerProcess(t, database, "search-worker-second")
	second.start(t, RunSearchItemsWorker)
	type ticks struct{ tries, takes int64 }
	seen := testwait.Until(t, "the second process's worker to try for the worker key three times, or to take the search items lock",
		func() (ticks, bool) {
			seen := ticks{second.statements.tries.Load(), second.statements.takes.Load()}
			return seen, seen.tries >= 3 || seen.takes > 0
		})
	if seen.takes > 0 {
		t.Fatalf("the second process's worker sent %d takes of the search items lock while the first process's batch held it, "+
			"and %d of its backends wait on a lock; want each of its ticks to end at the worker key",
			seen.takes, waitingSearchWorkerBackends(t, database, second.application, lockwaittest.Waiting))
	}
	if waiting := waitingSearchWorkerBackends(t, database, second.application, lockwaittest.Waiting); waiting != 0 {
		t.Errorf("%d of the second process's backends wait on a lock after %d of its tries; want none", waiting, seen.tries)
	}
	if pid := blockedSearchWorkerBackend(t, database, held.first.application, held.holderPID); pid != held.firstPID {
		t.Fatalf("the first process's batch (backend %d) no longer stands behind the test's hold (backend %d stands there), "+
			"so the second process's tries may have come after it", held.firstPID, pid)
	}

	held.release(t)
	if state, ok := awaitSearchItem(t, database, held.key); !ok || !strings.Contains(state.text, "changed") {
		t.Errorf("the comment's row after the hold went is %+v (held %v); want its changed text", state, ok)
	}
}

// A batch whose process stops in the middle of it costs the queue no more than the next tick of
// another process. One process's batch stands inside its write (holdASearchItemsBatch) while the
// other process's worker skips its ticks and ten more writes, two of each kind, queue their rows.
// Then the test terminates the first process's batch's backend while the batch is still held, so
// the transaction rolls back, gives the worker key and the search items lock back, and puts back
// the queue row it took. The test lets its hold go, and from that moment the
// other process's worker brings all eleven items to the rows the live tables give them within
// 2 s.
//
// Negative control: a worker loop that ends for good at the first tick that finds the worker key
// taken leaves the eleven rows as they were.
func TestTheSearchQueueDrainsWithinItsBoundAfterTheProcessHoldingItsBatchStops(t *testing.T) {
	// Not parallel: the recovery latency is held to 2 s by the wall clock, and a parallel test's
	// load would be in it.
	ctx := context.Background()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	held := holdASearchItemsBatch(t, database)
	// Unblock the held pass before its worker and pool cleanups wait for it after a failure.
	defer held.holder.Rollback(ctx)

	second := newSearchWorkerProcess(t, database, "search-worker-second")
	second.start(t, RunSearchItemsWorker)
	testwait.Until(t, "the second process's worker to try for the worker key", func() (int64, bool) {
		tries := second.statements.tries.Load()
		return tries, tries > 0
	})
	keys := []searchItemKey{held.key}
	for _, item := range searchItemsLatencyItems(10) {
		searchItemsCommit(t, database, fmt.Sprintf("the insert of %s %s while the first process's batch is held", item.key.kind, item.key.id), item.insert)
		keys = append(keys, item.key)
	}

	var ended bool
	if err := database.Pool.QueryRow(ctx, `
		select pg_terminate_backend(pid) from pg_stat_activity
		 where datname = current_database() and pid = $1 and $2::int = any(pg_blocking_pids(pid))`,
		held.firstPID, held.holderPID).Scan(&ended); err != nil || !ended {
		t.Fatalf("end the session of the first process's batch, backend %d: ended %v, %v", held.firstPID, ended, err)
	}
	testwait.Until(t, "the first process's batch backend to leave pg_stat_activity", func() (int, bool) {
		var left int
		if err := database.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and pid = $1`, held.firstPID).Scan(&left); err != nil {
			t.Fatalf("read whether backend %d is gone: %v", held.firstPID, err)
		}
		return left, left == 0
	})
	held.first.stop()
	released := time.Now()
	held.release(t)

	ids := make([]string, 0, len(keys))
	for _, key := range keys {
		ids = append(ids, key.id)
	}
	testwait.Until(t, "the rows of the eleven items to be what the live tables give them (the items still missing)",
		func() (missing []string, ok bool) {
			want := expectedSearchItems(t, database, `where id = any($1)`, ids)
			got := storedSearchItems(t, database, `where id = any($1)`, ids)
			for key, row := range want {
				if stored, held := got[key]; !held || stored != row {
					missing = append(missing, key.kind+" "+key.id)
				}
			}
			slices.Sort(missing)
			return missing, len(want) == len(keys) && len(got) == len(want) && len(missing) == 0
		})
	took := time.Since(released)
	t.Logf("all %d items reached search_items %v after the first process's batch stopped and the hold went", len(keys), took.Round(time.Millisecond))
	if took > 2*time.Second {
		t.Errorf("the items queued while a stopped process's batch held the worker key reached search_items %v after it stopped, past the bound of 2 s", took)
	}
	if second.statements.takes.Load() == 0 {
		t.Error("the second process's worker took the search items lock in no batch, so something else drained the queue")
	}
}

// A pass must keep draining full batches without waiting for another tick. Two full batches and
// one comment more: a pass that stopped after its first full batch, or after the one batch more
// that follows a batch that took rows, leaves the end of this queue and its comments unwritten.
func TestASearchWorkerPassDrainsPastAFullBatch(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	const comments = 2*store.SearchItemsQueueBatch + 1
	searchItemsCommit(t, database, "queue more than two batches of comments", []searchItemsStatement{
		searchItemsSQL(`
			insert into comments (id, issue_key, author, body)
			select gen_random_uuid(), 'SRCH-1', $1::jsonb, 'Queued comment ' || n::text
			  from generate_series(1, $2::int) n`, searchItemsAuthorJSON, comments),
	})
	if queued := countRows(t, database, `select count(*) from search_items_queue`); queued <= 2*store.SearchItemsQueueBatch {
		t.Fatalf("the fixture queued %d rows; want more than two full batches", queued)
	}

	drainSearchItemsQueue(ctx, database)
	if queued := countRows(t, database, `select count(*) from search_items_queue`); queued != 0 {
		t.Errorf("one worker pass left %d queue rows; want none", queued)
	}
	if stored := countRows(t, database, `select count(*) from search_items where kind = 'comment'`); stored != comments {
		t.Errorf("one worker pass wrote %d comments; want %d", stored, comments)
	}
	drainSearchItemsQueue(ctx, database)
	if err := poolguard.Check(ctx); err != nil {
		t.Errorf("a completed pass or an empty pass kept its pool mark: %v", err)
	}
}

// commitDuringEachBatch commits a comment on another pool at the start of each write of
// search_items a worker batch on the pool it traces sends, for the first five batches, and counts
// those writes, so a pass always finds rows that came in during the batch before it.
type commitDuringEachBatch struct {
	t        *testing.T
	database *store.Store
	batches  int
	ids      []string
}

func (c *commitDuringEachBatch) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "insert into search_items ") {
		return ctx
	}
	c.batches++
	if c.batches <= 5 {
		id := uuid.NewString()
		searchItemsCommit(c.t, c.database, "commit a comment while a batch runs", []searchItemsStatement{insertSearchComment(id, "A comment that came in during a batch.")})
		c.ids = append(c.ids, id)
	}
	return ctx
}

func (c *commitDuringEachBatch) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A write that commits while a worker batch runs is drained by the same pass, without waiting for
// the next tick, and a pass that keeps finding such writes still ends: after its first batch that
// took rows and was not full it makes one batch more, and then stops. When two processes' ticks
// meet, the other process's try is refused while this batch runs, so without the one batch more
// such a write would wait a whole tick; without the stop, a steady stream of writes would keep the
// pass sending batches. Here a comment commits at the start of every batch's write: the pass makes
// two batches, writes the comment queued before it and the one that came in during its first
// batch, and leaves the one that came in during its second.
//
// Negative controls: a pass that drains again only after a full batch leaves the second comment
// without its row; a pass that drains on while any batch took a row makes six batches.
func TestASearchWorkerPassDrainsWhatCameInDuringItsBatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	drainSearchItems(t, ctx, database)
	first := searchItemKey{"comment", uuid.NewString()}
	searchItemsCommit(t, database, "queue the first batch's own comment", []searchItemsStatement{insertSearchComment(first.id, "The batch's own comment.")})
	during := &commitDuringEachBatch{t: t, database: database}
	worker := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, during)
	})

	drainSearchItemsQueue(ctx, worker)
	if during.batches != 2 {
		t.Fatalf("the pass made %d batches that wrote search_items while a comment came in during each; want 2, its first and one more", during.batches)
	}
	stored := storedSearchItems(t, database, `where kind = 'comment' and id = any($1)`, []string{first.id, during.ids[0], during.ids[1]})
	for _, key := range []searchItemKey{first, {"comment", during.ids[0]}} {
		if _, held := stored[key]; !held {
			t.Errorf("the pass wrote no row for comment %s", key.id)
		}
	}
	if _, held := stored[searchItemKey{"comment", during.ids[1]}]; held {
		t.Error("the pass wrote the comment that came in during its second batch; want it left for the next tick")
	}
	if queued := countRows(t, database, `select count(*) from search_items_queue`); queued != 1 {
		t.Errorf("the pass left %d queue rows; want the one comment that came in during its second batch", queued)
	}
}

// A refused database statement and a refused commit both leave the queue intact, release the
// worker lease and the caller's pool mark, and leave the session reusable. Closing the session
// instead of rolling back would conceal a lease accidentally taken for the session.
func TestASearchWorkerBatchErrorRollsBackWithoutClosingItsSession(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"try", "commit"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			ctx := poolguard.WithTransactionTracking(context.Background())
			database := storetest.Open(t)
			seedSearchItemsParent(t, database)
			drainSearchItems(t, context.Background(), database)
			key := searchItemKey{"comment", uuid.NewString()}
			searchItemsCommit(t, database, "queue the comment whose batch fails",
				[]searchItemsStatement{insertSearchComment(key.id, "The batch must not lose this comment.")})
			gate := storetest.NewStatementGate()
			worker := storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
				config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, gate)
			})
			var pid uint32
			var injected error
			failure := errors.New("refuse the worker batch's commit")
			failCtx := ctx
			if phase == "try" {
				gate.Arm(func(data pgx.TraceQueryStartData) bool {
					return strings.Contains(data.SQL, "pg_try_advisory_xact_lock")
				}, func(ctx context.Context, conn *pgx.Conn) {
					pid = conn.PgConn().PID()
					_, injected = conn.Exec(ctx, "select 1 / 0")
				})
			} else {
				failCtx = store.WithBeforeCommit(ctx, func(_ context.Context, tx pgx.Tx) error {
					pid = tx.Conn().PgConn().PID()
					return failure
				})
			}
			taken, err := worker.TryDrainSearchItemsQueue(failCtx)
			if phase == "try" {
				var poison, refused *pgconn.PgError
				if !errors.As(injected, &poison) || poison.Code != "22012" ||
					!errors.As(err, &refused) || refused.Code != "25P02" {
					t.Fatalf("the try's failed transaction answered %v after injection %v; want an aborted-transaction error after division by zero", err, injected)
				}
			} else if !errors.Is(err, failure) {
				t.Fatalf("the failed commit answered %v; want %v", err, failure)
			}
			if taken != 0 {
				t.Errorf("the failed batch answered taken=%d; want 0", taken)
			}
			if err := poolguard.Check(ctx); err != nil {
				t.Fatalf("the failed batch kept the caller's pool mark: %v", err)
			}
			if acquired := worker.Pool.Stat().AcquiredConns(); acquired != 0 {
				t.Fatalf("the failed batch kept %d pooled connections; want none", acquired)
			}
			var reused uint32
			if err := worker.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&reused); err != nil || pid == 0 || reused != pid {
				t.Fatalf("the next statement used backend %d, %v; want the failed batch's still-open backend %d", reused, err, pid)
			}
			if held, err := duty.LeaseHeld(ctx, worker.Pool, "search-items-worker"); err != nil || held {
				t.Fatalf("the failed batch left the worker lease held=%v, %v; want false", held, err)
			}
			if queued := countRows(t, database, `select count(*) from search_items_queue`); queued != 1 {
				t.Errorf("the failed batch left %d queue rows; want its one uncommitted row back", queued)
			}
			if stored := storedSearchItems(t, database, `where kind = $1 and id = $2`, key.kind, key.id); len(stored) != 0 {
				t.Errorf("the failed batch made its comment visible: %v", stored)
			}
			if taken, err := worker.TryDrainSearchItemsQueue(ctx); err != nil || taken != 1 {
				t.Fatalf("the next batch answered taken=%d, %v; want its one queue row", taken, err)
			}
			if _, held := storedSearchItems(t, database, `where kind = $1 and id = $2`, key.kind, key.id)[key]; !held {
				t.Error("the next batch did not write the comment")
			}
		})
	}
}

// The fill owns only the shared writer lock. A worker waiting behind it must own the worker
// lease, so another worker skips instead of joining the lock queue. The fill reads before the
// person's last edit and the worker after it; the table must finish with the newer text.
//
// Negative control: a worker batch that takes the worker key and not the search items lock waits
// on the row the fill writes rather than on the lock, and fails the check that its wait is on an
// advisory lock.
func TestASearchWorkerWaitsForTheFillAndWritesTheNewerRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	key := searchItemKey{"comment", uuid.NewString()}
	searchItemsCommit(t, database, "store the comment the fill will read",
		[]searchItemsStatement{insertSearchComment(key.id, "The original comment.")})
	drainSearchItems(t, ctx, database)
	searchItemsCommit(t, database, "leave a changed comment for the fill", []searchItemsStatement{
		searchItemsSQL(`update comments set body = 'The fill reads this text.' where id = $1`, key.id),
		searchItemsSQL(`update search_items_fill set kind = 'comment', id = '', done = false, completed_at = null`),
	})
	fill := newSearchWorkerProcess(t, database, "search-items-fill")
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	var holderPID int32
	if err := holder.QueryRow(ctx, `
		select pg_backend_pid() from search_items where kind = $1 and id = $2 for update`,
		key.kind, key.id).Scan(&holderPID); err != nil {
		t.Fatalf("hold the row the fill will write: %v", err)
	}
	filled := make(chan error, 1)
	fill.start(t, func(ctx context.Context, database *store.Store) {
		_, err := database.FillSearchItems(ctx)
		filled <- err
	})
	fillPID := testwait.Until(t, "the fill to wait inside its write of the comment", func() (int32, bool) {
		pid := blockedSearchWorkerBackend(t, database, fill.application, holderPID)
		return pid, pid != 0
	})
	if held, err := duty.LeaseHeld(ctx, database.Pool, "search-items-worker"); err != nil || held {
		t.Fatalf("the fill left the worker lease held=%v, %v; want false", held, err)
	}
	searchItemsCommit(t, database, "change the comment after the fill read it", []searchItemsStatement{
		searchItemsSQL(`update comments set body = 'The worker reads the newer text.' where id = $1`, key.id),
	})
	worker := newSearchWorkerProcess(t, database, "search-worker-after-fill")
	worker.start(t, drainSearchItemsQueue)
	// The worker must wait on the search items lock itself, an advisory lock, and not only on the
	// row the fill writes: a worker that skipped the lock would also queue behind the fill there,
	// on the row, and its write would still land after the fill's.
	type wait struct{ advisory, all int }
	waited := testwait.Until(t, "the worker to wait on a lock behind the fill", func() (wait, bool) {
		var w wait
		w.advisory, w.all = searchWorkerWaits(t, database, worker.application)
		return w, w.all > 0
	})
	if waited.advisory == 0 {
		t.Fatalf("the worker waits behind the fill on a lock other than the search items lock (%+v): it reads before it takes that lock", waited)
	}
	if pid := blockedSearchWorkerBackend(t, database, worker.application, fillPID); pid == 0 {
		t.Fatal("the worker's wait is not behind the fill's batch")
	}
	if held, err := duty.LeaseHeld(ctx, database.Pool, "search-items-worker"); err != nil || !held {
		t.Fatalf("the waiting worker left its lease held=%v, %v; want true", held, err)
	}
	standby := newSearchWorkerProcess(t, database, "search-worker-standby")
	type batch struct {
		taken int
		err   error
	}
	skipped := make(chan batch, 1)
	standby.start(t, func(ctx context.Context, database *store.Store) {
		taken, err := database.TryDrainSearchItemsQueue(ctx)
		skipped <- batch{taken, err}
	})
	if got := testwait.Receive(t, "the standby worker's refused batch to return without waiting for the fill", skipped); got.err != nil || got.taken != 0 {
		t.Fatalf("the standby worker answered %+v; want no batch and no error", got)
	}
	if takes := standby.statements.takes.Load(); takes != 0 {
		t.Errorf("the standby worker took the shared lock %d times; want none", takes)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the fill's write: %v", err)
	}
	if err := testwait.Receive(t, "the fill to finish after its write is released", filled); err != nil {
		t.Fatalf("fill search items: %v", err)
	}
	if state, held := awaitSearchItem(t, database, key); !held || state.text != "The worker reads the newer text." {
		t.Errorf("the row after the fill and worker reads %+v, held=%v; want the worker's newer text", state, held)
	}
}

// A batch whose process freezes between two of its statements, sending nothing, costs the queue no
// more than the batch's idle timeout and a tick of another process, wherever it freezes once it
// holds the worker key: at the first statement after the try that took the key, or later, holding
// the search items lock and a queue row too, before its write of search_items. The first
// process's batch stops there (a statement gate that waits for the test's end), so its session
// sits idle in its transaction, under the idle timeout its store gives it, 1 s here
// (store.SearchItemsWorkerIdle; production's is store.SearchItemsWorkerIdleTimeout). Postgres ends
// that session once it has sat idle that long, which gives back what the batch held and puts back
// any queue row it took. The other process's worker, refused until then, writes the rows of all
// eleven items within the timeout, a tick and a second for its batch, counted from the moment the
// batch froze.
//
// Negative controls: a worker batch that sets no idle timeout keeps its session and its locks while
// it is frozen, and the rows do not come; nor do they where the batch sets the timeout only after
// the statement that follows the try, which leaves the key held with no timeout between the two.
func TestASearchWorkerBatchFrozenIdleInItsTransactionLosesItsSessionAtItsTimeout(t *testing.T) {
	// Not parallel: the drain after the frozen batch is held to its bound by the wall clock, and a
	// parallel test's load would be in it.
	for _, point := range []struct {
		name  string
		match func() func(pgx.TraceQueryStartData) bool
	}{
		{"at the first statement after the worker key", func() func(pgx.TraceQueryStartData) bool {
			tried := false
			return func(data pgx.TraceQueryStartData) bool {
				if tried {
					return true
				}
				tried = strings.Contains(data.SQL, "pg_try_advisory_xact_lock")
				return false
			}
		}},
		{"before its write of search_items", func() func(pgx.TraceQueryStartData) bool {
			return func(data pgx.TraceQueryStartData) bool {
				return strings.Contains(data.SQL, "insert into search_items ")
			}
		}},
	} {
		t.Run(point.name, func(t *testing.T) {
			// Not parallel, as the test it is part of.
			frozenSearchWorkerBatchLosesItsSession(t, point.match())
		})
	}
}

// frozenSearchWorkerBatchLosesItsSession is TestASearchWorkerBatchFrozenIdleInItsTransactionLosesItsSessionAtItsTimeout
// with the first process's batch frozen at the first statement freezeAt accepts.
func frozenSearchWorkerBatchLosesItsSession(t *testing.T, freezeAt func(pgx.TraceQueryStartData) bool) {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	drainSearchItems(t, ctx, database)
	key := searchItemKey{"comment", uuid.NewString()}
	searchItemsCommit(t, database, "queue a comment before the batch freezes", []searchItemsStatement{insertSearchComment(key.id, "A comment queued before a batch froze.")})

	const idle = time.Second
	gate := storetest.NewStatementGate()
	frozen := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, gate)
	})
	frozen.SearchItemsWorkerIdle = idle
	froze, thaw := make(chan time.Time, 1), make(chan struct{})
	gate.Arm(freezeAt, func(context.Context, *pgx.Conn) {
		froze <- time.Now()
		<-thaw
	})
	startSearchItemsWorker(t, frozen, drainSearchItemsQueue)
	// Registered after the worker's stop, so it runs before it: the stop waits for the frozen pass.
	testcleanup.Add(t, sync.OnceFunc(func() { close(thaw) }))
	frozeAt := testwait.Receive(t, "the first process's batch to freeze", froze)

	second := newSearchWorkerProcess(t, database, "search-worker-second")
	second.start(t, RunSearchItemsWorker)
	keys := []searchItemKey{key}
	for _, item := range searchItemsLatencyItems(10) {
		searchItemsCommit(t, database, fmt.Sprintf("the insert of %s %s while the first process's batch is frozen", item.key.kind, item.key.id), item.insert)
		keys = append(keys, item.key)
	}
	ids := make([]string, 0, len(keys))
	for _, key := range keys {
		ids = append(ids, key.id)
	}

	bound := idle + searchItemsWorkerInterval + time.Second
	// The wait holds once every item's row is in search_items, or once the bound has passed, so a
	// worker that never takes over fails at the bound, not at the test binary's deadline.
	type reading struct {
		complete bool
		missing  []string
	}
	last := testwait.Until(t, "every item's row in search_items, or the bound past the freeze", func() (reading, bool) {
		want := expectedSearchItems(t, database, `where id = any($1)`, ids)
		got := storedSearchItems(t, database, `where id = any($1)`, ids)
		var missing []string
		for key, row := range want {
			if stored, held := got[key]; !held || stored != row {
				missing = append(missing, key.kind+" "+key.id)
			}
		}
		now := reading{complete: len(want) == len(keys) && len(missing) == 0, missing: missing}
		return now, now.complete || time.Since(frozeAt) > bound
	})
	if !last.complete {
		slices.Sort(last.missing)
		t.Fatalf("%v after the first process's batch froze idle in its transaction, past the bound of %v (idle timeout %v, a tick, a second), "+
			"search_items still lacks the rows of %v", time.Since(frozeAt).Round(time.Millisecond), bound, idle, last.missing)
	}
	t.Logf("all %d items reached search_items %v after the first process's batch froze idle in its transaction (idle timeout %v)",
		len(keys), time.Since(frozeAt).Round(time.Millisecond), idle)
	if second.statements.takes.Load() == 0 {
		t.Error("the second process's worker took the search items lock in no batch, so something else drained the queue")
	}
}
