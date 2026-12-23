package embedqueue

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/poolguard"
)

// This file holds the upkeep recount (RunUpkeepRecount), which repairs search upkeep's base, and
// what it shares with the release before's counts loop in counts.go (RunCounts): what both run
// with (CountsDeps), the recount's bound and spacing (coverageRecountTimeout, recountGap), the
// backoff after a failed run (CountsDeps.backoff), and the transaction their statements run in
// (countsTransaction). counts.go holds the counts loop alone.

// coverageBackoffCeiling is the backoff's cap, the most a bound grows to: a fill or recount that
// keeps failing is tried again within 10 minutes, 5 minutes apart on average (full jitter draws
// each wait from 0 up to its bound), so the counts are filled or recounted within 10 minutes of
// a lasting failure's end, about the regular gap between two recounts (recountSchedule).
const coverageBackoffCeiling = 10 * time.Minute

// CoverageFirstBackoff is the first bound of the wait after a failed fill or recount, which
// coverageFirstBackoff starts at: the first retry comes within 10 s, one fold period, so a failure
// that clears at once leaves the counts unfilled, or not recounted, at most that much longer. A
// test can shorten it (ShortenCoverageBackoffForTest) but not lengthen it, so cmd/dispatch refuses
// DISPATCH_TEST_COVERAGE_FILL_BACKOFF above it.
const CoverageFirstBackoff = 10 * time.Second

// coverageFillTimeout and coverageRecountTimeout are the fill's timeout and the recount's bound.
// Each is sized as the larger of two times. The first is four times the fill's, or the recount's,
// own longest time in the coverage-scale Job, rounded up to the next 10 s. The second is four
// times the longer of two production runs of main's coverage statement, a first run and a second
// run right after it, through a production read-only login; where that login's 30 s statement
// bound cut a run, the bound is at least 120 s.
//
// The scale run at scale 3.6 of scripts/coverage-scale.sh's corpus held 3,582,232 items, 2.2 times
// production's 1,622,093. Its longest whole recount took 18,167 ms, in the state where no page of
// embeddings is all-visible ("all"), and the server's recount at its second start 8,472 ms. Four
// times 18,167 ms, rounded up, is 80 s. A raise of the recount's bound lengthens the span
// coverageDeltaBound is sized over, one recount bound and one fold period. The fill's times in
// that run are at coverageFillTimeout (counts.go).
//
// coverageRecountTimeout is T, the one deadline of a whole recount (CountsDeps.recount) and of a
// whole upkeep recount (CountsDeps.recountUpkeep); the recounts' spacing follows from it
// (recountGap).
const coverageRecountTimeout = 80 * time.Second

// coverageFirstBackoff is the first bound of the wait after a failed fill or recount, the
// backoff's base (CountsDeps.backoff), CoverageFirstBackoff unless a test shortened it. It is a
// var for one writer, ShortenCoverageBackoffForTest, which cmd/dispatch calls under a test's hook
// in a server process of its own, before the counts loop starts. No test of this package writes it.
var coverageFirstBackoff = CoverageFirstBackoff

// recountSchedule is the recount's interval and jitter for T, the recount's deadline: the
// interval is 10 minutes and the jitter one minute less T while T is under one minute, and
// otherwise the interval is 11 minutes less T and the jitter 0. A recount that ends took at most T,
// so each recount starts at most 11 minutes less one recount after the one before, whatever a
// recount takes, and every 10 to 11 minutes while T is under one minute.
func recountSchedule(timeout time.Duration) (interval, jitter time.Duration) {
	if timeout < time.Minute {
		return 10 * time.Minute, time.Minute - timeout
	}
	return 11*time.Minute - timeout, 0
}

// recountGap is how long after a recount started the next one starts, for a recount whose
// deadline is timeout (T): the interval recountSchedule names for T plus random's fraction of the
// jitter it names. The loop's T is coverageRecountTimeout.
func recountGap(random func() float64, timeout time.Duration) time.Duration {
	interval, jitter := recountSchedule(timeout)
	return interval + time.Duration(random()*float64(jitter))
}

