package embedqueue

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

// The previous release's coverage counts are kept by triggers as delta rows (migration
// 20261124011834_search_coverage_counts): each write statement on a counted table inserts one delta
// row for each class it moved, in its own transaction, and the report sums the base rows and the
// delta rows not yet folded (coverageRead). This file is what keeps the base: the fold, which moves
// the delta rows into it every 10 s; the recount, which counts every class from its rows again, so
// a write that fired no trigger is followed; the fill, which is the recount over counts that hold
// nothing yet and records that it ended; and the loop that runs them (RunCounts).
//
// The fold, the recount and the fill each take one advisory lock inside their own transaction
// (countsLock), as api/issue_rank.go's lockProjectRankAllocation takes its lock, never a session
// lock on a pooled connection, so the lock ends with the transaction. So no fold and no recount
// run at once, in this process or in another one during a roll, and a fold never adds to a base
// row that a recount is replacing.

// The counts loop's periods and bounds (RunCounts): a fold every 10 s, plus a jitter of up to 1 s;
// and after a failed fill, or a failed recount, a wait whose first bound is 10 s, each later bound
// twice the one before, and no bound past 10 minutes. coverageFoldTimeout bounds one fold: a fold
// still running when the next would start has failed, and the next period runs it again.
const (
	coverageFoldInterval   = 10 * time.Second
	coverageFoldJitter     = time.Second
	coverageFoldTimeout    = coverageFoldInterval
	coverageFirstBackoff   = 10 * time.Second
	coverageBackoffCeiling = 10 * time.Minute
)

// coverageFillTimeout and coverageRecountTimeout are the fill's timeout and the recount's bound.
// Each is sized as the larger of two times. The first is four times the fill's, or the recount's,
// own longest time in the coverage-scale Job, rounded up to the next 10 s. The second is four
// times the longer of two production runs of main's coverage statement, a first run and a second
// run right after it, through a production read-only login; where that login's 30 s statement
// bound cut a run, the bound is at least 120 s.
//
// The scale run at 4c73bcc9 (2026-11-24), at scale 3.6 of scripts/coverage-scale.sh's corpus,
// held 3,582,232 items, 2.2 times production's 1,622,093 on 2026-11-24. Its longest fill was the
// server's own at its first start, 39,039 ms; the scale test's fill took 19,212 ms. Four times
// 39,039 ms, rounded up, is 160 s. Its longest whole recount took 18,167 ms, in the state where no
// page of embeddings is all-visible ("all"), and the server's recount at its second start
// 8,472 ms. Four times 18,167 ms, rounded up, is 80 s. A raise of the recount's bound lengthens
// the span coverageDeltaBound is sized over, one recount bound and one fold period.
//
// coverageRecountTimeout is T, the one deadline of a whole recount (CountsDeps.recount); the
// recounts' spacing follows from it (recountGap).
const coverageRecountTimeout = 80 * time.Second

var (
	// coverageFillTimeout bounds the whole fill (CountsDeps.fill); a fill that reaches it fails. It
	// is a var for one writer, ShortenCoverageFillTimeoutForTest, which cmd/dispatch calls under a
	// test's hook in a server process of its own, before the counts loop starts. No test of this
	// package writes it.
	coverageFillTimeout = 160 * time.Second
	// coverageFillFailures is how many fills from now on fail before their first statement
	// (errFillMadeToFail): 0 but under cmd/dispatch's DISPATCH_TEST_COVERAGE_FILL_FAILURES
	// (FailCoverageFillsForTest), which a test of a failed fill sets.
	coverageFillFailures atomic.Int64
)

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

// countsLock takes the one transaction-scoped advisory lock the fold, the recount and the fill
// share (pg_advisory_xact_lock), which ends with the transaction that took it.
const countsLock = `select pg_advisory_xact_lock(hashtext('search-coverage-counts'))`

// foldDeltas moves every delta row its snapshot sees into the base: it deletes them and adds their
// sums to the base rows of their classes, in one statement, so a reader sees the delta rows or the
// base they were folded into, never both and never neither. A delta of a transaction that has not
// committed at its snapshot is not visible to the delete and stays for the next fold.
const foldDeltas = `
	with moved as (delete from search_coverage_deltas returning kind, model, matched, dead, items)
	insert into search_coverage_counts (kind, model, matched, dead, items)
	select kind, model, matched, dead, sum(items)::bigint from moved group by kind, model, matched, dead
	on conflict (kind, model, matched, dead) do update set items = search_coverage_counts.items + excluded.items`

// recountStatement is one group's recount over counted, a select of that group's classes from its
// rows as (kind, model, matched, dead, items): at the statement's one snapshot it counts them,
// replaces the base rows of the group's kinds ($1) with them, a class the rows no longer hold at 0,
// and deletes the group's delta rows. A delta of a transaction that committed before that snapshot
// is in the rows counted and goes; a delta of any other transaction, one still running or one that
// commits after the snapshot, is not visible to the delete and stays for the next fold. A base row
// whose count stands is not written.
func recountStatement(counted string) string {
	return `
	with counted (kind, model, matched, dead, items) as (` + counted + `),
	     moved as (delete from search_coverage_deltas where kind = any($1::text[])),
	     kept as (select kind, model, matched, dead from search_coverage_counts where kind = any($1::text[]))
	insert into search_coverage_counts (kind, model, matched, dead, items)
	select kind, model, matched, dead, coalesce(counted.items, 0)
	from counted full join kept using (kind, model, matched, dead)
	on conflict (kind, model, matched, dead) do update set items = excluded.items
	where search_coverage_counts.items is distinct from excluded.items`
}

