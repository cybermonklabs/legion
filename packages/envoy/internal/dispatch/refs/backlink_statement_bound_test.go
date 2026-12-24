package refs

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	backlinkCutBound  = 100 * time.Millisecond
	backlinkSlowCount = 300 * time.Millisecond
)

const backlinkCutLine = "dispatch: backlink count cut by its statement bound"

func slowBacklinkBuild(name, issue string) *backlinkBuild {
	build := backlinkTestBuild(name)
	build.statement = fmt.Sprintf(`select c.to_id, c.n from (%s) c (to_id, n) cross join lateral pg_catalog.pg_sleep(case when c.to_id = '%s' then %g else 0 end) s`,
		build.statement, issue, backlinkSlowCount.Seconds())
	return build
}

type backlinkCutPool struct {
	BacklinkPool
	statement, issue string
	cuts, gateCuts   atomic.Int32
}

func (p *backlinkCutPool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.BacklinkPool.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return &backlinkCutTx{Tx: tx, pool: p}, nil
}

type backlinkCutTx struct {
	pgx.Tx
	pool *backlinkCutPool
}

func (tx *backlinkCutTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if sql == tx.pool.statement && len(args) > 0 && args[0] == any(tx.pool.issue) && tx.pool.cuts.Add(-1) >= 0 {
		if _, err := tx.Tx.Exec(ctx, store.StatementTimeoutSetting(backlinkCutBound)); err != nil {
			return nil, err
		}
	}
	return tx.Tx.Query(ctx, sql, args...)
}

func (tx *backlinkCutTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if sql == backlinkFillGateSQL && tx.pool.gateCuts.Add(-1) >= 0 {
		if _, err := tx.Tx.Exec(ctx, store.StatementTimeoutSetting(backlinkCutBound)); err != nil {
			return pgconn.CommandTag{}, err
		}
	}
	return tx.Tx.Exec(ctx, sql, args...)
}

func holdBacklinkFillGate(t *testing.T, database *store.Store, definition string) (release func()) {
	t.Helper()
	ctx := context.Background()
	holder, err := store.Connect(ctx, database.Pool.Config().ConnString(), "backlink-fill-gate-holder")
	if err != nil {
		t.Fatalf("connect the gate's holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Close(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_lock_shared($1, hashtext($2::text || ':gate'))`, backlinkFillSlotNamespace, definition); err != nil {
		t.Fatalf("hold the fill's gate shared: %v", err)
	}
	return func() {
		if _, err := holder.Exec(ctx, `select pg_advisory_unlock_shared($1, hashtext($2::text || ':gate'))`, backlinkFillSlotNamespace, definition); err != nil {
			t.Fatalf("let the fill's gate go: %v", err)
		}
	}
}

func newBacklinkCutProcess(t *testing.T, database *store.Store, issue string) (*backlinkProcess, *backlinkCutPool) {
	t.Helper()
	build := slowBacklinkBuild("definition", issue)
	pool := &backlinkCutPool{BacklinkPool: database.Pool, statement: build.statement, issue: issue}
	logs := &logtest.Buffer{}
	process := &backlinkProcess{identity: newBacklinkIdentity(pool, "backlink-cut", slog.New(slog.NewJSONHandler(logs, nil)), build), logs: logs}
	process.refresh(t)
	return process, pool
}

func requireOneCutLine(t *testing.T, logs *logtest.Buffer, definition, issue, when string) {
	t.Helper()
	lines := backlinkSweepLines(t, logs, backlinkCutLine)
	if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["definition"] != definition || lines[0]["issue"] != issue {
		t.Errorf("%s the process logged the cut lines %v, want one WARN line naming definition %s and issue %s", when, lines, definition, issue)
		return
	}
	if duration, ok := lines[0]["duration"].(float64); !ok || time.Duration(duration) < backlinkCutBound {
		t.Errorf("%s the cut line holds the duration %v, want how long the count ran, at least the %s bound that cut it", when, lines[0]["duration"], backlinkCutBound)
	}
}

func backlinkIssueMarksOf(t *testing.T, q store.Queryer, definition, issue string) int {
	t.Helper()
	var n int
	if err := q.QueryRow(context.Background(), `
		select count(*) from issue_backlink_issue_marks where definition_id = $1 and issue_key = $2
	`, definition, issue).Scan(&n); err != nil {
		t.Fatalf("read %s's issue marks: %v", issue, err)
	}
	return n
}

func requireBacklinkClaimFree(t *testing.T, database *store.Store, issue string) {
	t.Helper()
	if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
		var key string
		return tx.QueryRow(context.Background(), `select issue_key from issue_backlink_count_claims where issue_key = $1 for update nowait`, issue).Scan(&key)
	}); err != nil {
		t.Errorf("a second connection takes %s's claim row with for update nowait: %v, want the row there and free for the next pass", issue, err)
	}
}