// countsLock takes the one transaction-scoped advisory lock the fold, the recount and the fill
// share (pg_advisory_xact_lock), which ends with the transaction that took it.
const countsLock = `select pg_advisory_xact_lock(hashtext('search-coverage-counts'))`

// countsTransaction runs fn in a transaction of its own whose statements each run under the time
// left on c until deadline, the deadline of ctx that every caller sets on c (the recount's, the
// fill's, the fold's), after taking countsLock when locked. The deadline comes as a value, not
// from ctx: a context a clocktest.Fake made keeps its deadline to itself. It commits when fn
// answers nil. The rollback runs on a context ctx's end does not end, so a loop stopped
// mid-statement still hands its connection back to the pool.
//
// The transaction may sit idle between its statements for that statement bound plus
// coverageRollbackTimeout. No running caller leaves it idle that long: ctx ends at deadline, and
// after it the caller sends only rollbacks, each of which waits coverageRollbackTimeout at most.
// The upkeep recount's guard sits idle while its measurement runs under the same deadline, and can
// wait for the measurement's rollback before it sends its own; it took its bound before its own
// statements ran, so that wait still ends inside the bound. So the server ends only a transaction
// whose process stopped serving it (stopped, hung or cut off), and with it the counts lock, the
// guard's input locks and its count in every other process's load signal
// (textversions.ReadLoadSignal).
//
// The bounds and the lock go in one Exec: they carry no argument, so pgx sends them over the simple
// protocol, which takes a statement list, and Postgres bounds each statement of a list by the
// statement_timeout in force when it starts, so the lock's wait is bounded too. The error of a
// failed Exec names them together.
func countsTransaction(ctx context.Context, c clock.Clock, deadline time.Time, database *store.Store, locked bool, fn func(pgx.Tx) error) error {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), coverageRollbackTimeout)
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	left := deadline.Sub(c.Now())
	setup := store.StatementTimeoutSetting(left) + "; " + idleTimeoutSetting(store.StatementTimeout(left)+coverageRollbackTimeout)
	failed := "bound the statements and the idle time"
	if locked {
		setup, failed = setup+"; "+countsLock, "bound the statements and the idle time and take the counts lock"
	}
	if _, err := tx.Exec(ctx, setup); err != nil {
		return fmt.Errorf("%s: %w", failed, err)
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// idleTimeoutSetting is the `set local` that lets a transaction sit idle between its statements
// for d at most (idle_in_transaction_session_timeout), in whole milliseconds and never under one,
// as StatementTimeoutSetting writes its bound: 0 would turn the bound off. The server ends the
// session of a transaction idle longer.
func idleTimeoutSetting(d time.Duration) string {
	return "set local idle_in_transaction_session_timeout = " + strconv.FormatInt(store.StatementTimeout(d).Milliseconds(), 10)
}

// upkeepMeasureIdleTimeout is how long the upkeep recount's measurement may sit idle between its
// statements, the bound the fill's batch sets (textversions batchBoundsQuery). Its statements
// follow one another with only the client's reading of each answer between them, so a running
// measurement never sits idle near it. Once a stopped process's measurement ends, that process
// counts once in every other process's load signal, through its guard, below the pause bound the
// keyword fill waits under (textversions.DefaultPauseBackends); the guard ends at its own bound,
// the recount's time left plus coverageRollbackTimeout (countsTransaction).
const upkeepMeasureIdleTimeout = 10 * time.Second

// coverageRefreshBatch bounds how many issues one transaction of the refresh refreshes
// (refreshIssueStates, refreshIssues), and how many one transaction of the upkeep recount repairs
// (repairUpkeepIssues). Each refresh (search_coverage_issue_refresh) holds its
// issue's state row lock until its transaction commits, and a write of that issue's inputs, whose
// trigger refreshes the same row, waits for it; so that write waits for at most one transaction of
// 10 refreshes, which runs nothing else: the find before it (staleIssueKeys, goneIssueKeys) is a
// transaction of its own that locks no row. Measured at scale 1 of the coverage-scale corpus on a
// test Postgres, a refresh statement of 10 issues took 3.6 to 3.9 ms on average in a fill, where
// each issue's hash is read from its recorded source, and 14.9 to 16.7 ms in a recount after 2,000
// issues' titles changed with their triggers off, where each refresh builds and hashes its issue's
// text. Beside four writers of issues, documents and embeddings on that server, the longest
// transaction of 10 refreshes took 83 ms in a fill and 92 ms in such a recount, and no write was
// seen waiting on one. Transactions of coverageStatementRows refreshes held such a write far longer
// on that server: a fill's took 344 to 991 ms and an issue's title update waited about 330 ms on
// one; a recount's over 2,000 stale issues took 2,561 to 4,740 ms, and a title update took
// 2,048 ms, about 1.7 s of it waiting.
const coverageRefreshBatch = 10

// CountsDeps are what the counts loop (RunCounts) and the upkeep recount (RunUpkeepRecount) run
// with.
type CountsDeps struct {
	Store *store.Store
	// Serving is closed once this process serves: it listens and the registry of live server
	// processes admitted it (cmd/dispatch). RunCounts takes nothing and writes nothing before.
	Serving <-chan struct{}
	// Clock is the time the counts loop reads and waits on: its schedule and its one wait
	// (CountsDeps.wait), the bounds of the fill, the recount and the fold, and the lengths they
	// log. clock.Real() when nil; a test sets a clocktest.Fake, whose timers fire only where the
	// test moves it. No deployment sets it. The statement_timeout and the idle bound of each counts
	// transaction are set from what is left on it until the bound (countsTransaction), server timers
	// no fake reaches, and a counts transaction's rollback (coverageRollbackTimeout) stays on the
	// wall clock.
	Clock clock.Clock
	// Logger is where the counts loop and its fill, recount and fold log (CountsDeps.log):
	// slog.Default() when nil. No deployment sets it, and cmd/dispatch leaves it nil. A test of
	// this package sets a recorder of its own, so it reads the loop's lines without the process's
	// default logger and runs beside the package's other tests.
	Logger *slog.Logger
	// fillBound and recountBound, when above 0, bound the fill and the recount in place of
	// coverageFillTimeout and coverageRecountTimeout. TestCoverageStatementScale sets both to a
	// bound past any run it times, so what it reads is each one's whole length, and
	// TestAStalledUpkeepRecountIsEndedByTheServer sets recountBound to seconds, so the server's idle
	// bound on the guard (countsTransaction) passes within the test. A field rather than a package
	// variable, so no test beside them runs under those bounds. 0 in production.
	fillBound, recountBound time.Duration
	// foldRandom, recountRandom and backoffRandom are the random sources of the fold's jitter
	// (foldGap), of the recount's jitter (recountGap) and of the backoff after a failed fill or
	// recount (CountsDeps.backoff), each a fraction in [0, 1): rand.Float64 when nil, as in
	// production. A test of this package sets them to read each wait it draws exactly.
	foldRandom, recountRandom, backoffRandom func() float64
	// waiting, when set, is told the moment the loop's one wait is for (CountsDeps.wait), on the
	// loop's goroutine, before that wait's timer is armed: the loop arms it (Sleep) once waiting
	// returns. A test of this package reads through it which moment the loop's own wait is for, and
	// then waits for that timer armed on the clock: a fold's bound can stand at the same moment
	// (coverageFoldTimeout is coverageFoldInterval). Nil in production.
	waiting func(until time.Time)
	// measuring, when set, is called in the upkeep recount's measurement once its transaction and
	// the guard's hold their inputs, before it reads them (measureUpkeepRecount), on the recount's
	// goroutine. A test of this package stalls a recount there. Nil in production.
	measuring func()
}

// clock is the time the counts loop and its bounds run on: Clock, or clock.Real() when it is nil.
func (d CountsDeps) clock() clock.Clock {
	if d.Clock == nil {
		return clock.Real()
	}
	return d.Clock
}

// log is where the counts loop and its fill, recount and fold log: Logger, or slog.Default() when
// it is nil.
func (d CountsDeps) log() *slog.Logger {
	if d.Logger == nil {
		return slog.Default()
	}
	return d.Logger
}

// orFloat64 is random, or rand.Float64 when random is nil, as it is in production.
func orFloat64(random func() float64) func() float64 {
	if random == nil {
		return rand.Float64
	}
	return random
}

// wait waits until until on d's clock, and answers false when ctx ends first. It tells d.waiting
// the moment first, before Sleep arms the wait's timer.
func (d CountsDeps) wait(ctx context.Context, until time.Time) bool {
	if d.waiting != nil {
		d.waiting(until)
	}
	c := d.clock()
	err := c.Sleep(ctx, max(until.Sub(c.Now()), 0))
	return err == nil && ctx.Err() == nil
}

// backoff is the schedule of the wait after the failures'th failed fill, or failed recount, in a
// row, read by attempt (Wait(failures)): capped exponential backoff with full jitter
// (https://aws.amazon.com/blogs/architecture/exponential-backoff-and-jitter/). The first bound is
// coverageFirstBackoff, each later one twice the one before, and none passes
// coverageBackoffCeiling; the wait is backoffRandom's fraction of its bound, a random time from 0
// up to, not including, it (retry.DrawBelowCeiling).
func (d CountsDeps) backoff() retry.Backoff {
	return retry.Backoff{
		Base:   coverageFirstBackoff,
		Cap:    coverageBackoffCeiling,
		Jitter: retry.DrawBelowCeiling(orFloat64(d.backoffRandom)),
	}
}

// RunUpkeepRecount repairs counts after activation. Unlike RunCounts, it folds no marks:
// each worker transaction already moves the effect of its marks into the upkeep base.
func RunUpkeepRecount(ctx context.Context, deps CountsDeps) {
	select {
	case <-ctx.Done():
		return
	case <-deps.Serving:
	}
	ctx = poolguard.ForConcurrentWorker(ctx)
	c := deps.clock()
	random, backoff := orFloat64(deps.recountRandom), deps.backoff()
	failures := 0
	for started := c.Now(); ctx.Err() == nil; started = c.Now() {
		active, err := deps.recountUpkeep(ctx)
		var next time.Time
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			failures++
			wait := backoff.Wait(failures)
			deps.log().Error("dispatch embedqueue: upkeep recount failed; it runs again later", "error", err, "retryIn", wait)
			next = c.Now().Add(wait)
		case !active:
			failures = 0
			next = c.Now().Add(time.Second)
		default:
			failures = 0
			next = started.Add(recountGap(random, coverageRecountTimeout))
		}
		if !deps.wait(ctx, next) {
			return
		}
	}
}

