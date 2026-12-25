package delivery

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	changeLockClass  = 6900
	changeLockObject = 0
)

const (
	drainStatement    = "select delivery_changes_drain("
	runJobsWrite      = "insert into delivery_run_jobs ("
	deployedMark      = "update delivery_pull_requests set deployed_event_at"
	pullRequestWrite  = "insert into delivery_pull_requests ("
	runInsert         = "insert into delivery_runs ("
	sessionsRead      = "select distinct unnest(sessions) from delivery_pull_requests"
	sessionGroupsLock = "hashtext('delivery-session-groups')"
)

const batchRows = 250

func clearPending(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `delete from delivery_changes_pending`); err != nil {
		t.Fatalf("clear the pending changes: %v", err)
	}
}

func recordPending(t *testing.T, ctx context.Context, pool *store.Pool, project string, count int) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		select delivery_change_log_pending('issue_facts', null, $1, $1 || '-' || n, null, null)
		from generate_series(1, $2) n
	`, project, count); err != nil {
		t.Fatalf("record %d pending changes of %s: %v", count, project, err)
	}
}

func wideTestPool(t *testing.T, pool *store.Pool) *store.Pool {
	t.Helper()
	return storetest.Reopened(t, &store.Store{Pool: pool}, func(config *pgxpool.Config) { config.MaxConns = 16 }).Pool
}

func takeChangeLock(t *testing.T, ctx context.Context, pool *store.Pool) pgx.Tx {
	t.Helper()
	gate, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the gate: %v", err)
	}
	t.Cleanup(func() { _ = gate.Rollback(context.Background()) })
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock($1, $2)`, changeLockClass, changeLockObject); err != nil {
		t.Fatalf("take the change log's lock: %v", err)
	}
	return gate
}

type timedCall struct {
	err error
	at  time.Time
}

func goTimed(call func() error) <-chan timedCall {
	done := make(chan timedCall, 1)
	go func() {
		err := call()
		done <- timedCall{err: err, at: testwait.Now()}
	}()
	return done
}

func rowLockedByAnother(t *testing.T, ctx context.Context, pool *store.Pool, query string, args ...any) bool {
	t.Helper()
	probe, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the probe: %v", err)
	}
	defer func() { _ = probe.Rollback(context.Background()) }()
	_, err = probe.Exec(ctx, query+` for no key update nowait`, args...)
	switch {
	case err == nil:
		return false
	case store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable):
		return true
	default:
		t.Fatalf("probe the row's lock: %v", err)
		return false
	}
}

func requireNotDeadlocked(t *testing.T, what string, err error) {
	t.Helper()
	switch {
	case store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected):
		t.Errorf("%s deadlocked (SQLSTATE %s): %v", what, pgerrcode.DeadlockDetected, err)
	case err != nil:
		t.Errorf("%s: %v", what, err)
	}
}

func TestEachPendingChangeIsMovedOnceUnderConcurrentDrains(t *testing.T) {
	t.Parallel()
	shared, ctx := deliveryTestPool(t)
	pool := wideTestPool(t, shared)
	clearPending(t, ctx, pool)
	before := latestChange(t, ctx, pool)
	const recorded, trickled, drains = 3000, 300, 8
	recordPending(t, ctx, pool, "BURST", recorded)
	const drainsApplication = "delivery concurrent drains"
	drainPool := storetest.Reopened(t, &store.Store{Pool: shared}, func(config *pgxpool.Config) {
		config.MaxConns = drains
		config.ConnConfig.RuntimeParams["application_name"] = drainsApplication
	}).Pool
	gate := takeChangeLock(t, ctx, pool)

	var moved atomic.Int64
	var running sync.WaitGroup
	for range drains {
		running.Go(func() {
			for range 5 {
				n, err := DrainPending(ctx, drainPool)
				if err != nil {
					t.Errorf("a drain: %v", err)
					return
				}
				moved.Add(n)
			}
		})
	}
	running.Go(func() {
		for n := 1; n <= trickled; n++ {
			if _, err := pool.Exec(ctx, `select delivery_change_log_pending('issue_facts', null, 'TRICKLE', $1, null, null)`, fmt.Sprintf("TRICKLE-%d", n)); err != nil {
				t.Errorf("record a pending change: %v", err)
				return
			}
		}
	})
	testwait.Until(t, "two drains to queue behind the change log's lock (the drains' backends queued)", func() (int, bool) {
		queued, err := storetest.LockWaitersFrom(ctx, gate, drainsApplication)
		if err != nil {
			t.Fatal(err)
		}
		return queued, queued >= 2
	})
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	running.Wait()
	last, err := DrainPending(ctx, pool)
	if err != nil {
		t.Fatalf("the last drain: %v", err)
	}
	moved.Add(last)

	if got := moved.Load(); got != recorded+trickled {
		t.Errorf("the drains moved %d rows together, want %d", got, recorded+trickled)
	}
	var changes []Change
	for page := changesAfter(t, ctx, pool, before); len(page) > 0; page = changesAfter(t, ctx, pool, page[len(page)-1].Seq) {
		changes = append(changes, page...)
	}
	seen := map[string]int{}
	var burst []string
	for _, change := range changes {
		seen[change.Ref]++
		if change.Repo == "BURST" {
			burst = append(burst, change.Ref)
		}
	}
	twice := 0
	for ref, times := range seen {
		if times != 1 {
			twice++
			if twice <= 5 {
				t.Errorf("the log holds %s %d times, want once", ref, times)
			}
		}
	}
	if len(seen) != recorded+trickled || len(changes) != recorded+trickled {
		t.Errorf("the log holds %d changes naming %d refs, want %d of each", len(changes), len(seen), recorded+trickled)
	}
	want := make([]string, recorded)
	for n := range recorded {
		want[n] = fmt.Sprintf("BURST-%d", n+1)
	}
	if !slices.Equal(burst, want) {
		t.Errorf("the burst's changes hold seqs in another order than their pending ids")
	}
	var left int
	if err := pool.QueryRow(ctx, `select count(*) from delivery_changes_pending`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("%d changes are still pending after the last drain", left)
	}
	t.Logf("%d drains at once and a trickle of %d commits moved %d changes, %d of them by the last drain; %d refs held more than once",
		drains, trickled, moved.Load(), last, twice)
}