// windowClasses is the window kinds' classes, read from their rows as the window arm of main's
// coverage statement read them, through a BitmapOr of the two window indexes under planCoverage's
// settings (windowItems, planCoverage), and grouped by the kind's position for the reason that arm
// grouped by it: no index's order is of use to it. A class is matched where the row holds a vector
// of its current text, and then carries the row's model (the empty string for none); otherwise its
// model is the empty string.
var windowClasses = `
	select (` + windowKindArray + `)[windows.position], windows.model, windows.matched, windows.dead, count(*)
	from (select array_position(` + windowKindArray + `, kind) as position,
	             coalesce(embedding is not null and embedded_hash = content_hash, false) as matched,
	             case when embedding is not null and embedded_hash = content_hash then coalesce(model, '') else '' end as model,
	             dead
	      from embeddings
	      where (` + windowEmbedded + `) or (` + windowUnembedded + `)) windows
	group by windows.position, windows.model, windows.matched, windows.dead`

// issueClasses is the issue's classes, read from the issues' state rows, which the triggers and
// the recount's refresh keep (refreshIssueStates); an issue with nothing to embed holds no class.
const issueClasses = `select '` + issueKind + `'::text, model, matched, dead, count(*)
	from search_coverage_issues where has_text group by model, matched, dead`

// countsGroup is one group the recount counts in a transaction and a statement of its own: its
// kinds, and that statement (recountStatement over the select of its classes). planned is the
// window group's, which runs under planCoverage's settings.
type countsGroup struct {
	kinds     []string
	statement string
	planned   bool
}

// countsGroups is every group the recount counts, in the order it counts them: the issue, whose
// state rows the recount refreshes first (refreshIssueStates), the window kinds, and each
// not-indexed kind a count keeps (notIndexedKinds' kept), one class of every row of its table.
var countsGroups = func() []countsGroup {
	groups := []countsGroup{
		{kinds: []string{issueKind}, statement: recountStatement(issueClasses)},
		{kinds: windowCoverageKinds, statement: recountStatement(windowClasses), planned: true},
	}
	for _, kind := range notIndexedKinds {
		if !kind.kept {
			continue
		}
		groups = append(groups, countsGroup{
			kinds:     []string{kind.kind},
			statement: recountStatement("select '" + kind.kind + "'::text, ''::text, false, false, " + kind.items),
		})
	}
	return groups
}()

// staleIssueKeys answers, in key order, up to $2 keys of issues whose key sorts after $1 and whose
// state row is missing or records other inputs than the issue's own now:
// search_coverage_issue_inputs over issueSource, the issue's created_at and its embeddings row's id
// and xmin, the one rendering the refresh records, so a write to any input with its triggers off
// changes a value or a row's xmin and the comparison finds it (issueSource's comment names its one
// theoretical miss). It only reads: it refreshes nothing and locks no row, and refreshIssueStates
// refreshes the issues it answers (refreshIssues).
//
// The join to the state rows bounds their key at $1 as well, which changes no row it answers,
// since i.key > $1 already holds: Postgres carries no range condition from one side of a join to
// the other, so without it the merge join the planner picks for all but the last keys reads the
// state rows from the first key on every call and passes over every one before $1 (from the
// middle key at scale 0.3 of the coverage-scale corpus, 1,683 state rows in 2.2 ms, measured on a
// test Postgres).
const staleIssueKeys = `
	select i.key
	from ` + issueSourceFrom + `
	left join search_coverage_issues s on s.key = i.key and s.key > $1
	where i.key > $1
	  and s.inputs is distinct from search_coverage_issue_inputs(` + issueSource + `, i.created_at, e.id, e.xmin)
	order by i.key
	limit $2`

// goneIssueKeys answers, in key order, up to $2 keys of state rows whose key sorts after $1 and
// whose issue is gone. It only reads, as staleIssueKeys does; the refresh of those keys
// (refreshIssues) deletes their rows.
const goneIssueKeys = `
	select s.key from search_coverage_issues s
	where s.key > $1 and not exists (select 1 from issues i where i.key = s.key)
	order by s.key
	limit $2`

// refreshIssues refreshes (search_coverage_issue_refresh) the issues whose keys $1 holds, in key
// order, as every statement that refreshes several issues does, and answers how many. Its plan is
// a sort of the array's keys, with no table to scan or join, so it costs its refreshes and little
// else.
const refreshIssues = `select count(*) from (select search_coverage_issue_refresh(k) from unnest($1::text[]) as k order by k) refreshed`

// markFilled records that a fill has ended, in the transaction of the fill's last group.
const markFilled = `insert into search_coverage_filled (done_at) values (now()) on conflict (id) do nothing`

// countsFilled reads whether a fill has ended since the migration that made the counts.
const countsFilled = `select exists (select 1 from search_coverage_filled where id)`

// errFillTimedOut is what a fill that reached its bound (coverageFillTimeout, or
// CountsDeps.fillBound) answers, wrapped around the error of the statement the bound ended.
var errFillTimedOut = errors.New("the search coverage counts fill ran past its timeout")

// errFillMadeToFail is what a fill answers while coverageFillFailures is above 0.
var errFillMadeToFail = errors.New("the search coverage counts fill was made to fail (DISPATCH_TEST_COVERAGE_FILL_FAILURES)")