// The guard transaction serializes measurements with other recounts, not with normal writes
// or the upkeep worker. Its input locks prevent a TRUNCATE (which replaces the affected base
// outright) from getting between the snapshot and addition of the error.
const upkeepRecountLock = `select pg_try_advisory_xact_lock(hashtext('search-upkeep-recount'))`
const upkeepRecountInputs = `lock table issues, artifacts, artifact_versions, embeddings,
	components, check_results, handoffs, embedding_queue in access share mode`

func (d CountsDeps) recountUpkeep(parent context.Context) (bool, error) {
	c, bound := d.clock(), cmp.Or(d.recountBound, coverageRecountTimeout)
	started := c.Now()
	deadline := started.Add(bound)
	ctx, cancel := c.WithDeadline(parent, deadline)
	defer cancel()

	// The guard locks the input relations through correction; the measurement
	// needs its own repeatable-read snapshot. Give the reader its own pool mark
	// before either transaction opens.
	readCtx, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		return false, err
	}

	var measured upkeepRecount
	var active, counted bool
	err = countsTransaction(ctx, c, deadline, d.Store, false, func(guard pgx.Tx) error {
		gate, err := upkeep.ReadGateInTx(ctx, guard)
		if err != nil || !gate.On {
			return err
		}
		active = true
		var locked bool
		if err := guard.QueryRow(ctx, upkeepRecountLock).Scan(&locked); err != nil || !locked {
			return err
		}
		if _, err := guard.Exec(ctx, upkeepRecountInputs); err != nil {
			return err
		}
		d.log().Info("dispatch embedqueue: upkeep recount started", "timeout", bound)
		measured, err = d.measureUpkeepRecount(readCtx, deadline, c)
		if err != nil || measured.activatedAt.IsZero() {
			active = false
			return err
		}
		counted, err = sameUpkeepActivation(ctx, guard, measured.activatedAt)
		if err != nil || !counted {
			active = false
			return err
		}
		return upkeep.AddCounts(ctx, guard, measured.differences)
	})
	if err != nil || !counted {
		return active, err
	}

	for keys := range slices.Chunk(measured.issues, coverageRefreshBatch) {
		if err := countsTransaction(ctx, c, deadline, d.Store, false, func(tx pgx.Tx) error {
			return repairUpkeepIssues(ctx, tx, keys, measured.activatedAt)
		}); err != nil {
			return active, fmt.Errorf("repair issue coverage state: %w", err)
		}
	}
	for keys := range slices.Chunk(measured.windows, coverageStatementRows) {
		if err := countsTransaction(ctx, c, deadline, d.Store, false, func(tx pgx.Tx) error {
			return repairUpkeepWindowAges(ctx, tx, keys, measured.activatedAt)
		}); err != nil {
			return active, fmt.Errorf("repair stored window ages: %w", err)
		}
	}
	d.log().Info("dispatch embedqueue: upkeep recounted", "elapsed_ms", c.Now().Sub(started).Milliseconds())
	return active, nil
}