func TestAReaderCursorNeverSkipsAChangeWhoseWriterCommitsAfterALaterOne(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	clearPending(t, ctx, pool)
	cursor := latestChange(t, ctx, pool)
	record := func(tx pgx.Tx, ref string) int64 {
		t.Helper()
		var id int64
		if err := tx.QueryRow(ctx, `select delivery_change_log_pending('issue_facts', null, 'CURSOR', $1, null, null)`, ref).Scan(&id); err != nil {
			t.Fatalf("record %s's pending change: %v", ref, err)
		}
		return id
	}
	a, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Rollback(context.Background()) }()
	aID := record(a, "CURSOR-A")
	b, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	bID := record(b, "CURSOR-B")
	if err := b.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if aID >= bID {
		t.Fatalf("A's pending id %d is not below B's %d, so the writers did not commit out of id order", aID, bID)
	}

	read := func(what string) []Change {
		t.Helper()
		if _, err := DrainPending(ctx, pool); err != nil {
			t.Fatalf("drain %s: %v", what, err)
		}
		changes := changesAfter(t, ctx, pool, cursor)
		if len(changes) > 0 {
			cursor = changes[len(changes)-1].Seq
		}
		return changes
	}
	first := read("before A commits")
	if err := a.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	second := read("after A commits")

	seen := map[string]int{}
	for _, change := range slices.Concat(first, second) {
		seen[change.Ref]++
	}
	if len(first) != 1 || first[0].Ref != "CURSOR-B" {
		t.Errorf("the reader's first read, between the drains, saw %+v, want B's change alone", first)
	}
	if len(second) != 1 || second[0].Ref != "CURSOR-A" {
		t.Errorf("the reader's read from its cursor after A committed saw %+v, want A's change", second)
	}
	if seen["CURSOR-A"] != 1 || seen["CURSOR-B"] != 1 {
		t.Errorf("the reader saw A's change %d times and B's %d, want each once", seen["CURSOR-A"], seen["CURSOR-B"])
	}
	if len(first) == 1 && len(second) == 1 {
		t.Logf("pending ids A %d < B %d; seqs B %d < A %d: seq follows the drains, and the cursor at B's seq still reads A's",
			aID, bID, first[0].Seq, second[0].Seq)
	}
}

type drainTransaction struct {
	txid  int64
	moved int
	holds bool
}

func recordDrainTransactions(t *testing.T, ctx context.Context, pool *store.Pool) func() []drainTransaction {
	t.Helper()
	for _, statement := range []string{
		`create table outbox_test_drains (id bigserial primary key, txid bigint not null, moved integer not null, holds boolean not null)`,
		fmt.Sprintf(`create function outbox_test_record_drain() returns trigger language plpgsql as $$
		begin
			insert into outbox_test_drains (txid, moved, holds)
			select txid_current(), count(*), exists (
				select 1 from pg_locks where locktype = 'advisory' and classid = %d and objid = %d and objsubid = 2
				  and pid = pg_backend_pid() and granted)
			from inserted;
			return null;
		end $$`, changeLockClass, changeLockObject),
		`create trigger outbox_test_record_drain after insert on delivery_changes
			referencing new table as inserted for each statement execute function outbox_test_record_drain()`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("record the drain's transactions: %v", err)
		}
	}
	return func() []drainTransaction {
		t.Helper()
		rows, err := pool.Query(ctx, `
			with taken as (delete from outbox_test_drains returning *)
			select txid, moved, holds from taken order by id`)
		if err != nil {
			t.Fatalf("read the drain's transactions: %v", err)
		}
		recorded, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (drainTransaction, error) {
			var transaction drainTransaction
			err := row.Scan(&transaction.txid, &transaction.moved, &transaction.holds)
			return transaction, err
		})
		if err != nil {
			t.Fatalf("read the drain's transactions: %v", err)
		}
		return recorded
	}
}

