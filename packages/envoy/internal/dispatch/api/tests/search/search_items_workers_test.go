//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/envoy/poolguard"
)

type searchWorkerSent func(sql string, args []any)

// triesSearchItemsWorkerLease is whether the statement tries for the worker's lease, and not for the lease
// of the pass over the word changes, which runs beside the worker.
func triesSearchItemsWorkerLease(sql string, args []any) bool {
	return strings.Contains(sql, "pg_try_advisory_xact_lock") && slices.Contains(args, any("search-items-worker"))
}

func (sent searchWorkerSent) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	sent(data.SQL, data.Args)
	return ctx
}

func (searchWorkerSent) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (sent searchWorkerSent) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		sent(query.SQL, query.Arguments)
	}
	return ctx
}

func (searchWorkerSent) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (searchWorkerSent) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

type searchWorkerStatements struct {
	tries, takes atomic.Int64
}

func (s *searchWorkerStatements) Count(sql string, args []any) {
	switch {
	case triesSearchItemsWorkerLease(sql, args):
		s.tries.Add(1)
	case strings.Contains(sql, "hashtext('dispatch-search-items')"):
		s.takes.Add(1)
	}
}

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
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, searchWorkerSent(statements.Count))
		config.ConnConfig.RuntimeParams["application_name"] = application
	})
	return &searchWorkerProcess{application: application, database: process, statements: statements}
}

func (p *searchWorkerProcess) start(t *testing.T, run func(context.Context, *store.Store)) {
	t.Helper()
	p.stop = apitest.RunUntilStopped(t, p.database, run)
}

func runUnwokenSearchItemsWorker(ctx context.Context, database *store.Store) {
	api.RunSearchItemsWorker(ctx, database, nil)
}

func runOneSearchItemsDrain(ctx context.Context, database *store.Store) {
	api.DrainSearchItemsQueueForTest(ctx, database)
}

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

type queuedSearchItem struct {
	key    searchItemKey
	insert []searchItemsStatement
}

func twoSearchItemsOfEachKind() []queuedSearchItem {
	var items []queuedSearchItem
	for i := range 2 {
		issue := searchItemKey{"issue", fmt.Sprintf("SRCH-%d", 100+i)}
		document := searchItemKey{"document", uuid.NewString()}
		slug := fmt.Sprintf("queued-%d", i)
		comment := searchItemKey{"comment", uuid.NewString()}
		ask := searchItemKey{"ask", uuid.NewString()}
		message := searchItemKey{"message", uuid.NewString()}
		items = append(items,
			queuedSearchItem{issue, []searchItemsStatement{insertSearchIssue(issue.id, 100+i, "A queued issue")}},
			queuedSearchItem{document, insertSearchDocument(document.id, "", slug, slug+".md", "Queued notes.")},
			queuedSearchItem{comment, []searchItemsStatement{insertSearchComment(comment.id, "A queued comment.")}},
			queuedSearchItem{ask, []searchItemsStatement{insertSearchAsk(ask.id, "A queued ask?")}},
			queuedSearchItem{message, []searchItemsStatement{insertSearchMessage(message.id, "A queued message.")}})
	}
	return items
}

type heldSearchComment struct {
	key       searchItemKey
	holder    pgx.Tx
	holderPID int32
}

type heldSearchItemsBatch struct {
	heldSearchComment
	first    *searchWorkerProcess
	firstPID int32
}

func holdASearchItemsBatch(t *testing.T, database *store.Store) *heldSearchItemsBatch {
	t.Helper()
	return holdASearchItemsBatchOf(t, database, newSearchWorkerProcess(t, database, "search-worker-first"), runOneSearchItemsDrain)
}

func holdASearchItemsBatchOf(t *testing.T, database *store.Store, first *searchWorkerProcess, run func(context.Context, *store.Store)) *heldSearchItemsBatch {
	t.Helper()
	comment := holdSearchComments(t, database, 1)[0]
	first.start(t, run)
	return &heldSearchItemsBatch{heldSearchComment: comment, first: first, firstPID: comment.batchBehind(t, database, first)}
}