// countsTransaction runs fn in a transaction of its own whose statements each run under the time
// left on c until deadline, the deadline of ctx that every caller sets on c (the recount's, the
// fill's, the fold's), after taking countsLock when locked. The deadline comes as a value, not
// from ctx: a context a clocktest.Fake made keeps its deadline to itself. It commits when fn
// answers nil. The rollback runs on a context ctx's end does not end, so a loop stopped
// mid-statement still hands its connection back to the pool.
//
// The bound and the lock go in one Exec: they carry no argument, so pgx sends them over the simple
// protocol, which takes a statement list, and Postgres bounds each statement of a list by the
// statement_timeout in force when it starts, so the lock's wait is bounded too. The error of a
// failed Exec names the two together.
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
	setup, failed := store.StatementTimeoutSetting(deadline.Sub(c.Now())), "bound the statements"
	if locked {
		setup, failed = setup+"; "+countsLock, "bound the statements and take the counts lock"
	}
	if _, err := tx.Exec(ctx, setup); err != nil {
		return fmt.Errorf("%s: %w", failed, err)
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// fold runs one fold (foldDeltas) under the counts lock, within coverageFoldTimeout on d's clock.
func (d CountsDeps) fold(ctx context.Context) error {
	c := d.clock()
	deadline := c.Now().Add(coverageFoldTimeout)
	ctx, cancel := c.WithDeadline(ctx, deadline)
	defer cancel()
	return countsTransaction(ctx, c, deadline, d.Store, true, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, foldDeltas); err != nil {
			return fmt.Errorf("fold the coverage counts: %w", err)
		}
		return nil
	})
}

// coverageRefreshBatch bounds how many issues one transaction of the refresh refreshes
// (refreshIssueStates, refreshIssues). Each refresh (search_coverage_issue_refresh) holds its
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

// refreshIssueStates brings every issue's state row up to its inputs before the issue group is
// counted. It finds the stale issues (staleIssueKeys), then the state rows whose issue is gone
// (goneIssueKeys), a page of coverageStatementRows keys at a time, each page found in a
// transaction of its own that only reads, and refreshes each page's keys (refreshIssues) in
// transactions of at most coverageRefreshBatch keys. None of them takes the counts lock: a refresh
// writes state rows, and through their trigger delta rows, as any write does, and no base row.
//
// A refresh computes its issue's row from the issue as it stands when it runs, so it is right
// whatever ran between the find and it: an issue a trigger refreshed in between is refreshed to the
// row it already holds, and an issue gone by then has its state row deleted. So every issue stale
// when refreshIssueStates starts is refreshed, by it or by a trigger, and every state row whose
// issue is gone is deleted.
func refreshIssueStates(ctx context.Context, c clock.Clock, deadline time.Time, database *store.Store) error {
	var keys []string
	for _, find := range []string{staleIssueKeys, goneIssueKeys} {
		after := ""
		for {
			if err := countsTransaction(ctx, c, deadline, database, false, func(tx pgx.Tx) error {
				rows, err := tx.Query(ctx, find, after, coverageStatementRows)
				if err != nil {
					return err
				}
				keys, err = pgx.AppendRows(keys[:0], rows, pgx.RowTo[string])
				return err
			}); err != nil {
				return fmt.Errorf("find the issues' coverage states to refresh: %w", err)
			}
			for batch := range slices.Chunk(keys, coverageRefreshBatch) {
				if err := countsTransaction(ctx, c, deadline, database, false, func(tx pgx.Tx) error {
					_, err := tx.Exec(ctx, refreshIssues, batch)
					return err
				}); err != nil {
					return fmt.Errorf("refresh the issues' coverage states: %w", err)
				}
			}
			if len(keys) < coverageStatementRows {
				break
			}
			after = keys[len(keys)-1]
		}
	}
	return nil
}

// recountGroups counts every group (countsGroups), each in a transaction of its own under the
// counts lock, after refreshing the issues' state rows, each statement bound by what is left on c
// until deadline (countsTransaction); with fill, the last group's transaction records that the
// fill ended (markFilled).
func recountGroups(ctx context.Context, c clock.Clock, deadline time.Time, database *store.Store, fill bool) error {
	if err := refreshIssueStates(ctx, c, deadline, database); err != nil {
		return err
	}
	for position, group := range countsGroups {
		last := fill && position == len(countsGroups)-1
		if err := countsTransaction(ctx, c, deadline, database, true, func(tx pgx.Tx) error {
			if group.planned {
				if err := planCoverage(ctx, tx); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, group.statement, group.kinds); err != nil {
				return err
			}
			if last {
				if _, err := tx.Exec(ctx, markFilled); err != nil {
					return fmt.Errorf("record the fill: %w", err)
				}
			}
			return nil
		}); err != nil {
			return fmt.Errorf("recount %s: %w", strings.Join(group.kinds, ", "), err)
		}
	}
	return nil
}

// recount counts every class of the coverage counts from its rows again, group by group
// (recountGroups), beside live writes: a write that commits while it runs keeps its delta row for
// the next fold, and one that fired no trigger is counted. The whole recount runs under one
// deadline on d's clock, coverageRecountTimeout (or d.recountBound). It logs when it starts and,
// with its length on d's clock, when it ends.
func (d CountsDeps) recount(ctx context.Context) error {
	c, bound := d.clock(), cmp.Or(d.recountBound, coverageRecountTimeout)
	started := c.Now()
	deadline := started.Add(bound)
	ctx, cancel := c.WithDeadline(ctx, deadline)
	defer cancel()
	d.log().Info("dispatch embedqueue: coverage counts recount started", "timeout", bound)
	if err := recountGroups(ctx, c, deadline, d.Store, false); err != nil {
		return err
	}
	d.log().Info("dispatch embedqueue: coverage counts recounted", "elapsed_ms", c.Now().Sub(started).Milliseconds())
	return nil
}