// If this test fails because it is brittle, delete it.
func TestTheDrainMovesABurstABatchPerTransaction(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	clearPending(t, ctx, pool)
	if moved, err := DrainPending(ctx, pool); err != nil || moved != 0 {
		t.Fatalf("a drain of an empty outbox moved %d, %v; want 0", moved, err)
	}
	transactions := recordDrainTransactions(t, ctx, pool)
	for _, burst := range []struct{ rows, transactions int }{{1400, 6}, {10000, 40}} {
		recordPending(t, ctx, pool, fmt.Sprintf("BATCHED%d", burst.rows), burst.rows)
		stop := storetest.SampleAdvisoryHolds(t, pool, changeLockClass, changeLockObject)
		moved, err := DrainPending(ctx, pool)
		holds := stop()
		if err != nil || moved != int64(burst.rows) {
			t.Fatalf("DrainPending of %d pending changes moved %d, %v", burst.rows, moved, err)
		}
		recorded := transactions()
		want := burst.transactions
		ids := map[int64]bool{}
		total, unlocked, oversized := 0, 0, 0
		for _, transaction := range recorded {
			ids[transaction.txid] = true
			total += transaction.moved
			if !transaction.holds {
				unlocked++
			}
			if transaction.moved > batchRows {
				oversized++
			}
		}
		if len(recorded) != want || len(ids) != want || total != burst.rows {
			t.Errorf("the drain of %d moved %d rows in %d statements of %d transactions, want %d rows in %d transactions of one statement each",
				burst.rows, total, len(recorded), len(ids), burst.rows, want)
		}
		if oversized > 0 {
			t.Errorf("%d of the drain's transactions moved more than %d rows", oversized, batchRows)
		}
		if unlocked > 0 {
			t.Errorf("%d of the drain's transactions moved rows without holding the change log's lock", unlocked)
		}
		held := make([]string, len(holds))
		for i, hold := range holds {
			held[i] = fmt.Sprintf("%.1fms", float64(hold.Held().Microseconds())/1000)
		}
		sizes := make([]int, len(recorded))
		for i, transaction := range recorded {
			sizes[i] = transaction.moved
		}
		t.Logf("the drain of %d pending changes moved them in %d transactions of %v rows; the samples saw %d of them hold the lock, for %v",
			burst.rows, len(recorded), sizes, len(holds), held)
	}
}