// Check the activation generation before each write, excluding deactivation or a new fill
// until it commits. A fill after the measurement has already replaced the base we measured.
func sameUpkeepActivation(ctx context.Context, tx pgx.Tx, at time.Time) (bool, error) {
	var same bool
	err := tx.QueryRow(ctx, `select coalesce(marking and activated_at = $1, false)
		from search_upkeep_state where id for share`, at).Scan(&same)
	return same, err
}

// upkeepRecount is what one measurement read: for each class, its source total less its base count
// and less the numeric marks not yet applied, which the guard adds to the base (differences); the
// issues whose state row differs from their source and that no mark waits on (issues); the windows
// whose stored age differs from their rows (windows); and the activation it measured (activatedAt).
type upkeepRecount struct {
	differences map[upkeep.Class]int64
	issues      []string
	windows     []upkeep.WindowKey
	activatedAt time.Time
}

func (d CountsDeps) measureUpkeepRecount(ctx context.Context, deadline time.Time, c clock.Clock) (upkeepRecount, error) {
	var measured upkeepRecount
	tx, err := d.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return measured, err
	}
	defer func() {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), coverageRollbackTimeout)
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(deadline.Sub(c.Now()))+"; "+idleTimeoutSetting(upkeepMeasureIdleTimeout)); err != nil {
		return measured, err
	}
	// Do not wait behind an ACCESS EXCLUSIVE waiter on a lock already held by the
	// guard connection. Leave the guard and let the truncate proceed instead.
	if _, err := tx.Exec(ctx, upkeepRecountInputs+` nowait`); err != nil {
		return measured, err
	}
	if d.measuring != nil {
		d.measuring()
	}
	gate, err := upkeep.ReadGateInTx(ctx, tx)
	if err != nil || !gate.On {
		return measured, err
	}
	if err := tx.QueryRow(ctx, `select activated_at from search_upkeep_state where id`).Scan(&measured.activatedAt); err != nil {
		return measured, err
	}
	measured.differences = make(map[upkeep.Class]int64)
	marked, err := readUpkeepRecountMarks(ctx, tx, &measured)
	if err != nil {
		return measured, fmt.Errorf("measure unapplied marks: %w", err)
	}
	rows, err := tx.Query(ctx, upkeepIssueDrift, marked)
	if err == nil {
		measured.issues, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		return measured, fmt.Errorf("find stale issue coverage state: %w", err)
	}
	measured.windows, err = upkeep.MeasureDrift(ctx, tx, measured.differences)
	if err != nil {
		return measured, fmt.Errorf("measure coverage counts and ages: %w", err)
	}
	return measured, tx.Commit(ctx)
}