// holdSearchComments stores count comments and their rows of search_items, holds each row in a transaction
// of its own, and then queues a change of each, the oldest first.
func holdSearchComments(t *testing.T, database *store.Store, count int) []heldSearchComment {
	t.Helper()
	ctx := context.Background()
	held := make([]heldSearchComment, count)
	for i := range held {
		held[i].key = searchItemKey{"comment", uuid.NewString()}
		searchItemsCommit(t, database, "store the comment whose row the test holds",
			[]searchItemsStatement{insertSearchComment(held[i].key.id, "A comment whose row the test holds.")})
	}
	apitest.DrainSearchItems(t, ctx, database)
	for i := range held {
		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the transaction that holds the comment's row: %v", err)
		}
		testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
		held[i].holder = holder
		if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&held[i].holderPID); err != nil {
			t.Fatalf("read the holding transaction's backend: %v", err)
		}
		locked, err := holder.Exec(ctx, `select 1 from search_items where kind = $1 and id = $2 for update`, held[i].key.kind, held[i].key.id)
		if err != nil || locked.RowsAffected() != 1 {
			t.Fatalf("hold the comment's row of search_items: locked %d rows, %v; want 1", locked.RowsAffected(), err)
		}
	}
	for _, comment := range held {
		searchItemsCommit(t, database, "change the comment whose row the test holds", []searchItemsStatement{
			searchItemsSQL(`update comments set body = $2, edited_at = now() where id = $1`, comment.key.id, "A comment whose row the test holds, changed."),
		})
	}
	return held
}

func (h *heldSearchComment) batchBehind(t *testing.T, database *store.Store, process *searchWorkerProcess) int32 {
	t.Helper()
	return testwait.Until(t, "a batch of "+process.application+" to queue behind the test's hold of the comment's row", func() (int32, bool) {
		pid := blockedSearchWorkerBackend(t, database, process.application, h.holderPID)
		return pid, pid != 0
	})
}

func (h *heldSearchComment) Release(t *testing.T) {
	t.Helper()
	if err := h.holder.Commit(context.Background()); err != nil {
		t.Fatalf("let the comment's row go: %v", err)
	}
}