func TestADrainBatchMovesOneBatchAndSaysWhetherRowsRemain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	clearPending(t, ctx, pool)
	type batch struct {
		moved int64
		more  bool
	}
	for _, burst := range []struct {
		rows    int
		batches []batch
	}{
		{batchRows + 10, []batch{{batchRows, true}, {10, false}, {0, false}}},
		{batchRows, []batch{{batchRows, true}, {0, false}}},
	} {
		project := fmt.Sprintf("ONEBATCH%d", burst.rows)
		recordPending(t, ctx, pool, project, burst.rows)
		if _, err := pool.Exec(ctx, `update delivery_changes_pending set at = now() - interval '25 hours'`); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into delivery_changes (kind) values ('settings')`); err != nil {
			t.Fatal(err)
		}
		taken := 0
		for index, want := range burst.batches {
			head := latestChange(t, ctx, pool)
			moved, more, err := DrainPendingBatch(ctx, pool)
			if err != nil || moved != want.moved || more != want.more {
				t.Errorf("batch %d of %d pending changes moved %d and said more %t (%v), want %d and %t",
					index, burst.rows, moved, more, err, want.moved, want.more)
			}
			rows, err := pool.Query(ctx, `select ref from delivery_changes where seq > $1 order by seq`, head)
			if err != nil {
				t.Fatalf("read the moved changes: %v", err)
			}
			refs, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read the moved changes: %v", err)
			}
			wanted := make([]string, want.moved)
			for i := range wanted {
				wanted[i] = fmt.Sprintf("%s-%d", project, taken+i+1)
			}
			if !slices.Equal(refs, wanted) {
				t.Errorf("batch %d of %d pending changes moved %v, want the %d lowest pending ids in id order, %v", index, burst.rows, refs, want.moved, wanted)
			}
			taken += len(refs)
			var early int
			if err := pool.QueryRow(ctx, `
				select count(*) from delivery_changes moved
				where moved.seq > $1 and exists (
					select 1 from delivery_changes earlier where earlier.seq < moved.seq and earlier.at > moved.at
				)`, head).Scan(&early); err != nil {
				t.Fatal(err)
			}
			if early != 0 {
				t.Errorf("batch %d moved %d changes whose at precedes an earlier seq", index, early)
			}
		}
	}

	t.Run("after waiting for the change log lock", func(t *testing.T) {
		recordPending(t, ctx, pool, "LATE", 1)
		// The drain runs on a pool of its own, so the backend queued behind the gate in its statement
		// (drainStatement) is its own. The pool is opened before the gate, so it closes after the
		// gate's cleanup has let the drain go.
		drain := storetest.NewRunningStatements(drainStatement)
		drainPool := storetest.Traced(t, pool, drain, nil)
		gate := takeChangeLock(t, ctx, pool)
		drained := goTimed(func() error {
			n, more, err := DrainPendingBatch(ctx, drainPool)
			if err != nil {
				return err
			}
			if n != 1 || more {
				return fmt.Errorf("drained %d, more %t; want one and false", n, more)
			}
			return nil
		})
		if _, answer, early := storetest.WaitForRunningQueuedBehind(t, gate, drain, drained); early {
			t.Fatalf("the drain answered (%v) before it queued behind the change log's lock", answer.err)
		}
		var earlier Change
		if err := gate.QueryRow(ctx, `insert into delivery_changes (kind) values ('settings') returning seq, at`).Scan(&earlier.Seq, &earlier.At); err != nil {
			t.Fatal(err)
		}
		if err := gate.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the waiting drain to finish", drained).err; err != nil {
			t.Fatal(err)
		}
		got := changesAfter(t, ctx, pool, earlier.Seq)
		if len(got) != 1 || got[0].Ref != "LATE-1" || got[0].At.Before(earlier.At) {
			t.Errorf("drain wrote %+v after seq %d at %v; want LATE-1 stamped no earlier", got, earlier.Seq, earlier.At)
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestARunsJobsWriteTakesTheChangeLogLockLast(t *testing.T) {
	t.Parallel()
	shared, ctx := deliveryTestPool(t)
	pool := wideTestPool(t, shared)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	if err := UpsertRun(ctx, pool, changeTestRun(811, DeliveryRunKindDeploy, started, started)); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	unfinished := make([]DeliveryRunJob, 400)
	for i := range unfinished {
		unfinished[i] = DeliveryRunJob{Repo: "acme/widgets", RunID: 811, Name: fmt.Sprintf("job-%d", i), StartedAt: &started}
	}
	if err := UpsertRunJobs(ctx, pool, "acme/widgets", 811, nil, unfinished, ListedWhileRunning()); err != nil {
		t.Fatalf("write the run's jobs unfinished: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		update delivery_runs set jobs_unfetchable_at = now(), jobs_unfetchable_reason = 'a listing that failed'
		where repo = 'acme/widgets' and run_id = 811
	`); err != nil {
		t.Fatalf("mark the run's jobs unfetchable: %v", err)
	}
	finished, success := started.Add(10*time.Minute), DeliveryJobConclusionSuccess
	jobs := make([]DeliveryRunJob, len(unfinished))
	for i := range jobs {
		jobs[i] = DeliveryRunJob{Repo: "acme/widgets", RunID: 811, Name: fmt.Sprintf("job-%d", i), StartedAt: &started, CompletedAt: &finished, Conclusion: &success}
	}

	// The jobs write runs on a pool of its own, so the backend queued behind the gate in its
	// statement (runJobsWrite) is its own. The pool is opened before the gate, so it closes after
	// the gate's cleanup has let the write go.
	jobsWrite := storetest.NewRunningStatements(runJobsWrite)
	jobsPool := storetest.Traced(t, pool, jobsWrite, nil)
	gate := takeChangeLock(t, ctx, pool)
	done := goTimed(func() error { return UpsertRunJobs(ctx, jobsPool, "acme/widgets", 811, nil, jobs, ListedAfterEnd(nil)) })
	if _, answer, early := storetest.WaitForRunningQueuedBehind(t, gate, jobsWrite, done); early {
		t.Fatalf("the jobs write answered (%v) before it queued behind the change log's lock", answer.err)
	}
	if !rowLockedByAnother(t, ctx, pool, `select 1 from delivery_runs where repo = 'acme/widgets' and run_id = 811`) {
		t.Error("the jobs write waits for the change log's lock holding no lock of its run's row: it takes the change log's lock before its rows")
	}
	if free := jobRowsFreeToAnother(t, ctx, pool, "acme/widgets", 811); free != 0 {
		t.Errorf("the jobs write waits for the change log's lock while another transaction can lock %d of its %d job rows: it takes the change log's lock before its jobs' rows", free, len(jobs))
	}
	released := testwait.Now()
	if err := gate.Commit(ctx); err != nil {
		t.Fatalf("let the lock go: %v", err)
	}
	answer := testwait.Receive(t, "the jobs write to finish", done)
	if answer.err != nil {
		t.Fatalf("UpsertRunJobs: %v", answer.err)
	}
	held := answer.at.Sub(released)
	stored, err := ListRunJobs(ctx, pool, "acme/widgets", 811)
	if err != nil || len(stored) != len(jobs) {
		t.Fatalf("jobs after the write = %d, %v; want %d", len(stored), err, len(jobs))
	}
	t.Logf("the jobs write of %d jobs answered at most %s after the change log's lock was let go", len(jobs), held.Round(time.Microsecond))
}

