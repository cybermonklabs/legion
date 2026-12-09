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
// range's insert-only ledger replaced under a transaction lock of that ledger's own. Only a
// complete pass reconciles the two ledgers into the base, under countsLock; no scan of embeddings,
// artifact_versions, check_results or handoffs holds countsLock.

// The counts loop's periods and bounds (RunCounts): a fold every 10 s, plus a jitter of up to 1 s;
// and after a failed fill, or a failed recount, a wait whose first bound is 10 s, each later bound
// twice the one before, and no bound past 10 minutes. coverageFoldTimeout bounds one fold: a fold
// still running when the next would start has failed, and the next period runs it again.
const (
	coverageFoldInterval   = 10 * time.Second
	coverageFoldJitter     = time.Second
	coverageFoldTimeout    = countsWorkTimeout
	coverageBackoffCeiling = 10 * time.Minute
)

// CoverageFirstBackoff is the first bound of the wait after a failed fill or recount, which
// coverageFirstBackoff starts at: a test can shorten it (ShortenCoverageBackoffForTest) but not
// lengthen it, so cmd/dispatch refuses DISPATCH_TEST_COVERAGE_FILL_BACKOFF above it.
const CoverageFirstBackoff = 10 * time.Second

// coverageRecountTimeout bounds a complete pass, not a transaction. The pass repairs all 256
// ranges of each window kind and of each kind counted by parts (rowPartKinds), 1,792 ranges, before
// reconciling them. Its five-minute budget leaves six minutes between starts (recountSchedule), so
// a completed pass follows an untriggered write within eleven minutes. Scale measurements must
// check the pass as well as its individual transactions.
const coverageRecountTimeout = 5 * time.Minute

// countsWorkTimeout budgets a transaction's whole work, with countsRollbackMargin for rollback:
// four seconds in all. These wall-clock bounds also apply when a test drives the pass's schedule
// with a fake clock. No server-wide whole-transaction timeout backs these client deadlines.
const (
	countsWorkTimeout    = 3500 * time.Millisecond
	countsRollbackMargin = 500 * time.Millisecond
)