func (h *heldSearchComment) endTheBatchBehind(t *testing.T, database *store.Store, pid int32) {
	t.Helper()
	ctx := context.Background()
	var ended bool
	if err := database.Pool.QueryRow(ctx, `
		select pg_terminate_backend(pid) from pg_stat_activity
		 where datname = current_database() and pid = $1 and $2::int = any(pg_blocking_pids(pid))`,
		pid, h.holderPID).Scan(&ended); err != nil || !ended {
		t.Fatalf("end the session of the batch, backend %d: ended %v, %v", pid, ended, err)
	}
	testwait.Until(t, "the batch's backend to leave pg_stat_activity", func() (int, bool) {
		var left int
		if err := database.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and pid = $1`, pid).Scan(&left); err != nil {
			t.Fatalf("read whether backend %d is gone: %v", pid, err)
		}
		return left, left == 0
	})
}

// Two processes' search items workers on one database never queue on each other. One process's
// batch holds the worker's lease and the search items lock and stands inside its write
// (holdASearchItemsBatch). The other process's worker, started then on no wake, tries for the lease
// at its boot pass, finds it taken and ends the pass, and passes again searchItemsWorkerRetry later:
// it sends three tries, so two of its passes have ended, it never sends the take of the search items
// lock, and none of its backends waits on a lock, all while the first batch still stands behind the
// test's hold. Once the hold goes, that batch writes the comment's row.
//
// Negative controls: a worker whose batches take the search items lock alone and blocking
// (store.DrainSearchItemsQueue in drainSearchItemsQueue) sends the take in its first batch and queues
// on the lock behind the first process's; and a refused worker that waits for a wake sends one try.
func TestASecondProcesssSearchWorkerSkipsItsTickWhileAnotherProcesssBatchRuns(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	held := holdASearchItemsBatch(t, database)
	defer held.holder.Rollback(context.Background())

	second := newSearchWorkerProcess(t, database, "search-worker-second")
	second.start(t, runUnwokenSearchItemsWorker)
	type sent struct{ tries, takes int64 }
	seen := testwait.Until(t, "the second process's worker to try for the worker's lease three times, or to take the search items lock",
		func() (sent, bool) {
			seen := sent{second.statements.tries.Load(), second.statements.takes.Load()}
			return seen, seen.tries >= 3 || seen.takes > 0
		})
	if seen.takes > 0 {
		t.Fatalf("the second process's worker sent %d takes of the search items lock while the first process's batch held it, "+
			"and %d of its backends wait on a lock; want each of its passes to end at the lease",
			seen.takes, waitingSearchWorkerBackends(t, database, second.application, lockwaittest.Waiting))
	}
	if waiting := waitingSearchWorkerBackends(t, database, second.application, lockwaittest.Waiting); waiting != 0 {
		t.Errorf("%d of the second process's backends wait on a lock after %d of its tries; want none", waiting, seen.tries)
	}
	if pid := blockedSearchWorkerBackend(t, database, held.first.application, held.holderPID); pid != held.firstPID {
		t.Fatalf("the first process's batch (backend %d) no longer stands behind the test's hold (backend %d stands there), "+
			"so the second process's tries may have come after it", held.firstPID, pid)
	}

	held.Release(t)
	if state, ok := awaitSearchItem(t, database, held.key); !ok || !strings.Contains(state.text, "changed") {
		t.Errorf("the comment's row after the hold went is %+v (held %v); want its changed text", state, ok)
	}
}

// A worker of two writers writes a comment that arrives while one of them stands inside its write: the
// comment's wake reaches the other writer.
//
// Negative control: a wake that reaches the first writer alone leaves the comment until the first ends.
func TestAWakeReachesTheWriterThatIsFree(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	worker := newSearchWorkerProcess(t, database, "search-worker-of-two")
	worker.database.SearchItemsWriters = 2
	wake := make(chan struct{}, 1)
	held := holdASearchItemsBatchOf(t, database, worker, func(ctx context.Context, database *store.Store) {
		api.RunSearchItemsWorker(ctx, database, wake)
	})
	defer held.holder.Rollback(context.Background())
	key := searchItemKey{"comment", uuid.NewString()}
	searchItemsCommit(t, database, "a comment beside the held batch", []searchItemsStatement{insertSearchComment(key.id, "A comment for the writer that is free.")})
	wake <- struct{}{}
	if state, ok := awaitSearchItem(t, database, key); !ok {
		t.Errorf("the comment beside the held batch is %+v (held %v); want it written", state, ok)
	}
	if pid := blockedSearchWorkerBackend(t, database, worker.application, held.holderPID); pid != held.firstPID {
		t.Fatalf("backend %d stands behind the test's hold, want the first writer's batch on backend %d still there", pid, held.firstPID)
	}
	held.Release(t)
	if state, ok := awaitSearchItem(t, database, held.key); !ok || !strings.Contains(state.text, "changed") {
		t.Errorf("the comment's row after the hold went is %+v (held %v); want its changed text", state, ok)
	}
}

// Two writers of one worker stand inside their batches. The first one's ends and it finds nothing more that
// is free, so it rests. Then the other one's session ends, and its row stays in the queue. Nothing is
// written and nothing wakes the worker, and the first writer writes the row.
//
// Negative control: where the end of the other writer's batch signals nobody, the row waits for the next
// write, since a writer that is not the first starts nothing without the lease.
func TestTheFirstWriterWritesWhatAnotherWritersFailedBatchLeft(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	worker := newSearchWorkerProcess(t, database, "search-worker-of-two")
	worker.database.SearchItemsWriters = 2
	comments := holdSearchComments(t, database, 2)
	worker.start(t, runUnwokenSearchItemsWorker)
	comments[0].batchBehind(t, database, worker)
	other := comments[1].batchBehind(t, database, worker)
	tries := worker.statements.tries.Load()
	comments[0].Release(t)
	testwait.Until(t, "the first writer to find nothing more that is free", func() (int, bool) {
		if worker.statements.tries.Load() == tries {
			return 0, false
		}
		busy := waitingSearchWorkerBackends(t, database, worker.application, fmt.Sprintf("pid <> %d and state <> 'idle'", other))
		return busy, busy == 0
	})
	comments[1].endTheBatchBehind(t, database, other)
	comments[1].Release(t)
	for _, comment := range comments {
		if state, ok := awaitSearchItem(t, database, comment.key); !ok || !strings.Contains(state.text, "changed") {
			t.Errorf("the comment's row is %+v (held %v); want its changed text", state, ok)
		}
	}
}

// A worker that another process's batch refuses passes again searchItemsWorkerRetry later with no
// wake, since no notification says that the other batch ended or that its process stopped, and
// rests once it has drained the queue. The loop runs as RunSearchItemsWorker runs it, on a wake
// that never comes and on a fake clock. The test's transaction holds the worker's lease, as another
// process's batch does, with a comment queued. The worker's boot pass and the next two each end with
// a timer armed searchItemsWorkerRetry after them, a wait that does not grow as a failure's does.
// Once the test's transaction ends, the pass after it writes the comment's row and ends in a rest,
// a wait that holds no timer.
//
// Negative control: a refused worker that waits for a wake rests after its boot pass.
func TestARefusedSearchWorkerPassesAgainWithNoWake(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	apitest.DrainSearchItems(t, ctx, database)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the worker's lease: %v", err)
	}
	defer holder.Rollback(ctx)
	if took, err := duty.TryTransactionLease(ctx, holder, "search-items-worker"); err != nil || !took {
		t.Fatalf("take the worker's lease: took %v, %v", took, err)
	}
	key := searchItemKey{"comment", uuid.NewString()}
	searchItemsCommit(t, database, "queue a comment while the lease is held", []searchItemsStatement{insertSearchComment(key.id, "A comment a refused worker leaves.")})

	fake := clocktest.New(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
	run := apitest.RunWokenLoop(t, func(context.Context) duty.WokenLoop {
		return api.SearchItemsWorkerForTest(database, make(chan struct{}), fake)
	})
	run.Next(t, "the worker's wait before its boot pass")
	for pass := int64(1); pass <= 3; pass++ {
		wait := run.Next(t, "the worker's wait after a refused pass")
		if want := fake.Now().Add(api.SearchItemsWorkerRetryForTest); !wait.OK || !wait.At.Equal(want) || wait.Passes != pass {
			t.Fatalf("after refused pass %d the worker waits %+v, want a timer at %v", pass, wait, want)
		}
		if pass == 3 {
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("let the worker's lease go: %v", err)
			}
		}
		fake.Advance(api.SearchItemsWorkerRetryForTest)
	}
	if rest := run.Next(t, "the worker's wait after the lease went"); rest.OK || rest.Passes != 4 {
		t.Fatalf("after the lease went the worker waits %+v, want a rest after its fourth pass", rest)
	}
	if _, held := storedSearchItems(t, database, `where kind = $1 and id = $2`, key.kind, key.id)[key]; !held {
		t.Error("the pass after the lease went wrote no row for the queued comment")
	}
}

// A refused pass between two failed ones leaves the wait after a failure to grow, so two workers that
// fail on the same row wait longer each time, up to searchItemsWorkerRetryMax.
//
// Negative control: a refused pass that starts the wait again makes the second failure wait as the first.
func TestARefusedPassLeavesTheWaitAfterAFailureToGrow(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	apitest.DrainSearchItems(t, ctx, database)
	searchItemsCommit(t, database, "queue a comment that cannot be written", []searchItemsStatement{
		searchItemsSQL(`create function refuse_search_item() returns trigger language plpgsql as 'begin raise exception ''refused''; end'`),
		searchItemsSQL(`create trigger refuse_search_item before insert on search_items for each row execute function refuse_search_item()`),
		insertSearchComment(uuid.NewString(), "A comment no batch can write."),
	})
	fake := clocktest.New(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
	run := apitest.RunWokenLoop(t, func(context.Context) duty.WokenLoop {
		return api.SearchItemsWorkerForTest(database, make(chan struct{}), fake)
	})
	run.Next(t, "the worker's wait before its boot pass")
	requireWait := func(after string, want time.Duration) {
		t.Helper()
		if wait := run.Next(t, "the worker's wait after "+after); !wait.OK || !wait.At.Equal(fake.Now().Add(want)) {
			t.Fatalf("after %s the worker waits %+v at %v, want %v", after, wait, fake.Now(), want)
		}
	}
	requireWait("a failed pass", api.SearchItemsWorkerRetryForTest)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if took, err := duty.TryTransactionLease(ctx, holder, "search-items-worker"); err != nil || !took {
		t.Fatalf("take the worker's lease: took %v, %v", took, err)
	}
	fake.Advance(api.SearchItemsWorkerRetryForTest)
	requireWait("a refused pass", api.SearchItemsWorkerRetryForTest)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	fake.Advance(api.SearchItemsWorkerRetryForTest)
	requireWait("a second failed pass", 2*api.SearchItemsWorkerRetryForTest)
}

// A batch whose process stops in the middle of it costs the queue no more than another process's
// next pass, which no notification has to wake. One process's batch stands inside its write
// (holdASearchItemsBatch) while the other process's worker, which has no wake, is refused, and ten
// more writes, two of each kind, queue their rows. Then the test terminates the first process's
// batch's backend while the batch is still held, so the transaction rolls back, gives the worker's
// lease and the search items lock back, and puts back the queue row it took. The test lets its hold
// go, and from that moment the other process's worker brings all eleven items to the rows the live
// tables give them within 2 s.
//
// Negative control: a refused worker that waits for a wake leaves the eleven rows as they were.
//
//nolint:paralleltest // it holds the recovery to 2 s of wall clock, which the load of the tests beside it could push past.
func TestTheSearchQueueDrainsWithinItsBoundAfterTheProcessHoldingItsBatchStops(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	held := holdASearchItemsBatch(t, database)
	defer held.holder.Rollback(ctx)

	second := newSearchWorkerProcess(t, database, "search-worker-second")
	second.start(t, runUnwokenSearchItemsWorker)
	testwait.Until(t, "the second process's worker to try for the worker's lease", func() (int64, bool) {
		tries := second.statements.tries.Load()
		return tries, tries > 0
	})
	keys := []searchItemKey{held.key}
	for _, item := range twoSearchItemsOfEachKind() {
		searchItemsCommit(t, database, fmt.Sprintf("the insert of %s %s while the first process's batch is held", item.key.kind, item.key.id), item.insert)
		keys = append(keys, item.key)
	}

	held.endTheBatchBehind(t, database, held.firstPID)
	held.first.stop()
	released := time.Now()
	held.Release(t)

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
		t.Errorf("the items queued while a stopped process's batch held the worker's lease reached search_items %v after it stopped, past the bound of 2 s", took)
	}
	if second.statements.takes.Load() == 0 {
		t.Error("the second process's worker took the search items lock in no batch, so something else drained the queue")
	}
}

// A pass must keep draining full batches without waiting for another pass. Two full batches and
// one comment more: a pass that stopped after its first full batch, or after the one batch more
// that follows a batch that took rows, leaves the end of this queue and its comments unwritten.
//
// Negative control: a pass that calls a batch full at SearchItemsQueueBatch rows, and not at the rows
// it asked for, stops after two batches, since a new Store's first batch asks for one row.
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
	if queued := apitest.CountRows(t, database, `select count(*) from search_items_queue`); queued <= 2*store.SearchItemsQueueBatch {
		t.Fatalf("the fixture queued %d rows; want more than two full batches", queued)
	}

	api.DrainSearchItemsQueueForTest(ctx, database)
	if queued := apitest.CountRows(t, database, `select count(*) from search_items_queue`); queued != 0 {
		t.Errorf("one worker pass left %d queue rows; want none", queued)
	}
	if stored := apitest.CountRows(t, database, `select count(*) from search_items where kind = 'comment'`); stored != comments {
		t.Errorf("one worker pass wrote %d comments; want %d", stored, comments)
	}
	api.DrainSearchItemsQueueForTest(ctx, database)
	if err := poolguard.Check(ctx); err != nil {
		t.Errorf("a completed pass or an empty pass kept its pool mark: %v", err)
	}
}

// A pass whose first batch leaves the queue empty sends no batch more: it reads that the queue holds
// no row and ends, so a pass over a few rows, the common one, costs one batch and not two.
//
// Negative control: a pass that makes its one batch more without reading the queue tries for the
// worker's lease twice.
func TestASearchWorkerPassSendsNoBatchOverAnEmptyQueue(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	apitest.DrainSearchItems(t, ctx, database)
	key := searchItemKey{"comment", uuid.NewString()}
	searchItemsCommit(t, database, "queue one comment", []searchItemsStatement{insertSearchComment(key.id, "The only comment queued.")})
	worker := newSearchWorkerProcess(t, database, "search-worker")

	if drain := api.DrainSearchItemsQueueForTest(ctx, worker.database); drain != api.SearchItemsDrainedForTest {
		t.Fatalf("the pass over one queued comment ended %d, want it drained (%d)", drain, api.SearchItemsDrainedForTest)
	}
	if tries := worker.statements.tries.Load(); tries != 1 {
		t.Errorf("the pass over one queued comment tried for the worker's lease %d times; want once, for its one batch", tries)
	}
	if _, held := storedSearchItems(t, database, `where kind = $1 and id = $2`, key.kind, key.id)[key]; !held {
		t.Error("the pass wrote no row for the queued comment")
	}
}

type commitDuringEachBatch struct {
	t        *testing.T
	database *store.Store
	armed    bool
	batches  int
	ids      []string
}

func (c *commitDuringEachBatch) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !c.armed || !strings.Contains(data.SQL, "insert into search_items ") {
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

// A write that commits while a worker batch runs is drained by the same pass, and a pass that keeps
// finding such writes still ends: after its first batch that took rows and was not full it makes one
// batch more, and then stops. The pass such a write wakes in another process is refused while this
// batch runs, so without the one batch more the write would wait for a pass after the gap; without
// the stop, a steady stream of writes would keep the pass sending batches. Here a comment commits at
// the start of every batch's write: the pass makes two batches, writes the comment queued before it
// and the one that came in during its first batch, and leaves the one that came in during its second.
// The worker's Store drains the parent issue first and its clock stands still, so each batch here asks
// for two rows and is not full, however slow the machine is.
//
// Negative controls: a pass that drains again only after a full batch leaves the second comment
// without its row; a pass that drains on while any batch took a row makes six batches.
func TestASearchWorkerPassDrainsWhatCameInDuringItsBatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	during := &commitDuringEachBatch{t: t, database: database}
	worker := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, during)
	})
	worker.SetClockForTest(clocktest.New(time.Unix(0, 0).UTC()))
	apitest.DrainSearchItems(t, ctx, worker)
	first := searchItemKey{"comment", uuid.NewString()}
	searchItemsCommit(t, database, "queue the first batch's own comment", []searchItemsStatement{insertSearchComment(first.id, "The batch's own comment.")})
	during.armed = true

	api.DrainSearchItemsQueueForTest(ctx, worker)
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
		t.Error("the pass wrote the comment that came in during its second batch; want it left for the next pass")
	}
	if queued := apitest.CountRows(t, database, `select count(*) from search_items_queue`); queued != 1 {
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
			apitest.DrainSearchItems(t, context.Background(), database)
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
			taken, _, _, err := worker.TryDrainSearchItemsQueue(failCtx, versions.HeadForm)
			if phase == "try" {
				if !store.ReadSQLState(injected).Is(pgerrcode.DivisionByZero) ||
					!store.ReadSQLState(err).Is(pgerrcode.InFailedSQLTransaction) {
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
			if queued := apitest.CountRows(t, database, `select count(*) from search_items_queue`); queued != 1 {
				t.Errorf("the failed batch left %d queue rows; want its one uncommitted row back", queued)
			}
			if stored := storedSearchItems(t, database, `where kind = $1 and id = $2`, key.kind, key.id); len(stored) != 0 {
				t.Errorf("the failed batch made its comment visible: %v", stored)
			}
			if taken, _, held, err := worker.TryDrainSearchItemsQueue(ctx, versions.HeadForm); err != nil || !held || taken != 1 {
				t.Fatalf("the next batch answered taken=%d, held=%v, %v; want its one queue row under the lease", taken, held, err)
			}
			if _, held := storedSearchItems(t, database, `where kind = $1 and id = $2`, key.kind, key.id)[key]; !held {
				t.Error("the next batch did not write the comment")
			}
		})
	}
}

// The BM25 counts fill (store.FillBM25CountsWhen) holds the search items lock and not the worker's
// lease. A worker waiting behind it holds the lease, so another worker is refused instead of joining
// the lock queue. The fill's batch stands inside its wait for the comment's row, which the test's
// transaction holds, when a person edits the comment. The fill then counts the words of the text it
// finds in the row, and the worker writes the edited text after it: the row and its word counts must
// finish with that newer text.
//
// Negative control: a worker batch that takes the lease and not the search items lock waits on the row
// the test holds rather than on the lock, and fails the check that its wait is on an advisory lock.
func TestASearchWorkerWaitsForTheCountsFillAndWritesTheNewerRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	key := searchItemKey{"comment", uuid.NewString()}
	padding := strings.Repeat(" padding", 520)
	newer := "The harbor is the newer text." + padding
	searchItemsCommit(t, database, "store a comment long enough for the fill to count its words",
		[]searchItemsStatement{insertSearchComment(key.id, "The orchard is the older text."+padding)})
	apitest.DrainSearchItems(t, ctx, database)
	searchItemsCommit(t, database, "leave the comment's counts for the fill", []searchItemsStatement{
		searchItemsSQL(`delete from search_items_bm25_terms where kind = $1 and id = $2`, key.kind, key.id),
		searchItemsSQL(`update search_items_bm25_terms_fill set kind = '', id = '', done = false, completed_at = null`),
	})
	fill := newSearchWorkerProcess(t, database, "bm25-counts-fill")
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	var holderPID int32
	if err := holder.QueryRow(ctx, `
		select pg_backend_pid() from search_items where kind = $1 and id = $2 for update`,
		key.kind, key.id).Scan(&holderPID); err != nil {
		t.Fatalf("hold the row whose words the fill will count: %v", err)
	}
	filled := make(chan error, 1)
	fill.start(t, func(ctx context.Context, database *store.Store) {
		_, err := database.FillBM25CountsWhen(ctx, nil)
		filled <- err
	})
	fillPID := testwait.Until(t, "the fill to wait for the comment's row inside its batch", func() (int32, bool) {
		pid := blockedSearchWorkerBackend(t, database, fill.application, holderPID)
		return pid, pid != 0
	})
	if held, err := duty.LeaseHeld(ctx, database.Pool, "search-items-worker"); err != nil || held {
		t.Fatalf("the fill left the worker lease held=%v, %v; want false", held, err)
	}
	searchItemsCommit(t, database, "change the comment while the fill's batch waits", []searchItemsStatement{
		searchItemsSQL(`update comments set body = $2 where id = $1`, key.id, newer),
	})
	worker := newSearchWorkerProcess(t, database, "search-worker-after-fill")
	worker.start(t, runOneSearchItemsDrain)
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
		held  bool
		err   error
	}
	skipped := make(chan batch, 1)
	standby.start(t, func(ctx context.Context, database *store.Store) {
		taken, _, held, err := database.TryDrainSearchItemsQueue(ctx, versions.HeadForm)
		skipped <- batch{taken, held, err}
	})
	if got := testwait.Receive(t, "the standby worker's refused batch to return without waiting for the fill", skipped); got.err != nil || got.held || got.taken != 0 {
		t.Fatalf("the standby worker answered %+v; want no batch and no error", got)
	}
	if takes := standby.statements.takes.Load(); takes != 0 {
		t.Errorf("the standby worker took the shared lock %d times; want none", takes)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("let the comment's row go: %v", err)
	}
	if err := testwait.Receive(t, "the fill to finish after the comment's row is free", filled); err != nil {
		t.Fatalf("fill the BM25 counts: %v", err)
	}
	if state, held := awaitSearchItem(t, database, key); !held || state.text != newer {
		t.Errorf("the row after the fill and worker reads %+v, held=%v; want the worker's newer text", state, held)
	}
	var lexemes []string
	if err := database.Pool.QueryRow(ctx, `select lexemes from search_items_bm25_terms where kind = $1 and id = $2`,
		key.kind, key.id).Scan(&lexemes); err != nil {
		t.Fatalf("read the comment's word counts: %v", err)
	}
	if !slices.Contains(lexemes, "harbor") || slices.Contains(lexemes, "orchard") {
		t.Errorf("the comment's word counts hold %v; want the newer text's: harbor and no orchard", lexemes)
	}
}

// A batch whose process freezes between two of its statements, sending nothing, costs the queue no
// more than the batch's idle timeout and a refused worker's wait for its next pass, wherever it
// freezes once it holds the worker's lease: at the first statement after the try that took the lease,
// or later, holding the search items lock and a queue row too, before its write of search_items. The
// first process's batch stops there until the test's end, so its session sits idle in its
// transaction, under the idle timeout its store gives it, 1 s here (store.SearchItemsWorkerIdle;
// production's is store.SearchItemsWorkerIdleTimeout). Postgres ends that session once it has sat
// idle that long, which gives back what the batch held and puts back any queue row it took. The other
// process's worker, which has no wake and is refused until then, writes the rows of all eleven items
// within the timeout, searchItemsWorkerRetry and a second for its batch, counted from the moment the
// batch froze.
//
// Negative controls: a worker batch that sets no idle timeout keeps its session and its locks while
// it is frozen, and the rows do not come; nor do they where the batch sets the timeout only after
// the try, which leaves the lease held with no timeout between the two.
//
//nolint:paralleltest // it holds the drain after the frozen batch to 3 s of wall clock, which the load of the tests beside it could push past.
func TestASearchWorkerBatchFrozenIdleInItsTransactionLosesItsSessionAtItsTimeout(t *testing.T) {
	for _, point := range []struct {
		name  string
		match func() func(sql string) bool
	}{
		{"at the first statement after the worker's lease", func() func(string) bool {
			tried := false
			return func(sql string) bool {
				if tried {
					return true
				}
				tried = strings.Contains(sql, "pg_try_advisory_xact_lock")
				return false
			}
		}},
		{"before its write of search_items", func() func(string) bool {
			return func(sql string) bool { return strings.Contains(sql, "insert into search_items ") }
		}},
	} {
		t.Run(point.name, func(t *testing.T) {
			frozenSearchWorkerBatchLosesItsSession(t, point.match())
		})
	}
}

func frozenSearchWorkerBatchLosesItsSession(t *testing.T, freezeAt func(sql string) bool) {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	seedSearchItemsParent(t, database)
	apitest.DrainSearchItems(t, ctx, database)
	key := searchItemKey{"comment", uuid.NewString()}
	searchItemsCommit(t, database, "queue a comment before the batch freezes", []searchItemsStatement{insertSearchComment(key.id, "A comment queued before a batch froze.")})

	const idle = time.Second
	froze, thaw := make(chan time.Time, 1), make(chan struct{})
	frozenAlready := false
	freeze := searchWorkerSent(func(sql string, _ []any) {
		if frozenAlready || !freezeAt(sql) {
			return
		}
		frozenAlready = true
		froze <- time.Now()
		<-thaw
	})
	frozen := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, freeze)
	})
	frozen.SearchItemsWorkerIdle = idle
	apitest.RunUntilStopped(t, frozen, runOneSearchItemsDrain)
	testcleanup.Add(t, func() { close(thaw) })
	frozeAt := testwait.Receive(t, "the first process's batch to freeze", froze)

	second := newSearchWorkerProcess(t, database, "search-worker-second")
	second.start(t, runUnwokenSearchItemsWorker)
	keys := []searchItemKey{key}
	for _, item := range twoSearchItemsOfEachKind() {
		searchItemsCommit(t, database, fmt.Sprintf("the insert of %s %s while the first process's batch is frozen", item.key.kind, item.key.id), item.insert)
		keys = append(keys, item.key)
	}
	ids := make([]string, 0, len(keys))
	for _, key := range keys {
		ids = append(ids, key.id)
	}

	bound := idle + api.SearchItemsWorkerRetryForTest + time.Second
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
		t.Fatalf("%v after the first process's batch froze idle in its transaction, past the bound of %v (idle timeout %v, a retry, a second), "+
			"search_items still lacks the rows of %v", time.Since(frozeAt).Round(time.Millisecond), bound, idle, last.missing)
	}
	t.Logf("all %d items reached search_items %v after the first process's batch froze idle in its transaction (idle timeout %v)",
		len(keys), time.Since(frozeAt).Round(time.Millisecond), idle)
	if second.statements.takes.Load() == 0 {
		t.Error("the second process's worker took the search items lock in no batch, so something else drained the queue")
	}
}