// Read only owned marks through the source index, then restore the planner's choices
// before reading the full source tables. An issue mark needs only its distinct key.
func readUpkeepRecountMarks(ctx context.Context, tx pgx.Tx, measured *upkeepRecount) ([]string, error) {
	probe, err := tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := probe.Exec(ctx, planGuard); err != nil {
		return nil, err
	}
	rows, err := probe.Query(ctx, upkeepRecountMarks, upkeep.OwnSources)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var marked []string
	for rows.Next() {
		var kind, issueKeyOrModel string
		var matched, dead bool
		var items int64
		if err := rows.Scan(&kind, &issueKeyOrModel, &matched, &dead, &items); err != nil {
			return nil, err
		}
		if kind == issueKind {
			marked = append(marked, issueKeyOrModel)
		} else {
			measured.differences[upkeep.Class{Kind: kind, Model: issueKeyOrModel, Matched: matched, Dead: dead}] += items
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return marked, probe.Rollback(ctx)
}

// planGuard turns sequential and bitmap scans off for the rest of the transaction, or of the
// savepoint, it runs in, so the statements after it read through indexes.
const planGuard = `set local enable_seqscan = off; set local enable_bitmapscan = off`

const upkeepRecountMarks = `with marks as materialized (
	select source, kind, key, items from search_upkeep_marks where source = any($1::text[])
), ` + markedIssues + `,
numeric_marks(kind, model, matched, dead, items) as (` + numericMarkClasses + `)
select 'issue', key, false, false, 0::bigint from marked_issues
union all
select kind, model, matched, dead, -sum(items)::bigint from numeric_marks
group by 1, 2, 3, 4 having sum(items) <> 0`

const upkeepIssueDrift = `
	select coalesce(c.key, s.key) as key
	from search_upkeep_issue_classes(null) c full join search_upkeep_issues s using (key)
	where (c.has_text, c.matched, c.model, c.dead, c.waited_since) is distinct from
	      (s.has_text, s.matched, s.model, s.dead, s.waited_since)
	and not exists (select from unnest($1::text[]) m(key) where m.key = coalesce(c.key, s.key))
	order by key`

// repairUpkeepIssues repairs the state rows and classes of the issues of keys under their owner
// locks and slots. A mark may have arrived after the measurement: RepairIssueClasses leaves a
// marked issue to the worker and adds each unmarked issue's class change to the counts in the same
// transaction as its repair.
func repairUpkeepIssues(ctx context.Context, tx pgx.Tx, keys []string, at time.Time) error {
	if _, err := tx.Exec(ctx, upkeepRecountInputs); err != nil {
		return err
	}
	if err := upkeep.LockIssues(ctx, tx, keys); err != nil {
		return err
	}
	same, err := sameUpkeepActivation(ctx, tx, at)
	if err != nil || !same {
		return err
	}
	if _, err := tx.Exec(ctx, planGuard); err != nil {
		return err
	}
	return upkeep.RepairIssueClasses(ctx, tx, keys)
}

func repairUpkeepWindowAges(ctx context.Context, tx pgx.Tx, keys []upkeep.WindowKey, at time.Time) error {
	if _, err := tx.Exec(ctx, upkeepRecountInputs); err != nil {
		return err
	}
	kinds, ids, slots := make([]string, len(keys)), make([]string, len(keys)), make([]upkeep.Slot, len(keys))
	for i, key := range keys {
		kinds[i], ids[i], slots[i] = key.Kind, key.ID, upkeep.ItemSlot(key.Kind, key.ID)
	}
	if err := upkeep.LockSlots(ctx, tx, slots...); err != nil {
		return err
	}
	same, err := sameUpkeepActivation(ctx, tx, at)
	if err != nil || !same {
		return err
	}
	// Upkeep never leaves queued text its vector already holds. A hand SQL write
	// can do that: the counts are exact, but the oldest age can differ until this
	// recount settles the queue row, as the old enqueue did for a matched vector.
	if _, err := tx.Exec(ctx, `delete from embedding_queue q using embeddings e,
		unnest($1::text[], $2::text[]) k(kind, id)
		where q.kind = k.kind and q.id = k.id and e.kind = k.kind and e.id = k.id
		and e.embedding is not null and e.embedded_hash = q.content_hash`, kinds, ids); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, upkeep.RefreshWindowAges, kinds, ids)
	return err
}