func jobRowsFreeToAnother(t *testing.T, ctx context.Context, pool *store.Pool, repo string, runID int64) int {
	t.Helper()
	probe, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the probe: %v", err)
	}
	defer func() { _ = probe.Rollback(context.Background()) }()
	var free int
	if err := probe.QueryRow(ctx, `
		select count(*) from (
			select 1 from delivery_run_jobs where repo = $1 and run_id = $2 for no key update skip locked
		) free
	`, repo, runID).Scan(&free); err != nil {
		t.Fatalf("probe the job rows' locks: %v", err)
	}
	return free
}

// If this test fails because it is brittle, delete it.
func TestTheDeployedWriteTakesTheChangeLogLockLastAndNeverDeadlocksWithAPullRequestWrite(t *testing.T) {
	t.Parallel()
	shared, ctx := deliveryTestPool(t)
	pool := wideTestPool(t, shared)
	seedDeployedIssues(t, ctx, pool)
	merged := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	seedMergedPullRequest(t, ctx, pool, "acme/widgets", 21, merged, deployedIssue)
	broker := events.NewBroker()
	shipped := shippedPullRequest{Repo: "acme/widgets", Number: 21, IssueKey: deployedIssue, RunID: 901, CompletedAt: merged.Add(time.Hour)}
	issue := deployedIssue
	created := merged.Add(-time.Hour)
	retitled := DeliveryPullRequest{
		Repo: "acme/widgets", Number: 21, Title: deployedIssue + ": a widget, retitled", URL: "https://github.com/acme/widgets/pull/21",
		Author: "octocat", CreatedAt: &created, MergedAt: &merged, IssueKey: &issue,
	}

	// Each write runs on a pool of its own, so each backend queued behind the gate in the write's
	// statement (deployedMark, pullRequestWrite) is that write's. The pools are opened before the
	// gate, so they close after the gate's cleanup has let the writes go.
	deployedWrite, retitleWrite := storetest.NewRunningStatements(deployedMark), storetest.NewRunningStatements(pullRequestWrite)
	deployedPool, retitlePool := storetest.Traced(t, pool, deployedWrite, nil), storetest.Traced(t, pool, retitleWrite, nil)
	gate := takeChangeLock(t, ctx, pool)
	var wrote bool
	deployed := goTimed(func() error {
		var err error
		wrote, err = recordDeployedEvent(ctx, deployedPool, broker, shipped)
		return err
	})
	deployedPID, deployedEarly, early := storetest.WaitForRunningQueuedBehind(t, gate, deployedWrite, deployed)
	if early {
		t.Fatalf("the deployed write answered (%v) before it queued behind the change log's lock", deployedEarly.err)
	}
	if !rowLockedByAnother(t, ctx, pool, `select 1 from delivery_pull_requests where repo = 'acme/widgets' and number = 21`) {
		t.Error("the deployed write waits for the change log's lock holding no lock of its pull request's row: it takes the change log's lock before its rows")
	}
	retitle := goTimed(func() error { return UpsertPullRequest(ctx, retitlePool, retitled) })
	retitlePID, retitleEarly, early := storetest.WaitForRunningQueuedBehind(t, gate, retitleWrite, retitle)
	if early {
		t.Fatalf("the pull request's write answered (%v) before it queued behind the change log's lock or the deployed write", retitleEarly.err)
	}
	storetest.WaitForEachQueuedBehind(t, gate, deployedPID, retitlePID)
	released := testwait.Now()
	if err := gate.Commit(ctx); err != nil {
		t.Fatalf("let the lock go: %v", err)
	}
	deployedAnswer := testwait.Receive(t, "the deployed write to finish", deployed)
	retitleAnswer := testwait.Receive(t, "the retitle to finish", retitle)
	requireNotDeadlocked(t, "the deployed write", deployedAnswer.err)
	requireNotDeadlocked(t, "the pull request's write", retitleAnswer.err)
	if t.Failed() {
		return
	}
	held := deployedAnswer.at.Sub(released)
	if !wrote || deployedEventAt(t, ctx, pool, "acme/widgets", 21) == nil || len(deployedEvents(t, ctx, pool, deployedIssue)) != 1 {
		t.Errorf("the deployed write wrote %t; want the row marked and one issue.deployed on %s", wrote, deployedIssue)
	}
	var title string
	if err := pool.QueryRow(ctx, `select title from delivery_pull_requests where repo = 'acme/widgets' and number = 21`).Scan(&title); err != nil || title != retitled.Title {
		t.Errorf("the pull request's title is %q, %v; want %q", title, err, retitled.Title)
	}
	t.Logf("the deployed write waited for the change log's lock holding its pull request's row, the pull request's write behind it; it held the lock at most %s", held.Round(time.Microsecond))
}

