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
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// The coverage counts are kept by triggers as delta rows (migration
// 20261124011834_search_coverage_counts): each write statement on a counted table inserts one delta
// row for each class it moved, in its own transaction, and the report sums the base rows and the
// delta rows not yet folded (coverageRead). This file is what keeps the base: the fold, which moves
// the delta rows into it every 10 s; the recount, which counts every class from its rows again, so
// a write that fired no trigger is followed; the fill, which is the recount over counts that hold
// nothing yet and records that it ended; and the loop that runs them (RunCounts).
//
// Base replacements and folds share countsLock. The window kinds and the not-indexed kinds whose
// tables grow without bound (rowPartKinds) are repaired one fixed primary-key range at a time, each
// range's insert-only ledger rows replaced under a transaction lock of that range's own (partKey),
// several ranges at once (countsPassWorkers). Only a complete pass reconciles the two ledgers into
// the base, under countsLock, where a fill's attempt is complete once it and the attempts before it
// have repaired every range (repairedParts); no scan of embeddings, artifact_versions,
// check_results or handoffs holds countsLock.

// The counts loop's periods and bounds (RunCounts): a fold every 10 s, plus a jitter of up to 1 s;
// and after a failed fill, or a failed recount, a wait whose first bound is 10 s, each later bound
// twice the one before, and no bound past 10 minutes (CountsDeps.backoff). coverageFoldTimeout
// bounds one fold: a fold still running when the next would start has failed, and the next period
// runs it again.
const (
	coverageFoldInterval = 10 * time.Second
	coverageFoldJitter   = time.Second
	coverageFoldTimeout  = countsWorkTimeout
	// coverageBackoffCeiling is the backoff's cap, the most a bound grows to: a fill or recount that
	// keeps failing is tried again within 10 minutes, 5 minutes apart on average (full jitter draws
	// each wait from 0 up to its bound), so the counts are filled or recounted within 10 minutes of
	// a lasting failure's end, about the regular gap between two recounts (recountSchedule).
	coverageBackoffCeiling = 10 * time.Minute
)

// CoverageFirstBackoff is the first bound of the wait after a failed fill or recount, which
// coverageFirstBackoff starts at: the first retry comes within 10 s, one fold period, so a failure
// that clears at once leaves the counts unfilled, or not recounted, at most that much longer. A
// test can shorten it (ShortenCoverageBackoffForTest) but not lengthen it, so cmd/dispatch refuses
// DISPATCH_TEST_COVERAGE_FILL_BACKOFF above it.
const CoverageFirstBackoff = 10 * time.Second

// coverageRecountTimeout bounds a complete pass, not a transaction. The pass repairs the 5,440
// ranges of the window kinds (windowPartCounts) and the 256 of each kind counted by parts
// (rowPartKinds), 6,208 ranges, at most countsRecountWorkers at once (countsPassWorkers in a
// fill), before reconciling them. Its five-minute budget leaves six minutes between starts
// (recountSchedule), so a completed pass follows an untriggered write within eleven minutes.
// Scale measurements must check the pass as well as its individual transactions.
const coverageRecountTimeout = 5 * time.Minute

// countsWorkTimeout is a counts transaction's client budget for its whole work, from before its
// Begin, and countsRollbackMargin the further client budget for its rollback. They bound how long
// the client waits, not how long the transaction stays open (countsTransaction): no server-wide
// whole-transaction timeout backs them. These wall-clock budgets also apply when a test drives the
// pass's schedule with a fake clock.
const (
	countsWorkTimeout    = 3500 * time.Millisecond
	countsRollbackMargin = 500 * time.Millisecond
)

// countsLockTimeout bounds each lock wait of a counts transaction: the wait for its advisory lock
// before it begins (store.HoldStep.Within), which ends as a lock_timeout does (SQLSTATE 55P03), the
// wait for each of its tables outside it (waitForCountsTables), and every lock a statement of it
// waits for, under countsLockTimeoutSetting, the same second.
const (
	countsLockTimeout        = time.Second
	countsLockTimeoutSetting = `set local lock_timeout = '1s'`
)

// coverageFillTimeout bounds the whole fill (CountsDeps.fill); a fill that reaches it fails.
const coverageFillTimeout = coverageRecountTimeout