func backlinkIssueCount(t *testing.T, q store.Queryer) int {
	t.Helper()
	var issues int
	if err := q.QueryRow(context.Background(), `select count(*) from issues`).Scan(&issues); err != nil {
		t.Fatalf("count the seed's issues: %v", err)
	}
	return issues
}

func statementTimeoutOf(ctx context.Context, tx pgx.Tx) (time.Duration, error) {
	var milliseconds int64
	if err := tx.QueryRow(ctx, `select setting::bigint from pg_catalog.pg_settings where name = 'statement_timeout'`).Scan(&milliseconds); err != nil {
		return 0, fmt.Errorf("read the statement_timeout in force: %w", err)
	}
	return time.Duration(milliseconds) * time.Millisecond, nil
}

// TestACountTheBoundCutsLeavesItsIssueOwedAndThePassGoesOn holds the mark loop's pass to a count
// that its statement bound ends with SQLSTATE 57014, over the correctness seed filled and settled,
// under a definition whose count statement of ACME-2 runs backlinkSlowCount, and with the bound of
// that one statement lowered to backlinkCutBound (backlinkCutPool):
//
//   - a pass over marks of ACME-2, ACME-4 and ACME-5, written in that order, answers no error,
//     skips ACME-2, counts ACME-4 and ACME-5 after it, and leaves ACME-2's issue mark and its
//     claim row, free for the next pass; the process logs the cut once, at WARN, with the issue
//     and how long its count ran;
//   - the queue line the alert reads (RunBacklinkReport) then counts ACME-2's issue mark, and its
//     age is that mark's;
//   - the next pass, over ACME-2's mark and a newer one of ACME-4, counts ACME-4 first and then
//     ACME-2, behind the others, now that the bound lets its count end;
//   - once counted, ACME-2 is no longer behind: a pass over a new mark of ACME-2 and a newer one
//     of ACME-5 counts ACME-2 first.
//
// The worker then owes nothing, and every stored count is Q.
func TestACountTheBoundCutsLeavesItsIssueOwedAndThePassGoesOn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	newBacklinkSeed(t, database)
	process, pool := newBacklinkCutProcess(t, database, "ACME-2")
	worker := process.fill(t, database)
	definition := worker.Definition
	reporting := startBacklinkReporting(t, database, process, nil)
	var committed []string
	worker.at = func(_ context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
		if point == backlinkCountAfterCommit {
			committed = append(committed, issue)
		}
		return nil
	}
	pass := func(what string, want []string) {
		t.Helper()
		committed = nil
		got, err := worker.Pass(ctx)
		if err != nil {
			t.Fatalf("%s: the pass answered %v, want it to go on past ACME-2", what, err)
		}
		if !slices.Equal(committed, want) || got.Counted != len(want) {
			t.Errorf("%s: the pass committed the counts of %q and counted %d, want %q", what, committed, got.Counted, want)
		}
	}

	cutAt := markBacklinkIssue(t, database, "ACME-2")
	markBacklinkIssue(t, database, "ACME-4")
	markBacklinkIssue(t, database, "ACME-5")
	pool.cuts.Store(1)
	pass("the pass whose count of ACME-2 the bound cut", []string{"ACME-4", "ACME-5"})
	if n := backlinkIssueMarksOf(t, database.Pool, definition, "ACME-2"); n != 1 {
		t.Errorf("after the cut ACME-2 holds %d issue marks, want its one mark kept", n)
	}
	requireBacklinkClaimFree(t, database, "ACME-2")
	requireOneCutLine(t, process.logs, definition, "ACME-2", "after the pass")
	row := reporting.report(t, definition)
	requireReportCounts(t, row, 1, 0, "after the pass that left ACME-2 cut")
	requireReportedAge(t, row, cutAt, "after the pass that left ACME-2 cut")

	markBacklinkIssue(t, database, "ACME-4")
	pass("the next pass", []string{"ACME-4", "ACME-2"})
	markBacklinkIssue(t, database, "ACME-2")
	markBacklinkIssue(t, database, "ACME-5")
	pass("the pass after ACME-2 was counted", []string{"ACME-2", "ACME-5"})
	if untaken, issueMarks := backlinkOwed(t, database.Pool, definition); untaken+issueMarks != 0 {
		t.Errorf("the worker owes %d raw marks and %d issue marks, want none", untaken, issueMarks)
	}
	requireBacklinkCountsAreQ(t, database, definition, backlinkReaders)
}