func clearSessionGroups(t *testing.T, pool *store.Pool, names ...string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `delete from delivery_session_groups where name = any($1)`, names); err != nil {
		t.Fatalf("clear the groups: %v", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestASessionGroupWriteReadsBeforeItTakesTheChangeLogLock(t *testing.T) {
	t.Parallel()
	shared, ctx := deliveryTestPool(t)
	pool := wideTestPool(t, shared)
	seedDeliverySettings(t, ctx, pool)
	clearSessionGroups(t, pool, "Reading crew")
	actor := model.Actor{Kind: "system", ID: "delivery-test"}

	gate, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the gate: %v", err)
	}
	defer func() { _ = gate.Rollback(context.Background()) }()
	if _, err := gate.Exec(ctx, `lock table delivery_pull_requests in access exclusive mode`); err != nil {
		t.Fatalf("hold the pull requests from every read: %v", err)
	}
	// The create runs on a pool of its own, so the backend queued behind the gate in its read of
	// the pull requests' sessions (sessionsRead) is its own.
	createWrite := storetest.NewRunningStatements(sessionsRead)
	createPool := storetest.Traced(t, pool, createWrite, nil)
	create := goTimed(func() error {
		return pgx.BeginFunc(ctx, createPool, func(tx pgx.Tx) error {
			_, err := CreateSessionGroup(ctx, tx, "Reading crew", []string{"reading-s1"}, actor)
			return err
		})
	})
	if _, answer, early := storetest.WaitForRunningQueuedBehind(t, gate, createWrite, create); early {
		t.Fatalf("the group's create answered (%v) before its read of the pull requests queued behind the held table", answer.err)
	}
	probe, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the probe: %v", err)
	}
	var changesFree, groupsFree bool
	err = probe.QueryRow(ctx, `select pg_try_advisory_xact_lock($1, $2), pg_try_advisory_xact_lock(hashtext('delivery-session-groups'))`,
		changeLockClass, changeLockObject).Scan(&changesFree, &groupsFree)
	_ = probe.Rollback(ctx)
	if err != nil {
		t.Fatalf("probe the locks: %v", err)
	}
	if !changesFree {
		t.Error("the group's create reads the pull requests' sessions holding the change log's lock: it takes the lock before its reads")
	}
	if groupsFree {
		t.Error("the group's create reads the pull requests' sessions without the session groups' lock, which two writes' title checks need")
	}
	stop := storetest.SampleAdvisoryHolds(t, pool, changeLockClass, changeLockObject)
	released := testwait.Now()
	if err := gate.Commit(ctx); err != nil {
		t.Fatalf("let the reads on: %v", err)
	}
	answer := testwait.Receive(t, "the group create to finish", create)
	holds := stop()
	if answer.err != nil {
		t.Fatalf("the group's create: %v", answer.err)
	}
	for _, hold := range holds {
		t.Logf("the change log's lock: %s", hold)
	}
	t.Logf("the group's create waited for its read of the pull requests holding the session groups' lock and not the change log's; let on, it answered %s later", answer.at.Sub(released).Round(time.Microsecond))
}