// FillCoverage fills the coverage counts on database as the counts loop's first run does
// (CountsDeps.fill), on the wall clock, under coverageFillTimeout, and logging to slog.Default().
func FillCoverage(ctx context.Context, database *store.Store) error {
	return CountsDeps{Store: database}.fill(ctx)
}

// fill fills the coverage counts: the recount over counts that hold nothing yet, so it stays
// exact beside live writes as the recount does, which records in its last group's transaction
// that the fill ended, so a fill cut off before then leaves the counts not filled
// (ErrCoverageNotFilled) and the next fill runs whole. The whole fill runs under one deadline on
// d's clock, coverageFillTimeout (or d.fillBound), and a fill that reaches it fails with
// errFillTimedOut. It logs when it starts and, with its length on d's clock, when it ends.
func (d CountsDeps) fill(ctx context.Context) error {
	c, bound := d.clock(), cmp.Or(d.fillBound, coverageFillTimeout)
	started := c.Now()
	deadline := started.Add(bound)
	fillCtx, cancel := c.WithDeadline(ctx, deadline)
	defer cancel()
	d.log().Info("dispatch embedqueue: coverage counts fill started", "timeout", bound)
	if coverageFillFailures.Load() > 0 && coverageFillFailures.Add(-1) >= 0 {
		return errFillMadeToFail
	}
	if err := recountGroups(fillCtx, c, deadline, d.Store, true); err != nil {
		var pgErr *pgconn.PgError
		if ctx.Err() == nil && (errors.Is(fillCtx.Err(), context.DeadlineExceeded) || errors.As(err, &pgErr) && pgErr.Code == "57014") {
			return fmt.Errorf("%w (%s): %w", errFillTimedOut, bound, err)
		}
		return err
	}
	d.log().Info("dispatch embedqueue: coverage counts filled", "elapsed_ms", c.Now().Sub(started).Milliseconds())
	return nil
}