// TestTheFillMovesPastACountTheBoundCuts holds the fill to a count that its statement bound ends
// with SQLSTATE 57014, over the correctness seed under a definition whose count statement of
// ACME-2 runs backlinkSlowCount, with the bound of that one statement lowered to backlinkCutBound
// (backlinkCutPool):
//
//   - round: a round whose count of ACME-2 the bound cuts answers no error, counts every other
//     issue, stores nothing of ACME-2 and does not end the fill, and the process logs the cut once;
//     the next round, whose count the bound lets end, counts ACME-2 and ends the fill;
//   - loop: RunBacklinkFill, whose count of ACME-2 is cut in its first round, which counts the
//     other issues, and again in the next, which counts nothing, tries again on its own and ends
//     the fill, though nothing else wakes it; it logs two cuts and no failed round;
//   - gate: over the fill's seed with ACME-7 of backlinkFillAloneLinks links, which the fill
//     counts alone, and a second connection holding the fill's gate shared, as a count beside it
//     holds it, a round whose wait of ACME-7 at the gate a bound of backlinkCutBound cuts answers
//     no error, logs the cut once, counts every other issue and does not end the fill; once the
//     gate is let go the next round counts ACME-7 and ends the fill.
//
// Each ends with every stored count Q.
func TestTheFillMovesPastACountTheBoundCuts(t *testing.T) {
	t.Parallel()
	t.Run("round", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		issues := backlinkIssueCount(t, database.Pool)
		process, pool := newBacklinkCutProcess(t, database, "ACME-2")
		worker := process.identity.worker(process.current(t))
		order := &filledInOrder{}
		recordFilled(worker, order, nil)
		pool.cuts.Store(1)
		round, err := worker.fill(context.Background(), 1)
		if err != nil {
			t.Fatalf("the round whose count of ACME-2 the bound cut answered %v, want it to go on past ACME-2", err)
		}
		if round.ended || round.counted != issues-1 || slices.Contains(order.read(), "ACME-2") {
			t.Errorf("the round counted %d issues (%q) and ended %t, want the %d other than ACME-2 and no end", round.counted, order.read(), round.ended, issues-1)
		}
		if parts := storedBacklinkParts(t, database.Pool, "ACME-2", worker.Definition); len(parts) != 0 {
			t.Errorf("the round stored ACME-2's parts %v, want none", parts)
		}
		requireOneCutLine(t, process.logs, worker.Definition, "ACME-2", "after the round")
		round = fillRound(t, worker)
		if filled := order.read(); !round.ended || round.counted != 1 || filled[len(filled)-1] != "ACME-2" {
			t.Errorf("the next round counted %d issues (%q) and ended %t, want ACME-2 and the end", round.counted, filled, round.ended)
		}
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
	})
	t.Run("loop", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		process, pool := newBacklinkCutProcess(t, database, "ACME-2")
		definition := process.current(t)
		pool.cuts.Store(2)
		startBacklinkLoop(t, func(ctx context.Context) { RunBacklinkFill(ctx, process.identity, 1) })
		testwait.Until(t, "the fill to end once its count of ACME-2 is no longer cut", func() (time.Time, bool) {
			_, ended := fillTimes(t, database, definition.ID)
			return ended, !ended.IsZero()
		})
		if lines := backlinkSweepLines(t, process.logs, backlinkCutLine); len(lines) != 2 || lines[0]["issue"] != "ACME-2" || lines[1]["issue"] != "ACME-2" {
			t.Errorf("the fill logged the cuts %v, want two, each of ACME-2", lines)
		}
		if lines := backlinkSweepLines(t, process.logs, "dispatch: backlink count fill"); len(lines) != 0 {
			t.Errorf("the fill logged the failed rounds %v, want none: a cut count fails no round", lines)
		}
		requireBacklinkCountsAreQ(t, database, definition.ID, backlinkReaders)
	})
	t.Run("gate", func(t *testing.T) {
		t.Parallel()
		database := newLargeFillSeed(t, map[string]int{"ACME-7": backlinkFillAloneLinks})
		issues := backlinkIssueCount(t, database.Pool)
		worker := newBacklinkWorker(t, database, "definition")
		logs := &logtest.Buffer{}
		worker.Logger = slog.New(slog.NewJSONHandler(logs, nil))
		pool := &backlinkCutPool{BacklinkPool: database.Pool}
		pool.gateCuts.Store(1)
		worker.Pool = pool
		order := &filledInOrder{}
		recordFilled(worker, order, nil)
		release := holdBacklinkFillGate(t, database, worker.Definition)
		round, err := worker.fill(context.Background(), 1)
		if err != nil {
			t.Fatalf("the round whose wait of ACME-7 at the gate the bound cut answered %v, want it to go on past ACME-7", err)
		}
		if round.ended || round.counted != issues-1 || slices.Contains(order.read(), "ACME-7") {
			t.Errorf("the round counted %d issues (%q) and ended %t, want the %d other than ACME-7 and no end", round.counted, order.read(), round.ended, issues-1)
		}
		requireOneCutLine(t, logs, worker.Definition, "ACME-7", "after the round")
		release()
		round = fillRound(t, worker)
		if filled := order.read(); !round.ended || round.counted != 1 || filled[len(filled)-1] != "ACME-7" {
			t.Errorf("the next round counted %d issues (%q) and ended %t, want ACME-7 and the end", round.counted, filled, round.ended)
		}
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
	})
}