// If this test fails because it is brittle, delete it.
func TestASessionGroupWriteTakesTheChangeLogLockBeforeItsRows(t *testing.T) {
	t.Parallel()
	shared, ctx := deliveryTestPool(t)
	pool := wideTestPool(t, shared)
	seedDeliverySettings(t, ctx, pool)
	names := []string{"Outbox crew", "Outbox night crew"}
	clearSessionGroups(t, pool, names...)
	actor := model.Actor{Kind: "system", ID: "delivery-test"}
	var crew SessionGroup
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		crew, err = CreateSessionGroup(ctx, tx, names[0], []string{"outbox-s1"}, actor)
		return err
	}); err != nil {
		t.Fatalf("create the group: %v", err)
	}

	// Each write runs on a pool of its own, so each backend queued behind the gate in the write's
	// statement is that write's: the update's change log lock (lockChangesStatement), the run
	// write's insert (runInsert) and the second create's session groups' lock (sessionGroupsLock).
	// The pools are opened before the gate, so they close after the gate's cleanup has let the
	// writes go.
	updateWrite, runWrite, secondWrite := storetest.NewRunningStatements(lockChangesStatement), storetest.NewRunningStatements(runInsert), storetest.NewRunningStatements(sessionGroupsLock)
	updatePool, runPool, secondPool := storetest.Traced(t, pool, updateWrite, nil), storetest.Traced(t, pool, runWrite, nil), storetest.Traced(t, pool, secondWrite, nil)
	gate := takeChangeLock(t, ctx, pool)
	update := goTimed(func() error {
		return pgx.BeginFunc(ctx, updatePool, func(tx pgx.Tx) error {
			_, err := UpdateSessionGroup(ctx, tx, crew.ID, SessionGroupUpdate{Add: []string{"outbox-s2"}, Remove: []string{"outbox-s1"}}, actor)
			return err
		})
	})
	updatePID, updateEarly, early := storetest.WaitForRunningQueuedBehind(t, gate, updateWrite, update)
	if early {
		t.Fatalf("the group's update answered (%v) before it queued behind the change log's lock", updateEarly.err)
	}
	var groupsFree bool
	if err := pool.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtext('delivery-session-groups'))`).Scan(&groupsFree); err != nil {
		t.Fatal(err)
	}
	if groupsFree {
		t.Error("the update waits for the change log's lock without the session groups' lock")
	}
	if rowLockedByAnother(t, ctx, pool, `select 1 from delivery_session_groups where id = $1::uuid`, crew.ID) {
		t.Error("the group's update waits for the change log's lock holding its group's row: it writes before it takes the lock")
	}
	if rowLockedByAnother(t, ctx, pool, `select 1 from delivery_session_group_members where session_id = 'outbox-s1'`) {
		t.Error("the group's update waits for the change log's lock holding the member it removes: it writes before it takes the lock")
	}
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	run := goTimed(func() error {
		return UpsertRun(ctx, runPool, changeTestRun(812, DeliveryRunKindDeploy, started, started))
	})
	second := goTimed(func() error {
		return pgx.BeginFunc(ctx, secondPool, func(tx pgx.Tx) error {
			_, err := CreateSessionGroup(ctx, tx, names[1], []string{"outbox-s3"}, actor)
			return err
		})
	})
	runPID, runEarly, early := storetest.WaitForRunningQueuedBehind(t, gate, runWrite, run)
	if early {
		t.Fatalf("the run write answered (%v) before it queued behind the change log's lock", runEarly.err)
	}
	secondPID, secondEarly, early := storetest.WaitForRunningQueuedBehind(t, gate, secondWrite, second)
	if early {
		t.Fatalf("the second group's create answered (%v) before it queued behind the update", secondEarly.err)
	}
	storetest.WaitForEachQueuedBehind(t, gate, updatePID, runPID, secondPID)
	released := testwait.Now()
	if err := gate.Commit(ctx); err != nil {
		t.Fatalf("let the lock go: %v", err)
	}
	updateAnswer := testwait.Receive(t, "the group update to finish", update)
	runAnswer := testwait.Receive(t, "the run write to finish", run)
	secondAnswer := testwait.Receive(t, "the second group create to finish", second)
	requireNotDeadlocked(t, "the group's update", updateAnswer.err)
	requireNotDeadlocked(t, "the run write", runAnswer.err)
	requireNotDeadlocked(t, "the second group's create", secondAnswer.err)
	if t.Failed() {
		return
	}
	held := updateAnswer.at.Sub(released)
	groups, err := ListSessionGroups(ctx, pool)
	if err != nil {
		t.Fatalf("read the groups: %v", err)
	}
	stored := map[string][]string{}
	for _, group := range groups {
		stored[group.Name] = group.Sessions
	}
	if !slices.Equal(stored[names[0]], []string{"outbox-s2"}) || !slices.Equal(stored[names[1]], []string{"outbox-s3"}) {
		t.Errorf("the groups hold %v; want %s holding outbox-s2 and %s holding outbox-s3", stored, names[0], names[1])
	}
	t.Logf("the group's update waited for the change log's lock holding the session groups' lock and no group row; it held the lock at most %s, the run write and the second create behind it", held.Round(time.Microsecond))
}

func TestASessionGroupEditThatChangesNothingWritesNothing(t *testing.T) {
	t.Parallel()
	shared, ctx := deliveryTestPool(t)
	pool := wideTestPool(t, shared)
	clearSessionGroups(t, pool, "Steady crew")
	author := model.Actor{Kind: "system", ID: "delivery-test"}
	var crew SessionGroup
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		crew, err = CreateSessionGroup(ctx, tx, "Steady crew", []string{"steady-s1", "steady-s2"}, author)
		return err
	}); err != nil {
		t.Fatalf("create the group: %v", err)
	}
	seq := latestChange(t, ctx, pool)

	gate := takeChangeLock(t, ctx, pool)
	name := crew.Name
	var answered SessionGroup
	edit := goTimed(func() error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			var err error
			answered, err = UpdateSessionGroup(ctx, tx, crew.ID, SessionGroupUpdate{
				Name: &name, Add: []string{"steady-s1"}, Remove: []string{"steady-absent"},
			}, model.Actor{Kind: "user", ID: "another-editor"})
			return err
		})
	})
	if answer := testwait.Receive(t, "the unchanged edit to answer while the change log's lock is held", edit).err; answer != nil {
		t.Fatalf("the edit that changes nothing: %v", answer)
	}
	if err := gate.Rollback(ctx); err != nil {
		t.Fatalf("let the change log's lock go: %v", err)
	}

	stored, err := getSessionGroup(ctx, pool, crew.ID)
	if err != nil {
		t.Fatalf("read the group: %v", err)
	}
	for label, group := range map[string]SessionGroup{"the edit's answer": answered, "the stored group": stored} {
		if group.Name != crew.Name || !slices.Equal(group.Sessions, crew.Sessions) || group.UpdatedBy.ID != author.ID || !group.UpdatedAt.Equal(crew.UpdatedAt) {
			t.Errorf("%s = %+v, want the group as created, %+v", label, group, crew)
		}
	}
	changes := changesAfter(t, ctx, pool, seq)
	for _, change := range changes {
		if change.Kind == ChangeKindSessionGroup {
			t.Errorf("the edit that changes nothing logged a session_group change at seq %d", change.Seq)
		}
	}
	t.Logf("the edit answered with the change log's lock held elsewhere and logged none of the %d changes after seq %d", len(changes), seq)
}

func TestAFactsAndAFilingsWriteTakeNoChangeLogLock(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	if _, err := pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('OUT', 'Outbox', 'alice')`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ kind, sql string }{
		{ChangeKindIssueFacts, `insert into issue_facts (project_key, issue_key) values ('OUT', 'OUT-1')`},
		{ChangeKindIssueFilings, `insert into issue_filings (project_key, issue_key, filed_at, filer_role, class)
			values ('OUT', 'OUT-1', now(), 'architect', 'out_of_tree')`},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, tc.sql); err != nil {
				t.Fatal(err)
			}
			var locked bool
			if err := tx.QueryRow(ctx, `select exists (
				select 1 from pg_locks where pid = pg_backend_pid() and locktype = 'advisory'
				and classid = $1 and objid = $2 and objsubid = 2 and granted
			)`, changeLockClass, changeLockObject).Scan(&locked); err != nil {
				t.Fatal(err)
			}
			if locked {
				t.Errorf("%s trigger took the change log's lock (6900)", tc.kind)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			var pending, logged int
			if err := pool.QueryRow(ctx, `
				select (select count(*) from delivery_changes_pending where kind = $1 and repo = 'OUT' and ref = 'OUT-1'),
				       (select count(*) from delivery_changes where kind = $1 and repo = 'OUT' and ref = 'OUT-1')`,
				tc.kind).Scan(&pending, &logged); err != nil {
				t.Fatal(err)
			}
			if pending != 1 || logged != 0 {
				t.Errorf("%s wrote %d pending rows and %d log rows; want 1 and 0", tc.kind, pending, logged)
			}
		})
	}
}