// CountsDeps are what the counts loop runs with.
type CountsDeps struct {
	Store *store.Store
	// Serving is closed once this process serves: it listens and the registry of live server
	// processes admitted it (cmd/dispatch). RunCounts takes nothing and writes nothing before.
	Serving <-chan struct{}
	// Clock is the time the counts loop reads and waits on: its schedule and its one wait
	// (CountsDeps.wait), the bounds of the fill, the recount and the fold, and the lengths they
	// log. clock.Real() when nil; a test sets a clocktest.Fake, whose timers fire only where the
	// test moves it. No deployment sets it. The statement_timeout of each counts transaction is
	// what is left on it until the bound (countsTransaction), a server timer no fake reaches, and
	// a counts transaction's rollback (coverageRollbackTimeout) stays on the wall clock.
	Clock clock.Clock
	// Logger is where the counts loop and its fill, recount and fold log (CountsDeps.log):
	// slog.Default() when nil. No deployment sets it, and cmd/dispatch leaves it nil. A test of
	// this package sets a recorder of its own, so it reads the loop's lines without the process's
	// default logger and runs beside the package's other tests.
	Logger *slog.Logger
	// fillBound and recountBound, when above 0, bound the fill and the recount in place of
	// coverageFillTimeout and coverageRecountTimeout. TestCoverageStatementScale alone sets them,
	// to a bound past any run it times, so what it reads is each one's whole length; a field
	// rather than a package variable, so no test beside it runs under that bound. 0 in
	// production.
	fillBound, recountBound time.Duration
	// foldRandom, recountRandom and backoffRandom are the random sources of the fold's jitter
	// (foldGap), of the recount's jitter (recountGap) and of the backoff after a failed fill or
	// recount (backoffWait), each a fraction in [0, 1): rand.Float64 when nil, as in production. A
	// test of this package sets them to read each wait it draws exactly.
	foldRandom, recountRandom, backoffRandom func() float64
	// waiting, when set, is told the moment the loop's one wait is for (CountsDeps.wait), once
	// that wait's timer is armed on the clock and before the loop waits on it, on the loop's
	// goroutine. A test of this package reads through it which armed timer is the loop's own:
	// a fold's bound can stand at the same moment (coverageFoldTimeout is coverageFoldInterval).
	// Nil in production.
	waiting func(until time.Time)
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

// RunCounts keeps the previous release's counts until ctx ends or its triggers are dropped. It
// waits for deps.Serving, so nothing runs before the server listens and no start waits for a
// count. Its first run is the fill when no
// fill has ended (fillUnlessFilled), and a recount otherwise; then it folds every
// coverageFoldInterval plus up to coverageFoldJitter (foldGap, CountsDeps.fold), and starts each
// recount the gap its bound's schedule names after the one before started (recountGap,
// CountsDeps.recount), one fold or one recount at a time. Its schedule and its waits run on
// deps' clock (CountsDeps.Clock).
//
// A fill that fails, or that reaches its timeout, is logged at ERROR and run again after a capped
// exponential backoff with full jitter (backoffWait), until one ends; a stop that cuts a fill off
// leaves the counts not filled, and the next start fills again. A failed recount is logged at ERROR
// and run again after the same backoff, which a recount that ends resets, so a recount its bound
// outgrows runs at most every 10 minutes; the folds go on meanwhile. A failed fold is logged at
// ERROR and runs again at the next period. Cmd/dispatch starts it at every start, with an embedder
// or with none, since the counts follow every write whatever embeds.
func RunCounts(ctx context.Context, deps CountsDeps) {
	select {
	case <-ctx.Done():
		return
	case <-deps.Serving:
	}
	ctx = store.ForConcurrentWorker(ctx)
	c := deps.clock()
	foldRandom, recountRandom, backoffRandom := orFloat64(deps.foldRandom), orFloat64(deps.recountRandom), orFloat64(deps.backoffRandom)
	filledAt, ok := deps.fillUnlessFilled(ctx)
	if !ok {
		return
	}
	nextFold := c.Now().Add(foldGap(foldRandom))
	// A start whose counts were filled already recounts at once; a fill was a recount.
	nextRecount := c.Now()
	if !filledAt.IsZero() {
		nextRecount = filledAt.Add(recountGap(recountRandom, coverageRecountTimeout))
	}
	recountFailures := 0
	for {
		recount := !nextRecount.After(nextFold)
		due := nextFold
		if recount {
			due = nextRecount
		}
		if !deps.wait(ctx, due) {
			return
		}
		if gate, err := upkeep.ReadGate(ctx, deps.Store.Pool); err == nil && !gate.KeptTriggers {
			return
		}
		started := c.Now()
		if !recount {
			if err := deps.fold(ctx); err != nil {
				if ctx.Err() != nil {
					return
				}
				deps.log().Error("dispatch embedqueue: coverage counts fold failed; it runs again at the next period", "error", err)
			}
			nextFold = started.Add(foldGap(foldRandom))
			continue
		}
		if err := deps.recount(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			recountFailures++
			wait := backoffWait(backoffRandom, recountFailures)
			deps.log().Error("dispatch embedqueue: coverage counts recount failed; it runs again later",
				"error", err, "elapsed_ms", c.Now().Sub(started).Milliseconds(), "retryIn", wait)
			nextRecount = c.Now().Add(wait)
			continue
		}
		recountFailures = 0
		nextRecount = started.Add(recountGap(recountRandom, coverageRecountTimeout))
	}
}

// fillUnlessFilled is the counts loop's first run where no fill has ended: the fill, run again
// after its backoff until one ends. It answers when the fill that ended started, on d's clock, the
// zero time when the counts were filled already, and false once ctx has ended.
func (d CountsDeps) fillUnlessFilled(ctx context.Context) (filledAt time.Time, ok bool) {
	c, backoffRandom := d.clock(), orFloat64(d.backoffRandom)
	for failures := 0; ; {
		gate, gateErr := upkeep.ReadGate(ctx, d.Store.Pool)
		if gateErr == nil && !gate.KeptTriggers {
			return time.Time{}, false
		}
		started := c.Now()
		var filled bool
		err := gateErr
		if err == nil {
			err = d.Store.Pool.QueryRow(ctx, countsFilled).Scan(&filled)
		}
		switch {
		case err == nil && filled:
			return time.Time{}, true
		case err == nil:
			err = d.fill(ctx)
		default:
			err = fmt.Errorf("read whether the coverage counts are filled: %w", err)
		}
		if ctx.Err() != nil {
			return time.Time{}, false
		}
		if err == nil {
			return started, true
		}
		failures++
		wait := backoffWait(backoffRandom, failures)
		d.log().Error("dispatch embedqueue: coverage counts fill failed; it runs again later",
			"error", err, "elapsed_ms", c.Now().Sub(started).Milliseconds(), "timed_out", errors.Is(err, errFillTimedOut), "retryIn", wait)
		if !d.wait(ctx, c.Now().Add(wait)) {
			return time.Time{}, false
		}
	}
}

// backoffWait is the wait after the failures'th failed fill, or failed recount, in a row: random's
// fraction of its bound, a random time from 0 to it, capped exponential backoff with full jitter
// (https://aws.amazon.com/blogs/architecture/exponential-backoff-and-jitter/).
func backoffWait(random func() float64, failures int) time.Duration {
	return time.Duration(random() * float64(backoffBound(failures)))
}

// backoffBound is the bound of the wait after the failures'th failure in a row: the first is
// coverageFirstBackoff, each later one twice the one before, and none passes
// coverageBackoffCeiling.
func backoffBound(failures int) time.Duration {
	bound := coverageFirstBackoff
	for range failures - 1 {
		if bound >= coverageBackoffCeiling {
			break
		}
		bound *= 2
	}
	return min(bound, coverageBackoffCeiling)
}

// foldGap is how long after a fold started the next one starts: coverageFoldInterval plus the
// fold's jitter, random's fraction of coverageFoldJitter.
func foldGap(random func() float64) time.Duration {
	return coverageFoldInterval + time.Duration(random()*float64(coverageFoldJitter))
}

// recountGap is how long after a recount started the next one starts, for a recount whose
// deadline is timeout (T): the interval recountSchedule names for T plus random's fraction of the
// jitter it names. The loop's T is coverageRecountTimeout.
func recountGap(random func() float64, timeout time.Duration) time.Duration {
	interval, jitter := recountSchedule(timeout)
	return interval + time.Duration(random()*float64(jitter))
}

// wait waits until until on d's clock, and answers false when ctx ends first. It tells d.waiting
// the moment once its timer is armed.
func (d CountsDeps) wait(ctx context.Context, until time.Time) bool {
	c := d.clock()
	timer := c.NewTimer(max(until.Sub(c.Now()), 0))
	defer timer.Stop()
	if d.waiting != nil {
		d.waiting(until)
	}
	select {
	case <-ctx.Done():
		return false
	case <-timer.C():
		return ctx.Err() == nil
	}
}

// RunUpkeepRecount repairs counts after activation. Unlike RunCounts, it folds no marks:
// each worker transaction already moves the effect of its marks into the head's base.
func RunUpkeepRecount(ctx context.Context, deps CountsDeps) {
	select {
	case <-ctx.Done():
		return
	case <-deps.Serving:
	}
	ctx = store.ForConcurrentWorker(ctx)
	c := deps.clock()
	random, backoff := orFloat64(deps.recountRandom), orFloat64(deps.backoffRandom)
	failures := 0
	for started := c.Now(); ctx.Err() == nil; started = c.Now() {
		active, err := deps.recountHead(ctx)
		var next time.Time
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			failures++
			wait := backoffWait(backoff, failures)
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
const headRecountLock = `select pg_try_advisory_xact_lock(hashtext('search-upkeep-recount'))`
const headRecountInputs = `lock table issues, artifacts, artifact_versions, embeddings,
	components, check_results, handoffs, embedding_queue in access share mode`

type headClassError struct {
	Kind, Model   string
	Matched, Dead bool
	Items         int64
}

type headWindowKey struct{ Kind, ID string }

func (d CountsDeps) recountHead(parent context.Context) (bool, error) {
	c, bound := d.clock(), cmp.Or(d.recountBound, coverageRecountTimeout)
	started := c.Now()
	deadline := started.Add(bound)
	ctx, cancel := c.WithDeadline(parent, deadline)
	defer cancel()

	// The guard locks the input relations through correction; the measurement
	// needs its own repeatable-read snapshot. Give the reader its own pool mark
	// before either transaction opens.
	readCtx, err := store.ForConcurrentRead(ctx)
	if err != nil {
		return false, err
	}

	var measured headRecount
	var active, counted bool
	err = countsTransaction(ctx, c, deadline, d.Store, false, func(guard pgx.Tx) error {
		gate, err := upkeep.ReadGateInTx(ctx, guard)
		if err != nil || !gate.On {
			return err
		}
		active = true
		var locked bool
		if err := guard.QueryRow(ctx, headRecountLock).Scan(&locked); err != nil || !locked {
			return err
		}
		if _, err := guard.Exec(ctx, headRecountInputs); err != nil {
			return err
		}
		d.log().Info("dispatch embedqueue: upkeep recount started", "timeout", bound)
		measured, err = d.measureHeadRecount(readCtx, deadline, c)
		if err != nil || measured.activatedAt.IsZero() {
			active = false
			return err
		}
		counted, err = sameHeadActivation(ctx, guard, measured.activatedAt)
		if err != nil || !counted {
			active = false
			return err
		}
		return addHeadCountErrors(ctx, guard, measured.differences)
	})
	if err != nil || !counted {
		return active, err
	}

	for keys := range slices.Chunk(measured.issues, coverageRefreshBatch) {
		if err := countsTransaction(ctx, c, deadline, d.Store, false, func(tx pgx.Tx) error {
			return repairHeadIssues(ctx, tx, keys, measured.activatedAt)
		}); err != nil {
			return active, fmt.Errorf("repair issue coverage state: %w", err)
		}
	}
	for keys := range slices.Chunk(measured.windows, coverageStatementRows) {
		if err := countsTransaction(ctx, c, deadline, d.Store, false, func(tx pgx.Tx) error {
			return repairHeadWindowAges(ctx, tx, keys, measured.activatedAt)
		}); err != nil {
			return active, fmt.Errorf("repair stored window ages: %w", err)
		}
	}
	d.log().Info("dispatch embedqueue: upkeep recounted", "elapsed_ms", c.Now().Sub(started).Milliseconds())
	return active, nil
}

// Check the activation generation before each write, excluding deactivation or a new fill
// until it commits. A fill after the measurement has already replaced the base we measured.
func sameHeadActivation(ctx context.Context, tx pgx.Tx, at time.Time) (bool, error) {
	var same bool
	err := tx.QueryRow(ctx, `select coalesce(marking and activated_at = $1, false)
		from search_upkeep_state where id for share`, at).Scan(&same)
	return same, err
}

type headRecount struct {
	differences []headClassError
	issues      []string
	windows     []headWindowKey
	activatedAt time.Time
}

func (d CountsDeps) measureHeadRecount(ctx context.Context, deadline time.Time, c clock.Clock) (headRecount, error) {
	var measured headRecount
	tx, err := d.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return measured, err
	}
	defer func() {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), coverageRollbackTimeout)
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(deadline.Sub(c.Now()))); err != nil {
		return measured, err
	}
	// Do not wait behind an ACCESS EXCLUSIVE waiter on a lock already held by the
	// guard connection. Leave the guard and let the truncate proceed instead.
	if _, err := tx.Exec(ctx, headRecountInputs+` nowait`); err != nil {
		return measured, err
	}
	gate, err := upkeep.ReadGateInTx(ctx, tx)
	if err != nil || !gate.On {
		return measured, err
	}
	if err := tx.QueryRow(ctx, `select activated_at from search_upkeep_state where id`).Scan(&measured.activatedAt); err != nil {
		return measured, err
	}
	marked, err := readHeadRecountMarks(ctx, tx, &measured)
	if err != nil {
		return measured, fmt.Errorf("measure unapplied marks: %w", err)
	}
	measured.issues, err = collectRecountRows(ctx, tx, pgx.RowTo[string], headIssueDrift, marked)
	if err != nil {
		return measured, fmt.Errorf("find stale issue coverage state: %w", err)
	}
	if err := measureHeadSource(ctx, tx, &measured); err != nil {
		return measured, fmt.Errorf("measure coverage counts and ages: %w", err)
	}
	return measured, tx.Commit(ctx)
}