// TestTheSweepGoesOnPastAComparisonTheBoundCuts holds the sweep to a comparison that its
// statement bound ends with SQLSTATE 57014. Over the correctness seed, filled and settled, under a
// definition whose count statement of ACME-2 runs backlinkSlowCount, with a mark lost on ACME-4,
// which the sweep ranks after ACME-2, the first attempt of RunBacklinkSweep's loop has the bound
// of its count of ACME-2 lowered to backlinkCutBound (backlinkCutPool). The sweep logs that cut
// once, leaves ACME-2 uncompared, as it leaves an issue another worker's claim holds, goes on to
// compare every other issue, marks ACME-4 alone, ends, and serves the day, so the loop waits out
// the day; the worker, settled, stores Q.
func TestTheSweepGoesOnPastAComparisonTheBoundCuts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	issues := backlinkIssueCount(t, database.Pool)
	process, pool := newBacklinkCutProcess(t, database, "ACME-2")
	worker := process.fill(t, database)
	definition := worker.Definition
	loseACME4sMark(t, database, seed, worker)
	rows, err := database.Pool.Query(ctx, backlinkSweepRankSQL, definition)
	if err != nil {
		t.Fatalf("rank the issues the sweep compares: %v", err)
	}
	ranked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("rank the issues the sweep compares: %v", err)
	}
	if cut, lost := slices.Index(ranked, "ACME-2"), slices.Index(ranked, "ACME-4"); cut < 0 || lost < cut {
		t.Fatalf("the sweep ranks the issues %v, want ACME-4, whose mark is lost, after ACME-2, whose comparison the check cuts", ranked)
	}
	before := lastMark(t, database.Pool)

	pool.cuts.Store(1)
	fake := startBacklinkSweep(t, database, process.identity, backlinkSweepStart)
	fake.AwaitArmedAt(t, "the sweep loop to wait out the day its sweep served", backlinkSweepStart.Add(BacklinkSweepPeriod))

	requireOneCutLine(t, process.logs, definition, "ACME-2", "after the sweep")
	requireMarks(t, readMarks(t, database.Pool, before), []backlinkMark{newBacklinkMark("", backlinkSweepReason, []string{"ACME-4"})})
	if ended := backlinkSweepLines(t, process.logs, "dispatch: backlink count sweep ended"); len(ended) != 1 ||
		ended[0]["issues"] != float64(issues-1) || ended[0]["marked"] != float64(1) {
		t.Errorf("the sweep logged the ends %v, want one that compared the %d issues other than ACME-2 and marked ACME-4", ended, issues-1)
	}
	if days := backlinkSweepServedDays(t, database.Pool); len(days) != 1 || !days[0].Equal(time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("after the sweep duty_passes records the days %v served, want 2026-12-08 alone", days)
	}
	settleBacklinks(t, database, worker)
	requireBacklinkCountsAreQ(t, database, definition, backlinkReaders)
}

