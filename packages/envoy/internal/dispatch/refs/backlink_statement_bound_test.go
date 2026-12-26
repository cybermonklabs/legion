package refs

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	backlinkCutBound  = 100 * time.Millisecond
	backlinkSlowCount = 300 * time.Millisecond
)

const backlinkCutLine = "dispatch: backlink count cut by its statement bound"

var backlinkCutStart = time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)

func slowBacklinkBuild(name string, issues ...string) *backlinkBuild {
	build := backlinkTestBuild(name)
	build.statement = fmt.Sprintf(`select c.to_id, c.n from (%s) c (to_id, n) cross join lateral pg_catalog.pg_sleep(case when c.to_id in ('%s') then %g else 0 end) s`,
		build.statement, strings.Join(issues, "', '"), backlinkSlowCount.Seconds())
	return build
}

type backlinkCutPool struct {
	BacklinkPool
	statement      string
	issues         []string
	cuts, gateCuts atomic.Int32
	counting       func(issue string)
	executing      func(sql string)
	querying       func(sql string)
}

func (p *backlinkCutPool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if p.querying != nil {
		p.querying(sql)
	}
	return p.BacklinkPool.Query(ctx, sql, args...)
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
	if sql == tx.pool.statement && len(args) > 0 {
		issue, _ := args[0].(string)
		if tx.pool.counting != nil {
			tx.pool.counting(issue)
		}
		if slices.Contains(tx.pool.issues, issue) && tx.pool.cuts.Add(-1) >= 0 {
			if _, err := tx.Tx.Exec(ctx, store.StatementTimeoutSetting(backlinkCutBound)); err != nil {
				return nil, err
			}
		}
	}
	return tx.Tx.Query(ctx, sql, args...)
}

func (tx *backlinkCutTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if tx.pool.executing != nil {
		tx.pool.executing(sql)
	}
	return tx.Tx.Exec(ctx, sql, args...)
}