func collectRecountRows[T any](ctx context.Context, tx pgx.Tx, scan pgx.RowToFunc[T], sql string, args ...any) ([]T, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scan)
}

// Read only owned marks through the source index, then restore the planner's choices
// before reading the full source tables. An issue mark needs only its distinct key.
func readHeadRecountMarks(ctx context.Context, tx pgx.Tx, measured *headRecount) ([]string, error) {
	probe, err := tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := probe.Exec(ctx, `set local enable_seqscan = off; set local enable_bitmapscan = off`); err != nil {
		return nil, err
	}
	rows, err := probe.Query(ctx, headRecountMarks, upkeep.OwnSources)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var marked []string
	for rows.Next() {
		var d headClassError
		if err := rows.Scan(&d.Kind, &d.Model, &d.Matched, &d.Dead, &d.Items); err != nil {
			return nil, err
		}
		if d.Kind == issueKind {
			marked = append(marked, d.Model)
		} else {
			measured.differences = append(measured.differences, d)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return marked, probe.Rollback(ctx)
}

const headRecountMarks = `with marks as materialized (
	select source, kind, key, items from search_upkeep_marks where source = any($1::text[])
), ` + markedIssues + `,
numeric_marks(kind, model, matched, dead, items) as (` + numericMarkClasses + `)
select 'issue', key, false, false, 0::bigint from marked_issues
union all
select kind, model, matched, dead, -sum(items)::bigint from numeric_marks
group by 1, 2, 3, 4 having sum(items) <> 0`

func measureHeadSource(ctx context.Context, tx pgx.Tx, measured *headRecount) error {
	rows, err := tx.Query(ctx, headRecountSource)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var age bool
		var d headClassError
		if err := rows.Scan(&age, &d.Kind, &d.Model, &d.Matched, &d.Dead, &d.Items); err != nil {
			return err
		}
		if age {
			measured.windows = append(measured.windows, headWindowKey{Kind: d.Kind, ID: d.Model})
		} else {
			measured.differences = append(measured.differences, d)
		}
	}
	return rows.Err()
}

// The worker writes source classes of marked issues minus their state classes. The
// repairs below write that same difference for unmarked issues. Subtracting both from
// the source's issue total leaves exactly the state classes to compare with the base;
// comparing those directly avoids counting each unmarked repair twice.
var headRecountSource = `
	with windows as materialized (
		select coalesce(e.kind, q.kind) as kind, coalesce(e.id, q.id) as id,
			e.model, e.pending_since, q.id is not null as queued, coalesce(q.dead, false) as dead,
			coalesce(q.has_text, e.has_text) as has_text,
			coalesce(e.has_vector and e.embedded_hash = coalesce(q.content_hash, e.content_hash), false) as matched
		from (
			select kind, id, model, pending_since, content_hash, embedded_hash,
				embedding is not null as has_vector, text_snapshot ~ '[^[:space:]]' as has_text
			from embeddings where kind = any(` + windowKindArray + `) offset 0
		) e full join (
			select kind, id, dead, content_hash, text_snapshot ~ '[^[:space:]]' as has_text
			from embedding_queue where kind = any(` + windowKindArray + `) offset 0
		) q using (kind, id)
	), expected_ages as (
		select kind, id, model, pending_since, queued
		from windows where matched and (queued or has_text)
	), differences(kind, model, matched, dead, items) as (
		select kind, case when matched then coalesce(model, '') else '' end, matched, dead, count(*)
		from windows where has_text group by 1, 2, 3, 4
		union all select 'issue', model, matched, dead, count(*) from search_upkeep_issues where has_text group by 2, 3, 4
		union all select 'document_version', '', false, false, count(*) from artifact_versions
		union all select 'result', '', false, false, count(*) from check_results
		union all select 'handoff', '', false, false, count(*) from handoffs
		union all select 'component', '', false, false, count(*) from components
		union all select kind, model, matched, dead, -items from search_upkeep_counts
	)
	select false, kind, model, matched, dead, sum(items)::bigint
	from differences group by kind, model, matched, dead having sum(items) <> 0
	union all
	select true, coalesce(w.kind, a.kind), coalesce(w.id, a.id), false, false, 0
	from expected_ages w full join search_upkeep_window_ages a using (kind, id)
	where w.queued or (w.model, w.pending_since) is distinct from (a.model, a.written_at)`

func addHeadCountErrors(ctx context.Context, tx pgx.Tx, differences []headClassError) error {
	if len(differences) == 0 {
		return nil
	}
	n := len(differences)
	kinds, models := make([]string, n), make([]string, n)
	matched, dead := make([]bool, n), make([]bool, n)
	items := make([]int64, n)
	for i, d := range differences {
		kinds[i], models[i], matched[i], dead[i], items[i] = d.Kind, d.Model, d.Matched, d.Dead, d.Items
	}
	_, err := tx.Exec(ctx, `insert into search_upkeep_counts as c (kind, model, matched, dead, items)
		select kind, model, matched, dead, sum(items)
		from unnest($1::text[], $2::text[], $3::boolean[], $4::boolean[], $5::bigint[]) d(kind, model, matched, dead, items)
		group by 1, 2, 3, 4 having sum(items) <> 0
		order by 1, 2, 3, 4
		on conflict (kind, model, matched, dead) do update set items = c.items + excluded.items`,
		kinds, models, matched, dead, items)
	return err
}

const headIssueDrift = `
	select coalesce(c.key, s.key) as key
	from search_upkeep_issue_classes(null) c full join search_upkeep_issues s using (key)
	where (c.has_text, c.matched, c.model, c.dead, c.waited_since) is distinct from
	      (s.has_text, s.matched, s.model, s.dead, s.waited_since)
	and not exists (select from unnest($1::text[]) m(key) where m.key = coalesce(c.key, s.key))
	order by key`

func repairHeadIssues(ctx context.Context, tx pgx.Tx, keys []string, at time.Time) error {
	if _, err := tx.Exec(ctx, headRecountInputs); err != nil {
		return err
	}
	owners, slots := make([]store.Owner, len(keys)), make([]upkeep.Slot, len(keys))
	for i, key := range keys {
		owners[i], slots[i] = store.IssueOwner(key), upkeep.ItemSlot(issueKind, key)
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return err
	}
	if err := upkeep.LockSlots(ctx, tx, slots...); err != nil {
		return err
	}
	same, err := sameHeadActivation(ctx, tx, at)
	if err != nil || !same {
		return err
	}
	if _, err := tx.Exec(ctx, `set local enable_seqscan = off; set local enable_bitmapscan = off`); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, headIssueRepair, keys, upkeep.OwnSources)
	return err
}