// TestAnyOtherErrorOfACountStillEndsThePass holds the mark loop's pass to its errors other than a
// cut, over the correctness seed settled, with marks of ACME-2, ACME-4 and ACME-5 written in that
// order, and a fault in ACME-2's count after its claim:
//
//   - missing-function: a function the transaction calls is gone (SQLSTATE 42883);
//   - lost-connection: the count's connection is ended by the server (pg_terminate_backend), so
//     its next statement fails.
//
// The pass answers that error, counts neither ACME-4 nor ACME-5, and logs no cut; the issues keep
// their marks, and once the fault is gone the worker settles to Q.
func TestAnyOtherErrorOfACountStillEndsThePass(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		fault func(ctx context.Context, t *testing.T, database *store.Store, tx pgx.Tx) error
		ended func(err error) bool
	}{
		{"missing-function", func(ctx context.Context, _ *testing.T, _ *store.Store, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select public.issue_backlink_count_no_such_function()`)
			return err
		}, func(err error) bool { return store.ReadSQLState(err).Is(pgerrcode.UndefinedFunction) }},
		{"lost-connection", func(ctx context.Context, t *testing.T, database *store.Store, tx pgx.Tx) error {
			pid := tx.Conn().PgConn().PID()
			if _, err := database.Pool.Exec(ctx, `select pg_terminate_backend($1)`, pid); err != nil {
				return fmt.Errorf("end the count's connection: %w", err)
			}
			testwait.Eventually(t, "the count's backend to end", func() bool {
				var gone bool
				if err := database.Pool.QueryRow(ctx, `select not exists (select 1 from pg_stat_activity where pid = $1)`, pid).Scan(&gone); err != nil {
					t.Fatalf("read whether the count's backend ended: %v", err)
				}
				return gone
			})
			return nil
		}, func(err error) bool { return err != nil && !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database, _, worker := backlinkSettledSeed(t, "definition")
			logs := &logtest.Buffer{}
			worker.Logger = slog.New(slog.NewJSONHandler(logs, nil))
			for _, issue := range []string{"ACME-2", "ACME-4", "ACME-5"} {
				markBacklinkIssue(t, database, issue)
			}
			var committed []string
			faulted := false
			worker.at = func(ctx context.Context, point backlinkPoint, tx pgx.Tx, issue string) error {
				switch {
				case point == backlinkCountAfterClaim && issue == "ACME-2" && !faulted:
					faulted = true
					return c.fault(ctx, t, database, tx)
				case point == backlinkCountAfterCommit:
					committed = append(committed, issue)
				}
				return nil
			}
			_, err := worker.Pass(ctx)
			if !faulted {
				t.Fatal("the pass never reached ACME-2's count")
			}
			if !c.ended(err) {
				t.Errorf("the pass answered %v, want the fault's own error", err)
			}
			if len(committed) != 0 {
				t.Errorf("the pass committed the counts of %q after ACME-2's fault, want none: the fault ends the pass", committed)
			}
			for _, issue := range []string{"ACME-2", "ACME-4", "ACME-5"} {
				if n := backlinkIssueMarksOf(t, database.Pool, worker.Definition, issue); n != 1 {
					t.Errorf("after the fault %s holds %d issue marks, want its one mark", issue, n)
				}
			}
			if lines := backlinkSweepLines(t, logs, backlinkCutLine); len(lines) != 0 {
				t.Errorf("the pass logged the cuts %v, want none", lines)
			}
			settleBacklinks(t, database, worker)
			requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
		})
	}
}

// TestOnlyAStatementTimeoutIsACut holds which errors the count's passes take for a count the
// count's statement bound ended (BacklinkWorker.boundCut): SQLSTATE 57014 with Postgres's message
// of a statement its statement_timeout ended, wrapped or not, is one, and is logged once; 57014
// with the message of a cancel by request, which pg_cancel_backend and the cancel pgx sends for an
// ended context raise, is none, nor is a lock_timeout or any other error, and none of these is
// logged.
func TestOnlyAStatementTimeoutIsACut(t *testing.T) {
	t.Parallel()
	timeout := &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to statement timeout"}
	for _, c := range []struct {
		name string
		err  error
		cut  bool
	}{
		{"statement-timeout", timeout, true},
		{"wrapped", fmt.Errorf("count the backlinks of ACME-2: %w", timeout), true},
		{"cancel-by-request", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to user request"}, false},
		{"lock-timeout", &pgconn.PgError{Code: pgerrcode.LockNotAvailable, Message: "canceling statement due to lock timeout"}, false},
		{"missing-function", &pgconn.PgError{Code: pgerrcode.UndefinedFunction}, false},
		{"serialization-failure", &pgconn.PgError{Code: pgerrcode.SerializationFailure}, false},
		{"context", context.Canceled, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			logs := &logtest.Buffer{}
			worker := &BacklinkWorker{Definition: "definition", Process: "backlink-test", Logger: slog.New(slog.NewJSONHandler(logs, nil))}
			if cut := worker.boundCut(c.err, "ACME-2", time.Now()); cut != c.cut {
				t.Errorf("boundCut of %v answered %t, want %t", c.err, cut, c.cut)
			}
			want := 0
			if c.cut {
				want = 1
			}
			if lines := backlinkSweepLines(t, logs, backlinkCutLine); len(lines) != want {
				t.Errorf("boundCut of %v logged the cut lines %v, want %d", c.err, lines, want)
			}
		})
	}
}

// TestTheCountsTransactionsRunUnderTheCountsBound holds each transaction of the count to its
// statement_timeout, read from the server inside it: over the correctness seed, its raw marks
// dropped, a worker fills the definition, settles a write that cites ACME-2 and sweeps. Each
// count pass of the fill and of the mark loop, after its slot and its claim, and each comparison
// of the sweep, after its claim, runs under backlinkCountStatementTimeout, the bound the issue
// read's own count runs under; the fill's and the sweep's ranks, the distribution and the take run
// under the role's default, store.RoleStatementTimeout, which storetest gives every database.
func TestTheCountsTransactionsRunUnderTheCountsBound(t *testing.T) {
	t.Parallel()
	if backlinkCountStatementTimeout == store.RoleStatementTimeout {
		t.Fatalf("the count's bound is the role's default, %s: this test reads nothing", store.RoleStatementTimeout)
	}
	ctx := context.Background()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	dropBacklinkMarks(t, database)
	worker := newBacklinkWorker(t, database, "definition")
	type at struct {
		phase string
		point backlinkPoint
	}
	var mu sync.Mutex
	phase := ""
	seen := map[at][]time.Duration{}
	worker.at = func(ctx context.Context, point backlinkPoint, tx pgx.Tx, _ string) error {
		if tx == nil {
			return nil
		}
		bound, err := statementTimeoutOf(ctx, tx)
		if err != nil {
			return fmt.Errorf("at %s: %w", point, err)
		}
		mu.Lock()
		defer mu.Unlock()
		seen[at{phase, point}] = append(seen[at{phase, point}], bound)
		return nil
	}
	set := func(next string) {
		mu.Lock()
		defer mu.Unlock()
		phase = next
	}

	set("fill")
	fillToTheEnd(t, worker)
	set("marks")
	citeFromTheComment(t, database, seed, "ACME-2")
	settleBacklinks(t, database, worker)
	set("sweep")
	if _, err := worker.sweep(ctx); err != nil {
		t.Fatalf("the sweep: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, want := range []struct {
		at    at
		bound time.Duration
	}{
		{at{"fill", backlinkFillRanked}, store.RoleStatementTimeout},
		{at{"fill", backlinkFillAfterSlot}, backlinkCountStatementTimeout},
		{at{"fill", backlinkCountAfterClaim}, backlinkCountStatementTimeout},
		{at{"marks", backlinkDistributeBeforeCommit}, store.RoleStatementTimeout},
		{at{"marks", backlinkTakeAfterMarkRead}, store.RoleStatementTimeout},
		{at{"marks", backlinkCountAfterClaim}, backlinkCountStatementTimeout},
		{at{"sweep", backlinkSweepRanked}, store.RoleStatementTimeout},
		{at{"sweep", backlinkSweepAfterClaim}, backlinkCountStatementTimeout},
	} {
		got := seen[want.at]
		if len(got) == 0 {
			t.Errorf("the %s never reached %s", want.at.phase, want.at.point)
		}
		for _, bound := range got {
			if bound != want.bound {
				t.Errorf("the %s ran at %s under statement_timeout %s, want %s", want.at.phase, want.at.point, bound, want.bound)
				break
			}
		}
	}
}

// TestTheFillsAloneCountWaitsAtItsGateUnderTheCountsBound holds the wait of the fill's count of an
// issue it counts alone, at the fill's gate (backlinkFillGateSQL), to the count's bound. Over the
// fill's seed with ACME-7 of backlinkFillAloneLinks links, the first of the fill's order and
// counted alone, the database's role is given a default statement_timeout of
// storetest.LockWaitRoleDefault, and a second connection holds the gate shared, as a count of the
// fill beside it holds it. The alone count queues behind the gate; the holder lets go
// storetest.LockWaitPastTheDefault later, and the count then counts ACME-7 and stores its count.
//
//nolint:paralleltest // it gives its database's role a 200 ms default statement_timeout (storetest.SetRoleDefault), a wall-clock bound the parallel tests' load could push the fill's claim rows, sent bare on the pool, past.
func TestTheFillsAloneCountWaitsAtItsGateUnderTheCountsBound(t *testing.T) {
	ctx := context.Background()
	database := newLargeFillSeed(t, map[string]int{"ACME-7": backlinkFillAloneLinks})
	worker := newBacklinkWorker(t, database, "definition")
	issues, err := worker.fillRank(ctx)
	if err != nil {
		t.Fatalf("rank the fill: %v", err)
	}
	if len(issues) == 0 || issues[0] != (backlinkFillIssue{key: "ACME-7", alone: true}) {
		t.Fatalf("the fill ranks %v, want ACME-7 first, counted alone", issues)
	}
	holder, err := store.Connect(ctx, database.Pool.Config().ConnString(), "backlink-fill-gate-holder")
	if err != nil {
		t.Fatalf("connect the gate's holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Close(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_lock_shared($1, hashtext($2::text || ':gate'))`, backlinkFillSlotNamespace, worker.Definition); err != nil {
		t.Fatalf("hold the fill's gate shared: %v", err)
	}
	storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
	worker.Pool = storetest.Reopened(t, database, func(*pgxpool.Config) {}).Pool

	type tried struct {
		try backlinkFillTry
		err error
	}
	done := make(chan tried, 1)
	go func() {
		try, err := worker.fillCount(ctx, 1, &backlinkFillCursor{issues: issues})
		done <- tried{try, err}
	}()
	testwait.Eventually(t, "the alone count to queue behind the held gate", func() bool {
		select {
		case got := <-done:
			t.Fatalf("the alone count answered %v (%v) before it queued behind the held gate", got.try, got.err)
		default:
		}
		var waiting int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from pg_catalog.pg_locks l
			where l.locktype = 'advisory' and l.objsubid = 2 and not l.granted
			and l.classid::pg_catalog.int8 = $1::pg_catalog.int8
			and l.objid::pg_catalog.int8 = pg_catalog.hashtext($2::text || ':gate')::pg_catalog.int8 & 4294967295
			and l.database = (select d.oid from pg_catalog.pg_database d where d.datname = pg_catalog.current_database())
		`, backlinkFillSlotNamespace, worker.Definition).Scan(&waiting); err != nil {
			t.Fatalf("read the waits at the fill's gate: %v", err)
		}
		return waiting > 0
	})
	storetest.HoldPastTheDefault(t)
	if _, err := holder.Exec(ctx, `select pg_advisory_unlock_shared($1, hashtext($2::text || ':gate'))`, backlinkFillSlotNamespace, worker.Definition); err != nil {
		t.Fatalf("let the fill's gate go: %v", err)
	}
	got := testwait.Receive(t, "the alone count to answer once the gate was let go", done)
	if got.err != nil || got.try != backlinkFillCounted {
		t.Fatalf("the alone count answered %v (%v) after waiting %s past the role's default of %s at the gate, want ACME-7 counted: the wait runs under the count's bound",
			got.try, got.err, storetest.LockWaitPastTheDefault, storetest.LockWaitRoleDefault)
	}
	if parts, want := storedBacklinkParts(t, database.Pool, "ACME-7", worker.Definition), baseBacklinkCount(t, database.Pool, "ACME-7", nil); parts[""] != want {
		t.Errorf("ACME-7 stores %v, want its first part Q(NULL), %d", parts, want)
	}
}