func (tx *backlinkCutTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	if slices.ContainsFunc(b.QueuedQueries, func(q *pgx.QueuedQuery) bool { return q.SQL == backlinkFillGateSQL }) && tx.pool.gateCuts.Add(-1) >= 0 {
		bounded := &pgx.Batch{}
		bounded.Queue(store.StatementTimeoutSetting(backlinkCutBound))
		bounded.QueuedQueries = append(bounded.QueuedQueries, b.QueuedQueries...)
		b = bounded
	}
	return tx.Tx.SendBatch(ctx, b)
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

func holdBacklinkClaim(t *testing.T, database *store.Store, issue string) (release func()) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into issue_backlink_count_claims (issue_key) values ($1) on conflict do nothing`, issue); err != nil {
		t.Fatalf("make %s's claim row: %v", issue, err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hold of %s's claim: %v", issue, err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if tag, err := holder.Exec(ctx, `select 1 from issue_backlink_count_claims where issue_key = $1 for update`, issue); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold %s's claim: %v (%d rows)", issue, err, tag.RowsAffected())
	}
	return func() {
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("let %s's claim go: %v", issue, err)
		}
	}
}

func untilBacklinkLoopIdles(t *testing.T, id uint64, loop, what string) {
	t.Helper()
	header := fmt.Sprintf("goroutine %d [select", id)
	frame := "refs." + loop + "("
	testwait.Eventually(t, what, func() bool {
		return slices.ContainsFunc(goroutinetest.Traces(), func(trace string) bool {
			if !strings.HasPrefix(trace, header) {
				return false
			}
			for _, line := range strings.Split(trace, "\n")[1:] {
				if !strings.HasPrefix(line, "\t") && !strings.HasPrefix(line, "runtime.") {
					return strings.Contains(line, frame)
				}
			}
			return false
		})
	})
}

func newBacklinkCutProcess(t *testing.T, database *store.Store, issues ...string) (*backlinkProcess, *backlinkCutPool) {
	t.Helper()
	build := slowBacklinkBuild("definition", issues...)
	pool := &backlinkCutPool{BacklinkPool: database.Pool, statement: build.statement, issues: issues}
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
// under a definition whose count statement of ACME-2 runs backlinkSlowCount, with the bound of
// that one statement lowered to backlinkCutBound (backlinkCutPool), and the worker on a fake clock:
//
//   - a pass over marks of ACME-2, ACME-4 and ACME-5, written in that order, answers no error,
//     skips ACME-2, counts ACME-4 and ACME-5 after it, and leaves ACME-2's issue mark and its
//     claim row, free for the next pass; the process logs the cut once, at WARN, with the issue
//     and how long its count ran;
//   - the queue line the alert reads (RunBacklinkReport) then counts ACME-2's issue mark, and its
//     age is that mark's;
//   - the next pass, over ACME-2's mark and a newer one of ACME-4, a minute before ACME-2's retry
//     is due, counts ACME-4 alone;
//   - once the clock has moved that minute, a pass over ACME-2's mark and a newer one of ACME-4
//     counts ACME-4 first and then ACME-2, behind the others, now that the bound lets its count
//     end;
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
	fake := clocktest.New(backlinkCutStart)
	worker.clock = fake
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
	pass("the pass before ACME-2's retry is due", []string{"ACME-4"})
	fake.Advance(time.Minute)
	markBacklinkIssue(t, database, "ACME-4")
	pass("the pass once ACME-2's retry is due", []string{"ACME-4", "ACME-2"})
	markBacklinkIssue(t, database, "ACME-2")
	markBacklinkIssue(t, database, "ACME-5")
	pass("the pass after ACME-2 was counted", []string{"ACME-2", "ACME-5"})
	if untaken, issueMarks := backlinkOwed(t, database.Pool, definition); untaken+issueMarks != 0 {
		t.Errorf("the worker owes %d raw marks and %d issue marks, want none", untaken, issueMarks)
	}
	requireBacklinkCountsAreQ(t, database, definition, backlinkReaders)
}

// TestAnIssueTheBoundCutWaitsForEveryOtherOwedIssue holds the mark loop's batch to an issue whose
// count the count's statement bound cut: over the correctness seed filled and settled, under a
// definition whose count statement of ACME-2 runs backlinkSlowCount, with the worker's batch
// shrunk to 2, the worker on a fake clock, and marks of ACME-2, ACME-1, ACME-3, ACME-4 and ACME-5
// written in that order:
//
//   - the first pass, which lists ACME-2 and ACME-1, with the bound of ACME-2's count lowered to
//     backlinkCutBound, counts ACME-1 alone and answers ACME-2 left, its retry due in a minute;
//   - once that minute has gone, a pass whose other issues, ACME-3 and ACME-4, fill its batch
//     counts them and leaves ACME-2, though its retry is due;
//   - the pass after, whose one other issue, ACME-5, does not fill the batch, counts it and then
//     ACME-2, and answers no more owed, though ACME-5 and ACME-2 together fill a batch;
//   - a new mark of ACME-2, whose count the bound cuts again, answers its retry due in a minute
//     again, not two: a count starts the wait anew;
//   - once another worker has counted ACME-2, a pass that lists no issue forgets it, so a new mark
//     of ACME-2 and a newer one of ACME-5 are counted at once, ACME-2 first by its mark, though
//     the retry of its cut is not yet due.
//
// The worker then owes nothing, and every stored count is Q.
func TestAnIssueTheBoundCutWaitsForEveryOtherOwedIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	newBacklinkSeed(t, database)
	process, pool := newBacklinkCutProcess(t, database, "ACME-2")
	worker := process.fill(t, database)
	definition := worker.Definition
	worker.countBatch = 2
	fake := clocktest.New(backlinkCutStart)
	worker.clock = fake
	var committed []string
	worker.at = func(_ context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
		if point == backlinkCountAfterCommit {
			committed = append(committed, issue)
		}
		return nil
	}
	pass := func(what string, want []string) BacklinkPass {
		t.Helper()
		committed = nil
		got, err := worker.Pass(ctx)
		if err != nil {
			t.Fatalf("%s: the pass answered %v, want it to go on past ACME-2", what, err)
		}
		if !slices.Equal(committed, want) || got.Counted != len(want) {
			t.Errorf("%s: the pass committed the counts of %q and counted %d, want %q", what, committed, got.Counted, want)
		}
		return got
	}
	requireCutLeft := func(what string, got BacklinkPass) {
		t.Helper()
		if want := fake.Now().Add(time.Minute); got.Cut != 1 || !got.Due.Equal(want) {
			t.Errorf("%s: the pass answered %d cut issues left, the first due at %s, want ACME-2 alone, due at %s, a minute after its cut", what, got.Cut, got.Due, want)
		}
	}

	for _, issue := range []string{"ACME-2", "ACME-1", "ACME-3", "ACME-4", "ACME-5"} {
		markBacklinkIssue(t, database, issue)
	}
	pool.cuts.Store(1)
	requireCutLeft("the pass whose count of ACME-2 the bound cut", pass("the pass whose count of ACME-2 the bound cut", []string{"ACME-1"}))
	fake.Advance(time.Minute)
	if got := pass("the pass whose other issues fill its batch", []string{"ACME-3", "ACME-4"}); !got.More {
		t.Errorf("the pass whose other issues fill its batch answered no more owed, want more")
	}
	if got := pass("the pass whose other issue does not fill its batch", []string{"ACME-5", "ACME-2"}); got.More {
		t.Errorf("the pass whose other issue, ACME-5, does not fill its batch answered more owed, want none: ACME-2, a cut issue, does not count toward the batch")
	}

	markBacklinkIssue(t, database, "ACME-2")
	pool.cuts.Store(1)
	requireCutLeft("the pass that cut ACME-2 again", pass("the pass that cut ACME-2 again", nil))
	other := &BacklinkWorker{Pool: database.Pool, Definition: definition, Process: "backlink-test-other", Logger: slog.New(slog.DiscardHandler), build: worker.build}
	settleBacklinks(t, database, other)
	pass("the pass after another worker counted ACME-2", nil)
	markBacklinkIssue(t, database, "ACME-2")
	markBacklinkIssue(t, database, "ACME-5")
	pass("the pass over new marks of ACME-2 and ACME-5", []string{"ACME-2", "ACME-5"})
	if untaken, issueMarks := backlinkOwed(t, database.Pool, definition); untaken+issueMarks != 0 {
		t.Errorf("the worker owes %d raw marks and %d issue marks, want none", untaken, issueMarks)
	}
	requireBacklinkCountsAreQ(t, database, definition, backlinkReaders)
}

// TestAPassRetriesOneDueCutIssueAndReadsTheListAgain holds the mark loop to one retry of a cut
// issue per pass, over the correctness seed filled and settled, under a definition whose count
// statement of ACME-2 and ACME-3 runs backlinkSlowCount, with the bound of the first count of
// each lowered to backlinkCutBound, and marks of ACME-2 and ACME-3 written in that order:
//
//   - pass: on a worker on a fake clock, a pass cuts both counts; once both retries are due, a pass
//     counts ACME-2 alone, during whose count (backlinkCountBegun) a mark of ACME-4 is written,
//     and the pass after reads that mark and counts ACME-4 before ACME-3;
//   - loop: RunBacklinkMarks's loop on a fake clock cuts both counts and, once their retries are
//     due, counts both with no other signal, the second in a pass of its own that it starts at
//     once;
//   - held: the same loop, with ACME-2's claim held by another connection once both are cut,
//     passes once when their retries are due, skips ACME-2, counts ACME-3 in that pass and waits
//     for a release; at one, once the claim is let go, it counts ACME-2.
func TestAPassRetriesOneDueCutIssueAndReadsTheListAgain(t *testing.T) {
	t.Parallel()
	// Subtests run in turn, since CI's cap on a test's time counts a parallel subtest's wait for a slot.
	t.Run("pass", func(t *testing.T) {
		ctx := context.Background()
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		process, pool := newBacklinkCutProcess(t, database, "ACME-2", "ACME-3")
		worker := process.fill(t, database)
		fake := clocktest.New(backlinkCutStart)
		worker.clock = fake
		var committed []string
		retrying, marked := false, false
		worker.at = func(_ context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
			switch {
			case point == backlinkCountBegun && retrying && !marked:
				marked = true
				markBacklinkIssue(t, database, "ACME-4")
			case point == backlinkCountAfterCommit:
				committed = append(committed, issue)
			}
			return nil
		}
		pass := func(what string, want []string) {
			t.Helper()
			committed = nil
			if _, err := worker.Pass(ctx); err != nil {
				t.Fatalf("%s: the pass answered %v", what, err)
			}
			if !slices.Equal(committed, want) {
				t.Errorf("%s: the pass committed the counts of %q, want %q", what, committed, want)
			}
		}

		markBacklinkIssue(t, database, "ACME-2")
		markBacklinkIssue(t, database, "ACME-3")
		pool.cuts.Store(2)
		pass("the pass whose counts of ACME-2 and ACME-3 the bound cut", nil)
		fake.Advance(time.Minute)
		retrying = true
		pass("the pass once both retries are due", []string{"ACME-2"})
		if !marked {
			t.Fatal("the pass once both retries are due began no count")
		}
		pass("the pass after the retry of ACME-2", []string{"ACME-4", "ACME-3"})
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
	})
	t.Run("loop", func(t *testing.T) {
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		process, pool := newBacklinkCutProcess(t, database, "ACME-2", "ACME-3")
		definition := process.fill(t, database).Definition
		markBacklinkIssue(t, database, "ACME-2")
		awaitMarkAge(t, database, markBacklinkIssue(t, database, "ACME-3"), backlinkMarkDelay)
		pool.cuts.Store(2)
		var passes atomic.Int32
		pool.querying = func(sql string) {
			if strings.Contains(sql, "issue_backlink_issues_owed") {
				passes.Add(1)
			}
		}
		fake := clocktest.New(backlinkCutStart)
		startBacklinkLoop(t, func(ctx context.Context) { runBacklinkMarksOn(ctx, fake, process.identity, nil, nil, nil) })
		testwait.Until(t, "the loop to cut the initial counts of ACME-2 and ACME-3", func() (int, bool) {
			cuts := len(backlinkSweepLines(t, process.logs, backlinkCutLine))
			return cuts, cuts == 2
		})
		fake.AwaitArmedAt(t, "the loop to wait for the retries of ACME-2 and ACME-3", backlinkCutStart.Add(time.Minute))
		before := passes.Load()
		fake.Set(backlinkCutStart.Add(time.Minute))
		testwait.Until(t, "the loop to count ACME-2 and ACME-3 once their retries are due", func() ([]string, bool) {
			owing := backlinkIssuesOwing(t, database.Pool, definition)
			return owing, len(owing) == 0
		})
		if n := passes.Load() - before; n != 2 {
			t.Errorf("the loop passed %d times once both retries were due, want 2, with a new owed-issue read before each retry", n)
		}
		requireBacklinkCountsAreQ(t, database, definition, backlinkReaders)
	})
	t.Run("held", func(t *testing.T) {
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		process, pool := newBacklinkCutProcess(t, database, "ACME-2", "ACME-3")
		definition := process.fill(t, database).Definition
		markBacklinkIssue(t, database, "ACME-2")
		awaitMarkAge(t, database, markBacklinkIssue(t, database, "ACME-3"), backlinkMarkDelay)
		pool.cuts.Store(2)
		var passes atomic.Int32
		pool.querying = func(sql string) {
			if strings.Contains(sql, "issue_backlink_issues_owed") {
				passes.Add(1)
			}
		}
		fake := clocktest.New(backlinkCutStart)
		loop := startBacklinkLoop(t, func(ctx context.Context) { runBacklinkMarksOn(ctx, fake, process.identity, nil, nil, nil) })
		testwait.Until(t, "the loop to cut the initial counts of ACME-2 and ACME-3", func() (int, bool) {
			cuts := len(backlinkSweepLines(t, process.logs, backlinkCutLine))
			return cuts, cuts == 2
		})
		fake.AwaitArmedAt(t, "the loop to wait for the retries of ACME-2 and ACME-3", backlinkCutStart.Add(time.Minute))
		release := holdBacklinkClaim(t, database, "ACME-2")
		untilBacklinkLoopIdles(t, loop, "runBacklinkMarksOn", "the loop to wait for the retries of ACME-2 and ACME-3")
		before := passes.Load()
		fake.Set(backlinkCutStart.Add(time.Minute))
		testwait.Until(t, "the loop to count ACME-3 while ACME-2's claim is held", func() ([]string, bool) {
			owing := backlinkIssuesOwing(t, database.Pool, definition)
			return owing, slices.Equal(owing, []string{"ACME-2"})
		})
		untilBacklinkLoopIdles(t, loop, "runBacklinkMarksOn", "the loop, ACME-2's claim held, to wait for a release")
		if n := passes.Load() - before; n != 1 {
			t.Errorf("the loop passed %d times from the retries' due time to its wait for a release, want 1", n)
		}
		release()
		process.identity.CountCommitted()
		testwait.Until(t, "the loop to count ACME-2 once its claim is let go and a release wakes it", func() ([]string, bool) {
			owing := backlinkIssuesOwing(t, database.Pool, definition)
			return owing, len(owing) == 0
		})
		requireBacklinkCountsAreQ(t, database, definition, backlinkReaders)
	})
}

// TestTheMarkLoopTriesACutIssueAgainOnlyAtItsRetry holds the mark loop's retries of an issue whose
// count the count's statement bound ends at every try: over the correctness seed filled and
// settled, under a definition whose count statement of ACME-2 runs backlinkSlowCount, with the
// bound of every count of ACME-2 lowered to backlinkCutBound and a mark of ACME-2 alone owed, the
// loop, on a fake clock, tries ACME-2 at once, then a minute after that cut, and then two, four,
// eight, sixteen and thirty-two minutes after each cut, and an hour after each from then on:
//
//   - a mark of ACME-4 written during the first wait, with its wake, is counted at once;
//   - from then to the fifth try the check plays the probe's ticker on the fake clock, a tick at
//     every BacklinkProbeTick, as cmd/dispatch's ticker ticks on the real one: each tick finds
//     ACME-2's own mark, overdue, and the loop passes, and no such pass tries ACME-2 before its
//     retry is due; a mark of ACME-5 written before the first tick, whose wake is lost, is
//     counted at that tick;
//   - past the fifth try, a wake with no new mark before each retry passes and tries nothing.
func TestTheMarkLoopTriesACutIssueAgainOnlyAtItsRetry(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	newBacklinkSeed(t, database)
	process, pool := newBacklinkCutProcess(t, database, "ACME-2")
	definition := process.fill(t, database).Definition
	cutAt := markBacklinkIssue(t, database, "ACME-2")
	pool.cuts.Store(1 << 20)
	fake := clocktest.New(backlinkCutStart)
	wake, probe := make(chan struct{}, 1), make(chan time.Time, 1)
	startBacklinkLoop(t, func(ctx context.Context) { runBacklinkMarksOn(ctx, fake, process.identity, wake, nil, probe) })
	woken := func() { wake <- struct{}{} }
	ticked := func() { probe <- fake.Now() }
	requireTries := func(want int, when string) {
		t.Helper()
		if got := len(backlinkSweepLines(t, process.logs, backlinkCutLine)); got != want {
			t.Fatalf("%s the loop has tried ACME-2 %d times, want %d: at once and at each retry due before", when, got, want)
		}
	}
	passedOn := func(signal string, send func()) {
		t.Helper()
		arms := fake.Arms()
		send()
		testwait.Until(t, fmt.Sprintf("the loop to pass on %s and wait again for ACME-2's retry", signal), func() (int, bool) {
			return fake.Arms(), fake.Arms() > arms
		})
	}
	countedOn := func(issue, signal string, due time.Time, send func()) {
		t.Helper()
		markBacklinkIssue(t, database, issue)
		send()
		testwait.Until(t, fmt.Sprintf("the loop to count %s, marked while it waits for ACME-2's retry, on %s", issue, signal), func() (string, bool) {
			untaken, _ := backlinkOwed(t, database.Pool, definition)
			owing := backlinkIssuesOwing(t, database.Pool, definition)
			return fmt.Sprintf("%d raw marks untaken, issue marks of %q", untaken, owing), untaken == 0 && slices.Equal(owing, []string{"ACME-2"})
		})
		fake.AwaitArmedAt(t, fmt.Sprintf("the loop, having counted %s, to wait again for ACME-2's retry", issue), due)
	}

	try, due := 1, backlinkCutStart.Add(time.Minute)
	fake.AwaitArmedAt(t, "the loop to wait for its try 2 of ACME-2", due)
	requireTries(try, "waiting for its try 2,")
	countedOn("ACME-4", "its wake", due, woken)
	requireTries(try, "having counted ACME-4,")
	awaitMarkAge(t, database, cutAt, time.Second)
	fake.Advance(BacklinkProbeTick)
	countedOn("ACME-5", "the probe's next tick, its wake lost", due, ticked)
	requireTries(try, "having counted ACME-5,")
	for _, wait := range []time.Duration{2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute} {
		for {
			next := fake.Now().Add(BacklinkProbeTick)
			fake.Set(next)
			if next.Equal(due) {
				break
			}
			passedOn(fmt.Sprintf("the probe's tick at %s", next.Format(time.TimeOnly)), ticked)
			requireTries(try, fmt.Sprintf("after the probe's tick at %s,", next.Format(time.TimeOnly)))
		}
		try, due = try+1, due.Add(wait)
		fake.AwaitArmedAt(t, fmt.Sprintf("the loop to wait for its try %d of ACME-2", try+1), due)
		requireTries(try, fmt.Sprintf("waiting for its try %d,", try+1))
		passedOn(fmt.Sprintf("the probe's tick at its try %d", try), ticked)
		requireTries(try, fmt.Sprintf("after the probe's tick at its try %d,", try))
	}
	for _, wait := range []time.Duration{32 * time.Minute, time.Hour, time.Hour} {
		passedOn("a wake with no new mark", woken)
		requireTries(try, fmt.Sprintf("after a wake before its try %d,", try+1))
		fake.Set(due)
		try, due = try+1, due.Add(wait)
		fake.AwaitArmedAt(t, fmt.Sprintf("the loop to wait for its try %d of ACME-2", try+1), due)
		requireTries(try, fmt.Sprintf("waiting for its try %d,", try+1))
	}
}

// TestTheLoopsArmACutRetryAtItsDueTimeAndStopItOnReturn holds the retry timer of the mark loop and
// of the fill, each on a fake clock, over the correctness seed under a definition whose count
// statement of ACME-2 runs backlinkSlowCount, with the bound of every count of ACME-2 lowered to
// backlinkCutBound, and the clock moved 20 s while the first count after ACME-2's cut runs:
//
//   - marks: over the seed filled and settled, with ripe marks of ACME-2 and then ACME-4, the pass
//     that cuts ACME-2 and then counts ACME-4 arms ACME-2's retry a minute after the cut, not a
//     minute after the pass;
//   - fill: the round that cuts ACME-2 and then counts the issues ranked after it leaves the retry
//     a minute after the cut, not a minute after the round, and the round after it arms it there.
//
// Each loop, once its context ends, leaves no timer armed.
func TestTheLoopsArmACutRetryAtItsDueTimeAndStopItOnReturn(t *testing.T) {
	t.Parallel()
	moveAfterTheCut := func(pool *backlinkCutPool, fake *clocktest.Fake) {
		cut := false
		pool.counting = func(issue string) {
			switch {
			case issue == "ACME-2":
				cut = true
			case cut:
				cut = false
				fake.Advance(20 * time.Second)
			}
		}
	}
	run := func(t *testing.T, fake *clocktest.Fake, loop func(ctx context.Context)) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			loop(ctx)
		}()
		t.Cleanup(func() {
			cancel()
			<-done
		})
		fake.AwaitArmedAt(t, "the loop to wait for ACME-2's retry a minute after its cut", backlinkCutStart.Add(time.Minute))
		cancel()
		testwait.Receive(t, "the loop to return once its context ends", done)
		if armed := fake.Armed(); len(armed) != 0 {
			t.Errorf("the loop returned with timers due at %v armed, want none", armed)
		}
	}
	// Subtests run in turn, since CI's cap on a test's time counts a parallel subtest's wait for a slot.
	t.Run("marks", func(t *testing.T) {
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		process, pool := newBacklinkCutProcess(t, database, "ACME-2")
		process.fill(t, database)
		markBacklinkIssue(t, database, "ACME-2")
		awaitMarkAge(t, database, markBacklinkIssue(t, database, "ACME-4"), backlinkMarkDelay)
		pool.cuts.Store(1 << 20)
		fake := clocktest.New(backlinkCutStart)
		moveAfterTheCut(pool, fake)
		run(t, fake, func(ctx context.Context) { runBacklinkMarksOn(ctx, fake, process.identity, nil, nil, nil) })
	})
	t.Run("fill", func(t *testing.T) {
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		process, pool := newBacklinkCutProcess(t, database, "ACME-2")
		ranked, err := process.identity.worker(process.current(t)).fillRank(context.Background())
		if err != nil {
			t.Fatalf("rank the issues the fill counts: %v", err)
		}
		if ranked[len(ranked)-1].key == "ACME-2" {
			t.Fatalf("the fill ranks ACME-2 last of %v, want an issue counted after it", ranked)
		}
		pool.cuts.Store(1 << 20)
		fake := clocktest.New(backlinkCutStart)
		moveAfterTheCut(pool, fake)
		run(t, fake, func(ctx context.Context) { runBacklinkFillOn(ctx, fake, process.identity, 1) })
	})
}

// TestTheFillMovesPastACountTheBoundCuts holds the fill to a count that its statement bound ends
// with SQLSTATE 57014, over the correctness seed under a definition whose count statement of
// ACME-2 runs backlinkSlowCount, with the bound of that one statement lowered to backlinkCutBound
// (backlinkCutPool), and the worker on a fake clock:
//
//   - round: with the claim of the issue the fill ranks last held by another connection, a round
//     of one pass whose count of ACME-2 the bound cuts answers no error, counts every issue but
//     those two, stores nothing of ACME-2, does not end the fill and answers ACME-2 left, its
//     retry due in a minute, and the process logs the cut once; the next round, at once, counts
//     nothing and tries no count of ACME-2; once the claim is let go and the clock has moved that
//     minute, the next round counts the issue ranked last and then ACME-2, behind it, and ends
//     the fill;
//   - gate: over the fill's seed with ACME-7 of backlinkFillAloneLinks links, which the fill
//     counts alone, and a second connection holding the fill's gate shared, as a count beside it
//     holds it, a round whose wait of ACME-7 at the gate a bound of backlinkCutBound cuts answers
//     no error, logs the cut once, counts every other issue and does not end the fill; with the
//     gate let go, the next round, at once, leaves ACME-7, whose retry is not due; once the clock
//     has moved a minute, the next round counts ACME-7 and ends the fill;
//   - one-at-a-time: with ACME-2's and ACME-3's counts cut in the first round, a round once both
//     retries are due counts one of them and does not end the fill, and ACME-9, made while that
//     one is counted, is counted in the next round before the other;
//   - forget: once another worker has stored ACME-2, whose count a round cut, the next round
//     forgets it and ends the fill.
//
// Each ends with every stored count Q.
func TestTheFillMovesPastACountTheBoundCuts(t *testing.T) {
	t.Parallel()
	// Subtests run in turn, since CI's cap on a test's time counts a parallel subtest's wait for a slot.
	t.Run("round", func(t *testing.T) {
		ctx := context.Background()
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		issues := backlinkIssueCount(t, database.Pool)
		process, pool := newBacklinkCutProcess(t, database, "ACME-2")
		worker := process.identity.worker(process.current(t))
		fake := clocktest.New(backlinkCutStart)
		worker.clock = fake
		ranked, err := worker.fillRank(ctx)
		if err != nil {
			t.Fatalf("rank the issues the fill counts: %v", err)
		}
		last := ranked[len(ranked)-1].key
		if slices.IndexFunc(ranked, func(issue backlinkFillIssue) bool { return issue.key == "ACME-2" }) >= len(ranked)-1 {
			t.Fatalf("the fill ranks the issues %v, want ACME-2 before the last", ranked)
		}
		release := holdBacklinkClaim(t, database, last)
		order := &filledInOrder{}
		recordFilled(worker, order, nil)
		pool.cuts.Store(1)
		round, err := worker.fill(ctx, 1)
		if err != nil {
			t.Fatalf("the round whose count of ACME-2 the bound cut answered %v, want it to go on past ACME-2", err)
		}
		if filled := order.read(); round.ended || round.counted != issues-2 || slices.Contains(filled, "ACME-2") || slices.Contains(filled, last) {
			t.Errorf("the round counted %d issues (%q) and ended %t, want the %d other than ACME-2 and %s and no end", round.counted, filled, round.ended, issues-2, last)
		}
		if due := backlinkCutStart.Add(time.Minute); round.cut != 1 || !round.due.Equal(due) {
			t.Errorf("the round answered %d cut issues left, the first due at %s, want ACME-2 alone, due at %s", round.cut, round.due, due)
		}
		if parts := storedBacklinkParts(t, database.Pool, "ACME-2", worker.Definition); len(parts) != 0 {
			t.Errorf("the round stored ACME-2's parts %v, want none", parts)
		}
		requireOneCutLine(t, process.logs, worker.Definition, "ACME-2", "after the round")
		if round = fillRound(t, worker); round.ended || round.counted != 0 || round.cut != 1 || !round.due.Equal(backlinkCutStart.Add(time.Minute)) {
			t.Errorf("the round before ACME-2's retry is due counted %d issues, ended %t and answered %d cut issues left, the first due at %s, want none counted, no end, and ACME-2 left, due at %s",
				round.counted, round.ended, round.cut, round.due, backlinkCutStart.Add(time.Minute))
		}
		requireOneCutLine(t, process.logs, worker.Definition, "ACME-2", "after the round before ACME-2's retry is due")
		release()
		fake.Advance(time.Minute)
		before := len(order.read())
		round = fillRound(t, worker)
		if filled := order.read()[before:]; !round.ended || !slices.Equal(filled, []string{last, "ACME-2"}) {
			t.Errorf("the round once ACME-2's retry is due counted %q and ended %t, want %q and the end", filled, round.ended, []string{last, "ACME-2"})
		}
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
	})
	t.Run("gate", func(t *testing.T) {
		database := newLargeFillSeed(t, map[string]int{"ACME-7": backlinkFillAloneLinks})
		issues := backlinkIssueCount(t, database.Pool)
		worker := newBacklinkWorker(t, database, "definition")
		logs := &logtest.Buffer{}
		worker.Logger = slog.New(slog.NewJSONHandler(logs, nil))
		pool := &backlinkCutPool{BacklinkPool: database.Pool}
		pool.gateCuts.Store(1)
		worker.Pool = pool
		fake := clocktest.New(backlinkCutStart)
		worker.clock = fake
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
		if round = fillRound(t, worker); round.ended || round.counted != 0 {
			t.Errorf("the round before ACME-7's retry is due counted %d issues and ended %t, want none counted and no end", round.counted, round.ended)
		}
		fake.Advance(time.Minute)
		round = fillRound(t, worker)
		if filled := order.read(); !round.ended || round.counted != 1 || filled[len(filled)-1] != "ACME-7" {
			t.Errorf("the next round counted %d issues (%q) and ended %t, want ACME-7 and the end", round.counted, filled, round.ended)
		}
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
	})
	t.Run("one-at-a-time", func(t *testing.T) {
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		issues := backlinkIssueCount(t, database.Pool)
		process, pool := newBacklinkCutProcess(t, database, "ACME-2", "ACME-3")
		worker := process.identity.worker(process.current(t))
		fake := clocktest.New(backlinkCutStart)
		worker.clock = fake
		retrying, made := false, false
		order := &filledInOrder{}
		recordFilled(worker, order, func(_ context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
			if point == backlinkFillAfterSlot && retrying && !made && (issue == "ACME-2" || issue == "ACME-3") {
				made = true
				commitBacklinkWrite(t, database, func(tx pgx.Tx) { createFillIssue(t, tx, "ACME-9") })
			}
			return nil
		})
		pool.cuts.Store(2)
		if round := fillRound(t, worker); round.counted != issues-2 || round.ended {
			t.Fatalf("the round whose counts of ACME-2 and ACME-3 the bound cut counted %d issues and ended %t, want the %d others and no end", round.counted, round.ended, issues-2)
		}
		fake.Advance(time.Minute)
		retrying = true
		before := len(order.read())
		round := fillRound(t, worker)
		retried := order.read()[before:]
		if round.ended || len(retried) != 1 || !made {
			t.Fatalf("the round once both retries are due counted %q and ended %t, want one of ACME-2 and ACME-3, made ACME-9 while it counted it, and no end", retried, round.ended)
		}
		other := map[string]string{"ACME-2": "ACME-3", "ACME-3": "ACME-2"}[retried[0]]
		before = len(order.read())
		round = fillRound(t, worker)
		if filled := order.read()[before:]; !round.ended || !slices.Equal(filled, []string{"ACME-9", other}) {
			t.Errorf("the round after the retry of %s counted %q and ended %t, want %q and the end", retried[0], filled, round.ended, []string{"ACME-9", other})
		}
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
	})
	t.Run("forget", func(t *testing.T) {
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		process, pool := newBacklinkCutProcess(t, database, "ACME-2")
		worker := process.identity.worker(process.current(t))
		worker.clock = clocktest.New(backlinkCutStart)
		pool.cuts.Store(1)
		if round := fillRound(t, worker); round.cut != 1 || round.ended {
			t.Fatalf("the round whose count of ACME-2 the bound cut answered %d cut issues left and ended %t, want ACME-2 and no end", round.cut, round.ended)
		}
		other := &BacklinkWorker{Pool: database.Pool, Definition: worker.Definition, Process: "backlink-test-other", Logger: slog.New(slog.DiscardHandler), build: worker.build}
		markBacklinkIssue(t, database, "ACME-2")
		settleBacklinks(t, database, other)
		if round := fillRound(t, worker); !round.ended || round.cut != 0 {
			t.Errorf("the round after another worker stored ACME-2 answered %d cut issues left and ended %t, want none and the end", round.cut, round.ended)
		}
		if _, held := worker.cut["ACME-2"]; held {
			t.Errorf("after a round whose rank no longer holds ACME-2 the fill keeps its wait for ACME-2, want it forgotten")
		}
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
	})
}

// TestTheFillMovesPastACountTheBoundCutsInItsLoop holds RunBacklinkFill, on a fake clock, to the
// same over the same seed, definition and bound:
//
//   - loop: the fill, whose count of ACME-2 the bound cuts at its first three tries, counts the
//     other issues and tries ACME-2 again only a minute after its first cut, two minutes after its
//     second and four after its third, when its count ends and so does the fill; it logs three cuts
//     and no failed round;
//   - wake: with ACME-2's count cut and the claim of the issue the fill ranks last held, the fill
//     waits for ACME-2's retry; once the claim is let go, a count's commit (CountCommitted) runs a
//     round that counts that issue, the clock not moved; with ACME-2's retry left alone, another
//     count's commit runs no round;
//   - end: with every issue stored but the fill not ended, since its last round's end found ACME-9,
//     made after its rank, the fill's round counts nothing and finds ACME-10, made the same way, so
//     it does not end the fill; it waits for a count's commit (CountCommitted), and at one counts
//     ACME-10 and ends the fill;
//   - held: with ACME-2's and ACME-3's counts cut and the claim of the one the fill ranks first held
//     once both are cut, the fill runs one round when their retries are due, skips that one and
//     waits for a release; at one, once the claim is let go, it counts both and ends the fill.
//
// Each ends with every stored count Q.
func TestTheFillMovesPastACountTheBoundCutsInItsLoop(t *testing.T) {
	t.Parallel()
	// Subtests run in turn, since CI's cap on a test's time counts a parallel subtest's wait for a slot.
	t.Run("loop", func(t *testing.T) {
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		process, pool := newBacklinkCutProcess(t, database, "ACME-2")
		definition := process.current(t)
		pool.cuts.Store(3)
		fake := clocktest.New(backlinkCutStart)
		startBacklinkLoop(t, func(ctx context.Context) { runBacklinkFillOn(ctx, fake, process.identity, 1) })
		tries := func() int { return len(backlinkSweepLines(t, process.logs, backlinkCutLine)) }
		due := backlinkCutStart
		for n, wait := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute} {
			due = due.Add(wait)
			fake.AwaitArmedAt(t, fmt.Sprintf("the fill to wait for its try %d of ACME-2", n+2), due)
			if got := tries(); got != n+1 {
				t.Fatalf("waiting for its try %d of ACME-2, the fill has tried it %d times, want %d: at once and at each retry due before", n+2, got, n+1)
			}
			if _, ended := fillTimes(t, database, definition.ID); !ended.IsZero() {
				t.Fatalf("the fill ended at %s with ACME-2's count cut", ended)
			}
			fake.Set(due)
		}
		testwait.Until(t, "the fill to end once its count of ACME-2 is no longer cut", func() (time.Time, bool) {
			_, ended := fillTimes(t, database, definition.ID)
			return ended, !ended.IsZero()
		})
		if lines := backlinkSweepLines(t, process.logs, backlinkCutLine); len(lines) != 3 || lines[0]["issue"] != "ACME-2" || lines[1]["issue"] != "ACME-2" || lines[2]["issue"] != "ACME-2" {
			t.Errorf("the fill logged the cuts %v, want three, each of ACME-2", lines)
		}
		if lines := backlinkSweepLines(t, process.logs, "dispatch: backlink count fill"); len(lines) != 0 {
			t.Errorf("the fill logged the failed rounds %v, want none: a cut count fails no round", lines)
		}
		requireBacklinkCountsAreQ(t, database, definition.ID, backlinkReaders)
	})
	t.Run("wake", func(t *testing.T) {
		ctx := context.Background()
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		process, pool := newBacklinkCutProcess(t, database, "ACME-2")
		definition := process.current(t)
		ranked, err := process.identity.worker(definition).fillRank(ctx)
		if err != nil {
			t.Fatalf("rank the issues the fill counts: %v", err)
		}
		last := ranked[len(ranked)-1].key
		if last == "ACME-2" {
			t.Fatalf("the fill ranks ACME-2 last of %v, want another issue last", ranked)
		}
		release := holdBacklinkClaim(t, database, last)
		pool.cuts.Store(1)
		var rounds atomic.Int32
		pool.executing = func(sql string) {
			if sql == backlinkFillSortedSQL {
				rounds.Add(1)
			}
		}
		fake := clocktest.New(backlinkCutStart)
		loop := startBacklinkLoop(t, func(ctx context.Context) { runBacklinkFillOn(ctx, fake, process.identity, 1) })
		fake.AwaitArmedAt(t, "the fill to wait for ACME-2's retry", backlinkCutStart.Add(time.Minute))
		release()
		process.identity.CountCommitted()
		testwait.Until(t, fmt.Sprintf("the fill to count %s once its claim is let go and a count commits", last), func() (int, bool) {
			parts := len(storedBacklinkParts(t, database.Pool, last, definition.ID))
			return parts, parts > 0
		})
		fake.AwaitArmedAt(t, "the fill, ACME-2's retry left alone, to wait for it", backlinkCutStart.Add(time.Minute))
		untilBacklinkLoopIdles(t, loop, "runBacklinkFillOn", "the fill to wait for ACME-2's retry alone")
		ranks, arms := rounds.Load(), fake.Arms()
		process.identity.CountCommitted()
		untilBacklinkLoopIdles(t, loop, "runBacklinkFillOn", "the fill to wait after a count's commit")
		if rounds.Load() != ranks || fake.Arms() != arms {
			t.Errorf("a count's commit while only ACME-2's retry waits ran %d rounds and armed %d timers, want none: the fill waits for the retry alone", rounds.Load()-ranks, fake.Arms()-arms)
		}
		fake.Set(backlinkCutStart.Add(time.Minute))
		testwait.Until(t, "the fill to end once ACME-2's retry is due and its count no longer cut", func() (time.Time, bool) {
			_, ended := fillTimes(t, database, definition.ID)
			return ended, !ended.IsZero()
		})
		requireBacklinkCountsAreQ(t, database, definition.ID, backlinkReaders)
	})
	t.Run("end", func(t *testing.T) {
		ctx := context.Background()
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		process, pool := newBacklinkCutProcess(t, database)
		definition := process.current(t)
		made := "ACME-9"
		pool.executing = func(sql string) {
			if made != "" && strings.Contains(sql, "set fill_ended_at") {
				key := made
				made = ""
				commitBacklinkWrite(t, database, func(tx pgx.Tx) { createFillIssue(t, tx, key) })
			}
		}
		if round, err := process.identity.worker(definition).fill(ctx, 1); err != nil || round.ended {
			t.Fatalf("the round that made ACME-9 before its end answered %v and ended %t, want no end", err, round.ended)
		}
		settleBacklinks(t, database, &BacklinkWorker{Pool: database.Pool, Definition: definition.ID, Process: "backlink-test-marks", Logger: slog.New(slog.DiscardHandler), build: definition.build})
		if parts := storedBacklinkParts(t, database.Pool, "ACME-9", definition.ID); len(parts) == 0 {
			t.Fatalf("the mark loop stored no count of ACME-9, want every issue stored before the fill's loop starts")
		}
		made = "ACME-10"
		fake := clocktest.New(backlinkCutStart)
		loop := startBacklinkLoop(t, func(ctx context.Context) { runBacklinkFillOn(ctx, fake, process.identity, 1) })
		testwait.Until(t, "the fill's round to make ACME-10 before its end", func() (int, bool) {
			n := 0
			if err := database.Pool.QueryRow(ctx, `select count(*) from issues where key = 'ACME-10'`).Scan(&n); err != nil {
				t.Fatalf("read whether ACME-10 is made: %v", err)
			}
			return n, n == 1
		})
		untilBacklinkLoopIdles(t, loop, "runBacklinkFillOn", "the fill, whose round counted nothing and did not end, to wait")
		process.identity.CountCommitted()
		testwait.Until(t, "the fill to count ACME-10 and end once a count commits", func() (time.Time, bool) {
			_, ended := fillTimes(t, database, definition.ID)
			return ended, !ended.IsZero()
		})
		requireBacklinkCountsAreQ(t, database, definition.ID, backlinkReaders)
	})
	t.Run("held", func(t *testing.T) {
		ctx := context.Background()
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		process, pool := newBacklinkCutProcess(t, database, "ACME-2", "ACME-3")
		definition := process.current(t)
		ranked, err := process.identity.worker(definition).fillRank(ctx)
		if err != nil {
			t.Fatalf("rank the issues the fill counts: %v", err)
		}
		first := "ACME-2"
		if slices.IndexFunc(ranked, func(issue backlinkFillIssue) bool { return issue.key == "ACME-3" }) <
			slices.IndexFunc(ranked, func(issue backlinkFillIssue) bool { return issue.key == "ACME-2" }) {
			first = "ACME-3"
		}
		var rounds atomic.Int32
		pool.executing = func(sql string) {
			if sql == backlinkFillSortedSQL {
				rounds.Add(1)
			}
		}
		pool.cuts.Store(2)
		fake := clocktest.New(backlinkCutStart)
		loop := startBacklinkLoop(t, func(ctx context.Context) { runBacklinkFillOn(ctx, fake, process.identity, 1) })
		fake.AwaitArmedAt(t, "the fill to wait for the retries of ACME-2 and ACME-3", backlinkCutStart.Add(time.Minute))
		release := holdBacklinkClaim(t, database, first)
		untilBacklinkLoopIdles(t, loop, "runBacklinkFillOn", "the fill to wait for the retries of ACME-2 and ACME-3")
		before := rounds.Load()
		fake.Set(backlinkCutStart.Add(time.Minute))
		untilBacklinkLoopIdles(t, loop, "runBacklinkFillOn", fmt.Sprintf("the fill, %s's claim held, to wait for a release", first))
		if n := rounds.Load() - before; n != 1 {
			t.Errorf("the fill ran %d rounds from the retries' due time to its wait for a release, want 1", n)
		}
		release()
		process.identity.CountCommitted()
		testwait.Until(t, fmt.Sprintf("the fill to count ACME-2 and ACME-3 and end once %s's claim is let go and a count commits", first), func() (time.Time, bool) {
			_, ended := fillTimes(t, database, definition.ID)
			return ended, !ended.IsZero()
		})
		requireBacklinkCountsAreQ(t, database, definition.ID, backlinkReaders)
	})
}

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
	var compared filledInOrder
	pool.counting = compared.record
	pool.cuts.Store(1)
	fake := startBacklinkSweep(t, database, process.identity, backlinkSweepStart)
	armed := fake.AwaitArmed(t, "the sweep to wait after comparing the issues beyond its cut", 1)
	requireOneCutLine(t, process.logs, definition, "ACME-2", "after the first attempt")
	requireMarks(t, readMarks(t, database.Pool, before), []backlinkMark{newBacklinkMark("", backlinkSweepReason, []string{"ACME-4"})})
	if record := readBacklinkSweepRecord(t, database.Pool, definition); record.lastStarted.IsZero() || !record.lastEnded.IsZero() {
		t.Fatalf("the cut comparison left the record %+v, want a start and no end", record)
	}
	if ended := backlinkSweepLines(t, process.logs, "dispatch: backlink count sweep ended"); len(ended) != 0 {
		t.Fatalf("the sweep recorded completion with ACME-2 unchecked: %v", ended)
	}
	if len(armed) != 1 || !armed[0].After(backlinkSweepStart) || !armed[0].Before(duty.PeriodEnd(backlinkSweepStart, BacklinkSweepPeriod)) {
		t.Fatalf("the cut comparison waits until %v, want a retry inside its period", armed)
	}
	first := compared.read()
	if got := slices.Compact(slices.Sorted(slices.Values(first))); !slices.Equal(got, []string{"ACME-1", "ACME-2", "ACME-3", "ACME-4", "ACME-5"}) {
		t.Fatalf("the first attempt tried %v, want every issue despite ACME-2's cut", got)
	}

	fake.Set(armed[0])
	fake.AwaitArmed(t, "the retry to complete the sweep's last unchecked comparison", 1)
	if got := slices.Compact(slices.Sorted(slices.Values(compared.read()[len(first):]))); !slices.Equal(got, []string{"ACME-2"}) {
		t.Errorf("the retry compared %v, want ACME-2 alone without redoing the completed prefix", got)
	}
	record := readBacklinkSweepRecord(t, database.Pool, definition)
	if record.lastEnded.IsZero() {
		t.Errorf("the completed retry left no sweep end: %+v", record)
	}
	requireOneCutLine(t, process.logs, definition, "ACME-2", "after the retry")
	if ended := backlinkSweepLines(t, process.logs, "dispatch: backlink count sweep ended"); len(ended) != 1 ||
		ended[0]["issues"] != float64(issues) || ended[0]["marked"] != float64(1) || ended[0]["cut"] != float64(1) {
		t.Errorf("the completed sweep logged %v, want one end covering %d comparisons, one marked issue and one cut", ended, issues)
	}
	requireMarks(t, readMarks(t, database.Pool, before), []backlinkMark{newBacklinkMark("", backlinkSweepReason, []string{"ACME-4"})})
	again := startBacklinkSweep(t, database, process.identity, fake.Now().Add(time.Minute))
	again.AwaitArmed(t, "another loop of the definition to find its period complete", 1)
	if after := readBacklinkSweepRecord(t, database.Pool, definition); !after.equal(record) {
		t.Errorf("another loop repeated the completed daily sweep: %+v, want %+v", after, record)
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
		// Subtests run in turn, since CI's cap on a test's time counts a parallel subtest's wait for a slot.
		t.Run(c.name, func(t *testing.T) {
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
		// Subtests run in turn, since CI's cap on a test's time counts a parallel subtest's wait for a slot.
		t.Run(c.name, func(t *testing.T) {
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