// A mark may have arrived after the measurement. Under the slots, leave marked issues
// alone and adjust each unmarked state's class in the same transaction as its repair.
const headIssueRepair = `with eligible as materialized (
	select key from unnest($1::text[]) k(key) where not exists (
		select from search_upkeep_marks where source = any($2::text[])
		and source in ('issue_text', 'issue_item') and search_upkeep_marks.key = k.key
	)
), before as materialized (
	select s.* from eligible k cross join lateral (
		select * from search_upkeep_issues where key = k.key offset 0
	) s order by s.key
), after as materialized (
	select * from search_upkeep_issue_classes(array(select key from eligible))
), removed as (
	delete from search_upkeep_issues s using before b where s.key = b.key
	  and not exists (select from after a where a.key = b.key)
), saved as (
	insert into search_upkeep_issues as s (key, has_text, matched, model, dead, waited_since)
	select key, has_text, matched, model, dead, waited_since from after order by key
	on conflict (key) do update set has_text = excluded.has_text, matched = excluded.matched,
		model = excluded.model, dead = excluded.dead, waited_since = excluded.waited_since
	where (s.has_text, s.matched, s.model, s.dead, s.waited_since) is distinct from
	      (excluded.has_text, excluded.matched, excluded.model, excluded.dead, excluded.waited_since)
), differences as (
	select model, matched, dead, -1 as items from before where has_text
	union all select model, matched, dead, 1 from after where has_text
)
insert into search_upkeep_counts as c (kind, model, matched, dead, items)
select 'issue', model, matched, dead, sum(items) from differences
group by model, matched, dead having sum(items) <> 0 order by model, matched, dead
on conflict (kind, model, matched, dead) do update set items = c.items + excluded.items`