var changeKinds = []string{
	ChangeKindPullRequest, ChangeKindRun, ChangeKindRunJob, ChangeKindSessionGroup, ChangeKindSettings,
	ChangeKindIssueFacts, ChangeKindIssueFilings,
}

// If this test fails because it is brittle, delete it.
func TestEveryChangeKindIsAdmittedByTheChangeLog(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	reserved := []string{"eval_readings", "eval_versions", "eval_days"}
	all := append(slices.Clone(reserved), changeKinds...)
	pending := append(slices.Clone(reserved), ChangeKindIssueFacts, ChangeKindIssueFilings)
	literal := regexp.MustCompile(`'([^']+)'`)
	for _, tc := range []struct {
		table string
		want  []string
	}{
		{"delivery_changes", all},
		{"delivery_changes_pending", pending},
	} {
		var definition string
		if err := pool.QueryRow(ctx, `select pg_get_constraintdef(oid) from pg_constraint
			where conrelid = $1::text::regclass and conname = $1 || '_kind_check'`, tc.table).Scan(&definition); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, match := range literal.FindAllStringSubmatch(definition, -1) {
			got = append(got, match[1])
		}
		slices.Sort(got)
		slices.Sort(tc.want)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s admits %v; want %v", tc.table, got, tc.want)
		}
	}
}

var changeLockGoTakers = map[string]string{
	"changes.go:queueLockChanges -> lockChangesStatement": "TestASessionGroupWriteTakesTheChangeLogLockBeforeItsRows",
	"groups.go:writeSessionGroup -> queueLockChanges":     "TestASessionGroupWriteTakesTheChangeLogLockBeforeItsRows",
	"groups.go:DeleteSessionGroup -> queueLockChanges":    "TestASessionGroupWriteTakesTheChangeLogLockBeforeItsRows",
}