var (
	// coverageFillTimeout bounds the whole fill (CountsDeps.fill); a fill that reaches it fails. It
	// is a var for one writer, ShortenCoverageFillTimeoutForTest, which cmd/dispatch calls under a
	// test's hook in a server process of its own, before the counts loop starts. No test of this
	// package writes it.
	coverageFillTimeout = coverageRecountTimeout
	// coverageFirstBackoff is the first bound of the wait after a failed fill or recount
	// (backoffBound), CoverageFirstBackoff unless a test shortened it. It is a var for one writer,
	// ShortenCoverageBackoffForTest, which cmd/dispatch calls under a test's hook in a server
	// process of its own, before the counts loop starts. No test of this package writes it.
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

// markFilled records that a fill ended, in the final reconciliation's transaction.
const markFilled = `insert into search_coverage_filled (done_at) values (now()) on conflict (id) do nothing`

// countsFilled reads whether a fill has ended since the migration that made the counts.
const countsFilled = `select exists (select 1 from search_coverage_filled where id)`

// errFillTimedOut is what a fill that reached its bound (coverageFillTimeout, or
// CountsDeps.fillBound) answers, wrapped around the error of the statement the bound ended.
var errFillTimedOut = errors.New("the search coverage counts fill ran past its timeout")

// errFillMadeToFail is what a fill answers while coverageFillFailures is above 0.
var errFillMadeToFail = errors.New("the search coverage counts fill was made to fail (DISPATCH_TEST_COVERAGE_FILL_FAILURES)")

// countsTransaction bounds the whole transaction, not just each statement. Work has at most
// 3.5 wall-clock seconds from before Begin; rollback has the remaining half-second margin.
// The local statement_timeout also ends a running statement, but no server-wide whole-transaction
// timeout ends a transaction left idle by a stalled client.
// The pass deadline is supplied separately because a fake clock keeps its deadline to itself.
// Lock acquisition is a separate statement before fn, so fn's snapshot sees the previous
// holder's commit. Every setting is local and every advisory lock is transaction-scoped.
func countsTransaction(ctx context.Context, c clock.Clock, deadline time.Time, database *store.Store, lock string, fn func(context.Context, pgx.Tx) error) error {
	started := time.Now()
	work := min(countsWorkTimeout, deadline.Sub(c.Now()))
	if work <= 0 {
		return context.DeadlineExceeded
	}
	ctx, cancel := context.WithTimeout(ctx, work)
	defer cancel()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		rollback, cancel := context.WithDeadline(context.WithoutCancel(ctx), started.Add(countsWorkTimeout+countsRollbackMargin))
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	remaining := work - time.Since(started) - time.Millisecond
	if remaining < time.Millisecond {
		return context.DeadlineExceeded
	}
	setup := store.StatementTimeoutSetting(remaining) + "; set local lock_timeout = '1s'"
	if lock != "" {
		setup += "; " + lock
	}
	if _, err := tx.Exec(ctx, setup); err != nil {
		return fmt.Errorf("bound the counts transaction and take its lock: %w", err)
	}
	if err := fn(ctx, tx); err != nil {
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
	return countsTransaction(ctx, c, deadline, d.Store, countsLock, func(ctx context.Context, tx pgx.Tx) error {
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
			if err := countsTransaction(ctx, c, deadline, database, "", func(ctx context.Context, tx pgx.Tx) error {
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
				if err := countsTransaction(ctx, c, deadline, database, "", func(ctx context.Context, tx pgx.Tx) error {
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

// recountGroups first refreshes issues and recounts the absolute groups. A pass then commits every
// window part and every row part before its final reconciliation; a failed or cancelled pass never
// reconciles or marks a fill complete. A later pass repairs all parts again.
func (d CountsDeps) recountGroups(ctx context.Context, c clock.Clock, deadline time.Time, fill bool) error {
	if err := refreshIssueStates(ctx, c, deadline, d.Store); err != nil {
		return err
	}
	for _, group := range countsGroups {
		if err := countsTransaction(ctx, c, deadline, d.Store, countsLock, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, group.statement, group.kinds)
			return err
		}); err != nil {
			return fmt.Errorf("recount %s: %w", strings.Join(group.kinds, ", "), err)
		}
	}
	if err := d.repairWindowParts(ctx, c, deadline); err != nil {
		return err
	}
	if err := d.repairRowParts(ctx, c, deadline); err != nil {
		return err
	}
	return countsTransaction(ctx, c, deadline, d.Store, reconcileLocks+countsLock, func(ctx context.Context, tx pgx.Tx) error {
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
}

// reconcileLocks precede countsLock in the final reconciliation. A TRUNCATE of a table a ledger
// counts empties that ledger, its deltas and its base together; taking the table's lock first
// keeps that commit from falling between a reconciliation's snapshot and its base-row writes.
// ACCESS SHARE waits only for an ACCESS EXCLUSIVE holder, such as a truncate or a schema change,
// and the tables are named in the order migration 20261124011834 takes them in.
const reconcileLocks = `lock table artifact_versions, embeddings, check_results, handoffs in access share mode; `

const windowPartsLock = `select pg_advisory_xact_lock(hashtext('search-coverage-window-parts'))`

// repairWindowPart replaces the ledger of one fixed primary-key range at one snapshot.
// Trigger rows visible there are replaced by the exact count. An open writer's rows and its
// ledger inserts are both invisible; its inserts survive and apply when it commits.
// Separate edge statements leave every finite bound in Index Cond, including generic plans.
func windowPartStatement(part int) string {
	rangeSQL := `id >= (search_coverage_part_bounds($1::text))[$2::int]
		        and id < (search_coverage_part_bounds($1::text))[$2::int + 1]`
	if part == 0 {
		rangeSQL = `id < (search_coverage_part_bounds($1::text))[1]`
	} else if part == 255 {
		rangeSQL = `id >= (search_coverage_part_bounds($1::text))[255]`
	}
	return `
	with counted (model, matched, dead, items) as materialized (
		select case when embedding is not null and embedded_hash = content_hash then coalesce(model, '') else '' end,
		       coalesce(embedding is not null and embedded_hash = content_hash, false), dead, count(*)
		from embeddings
		where kind = $1::text and ` + rangeSQL + ` and text_snapshot ~ '[^[:space:]]'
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

var windowPartStatements = [3]string{windowPartStatement(0), windowPartStatement(1), windowPartStatement(255)}

func statementForWindowPart(part int) string {
	if part == 0 {
		return windowPartStatements[0]
	}
	if part == 255 {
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

func (d CountsDeps) repairWindowParts(ctx context.Context, c clock.Clock, deadline time.Time) error {
	var drift []windowPartDrift
	type class struct {
		kind, model   string
		matched, dead bool
	}
	totals := map[class]*windowDriftTotal{}
	parts, emptyParts := 0, 0
	complete := false
	// Include committed repairs from an incomplete pass too. Its caller logs the error;
	// complete tells an operator these totals do not describe all 1,024 parts.
	defer func() {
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
			"complete", complete, "parts_with_drift", parts, "empty_parts_with_drift", emptyParts, "drift_by_class", summary)
	}()
	for _, kind := range windowCoverageKinds {
		for part := range 256 {
			repair := func() error {
				drift = drift[:0]
				return countsTransaction(ctx, c, deadline, d.Store, windowPartsLock, func(ctx context.Context, tx pgx.Tx) error {
					// No other index bounds both kind and id. Keep this range scan independent of
					// statistics or of the share of rows whose vectors are current.
					if _, err := tx.Exec(ctx, partSettings); err != nil {
						return err
					}
					rows, err := tx.Query(ctx, statementForWindowPart(part), kind, part)
					if err != nil {
						return err
					}
					defer rows.Close()
					for rows.Next() {
						var row windowPartDrift
						if err := rows.Scan(&row.model, &row.matched, &row.dead, &row.items, &row.heldLedger); err != nil {
							return err
						}
						drift = append(drift, row)
					}
					return rows.Err()
				})
			}
			if err := repair(); err != nil {
				if ctx.Err() != nil {
					return err
				}
				if retryErr := repair(); retryErr != nil {
					return fmt.Errorf("repair window coverage %s part %d: %w", kind, part, retryErr)
				}
			}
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
			if d.partRepaired != nil {
				d.partRepaired(kind, part)
			}
		}
	}
	complete = true
	return nil
}

// partSettings keep a part statement of either ledger on its table's primary key: no statistics,
// share of all-visible pages or share of current vectors turns the read of one range into a read
// of a whole kind or table.
const partSettings = `set local enable_seqscan = off; set local enable_bitmapscan = off; set local max_parallel_workers_per_gather = 0; set local jit = off`

// rowPartsLock serializes the repairs of the row ledger, as windowPartsLock serializes the window
// ledger's: a repair's statement takes its snapshot once the repair before it has committed, so it
// sees and replaces that repair's ledger row rather than adding a second count beside it.
const rowPartsLock = `select pg_advisory_xact_lock(hashtext('search-coverage-row-parts'))`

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

// repairRowParts repairs all 256 parts of each kind counted by parts (rowPartStatement), each in
// a transaction of its own under rowPartsLock, as repairWindowParts repairs the windows': a part
// that fails is tried once more, and a second failure ends the pass before it reconciles.
func (d CountsDeps) repairRowParts(ctx context.Context, c clock.Clock, deadline time.Time) error {
	for i, kind := range rowPartKinds {
		for part := range 256 {
			first, last := rowPartBounds(part)
			repair := func() error {
				return countsTransaction(ctx, c, deadline, d.Store, rowPartsLock, func(ctx context.Context, tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, partSettings); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, rowPartStatements[i], kind, part, first, last)
					return err
				})
			}
			if err := repair(); err != nil {
				if ctx.Err() != nil {
					return err
				}
				if retryErr := repair(); retryErr != nil {
					return fmt.Errorf("repair %s coverage part %d: %w", kind, part, retryErr)
				}
			}
			if d.partRepaired != nil {
				d.partRepaired(kind, part)
			}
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
	if err := d.recountGroups(fillCtx, c, deadline, true); err != nil {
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
	// test moves it. No deployment sets it. Each transaction also has a wall-clock work budget
	// and a server-side statement timeout (countsTransaction), independent of this schedule clock.
	Clock clock.Clock
	// Logger is where the counts loop and its fill, recount and fold log:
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
	// goroutine. A test reads through it which armed timer is the loop's own.
	// Nil in production.
	waiting func(until time.Time)
	// partRepaired runs between committed part transactions, on the recount's goroutine, with the
	// window kind or the kind counted by parts (rowPartKinds) and the part just repaired. Tests
	// use it to order writes and folds across repair snapshots. Nil in production.
	partRepaired func(kind string, part int)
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

// RunCounts keeps the coverage counts until ctx ends. It waits for deps.Serving, so nothing of it
// runs before the server listens and no start waits for a count. Its first run is the fill when no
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
		started := c.Now()
		var filled bool
		err := d.Store.Pool.QueryRow(ctx, countsFilled).Scan(&filled)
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