func repairHeadWindowAges(ctx context.Context, tx pgx.Tx, keys []headWindowKey, at time.Time) error {
	if _, err := tx.Exec(ctx, headRecountInputs); err != nil {
		return err
	}
	kinds, ids, slots := make([]string, len(keys)), make([]string, len(keys)), make([]upkeep.Slot, len(keys))
	for i, key := range keys {
		kinds[i], ids[i], slots[i] = key.Kind, key.ID, upkeep.ItemSlot(key.Kind, key.ID)
	}
	if err := upkeep.LockSlots(ctx, tx, slots...); err != nil {
		return err
	}
	same, err := sameHeadActivation(ctx, tx, at)
	if err != nil || !same {
		return err
	}
	// The head never leaves queued text its vector already holds. A hand SQL write
	// can do that: the counts are exact, but the oldest age can differ until this
	// recount settles the queue row, as the old enqueue did for a matched vector.
	if _, err := tx.Exec(ctx, `delete from embedding_queue q using embeddings e,
		unnest($1::text[], $2::text[]) k(kind, id)
		where q.kind = k.kind and q.id = k.id and e.kind = k.kind and e.id = k.id
		and e.embedding is not null and e.embedded_hash = q.content_hash`, kinds, ids); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, headAgeRepair, kinds, ids)
	return err
}

const headAgeRepair = `with keys as materialized (
	select * from unnest($1::text[], $2::text[]) k(kind, id)
), kept as materialized (
	select e.kind, e.id, e.model, e.pending_since as written_at
	from keys k join embeddings e using (kind, id)
	where e.embedding is not null and e.embedded_hash = e.content_hash and e.text_snapshot ~ '[^[:space:]]'
	  and not exists (select from embedding_queue q where q.kind = k.kind and q.id = k.id)
), removed as (
	delete from search_upkeep_window_ages a using keys k where a.kind = k.kind and a.id = k.id
	and not exists (select from kept w where w.kind = k.kind and w.id = k.id)
)
insert into search_upkeep_window_ages as a (kind, id, model, written_at)
select kind, id, model, written_at from kept order by kind, id
on conflict (kind, id) do update set model = excluded.model, written_at = excluded.written_at
where (a.model, a.written_at) is distinct from (excluded.model, excluded.written_at)`