var (
	// coverageFirstFillTimeout, when above 0, bounds the first attempt of the counts loop's fill
	// (fillUnlessFilled) in place of coverageFillTimeout, and the attempts after it keep
	// coverageFillTimeout. A test holds that first attempt past its bound and then reads a later
	// attempt end, which repairs every part the held one did not reach, up to 6,208 transactions:
	// a bound of a second cuts them into many attempts on a loaded machine, and the backoff between
	// attempts doubles up to 10 minutes. It is a var for one writer,
	// ShortenCoverageFillTimeoutForTest, which cmd/dispatch calls under a test's hook in a server
	// process of its own, before the counts loop starts. No test of this package writes it.
	coverageFirstFillTimeout time.Duration
	// coverageFirstBackoff is the first bound of the wait after a failed fill or recount, the
	// backoff's base (CountsDeps.backoff), CoverageFirstBackoff unless a test shortened it. It is a
	// var for one writer, ShortenCoverageBackoffForTest, which cmd/dispatch calls under a test's
	// hook in a server process of its own, before the counts loop starts. No test of this package
	// writes it.
	coverageFirstBackoff = CoverageFirstBackoff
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
// share (pg_advisory_xact_lock), which ends with the transaction that took it. countsKey is that
// lock as a hold takes it before the transaction begins (store.HoldKeys): countsHold waits for it
// at session level, countsLock takes it over into the transaction and countsUnlock gives the
// session's back. countsTry takes it in a transaction without waiting, where the transaction's
// relation locks come first (countsLocking.tables). An older build takes countsLock inside its
// transaction; both levels of one key exclude each other.
const (
	countsLock   = `select pg_advisory_xact_lock(hashtext('search-coverage-counts'))`
	countsHold   = `select pg_advisory_lock(hashtext('search-coverage-counts'))`
	countsUnlock = `select pg_advisory_unlock(hashtext('search-coverage-counts'))`
	countsTry    = `select pg_try_advisory_xact_lock(hashtext('search-coverage-counts'))`
)

var countsKey = store.AdvisoryKey{What: "the search coverage counts", Session: countsHold, Xact: countsLock, Unlock: countsUnlock}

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

// issueClasses is the issue's classes, read from the issues' state rows, which the triggers and
// the recount's refresh keep (refreshIssueStates); an issue with nothing to embed holds no class.
const issueClasses = `select '` + issueKind + `'::text, model, matched, dead, count(*)
	from search_coverage_issues where has_text group by model, matched, dead`

// countsGroup is one absolute group's kinds and recount statement.
type countsGroup struct {
	kinds     []string
	statement string
}

// countsGroups counts the issue, after refreshing its state rows, and each kept not-indexed kind
// whose table stays small (notIndexedKinds' items): the component alone. The window kinds and the
// kinds counted by parts (rowPartKinds) are repaired separately, one key range at a time.
var countsGroups = func() []countsGroup {
	groups := []countsGroup{
		{kinds: []string{issueKind}, statement: recountStatement(issueClasses)},
	}
	for _, kind := range notIndexedKinds {
		if !kind.kept || kind.table != "" {
			continue
		}
		groups = append(groups, countsGroup{
			kinds:     []string{kind.kind},
			statement: recountStatement("select '" + kind.kind + "'::text, ''::text, false, false, " + kind.items),
		})
	}
	return groups
}()

// refreshFindKeys bounds how many keys one find of the refresh examines (staleIssueKeys,
// goneIssueKeys): each find reads one window of at most this many keys of its table, in key order,
// as a coverage step's find does (coverStatement), and the next window starts after the last key
// the one before examined, so what one find reads is one window's rows, however few of its table's
// keys are stale or gone. For each issue of its window the stale find reads, by the plan Postgres
// picks for it, at most six blocks of its own: its row of issues, its primary document's row of
// artifacts, a leaf of artifact_versions_artifact_id_number_key (the artifact's random uuid leads
// that key) and the latest version's row, its row of embeddings and its state row; the other
// indexes it reads in key order, a few leaves a window. So a window of 200 reads at most about
// 1,250 blocks on a cold cache, about 0.86 s at production's 0.687 ms a block read, well within the
// 5 s a transaction keeps however large its table grows, where a window of 500 could read about
// 3,000, over 2 s. The gone find reads at most two blocks of its own a row: its state row and its
// issue's row. At scale 1 of the coverage-scale corpus (11,151 issues), with shared buffers emptied
// before each statement, a stale find of 200 keys read 290 to 313 blocks and a gone find 26 to 38,
// where a find that reads on until it has 500 stale keys read 4,796 blocks in one statement over
// three stale issues.
const refreshFindKeys = 200

// staleIssueKeys reads one window of at most $1 issues, in key order, after the key $2, or from it
// in the first window ($3) (issuesWindow), and answers what a coverage step's find answers
// (coverFind): the window's last key, how many issues it holds, and the keys of those whose state
// row is missing or records other inputs than the issue's own now: search_coverage_issue_inputs
// over issueSource, the issue's created_at and its embeddings row's id and xmin, the one rendering
// the refresh records, so a write to any input with its triggers off changes a value or a row's
// xmin and the comparison finds it (issueSource's comment names its one theoretical miss). It only
// reads: it refreshes nothing and locks no row, and refreshIssueStates refreshes the issues it
// answers (refreshIssues).
//
// The join to the state rows bounds their key to the window's, from $2 to the window's last key,
// which changes no row it answers, since every key of the window lies there: Postgres carries no
// range condition from one side of a join to the other, so only bounds written on the state rows
// keep a join the planner may pick, a merge join or a hash join, from reading state rows outside
// the window. At scale 1 of the coverage-scale corpus it picks a merge join, whose scan of the
// state rows reads the window's alone.
var staleIssueKeys = coverFind(issuesWindow("$1", "$2", "$3"), `
		select i.key, null::text as seen, false as vector
		from win i `+issueSourceJoins+`
		left join search_coverage_issues s on s.key = i.key and s.key >= $2 and s.key <= (select max(w.key) from win w)
		where s.inputs is distinct from search_coverage_issue_inputs(`+issueSource+`, i.created_at, e.id, e.xmin)`)

// goneIssueKeys reads one window of at most $1 state rows, in key order, as staleIssueKeys reads
// the issues, and answers the window's last key, how many rows it holds, and the keys of those
// whose issue is gone. It only reads, as staleIssueKeys does; the refresh of those keys
// (refreshIssues) deletes their rows. Its read of the issues is bounded to the window's keys as
// staleIssueKeys bounds its state rows, for the same reason: at that scale Postgres reads them by
// a hash anti join over a bitmap scan of the window's range of issues.
var goneIssueKeys = coverFind(`
		select s.key from search_coverage_issues s
		where s.key >= $2 and (s.key > $2 or $3)
		order by s.key limit $1`, `
		select w.key, null::text as seen, false as vector from win w
		where not exists (select 1 from issues i
			where i.key = w.key and i.key >= $2 and i.key <= (select max(v.key) from win v))`)

// refreshIssues refreshes (search_coverage_issue_refresh) the issues whose keys $1 holds, in key
// order, as every statement that refreshes several issues does, and answers how many. Its plan is
// a sort of the array's keys, with no table to scan or join, so it costs its refreshes and little
// else.
const refreshIssues = `select count(*) from (select search_coverage_issue_refresh(k) from unnest($1::text[]) as k order by k) refreshed`

// markFilled records that a fill ended, in the final reconciliation's transaction.
const markFilled = `insert into search_coverage_filled (done_at) values (now()) on conflict (id) do nothing`

// countsFilled reads whether a fill has ended since the migration that made the counts.
const countsFilled = `select exists (select 1 from search_coverage_filled where id)`

// errFillTimedOut is what a fill that reached its bound (coverageFillTimeout, or
// CountsDeps.fillBound) answers, wrapped around the error of the statement the bound ended.
var errFillTimedOut = errors.New("the search coverage counts fill ran past its timeout")

// errFillMadeToFail is what a fill answers while coverageFillFailures is above 0.
var errFillMadeToFail = errors.New("the search coverage counts fill was made to fail (DISPATCH_TEST_COVERAGE_FILL_FAILURES)")

// countsLocking is what a counts transaction locks before fn runs (countsTransaction): key, the
// advisory lock fn runs under (countsKey, partKey), none where its What is empty; settings, local
// settings fn's statements need; and tables, relation locks the transaction takes before key
// (reconcileTables), with try, key's spelling that takes it inside the transaction without waiting
// (countsTry).
type countsLocking struct {
	key      store.AdvisoryKey
	settings string
	tables   string
	try      string
}

// countsTransaction budgets the client's wait for the whole transaction, not just for each
// statement: its work has 3.5 wall-clock seconds from before Begin (countsWorkTimeout), its
// rollback a further half second (countsRollbackMargin), and its statements run under a local
// statement_timeout of the work's remaining time. When a budget passes the client stops waiting;
// the server ends the transaction only once its backend handles the statement timeout, the
// rollback or the lost connection, which a backend waiting on storage can do later. No server-wide
// whole-transaction timeout backs these budgets, nor ends a transaction a stalled client leaves
// idle.
// The pass deadline is supplied separately because a fake clock keeps its deadline to itself.
//
// A transaction whose key is its first lock waits for that key before it begins, in session-level
// tries on the connection it then runs on (store.Pool.BeginHolding), for at most countsLockTimeout,
// which ends the wait with a lock_timeout's SQLSTATE 55P03 as the lock statement inside the
// transaction ended before; the work's budget runs from before that wait, so a wait spends it. The
// bounds' round trip then sets the statement timeout, countsLockTimeoutSetting and locking's
// settings, before fn, so fn's statements, each with a snapshot of its own, see the commit of the
// key's previous holder. Every setting is local and every advisory lock is transaction-scoped once
// the transaction has begun.
//
// A transaction whose tables come before its key takes both where they always stood, the tables
// and then the key, but neither waits inside it: the tables NOWAIT and the key by its try. A holder
// of a table's ACCESS EXCLUSIVE lock, or a waiter for it queued ahead, may itself wait on a
// transaction of an older build that holds the table and waits for the key, so the key is never
// held while a table is waited for. Where either is not free at once the transaction rolls back,
// waits for what was busy outside any transaction - the tables by waitForCountsTables, the key by a
// hold of it given back at once (waitForCountsKey) - and begins again from the start. Each wait
// gives up at countsLockTimeout, and the whole at the work's budget.
func countsTransaction(ctx context.Context, c clock.Clock, deadline time.Time, database *store.Store, locking countsLocking, fn func(context.Context, pgx.Tx) error) error {
	started := time.Now()
	work := min(countsWorkTimeout, deadline.Sub(c.Now()))
	if work <= 0 {
		return context.DeadlineExceeded
	}
	ctx, cancel := context.WithTimeout(ctx, work)
	defer cancel()
	for {
		var tx pgx.Tx
		var err error
		if locking.key.What != "" && locking.tables == "" {
			tx, err = database.Pool.BeginHolding(ctx, pgx.TxOptions{}, store.HoldKeys(locking.key).Within(countsLockTimeout))
			if err != nil {
				return fmt.Errorf("take the counts transaction's lock before it begins: %w", err)
			}
		} else if tx, err = database.Pool.Begin(ctx); err != nil {
			return err
		}
		busy, err := countsWork(ctx, started, work, tx, locking, fn)
		switch busy {
		case countsTablesBusy:
			err = waitForCountsTables(ctx, started, work, database.Pool, locking.tables)
		case countsKeyBusy:
			err = waitForCountsKey(ctx, database.Pool, locking.key)
		default:
			return err
		}
		if err != nil {
			return err
		}
	}
}

// countsBusy is what one attempt of a counts transaction found not free at once (countsWork).
type countsBusy int

const (
	countsFree countsBusy = iota
	countsTablesBusy
	countsKeyBusy
)

// countsWork is one attempt of countsTransaction on tx: its bounds, its locks and fn, and its
// commit. It rolls tx back unless it committed, and answers which of locking's tables or then its
// key was not free at once, so the transaction begins again once the wait for it is over.
func countsWork(ctx context.Context, started time.Time, work time.Duration, tx pgx.Tx, locking countsLocking, fn func(context.Context, pgx.Tx) error) (countsBusy, error) {
	defer func() {
		rollback, cancel := context.WithDeadline(context.WithoutCancel(ctx), started.Add(countsWorkTimeout+countsRollbackMargin))
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	remaining := work - time.Since(started) - time.Millisecond
	if remaining < time.Millisecond {
		return countsFree, context.DeadlineExceeded
	}
	setup := store.StatementTimeoutSetting(remaining) + "; " + countsLockTimeoutSetting
	if locking.settings != "" {
		setup += "; " + locking.settings
	}
	if locking.tables != "" {
		setup += "; lock table " + locking.tables + " in access share mode nowait"
	}
	if _, err := tx.Exec(ctx, setup); err != nil {
		var pgErr *pgconn.PgError
		if locking.tables != "" && errors.As(err, &pgErr) && pgErr.Code == "55P03" {
			return countsTablesBusy, nil
		}
		return countsFree, fmt.Errorf("bound the counts transaction and take its locks: %w", err)
	}
	if locking.tables != "" {
		var took bool
		if err := tx.QueryRow(ctx, locking.try).Scan(&took); err != nil {
			return countsFree, fmt.Errorf("take the counts transaction's lock: %w", err)
		}
		if !took {
			return countsKeyBusy, nil
		}
	}
	if err := fn(ctx, tx); err != nil {
		return countsFree, err
	}
	return countsFree, tx.Commit(ctx)
}

// waitForCountsTables waits, outside any transaction, until tables can be locked in ACCESS SHARE
// mode. Each try is one simple query, and so one implicit transaction that holds the tables only
// until the query ends: its lock_timeout is countsLockTimeoutSetting, the counts transaction's own,
// for each table it waits for, and its statement_timeout store.SessionLockTry, or the work's
// remaining time where that is less, for the whole try, since it takes one table after another. A
// try that waited longer for one table ends with that lock_timeout's SQLSTATE 55P03, which ends the
// wait as the same lock inside the transaction ended it; a try store.SessionLockTry ended while each
// of its tables was granted in time is followed by the next, and every other error, or the end of
// the work's budget, ends the wait.
func waitForCountsTables(ctx context.Context, started time.Time, work time.Duration, pool *store.Pool, tables string) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	for {
		remaining := work - time.Since(started) - time.Millisecond
		if remaining < time.Millisecond {
			return context.DeadlineExceeded
		}
		bound := min(store.SessionLockTry, remaining)
		_, err := conn.Exec(ctx, store.StatementTimeoutSetting(bound)+"; "+countsLockTimeoutSetting+"; lock table "+tables+" in access share mode")
		if err == nil {
			return nil
		}
		var pgErr *pgconn.PgError
		if bound < remaining && ctx.Err() == nil && errors.As(err, &pgErr) && pgErr.Code == "57014" {
			continue
		}
		return fmt.Errorf("wait for the counts transaction's tables outside it: %w", err)
	}
}

// waitForCountsKey waits for key outside any transaction as a counts transaction whose first lock
// it is waits for it (store.Pool.BeginHolding, for at most countsLockTimeout), and gives it back at
// once: the transaction it begins holding key is rolled back before it answers, so the next attempt
// takes key where it stands, after the tables, by its try.
func waitForCountsKey(ctx context.Context, pool *store.Pool, key store.AdvisoryKey) error {
	tx, err := pool.BeginHolding(ctx, pgx.TxOptions{}, store.HoldKeys(key).Within(countsLockTimeout))
	if err != nil {
		return fmt.Errorf("take the counts transaction's lock before it begins: %w", err)
	}
	return tx.Rollback(ctx)
}

// countsPassWorkers bounds the transactions one fill or recount runs at once (passTransactions):
// a fill runs this many, and a recount countsRecountWorkers.
// A pass's time is its rows': at scale 4 of coverage-scale.sh's corpus, 3,980,264 items, a fill on
// one connection spent 50.0 s of its 76.9 s in the window part statements, about 12.7 µs a window
// row, each row's heap page a random one of the table's, and 20.5 s in the refresh's statements,
// where a part transaction's other round trips took 0.65 ms on a test Postgres. So the
// pass runs its independent transactions side by side: the refresh's batches, each locking its
// own issues' state rows, and the parts' repairs, each writing its own part's ledger rows under
// its own lock (partKey). Four is the CPUs of the coverage-scale Job, whose database server runs
// beside the test. Each transaction runs on one connection of the shared pool (store.Pool, 63 at
// sharedPoolSize) under countsWorkTimeout and countsRollbackMargin, takes no other connection
// while it holds it, and waits on no other transaction of the pass, so a pass runs at most four
// transactions at any moment and cannot deadlock the pool. A backend still ending a transaction
// whose budget passed (countsTransaction) works beside them.
const countsPassWorkers = 4

// countsRecountWorkers is how many transactions a recount runs at once, fewer than a fill's: a
// recount starts every six minutes (recountSchedule at coverageRecountTimeout, five minutes) beside
// the writes it counts, and its reads write too. The first read of a row version no vacuum has
// seen prunes its page and sets its hint bits, which dirties the page, and once shared_buffers is
// full the recount's own backends write those pages out to make room. In coverage-scale.sh's
// state all, where every page of embeddings holds such a version, at scale 4 on its server
// (shared_buffers 256 MB, fsync, full_page_writes and synchronous_commit off): with four
// transactions at once the scale test's two writers of window rows and its fold each took up to
// 1.04 s, where beside a recount on one connection none took over 92.8 ms; with two, the fold
// took at most 69.1 ms and a writer 1.24 s once. pg_stat_activity, sampled every 100 ms, showed
// that writer waiting on a WAL write (IO WalWrite, and the other writer on LWLock WALWrite) while
// both recount transactions waited on writing out data pages (IO DataFileWrite). The fill, which
// runs once and leaves nothing to serve until it ends, keeps countsPassWorkers.
const countsRecountWorkers = 2

// passTransactions runs one pass's transactions, at most limit at once. start runs a transaction
// on a goroutine of its own, under a hold mark of its own (poolguard.ForConcurrentWorker), and the
// pass's own goroutine runs what follows it (its after) once it has committed, so the pass's
// records, its log lines and partRepaired never run at once and run where the pass runs. own runs
// one of the pass's own transactions, such as a find whose keys the next transactions refresh, on
// the pass's goroutine. The first transaction that fails cancels the others' context, start and
// own start nothing more, and the failure ends the pass once every transaction it started has
// ended (wait), so no transaction of a pass outlives it.
type passTransactions struct {
	ctx     context.Context
	cancel  context.CancelFunc
	limit   int
	running int
	ended   chan passTransaction
	err     error
}

// passTransaction is how one transaction start ran ended: its error, and what follows it.
type passTransaction struct {
	err   error
	after func()
}

// newPassTransactions is a pass of at most limit transactions at once under ctx.
func newPassTransactions(ctx context.Context, limit int) *passTransactions {
	ctx, cancel := context.WithCancel(ctx)
	return &passTransactions{ctx: ctx, cancel: cancel, limit: limit, ended: make(chan passTransaction, limit)}
}

// free waits until fewer than limit of p's transactions run, ending each that ends meanwhile, and
// reports whether none of p's transactions has failed.
func (p *passTransactions) free() bool {
	for p.running >= p.limit {
		p.end(<-p.ended)
	}
	return p.err == nil
}

// start runs work as one of p's transactions once fewer than limit run, and after on the pass's
// goroutine once work has ended without an error, and reports whether it started work: once a
// transaction of p has failed it starts none.
func (p *passTransactions) start(work func(context.Context) error, after func()) bool {
	if !p.free() {
		return false
	}
	p.running++
	ctx := poolguard.ForConcurrentWorker(p.ctx)
	go func() { p.ended <- passTransaction{work(ctx), after} }()
	return true
}

// own runs work, one of the pass's own transactions, on the pass's goroutine once fewer than limit
// others run. Once a transaction of p has failed it runs nothing. A failure, work's or an earlier
// one, waits for p's other transactions to end and is what own answers.
func (p *passTransactions) own(work func(context.Context) error) error {
	if p.free() {
		if err := work(p.ctx); err != nil {
			p.fail(err)
		}
	}
	if p.err != nil {
		return p.wait()
	}
	return nil
}

// wait waits for every transaction of p to end, ending each, and answers the first that failed.
func (p *passTransactions) wait() error {
	for p.running > 0 {
		p.end(<-p.ended)
	}
	return p.err
}

// end is the pass's goroutine's part in one transaction's end: what follows the transaction where
// it committed, even after another failed, since its repair stands, and otherwise its failure.
func (p *passTransactions) end(t passTransaction) {
	p.running--
	if t.err != nil {
		p.fail(t.err)
	} else if t.after != nil {
		t.after()
	}
}

// fail records the pass's first failure and cancels its other transactions.
func (p *passTransactions) fail(err error) {
	if p.err == nil {
		p.err = err
		p.cancel()
	}
}

// close waits for every transaction of p to end and releases p's context.
func (p *passTransactions) close() {
	_ = p.wait()
	p.cancel()
}

// fold runs one fold (foldDeltas) under the counts lock, within coverageFoldTimeout on d's clock.
func (d CountsDeps) fold(ctx context.Context) error {
	c := d.clock()
	deadline := c.Now().Add(coverageFoldTimeout)
	ctx, cancel := c.WithDeadline(ctx, deadline)
	defer cancel()
	return countsTransaction(ctx, c, deadline, d.Store, countsLocking{key: countsKey}, func(ctx context.Context, tx pgx.Tx) error {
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
// (goneIssueKeys), one window of at most refreshFindKeys keys a find, from the table's first key
// to its last, each window found in a transaction of its own on the pass's goroutine that only
// reads, and refreshes each window's keys (refreshIssues) in transactions of at most
// coverageRefreshBatch keys, the pass's transactions (passTransactions), beside one another and
// beside the next window's find; it returns once every refresh has ended. Two refreshes at once
// lock different issues' state rows, each batch's in key order. None of them takes the counts
// lock: a refresh writes state rows, and through their trigger delta rows, as any write does, and
// no base row.
//
// The windows of one find hold every key of its table once: each starts after the last key the
// one before examined, and a window that held fewer keys than it could ends the walk. A refresh
// computes its issue's row from the issue as it stands when it runs, so it is right whatever ran
// between the find and it: an issue a trigger refreshed in between is refreshed to the row it
// already holds, and an issue gone by then has its state row deleted. So every issue stale when
// refreshIssueStates starts is refreshed, by it or by a trigger, and every state row whose issue
// is gone is deleted.
func refreshIssueStates(pass *passTransactions, c clock.Clock, deadline time.Time, database *store.Store) error {
	for _, find := range []coverStatement{{find: staleIssueKeys}, {find: goneIssueKeys}} {
		var after *string
		for {
			// Each window's keys are its own: the refreshes of the window before may still read theirs.
			var window coverWindow
			if err := pass.own(func(ctx context.Context) error {
				if err := countsTransaction(ctx, c, deadline, database, countsLocking{}, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					window, err = find.read(ctx, tx, nil, refreshFindKeys, after)
					return err
				}); err != nil {
					return fmt.Errorf("find the issues' coverage states to refresh: %w", err)
				}
				return nil
			}); err != nil {
				return err
			}
			for batch := range slices.Chunk(window.keys, coverageRefreshBatch) {
				if !pass.start(func(ctx context.Context) error {
					if err := countsTransaction(ctx, c, deadline, database, countsLocking{}, func(ctx context.Context, tx pgx.Tx) error {
						_, err := tx.Exec(ctx, refreshIssues, batch)
						return err
					}); err != nil {
						return fmt.Errorf("refresh the issues' coverage states: %w", err)
					}
					return nil
				}, nil) {
					return pass.wait()
				}
			}
			if window.reached == nil || window.examined < refreshFindKeys {
				break
			}
			after = window.reached
		}
	}
	return pass.wait()
}

// recountGroups first refreshes issues and recounts the absolute groups. A pass then commits every
// window part and every row part before its final reconciliation; a failed or cancelled pass never
// reconciles or marks a fill complete. A later recount repairs every part again, and a later
// attempt of the same fill leaves out the parts an earlier attempt of it repaired
// (CountsDeps.fillRepaired). The refresh's batches and then the parts run up to passWorkers(fill)
// transactions at once (passTransactions), and each step starts once every transaction of the step
// before has ended.
func (d CountsDeps) recountGroups(ctx context.Context, c clock.Clock, deadline time.Time, fill bool) error {
	pass := newPassTransactions(ctx, d.passWorkers(fill))
	defer pass.close()
	if err := refreshIssueStates(pass, c, deadline, d.Store); err != nil {
		return err
	}
	for _, group := range countsGroups {
		if err := pass.own(func(ctx context.Context) error {
			if err := countsTransaction(ctx, c, deadline, d.Store, countsLocking{key: countsKey}, func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, group.statement, group.kinds)
				return err
			}); err != nil {
				return fmt.Errorf("recount %s: %w", strings.Join(group.kinds, ", "), err)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	var earlier repairedParts
	if fill {
		earlier = d.fillRepaired
	}
	if err := d.repairParts(pass, c, deadline, earlier); err != nil {
		return err
	}
	return pass.own(func(ctx context.Context) error {
		return countsTransaction(ctx, c, deadline, d.Store, reconcileLocking, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, reconcileWindowParts, windowCoverageKinds); err != nil {
				return fmt.Errorf("reconcile the window coverage counts: %w", err)
			}
			if _, err := tx.Exec(ctx, reconcileRowParts, rowPartKinds); err != nil {
				return fmt.Errorf("reconcile the %s coverage counts: %w", strings.Join(rowPartKinds, ", "), err)
			}
			if fill {
				if _, err := tx.Exec(ctx, markFilled); err != nil {
					return fmt.Errorf("record the fill: %w", err)
				}
			}
			return nil
		})
	})
}

// reconcileTables are locked in ACCESS SHARE mode before countsLock in the final reconciliation
// (reconcileLocking). A TRUNCATE of a table a ledger counts empties that ledger, its deltas and
// its base together; taking the table's lock first keeps that commit from falling between a
// reconciliation's snapshot and its base-row writes. ACCESS SHARE is refused only beside an ACCESS
// EXCLUSIVE holder or a waiter for it queued ahead, such as a truncate or a schema change, and the
// tables are named in the order migration 20261124011834 takes them in. An older build takes them in
// this order too, inside its transaction, before it waits there for countsLock.
const reconcileTables = `artifact_versions, embeddings, check_results, handoffs`

// reconcileLocking is the final reconciliation's locks: reconcileTables, then the counts lock, in
// that order and each without waiting inside the transaction (countsTransaction), so it never
// waits for one of the tables while it holds the counts lock, nor for either while it holds the
// other.
var reconcileLocking = countsLocking{key: countsKey, tables: reconcileTables, try: countsTry}

// The ledgers' names in their parts' transaction locks (partKey).
const (
	windowPartsLedger = "search-coverage-window-parts"
	rowPartsLedger    = "search-coverage-row-parts"
)

// The three spellings of a part's lock (partKey): $1 is ledger:kind and $2 the part.
const (
	partHold   = `select pg_advisory_lock(hashtext($1::text), $2::int)`
	partXact   = `select pg_advisory_xact_lock(hashtext($1::text), $2::int)`
	partUnlock = `select pg_advisory_unlock(hashtext($1::text), $2::int)`
)

// partKey is the lock of part of kind in ledger: the two-key advisory lock of hashtext(ledger:kind)
// and part, whose keys no single-key lock shares, the lock an older build takes inside its
// transaction with both keys written as literals. A repair holds it before its transaction begins
// (countsTransaction). Two repairs of one part, of one pass or of two, of one process or of two,
// run one after the other, each statement taking its snapshot once the repair before it has
// committed, so it sees and replaces that repair's ledger rows rather than adding a second count
// beside them. Repairs of different parts take different locks and run at once, since each writes
// only its own part's ledger rows.
func partKey(ledger, kind string, part int) store.AdvisoryKey {
	name := ledger + ":" + kind
	return store.AdvisoryKey{What: name, Session: partHold, Xact: partXact, Unlock: partUnlock, Args: []any{name, part}}
}

// windowHasText is a window part statement's test of a row's text, the counting trigger's
// `text_snapshot ~ '[^[:space:]]'`, which it equals: a text whose first 64 characters hold one that
// is not white space holds one, and only a text whose first 64 are all white space is matched
// whole. The regular expression widens every character of its subject, and a compressed text is
// decompressed whole for it; substr decompresses and reads a text's first characters alone.
// Through an index over the 73,826 document_block rows of the corpus at scale 0.1, every page in
// shared buffers on a test Postgres, the rows alone read in 60 ms, with the regular expression
// alone in 331 ms and with this test in 199 ms.
const windowHasText = `(substr(text_snapshot, 1, 64) ~ ` + somethingToEmbedPattern + ` or text_snapshot ~ ` + somethingToEmbedPattern + `)`

// windowPartCounts is how many fixed primary-key ranges, parts, each window kind is repaired in,
// each part in a transaction of its own (repairParts); search_coverage_part_bounds names one bound
// fewer for each kind, the lower bound of every part but the first. A part's statement reads each
// of its rows' heap tuple (it tests embedding, embedded_hash, content_hash and text_snapshot), a
// random page of embeddings each, so on a cold cache it costs about one random read a row. At 256
// parts a kind, a document_block part held about 11,500 rows at scale 4 of coverage-scale.sh's
// corpus and ran past countsWorkTimeout at a server's first start there, its cache cold and its
// boot passes reading beside it. So each kind has the fewest parts, a power of two, that hold at
// most 1,000 rows each on average at scale 4 of the corpus (testdata/coverage_corpus.sql,
// production's counts of 2026-11-17 times 4), about 200 or fewer at production's counts:
//
//   - document_block: 4,096 parts, 721 rows a part of 2,953,020 at scale 4 and 180 of 738,255 at
//     production's;
//   - comment_block: 1,024, 721 of 738,220 and 180 of 184,555;
//   - message_block: 256, 756 of 193,544 and 189 of 48,386;
//   - ask_part: 64, 801 of 51,264 and 200 of 12,816.
//
// A window's id starts with its owner's random uuid after the kind's prefix, and the bounds are hex
// prefixes at one step, so the parts hold about equal shares; every window of an owner is in one
// part. More parts cost their transactions' other round trips: the scale-4 fill countsPassWorkers
// describes measured 0.65 ms of them a part transaction on a test Postgres, at which 5,440 parts
// would take about 3.5 s of one connection. The trigger's lookup of a written row's part
// (search_coverage_part, migration 20261209031040) reads at most two literal arrays of 63 bounds
// for document_block and comment_block, not the kind's whole array of bounds.
var windowPartCounts = map[string]int{
	"document_block": 4096,
	"comment_block":  1024,
	"message_block":  256,
	"ask_part":       64,
}

// windowParts is how many parts the window kinds have together (windowPartCounts), every one of
// which a complete pass repairs.
var windowParts = func() (parts int) {
	for _, kind := range windowCoverageKinds {
		parts += windowPartCounts[kind]
	}
	return parts
}()

// windowPartStatement replaces the ledger of one fixed primary-key range at one snapshot.
// Trigger rows visible there are replaced by the exact count. An open writer's rows and its
// ledger inserts are both invisible; its inserts survive and apply when it commits.
// Separate edge statements leave every finite bound in Index Cond, including generic plans: the
// first part's has no lower bound and the last part's no upper bound, and each takes its part's
// bounds from search_coverage_part_bounds by the part's number ($2), whatever the kind's count.
func windowPartStatement(first, last bool) string {
	rangeSQL := `id >= (search_coverage_part_bounds($1::text))[$2::int]
		        and id < (search_coverage_part_bounds($1::text))[$2::int + 1]`
	if first {
		rangeSQL = `id < (search_coverage_part_bounds($1::text))[1]`
	} else if last {
		rangeSQL = `id >= (search_coverage_part_bounds($1::text))[$2::int]`
	}
	return `
	with counted (model, matched, dead, items) as materialized (
		select case when embedding is not null and embedded_hash = content_hash then coalesce(model, '') else '' end,
		       coalesce(embedding is not null and embedded_hash = content_hash, false), dead, count(*)
		from embeddings
		where kind = $1::text and ` + rangeSQL + ` and ` + windowHasText + `
		group by 1, 2, 3),
	moved as (
		delete from search_coverage_window_parts where kind = $1::text and part = $2::smallint
		returning model, matched, dead, items),
	kept as (
		insert into search_coverage_window_parts (kind, part, model, matched, dead, items)
		select $1::text, $2::smallint, model, matched, dead, items from counted)
	select model, matched, dead, coalesce(c.items, 0) - coalesce(m.items, 0) as drift,
	       exists (select 1 from moved) as held_ledger
	from counted c full join (
		select model, matched, dead, sum(items)::bigint as items from moved group by 1, 2, 3
	) m using (model, matched, dead)
	where coalesce(c.items, 0) <> coalesce(m.items, 0)`
}

// windowPartStatements are windowPartStatement's three forms: the first part's, a middle part's
// and the last part's.
var windowPartStatements = [3]string{windowPartStatement(true, false), windowPartStatement(false, false), windowPartStatement(false, true)}

// statementForWindowPart is the statement of part of kind (windowPartStatements).
func statementForWindowPart(kind string, part int) string {
	switch part {
	case 0:
		return windowPartStatements[0]
	case windowPartCounts[kind] - 1:
		return windowPartStatements[2]
	}
	return windowPartStatements[1]
}

// Reconciliation reads the small ledger, never embeddings. Resetting the base to the ledger
// sum and removing the deltas at the same snapshot preserves base + visible deltas = ledger.
// A fold cannot overlap it, and a triggered writer adds the same effect to ledger and deltas.
// Old builds can still fold or run their absolute recount under countsLock.
var reconcileWindowParts = recountStatement(`
	select kind, model, matched, dead, sum(items)::bigint
	from search_coverage_window_parts group by kind, model, matched, dead`)

type windowPartDrift struct {
	model         string
	matched, dead bool
	items         int64
	heldLedger    bool
}

// windowDriftTotal keeps both directions as well as the net: opposite drifts in two parts must
// not disappear from the summary when they cancel. It is logged as one structured list per pass.
type windowDriftTotal struct {
	Kind         string `json:"kind"`
	Model        string `json:"model"`
	Matched      bool   `json:"matched"`
	Dead         bool   `json:"dead"`
	Parts        int    `json:"parts"`
	DriftItems   int64  `json:"drift_items"`
	AddedItems   int64  `json:"added_items"`
	RemovedItems int64  `json:"removed_items"`
}

// repairedParts is the ranges of both ledgers whose repairs an earlier attempt of one fill
// committed, by ledger, kind and part (CountsDeps.fillRepaired), which the attempts after it leave
// out (repairParts), so a fill whose range transactions together outlast its bound
// (coverageFillTimeout) still ends: each attempt repairs ranges the ones before it left, where an
// attempt that began at the first range again would reach the same bound at the same range. A
// range's repair replaces its ledger rows with their exact count at one snapshot, and every
// triggered write after that snapshot adds its effect to the ledger and the deltas alike, so the
// range's ledger stays exact until the reconciliation sums it, in the same attempt or a later one,
// as the ranges of one pass, each repaired at a snapshot of its own, do. A write made with its
// table's triggers off after a range's repair is left to the next recount, as it is within one
// pass.
type repairedParts map[repairedPart]struct{}

// repairedPart is one range of a ledger: its ledger's name (windowPartsLedger, rowPartsLedger),
// its kind and its part.
type repairedPart struct {
	ledger, kind string
	part         int
}

// has reports whether r holds part of kind in ledger; a nil r holds none.
func (r repairedParts) has(ledger, kind string, part int) bool {
	_, ok := r[repairedPart{ledger, kind, part}]
	return ok
}

// add records part of kind in ledger in r, unless r is nil.
func (r repairedParts) add(ledger, kind string, part int) {
	if r != nil {
		r[repairedPart{ledger, kind, part}] = struct{}{}
	}
}

// repairParts repairs every part of both ledgers that earlier does not hold, each in a transaction
// of its own under its own lock (partKey), the pass's transactions (passTransactions): the 5,440
// window parts (windowPartCounts), the kind of most rows first, then the 768 row parts, whose
// counts read the primary key alone. Each part whose repair commits is added to earlier (a nil
// earlier, a recount's, leaves none out and records none). A part whose transaction fails is tried
// once more, and a second failure ends the pass before it reconciles, once the parts already
// running have ended. As a window part's repair commits it logs a warning for each drifted class
// of a part that held ledger rows, and once every part it started has ended it logs the window
// repairs' one summary, whose totals are this pass's repairs and whose complete counts the parts
// earlier held as repaired.
func (d CountsDeps) repairParts(pass *passTransactions, c clock.Clock, deadline time.Time, earlier repairedParts) error {
	type class struct {
		kind, model   string
		matched, dead bool
	}
	totals := map[class]*windowDriftTotal{}
	parts, emptyParts, repaired, repairedBefore := 0, 0, 0, 0
	// record runs on the pass's goroutine for each window part whose repair committed.
	record := func(kind string, part int, drift []windowPartDrift) {
		repaired++
		if len(drift) != 0 {
			parts++
			if !drift[0].heldLedger {
				emptyParts++
			}
		}
		for _, row := range drift {
			key := class{kind, row.model, row.matched, row.dead}
			total := totals[key]
			if total == nil {
				total = &windowDriftTotal{Kind: kind, Model: row.model, Matched: row.matched, Dead: row.dead}
				totals[key] = total
			}
			total.Parts++
			total.DriftItems += row.items
			if row.items > 0 {
				total.AddedItems += row.items
			} else {
				total.RemovedItems -= row.items
			}
			if row.heldLedger {
				d.log().Warn("dispatch embedqueue: window coverage ledger repaired",
					"kind", kind, "part", part, "model", row.model, "matched", row.matched, "dead", row.dead, "drift_items", row.items)
			}
		}
	}
	startEach := func() {
		for _, kind := range windowCoverageKinds {
			for part := range windowPartCounts[kind] {
				if earlier.has(windowPartsLedger, kind, part) {
					repairedBefore++
					continue
				}
				var drift []windowPartDrift
				repair := func(ctx context.Context) error {
					drift = drift[:0]
					// No other index bounds both kind and id: partSettings keep this range scan
					// independent of statistics or of the share of rows whose vectors are current.
					return countsTransaction(ctx, c, deadline, d.Store, countsLocking{key: partKey(windowPartsLedger, kind, part), settings: partSettings}, func(ctx context.Context, tx pgx.Tx) error {
						rows, err := tx.Query(ctx, statementForWindowPart(kind, part), kind, part)
						if err != nil {
							return err
						}
						drift, err = pgx.AppendRows(drift, rows, func(row pgx.CollectableRow) (windowPartDrift, error) {
							var drifted windowPartDrift
							err := row.Scan(&drifted.model, &drifted.matched, &drifted.dead, &drifted.items, &drifted.heldLedger)
							return drifted, err
						})
						return err
					})
				}
				if !pass.start(func(ctx context.Context) error {
					return repairTwice(ctx, "window coverage "+kind, part, repair)
				}, func() {
					record(kind, part, drift)
					earlier.add(windowPartsLedger, kind, part)
					d.repaired(kind, part)
				}) {
					return
				}
			}
		}
		for i, kind := range rowPartKinds {
			for part := range 256 {
				if earlier.has(rowPartsLedger, kind, part) {
					continue
				}
				first, last := rowPartBounds(part)
				repair := func(ctx context.Context) error {
					return countsTransaction(ctx, c, deadline, d.Store, countsLocking{key: partKey(rowPartsLedger, kind, part), settings: partSettings}, func(ctx context.Context, tx pgx.Tx) error {
						_, err := tx.Exec(ctx, rowPartStatements[i], kind, part, first, last)
						return err
					})
				}
				if !pass.start(func(ctx context.Context) error {
					return repairTwice(ctx, kind+" coverage", part, repair)
				}, func() {
					earlier.add(rowPartsLedger, kind, part)
					d.repaired(kind, part)
				}) {
					return
				}
			}
		}
	}
	startEach()
	err := pass.wait()
	// The summary includes the committed repairs of an incomplete pass too. Its caller logs the
	// error; complete tells an operator these totals do not describe all of the window parts.
	summary := make([]windowDriftTotal, 0, len(totals))
	for _, total := range totals {
		summary = append(summary, *total)
	}
	slices.SortFunc(summary, func(a, b windowDriftTotal) int {
		if n := cmp.Compare(a.Kind, b.Kind); n != 0 {
			return n
		}
		if n := cmp.Compare(a.Model, b.Model); n != 0 {
			return n
		}
		if a.Matched != b.Matched {
			if a.Matched {
				return 1
			}
			return -1
		}
		if a.Dead != b.Dead {
			if a.Dead {
				return 1
			}
			return -1
		}
		return 0
	})
	d.log().Info("dispatch embedqueue: window coverage ledger repair summary",
		"complete", repaired+repairedBefore == windowParts, "parts_with_drift", parts, "empty_parts_with_drift", emptyParts, "drift_by_class", summary)
	return err
}

// repairTwice runs repair, and once more where it fails while ctx has not ended, and answers the
// second failure naming the part, what of what.
func repairTwice(ctx context.Context, what string, part int, repair func(context.Context) error) error {
	err := repair(ctx)
	if err == nil || ctx.Err() != nil {
		return err
	}
	if err := repair(ctx); err != nil {
		return fmt.Errorf("repair %s part %d: %w", what, part, err)
	}
	return nil
}

// partSettings keep a part statement of either ledger on its table's primary key: no statistics,
// share of all-visible pages or share of current vectors turns the read of one range into a read
// of a whole kind or table. A part's transaction sets them in its first round trip, once it holds
// its lock (countsLocking.settings).
const partSettings = `set local enable_seqscan = off; set local enable_bitmapscan = off; set local max_parallel_workers_per_gather = 0; set local jit = off`

// rowPartKinds are the not-indexed kinds counted by parts, those notIndexedKinds names a table
// for, in the report's order, and rowPartStatements is each one's part statement
// (rowPartStatement). Migration 20261209104327_search_coverage_row_parts names the same three
// kinds in the counting function that writes their ledger.
var rowPartKinds, rowPartStatements = func() (kinds, statements []string) {
	for _, kind := range notIndexedKinds {
		if kind.table != "" {
			kinds = append(kinds, kind.kind)
			statements = append(statements, rowPartStatement(kind.table))
		}
	}
	return kinds, statements
}()

// rowPartStatement replaces, at one snapshot, the ledger of one part ($2) of the kind ($1) whose
// rows table holds: it counts table's rows whose uuid id lies from $3 to $4 (rowPartBounds),
// deletes the part's visible ledger rows and inserts the count, so the part's ledger is its exact
// row count at that snapshot. An open writer's row and its ledger insert are both invisible
// there, so the insert survives and applies when the writer commits. The count reads table's
// primary key from $3 to $4, both bounds in its index condition under a custom plan and a generic
// one, so it examines the rows of its part alone, about 1/256 of a table of random uuids: for
// artifact_versions 2,353 on average at production's 602,385 versions and 3,381 at scale 4's
// 865,656.
func rowPartStatement(table string) string {
	return `
	with counted (items) as materialized (
		select count(*) from ` + table + ` where id >= $3::uuid and id <= $4::uuid),
	moved as (delete from search_coverage_row_parts where kind = $1::text and part = $2::smallint)
	insert into search_coverage_row_parts (kind, part, items)
	select $1::text, $2::smallint, items from counted where items <> 0`
}

// rowPartBounds is the first and the last uuid of row part part: the ids whose first byte is
// part, which search_coverage_row_part answers part for, since a uuid sorts by its bytes.
func rowPartBounds(part int) (first, last string) {
	return fmt.Sprintf("%02x000000-0000-0000-0000-000000000000", part), fmt.Sprintf("%02xffffff-ffff-ffff-ffff-ffffffffffff", part)
}

// reconcileRowParts is reconcileWindowParts for the kinds counted by parts ($1, rowPartKinds): it
// replaces each kind's one class (the empty model, neither matched nor dead) with its ledger's sum
// and deletes the kind's visible deltas at the same snapshot, reading the ledger and no table it
// counts.
var reconcileRowParts = recountStatement(`
	select kind, ''::text, false, false, sum(items)::bigint
	from search_coverage_row_parts group by kind`)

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
	if err := d.recountGroups(ctx, c, deadline, false); err != nil {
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
// exact beside live writes as the recount does, which records in its final reconciliation's
// transaction that the fill ended, so a fill cut off before then leaves the counts not filled
// (ErrCoverageNotFilled). The next start's fill runs whole; the next attempt of this process's fill
// (fillUnlessFilled) leaves out the parts an attempt before it repaired (d.fillRepaired). The whole
// fill runs under one deadline on d's clock, coverageFillTimeout (or d.fillBound), and a fill that
// reaches it fails with errFillTimedOut. It logs when it starts and, with its length on d's clock,
// when it ends.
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
	if err := d.recountGroups(fillCtx, c, deadline, true); err != nil {
		// The deadline is read on d's clock too, not only from fillCtx: a transaction that finds it
		// passed answers context.DeadlineExceeded at once (countsTransaction), and the pass can end
		// on that before fillCtx's own timer has fired.
		if ctx.Err() == nil && !c.Now().Before(deadline) {
			return fmt.Errorf("%w (%s): %w", errFillTimedOut, bound, err)
		}
		return fillFailed(ctx, fillCtx, bound, err)
	}
	d.log().Info("dispatch embedqueue: coverage counts filled", "elapsed_ms", c.Now().Sub(started).Milliseconds())
	return nil
}

// fillFailed marks a fill timeout only while the counts loop is still running.
func fillFailed(ctx, fillCtx context.Context, bound time.Duration, err error) error {
	if ctx.Err() == nil && (errors.Is(fillCtx.Err(), context.DeadlineExceeded) || store.ReadCancellation(ctx, err) == store.TimedOut) {
		return fmt.Errorf("%w (%s): %w", errFillTimedOut, bound, err)
	}
	return err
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
	// test moves it. No deployment sets it. Each transaction also has a wall-clock work budget
	// and a server-side statement timeout (countsTransaction), independent of this schedule clock.
	Clock clock.Clock
	// Logger is where the counts loop and its fill, recount and fold log:
	// slog.Default() when nil. No deployment sets it, and cmd/dispatch leaves it nil. A test of
	// this package sets a recorder of its own, so it reads the loop's lines without the process's
	// default logger and runs beside the package's other tests.
	Logger *slog.Logger
	// fillBound and recountBound, when above 0, bound the fill and the recount in place of
	// coverageFillTimeout and coverageRecountTimeout. TestCoverageStatementScale sets them, to a
	// bound past any run it times, so what it reads is each one's whole length; a field rather
	// than a package variable, so no test beside it runs under that bound. fillUnlessFilled sets
	// fillBound to coverageFirstFillTimeout on the copy its first attempt runs on. 0 in
	// production.
	fillBound, recountBound time.Duration
	// foldRandom, recountRandom and backoffRandom are the random sources of the fold's jitter
	// (foldGap), of the recount's jitter (recountGap) and of the backoff after a failed fill or
	// recount (CountsDeps.backoff), each a fraction in [0, 1): rand.Float64 when nil, as in
	// production. A test of this package sets them to read each wait it draws exactly.
	foldRandom, recountRandom, backoffRandom func() float64
	// waiting, when set, is told the moment the loop's one wait is for (CountsDeps.wait), on the
	// loop's goroutine, before that wait's timer is armed: the loop arms it (Sleep) once waiting
	// returns. A test of this package reads through it which moment the loop's own wait is for, and
	// then waits for that timer armed on the clock. Nil in production.
	waiting func(until time.Time)
	// partRepaired runs on the pass's goroutine once a part's transaction has committed, with the
	// window kind or the kind counted by parts (rowPartKinds) and the part just repaired. A pass
	// whose deps set it runs one transaction at a time (passWorkers), so it runs between two
	// committed part transactions, before the next part's transaction starts, and the parts run in
	// order. Tests use it to order writes and folds across repair snapshots. Nil in production.
	partRepaired func(kind string, part int)
	// fillRepaired holds the parts an earlier attempt of the fill repaired (repairedParts), which
	// each attempt leaves out and adds its own repairs to. fillUnlessFilled alone sets it, for the
	// attempts of its fill; it is nil for a recount and for a fill run once (FillCoverage, a test's
	// fill), which repair every part.
	fillRepaired repairedParts
}

// clock is the time the counts loop and its bounds run on: Clock, or clock.Real() when it is nil.
func (d CountsDeps) clock() clock.Clock {
	if d.Clock == nil {
		return clock.Real()
	}
	return d.Clock
}

// passWorkers is how many transactions a pass of d runs at once (passTransactions):
// countsPassWorkers for a fill and countsRecountWorkers for a recount, or one where partRepaired
// is set, which can run between two of the pass's part transactions only while they run one at a
// time.
func (d CountsDeps) passWorkers(fill bool) int {
	switch {
	case d.partRepaired != nil:
		return 1
	case fill:
		return countsPassWorkers
	}
	return countsRecountWorkers
}

// repaired runs partRepaired, where it is set, for part of kind.
func (d CountsDeps) repaired(kind string, part int) {
	if d.partRepaired != nil {
		d.partRepaired(kind, part)
	}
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

// RunCounts waits for deps.Serving, after the server listens and its process registry admits
// it. Startup does not wait for the counts. It fills if no fill has finished (fillUnlessFilled)
// or recounts at once otherwise, folds deltas after coverageFoldInterval plus up to
// coverageFoldJitter, and schedules each recount from the preceding start (recountGap and
// coverageRecountTimeout). A successful recount includes writes the triggers missed. Fill,
// fold and recount take turns across processes on countsLock, not a duty lease. Waits use
// deps' clock (CountsDeps.Clock); ctx ending stops the loop.
//
// A fill that fails, or that reaches its timeout, is logged at ERROR and run again after a capped
// exponential backoff with full jitter (CountsDeps.backoff), until one ends, each attempt leaving
// out the parts an attempt before it repaired (CountsDeps.fillRepaired); a stop that cuts a fill
// off leaves the counts not filled, and the next start fills again. A failed recount is logged
// at ERROR and run again after the same backoff, which a recount that ends resets, so a recount its
// bound outgrows runs at most every 10 minutes; the folds go on meanwhile. A failed fold is logged
// at ERROR and runs again at the next period. Cmd/dispatch starts it at every start, with an
// embedder or with none, since the counts follow every write whatever embeds.
func RunCounts(ctx context.Context, deps CountsDeps) {
	select {
	case <-ctx.Done():
		return
	case <-deps.Serving:
	}
	ctx = poolguard.ForConcurrentWorker(ctx)
	c := deps.clock()
	foldRandom, recountRandom, backoff := orFloat64(deps.foldRandom), orFloat64(deps.recountRandom), deps.backoff()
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
			wait := backoff.Wait(recountFailures)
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
// after its backoff until one ends, each attempt leaving out the parts the attempts before it
// repaired (fillRepaired, which it sets on its own copy of d). Its first attempt runs under
// coverageFirstFillTimeout where a test set it. It answers when the fill that ended started, on
// d's clock, the zero time when the counts were filled already, and false once ctx has ended.
func (d CountsDeps) fillUnlessFilled(ctx context.Context) (filledAt time.Time, ok bool) {
	c, backoff := d.clock(), d.backoff()
	d.fillRepaired = repairedParts{}
	first := coverageFirstFillTimeout > 0
	for failures := 0; ; {
		started := c.Now()
		var filled bool
		err := d.Store.Pool.QueryRow(ctx, countsFilled).Scan(&filled)
		switch {
		case err == nil && filled:
			return time.Time{}, true
		case err == nil:
			attempt := d
			if first {
				attempt.fillBound, first = coverageFirstFillTimeout, false
			}
			err = attempt.fill(ctx)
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
		wait := backoff.Wait(failures)
		d.log().Error("dispatch embedqueue: coverage counts fill failed; it runs again later",
			"error", err, "elapsed_ms", c.Now().Sub(started).Milliseconds(), "timed_out", errors.Is(err, errFillTimedOut), "retryIn", wait)
		if !d.wait(ctx, c.Now().Add(wait)) {
			return time.Time{}, false
		}
	}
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
// the moment first, before Sleep arms the wait's timer.
func (d CountsDeps) wait(ctx context.Context, until time.Time) bool {
	if d.waiting != nil {
		d.waiting(until)
	}
	c := d.clock()
	err := c.Sleep(ctx, max(until.Sub(c.Now()), 0))
	return err == nil && ctx.Err() == nil
}
