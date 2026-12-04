package evals

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// refolds_test.go holds the checks of the `refold` records of a building rebuild's queue: a
// default move's and a register write's, which a short transaction of the refresher's turns into
// the end days its figures walk folds again (queueRefolds), and which the flip's first transaction
// refuses to flip past (refoldsQueued).

// refoldQueueProjects and refoldQueueEndDays size TestARefoldRecordQueuesEveryEndDayOfItsProjectInOneStatement:
// the projects a move at INFRA's size marks a cut of, and the end days of each.
const (
	refoldQueueProjects = 3
	refoldQueueEndDays  = 700
)

// TestARefoldRecordQueuesEveryEndDayOfItsProjectInOneStatement: a rebuild building, whose figures
// walks fold three projects, each of whose day rows begins 700 end days before the last end day
// figures are stored for, and a `refold` record of each, as a default move's page commit makes
// them (recordMovedRefolds, refoldFirst). The refresher's queue of them (queueRefolds) queues every
// end day of each project, 2,100 in all, from the day after its first day row through FigureLead
// days after today, drops the records, and logs the statement's time; the check logs how long the
// whole queue took, the measure of a move's queue at INFRA's size.
func TestARefoldRecordQueuesEveryEndDayOfItsProjectInOneStatement(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx := t.Context()
	last := refresherToday.AddDate(0, 0, FigureLead)
	first := last.AddDate(0, 0, -refoldQueueEndDays)
	var rb int64
	if err := r.database.Pool.QueryRow(ctx, `insert into eval_rebuilds (reason, built_by) values ($1, $2) returning id`, rebuildRelease, r.build).Scan(&rb); err != nil {
		t.Fatalf("begin a rebuild: %v", err)
	}
	var projects []string
	for index := range refoldQueueProjects {
		project := []string{"QALPHA", "QBRAVO", "QCHARLIE"}[index]
		projects = append(projects, project)
		r.exec(t, "the project", `insert into projects (key, name, default_assignee, next_number) values ($1, $1, 'alice', 1)`, project)
		r.exec(t, "its first day row", `insert into eval_days (project_key, eval_id, series, day, listed, built_by) values ($1, $2, 's', $3, true, 'test')`,
			project, EvalID(project, "queued"), first)
		r.exec(t, "the rebuild's figures walk of it", `insert into eval_rebuild_walks (rebuild_id, family, project_key) values ($1, $2, $3)`, rb, walkFigures, project)
	}
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := recordMovedRefolds(ctx, tx, projects); err != nil {
		t.Fatalf("record the move's refolds: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if records := r.count(t, `select count(*) from eval_rebuild_reverify where rebuild_id = $1 and family = $2`, rb, refoldFamily); records != refoldQueueProjects {
		t.Fatalf("the move recorded %d refold records, want %d", records, refoldQueueProjects)
	}
	pass := r.registry.newRefresh(r.build, r.now, r.batch)
	began := time.Now()
	if err := pass.queueRefolds(ctx); err != nil {
		t.Fatalf("queue the refold records: %v", err)
	}
	took := time.Since(began)
	queued := r.count(t, `select count(*) from eval_rebuild_reverify where rebuild_id = $1 and family = $2`, rb, walkFigures)
	if want := refoldQueueProjects * refoldQueueEndDays; queued != want {
		t.Errorf("the queue queued %d end days, want %d: each project's from the day after its first day row through %s", queued, want, last.Format(time.DateOnly))
	}
	if left := r.count(t, `select count(*) from eval_rebuild_reverify where rebuild_id = $1 and family = $2`, rb, refoldFamily); left != 0 {
		t.Errorf("the queue left %d refold records", left)
	}
	t.Logf("queued %d end days of %d projects in %v (the statement's own time is the log line's statement_ms)", queued, refoldQueueProjects, took)
}

// flipRolledBackForRecords is the message of the line a flip's first transaction logs as it rolls
// back for refold records it found (flipRebuild, errRefoldsQueued).
const flipRolledBackForRecords = "dispatch: the eval day-row refresher rolled back a flip's first transaction for refold records queued since its pass verified the rebuild"

// refoldRecordsStanding counts the refold records of every rebuild (eval_rebuild_reverify, family
// `refold`).
const refoldRecordsStanding = `select count(*) from eval_rebuild_reverify where family = 'refold'`

// writeTrace is a tracer (storetest.TracedStore) of a write's pool: the backend of the first
// transaction the pool begins, and whether that transaction's commit has answered.
type writeTrace struct {
	mu        sync.Mutex
	conn      *pgx.Conn
	pid       uint32
	committed bool
}

func (w *writeTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.conn == nil && strings.HasPrefix(data.SQL, "begin") {
		w.conn, w.pid = conn, conn.PgConn().PID()
	}
	return ctx
}

func (w *writeTrace) TraceQueryEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if conn == w.conn && data.Err == nil && data.CommandTag.String() == "COMMIT" {
		w.committed = true
	}
}

// state is the backend of the traced write's first transaction, 0 before it begins, and whether its
// commit has answered.
func (w *writeTrace) state() (uint32, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.pid, w.committed
}

// TestARegisterWriteThatRecordsDuringTheFlipsCheckWaitsForItsCommit (the refold lock): over EVAL's
// logged review-latency (seedLoggedQuantile) beside the batched flip's history (seedFlipHistory),
// whose release rebuilds the delivery and Legion projects and stages no figure of EVAL, so the
// flip's first transaction (T0) marks no cut of EVAL, a release's T0 is held open at its commit
// (commitHold, armed by T0's first statement, flipRowRead): it has counted the refold records of
// its rebuild under the refold lock (refoldsQueued), its last statement. A register write that
// folds review-latency's minutes by their largest value begins then: it marks the eval's two cuts,
// which T0 holds no lock of, and as it records the project for the rebuild (recordDefinitionRefold)
// it takes the refold lock in share mode, and queues behind T0's backend on that advisory lock
// (queuedBehindHeld) before it commits; no refold record stands committed as T0 commits. Once T0
// has committed, the write records nothing, the rebuild no longer building, commits, and merges its
// staging: its marks are made after T0's, and a first paint of each of its cuts (stagingReads),
// read in one snapshot as the eval list reads, states the fold of the day rows that stand under its
// definition (DayWindowIn), its staging laid over the stored figures and then merged into them;
// every first paint of every cut T0 marked (flipPaintReads) states the fold of the rows that stand.
// The flip commits no staging that misses the write. The longest a register write waits on the
// lock is T0's check and commit: T0 takes it alone just before its check, its last statement but
// its commit, and holds it to its commit; a write that takes it first holds T0's check back only
// for the rest of its own transaction, its marks done. Once every batch of the apply has committed
// and the refresher settles, every stored figure is the fold of the rows that stand. It logs the
// writes, cuts and answers it compared, and fails where any is none. Red with no refold lock: the
// write commits its record while T0 is open, after T0 counted the records, and T0 commits with it
// standing.
func TestARegisterWriteThatRecordsDuringTheFlipsCheckWaitsForItsCommit(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx := t.Context()
	r.seedLoggedQuantile(t)
	h := r.seedFlipHistory(t)
	through := r.figuresFolded(t)[r.project]
	cuts, reads, plain := r.stagingCuts(), stagingReads(through), r.registry
	trace := &writeTrace{}
	writer := r.tracedStore(t, trace)
	done := make(chan error, 1)
	waited, recordsAtCommit, holds := "", -1, 0
	hold := &commitHold{arm: func(data pgx.TraceQueryStartData) bool { return data.SQL == flipRowRead }}
	hold.held = func(t0 uint32) {
		if holds++; holds > 1 {
			return
		}
		go func() {
			registered, err := writer.Register(context.Background(), r.registerLatencyAgg(AggMax))
			if err == nil && !registered.Wrote {
				err = errors.New("the register write wrote nothing")
			}
			done <- err
		}()
		waited = testwait.Until(t, fmt.Sprintf("the register write to commit, or to queue behind the flip's first transaction on backend %d", t0), func() (string, bool) {
			if len(done) > 0 {
				return "", true
			}
			pid, committed := trace.state()
			if committed {
				return "", true
			}
			if pid == 0 {
				return "", false
			}
			var queued bool
			var waits string
			if err := r.database.Pool.QueryRow(ctx, queuedBehindHeld, int64(t0), int64(pid)).Scan(&queued, &waits); err != nil {
				t.Fatalf("read the waits of backend %d: %v", pid, err)
			}
			if !queued {
				return "", false
			}
			return cmp.Or(waits, "a lock"), true
		})
		recordsAtCommit = r.count(t, refoldRecordsStanding)
	}
	r.registry = r.tracedStore(t, hold)
	r.release("refold-lock-build")
	rb := r.flipRelease(t, func(int) {})
	r.registry = plain
	if err := testwait.Receive(t, "the register write's answer", done); err != nil {
		t.Fatalf("fold review-latency's minutes by their largest value: %v", err)
	}
	if holds != 1 {
		t.Fatalf("%d first transactions of the flip were held at their commits, and the check needs the one", holds)
	}
	if staged := r.count(t, `select (select count(*) from eval_rebuild_range_figures where rebuild_id = $1 and project_key = $2)
		+ (select count(*) from eval_rebuild_day_figures where rebuild_id = $1 and project_key = $2)`, rb, r.project); staged != 0 {
		t.Fatalf("the rebuild staged %d figures of %s, so its flip marked the register write's cuts, whose row locks would hold the write, and the check needs none", staged, r.project)
	}
	var failures []string
	switch {
	case waited == "":
		failures = append(failures, "the register write committed while the flip's first transaction was open after its check of the refold records, before its commit")
	case !strings.Contains(waited, "advisory"):
		failures = append(failures, "the register write queued behind the flip's first transaction on "+waited+", not on the refold lock")
	}
	if recordsAtCommit != 0 {
		failures = append(failures, fmt.Sprintf("as the flip's first transaction committed, %d refold records stood committed that its check had not counted", recordsAtCommit))
	}
	if flips := r.seeds.flips; flips.began != 1 || flips.redefined != 0 {
		failures = append(failures, fmt.Sprintf("the flip began %d first transactions, %d rolled back for refold records; want 1 and 0", flips.began, flips.redefined))
	}
	marks := r.flipMarks(t, rb)
	for _, cut := range cuts {
		if mark, held := marks[cut]; !held || mark.generation != 1 || mark.flip || mark.painted != nil {
			failures = append(failures, fmt.Sprintf("the register write left %s's cut %q marked %t at %s, and the check needs generation 1, after the flip's, its staging merged", cut.project, cut.repo, held, mark))
		}
	}
	what := "once the register write committed after the flip's first transaction"
	written := snapshotPaints(t, what, plain, cuts, reads, r.entriesOf(t, cuts))
	failures = append(failures, paintFailures(what, written, nil)...)
	what = "once the flip's first transaction committed"
	flipped := snapshotPaints(t, what, plain, h.cuts, h.paint, r.entriesOf(t, h.cuts))
	failures = append(failures, paintFailures(what, flipped, nil)...)
	t.Logf("compared 2 writes (the flip's first transaction and the register write begun at its commit, which waited on %q), %d cuts of the write and %d of the flip, and %d answers of their first paints; %d refold records stood as the flip committed",
		waited, len(cuts), len(h.cuts), len(written.stated)+len(flipped.stated), recordsAtCommit)
	if len(written.stated) == 0 || len(flipped.stated) == 0 {
		t.Errorf("compared %d answers of the write's cuts and %d of the flip's, and the check needs some of each", len(written.stated), len(flipped.stated))
	}
	if len(failures) > 0 {
		t.Fatalf("%d checks of the register write recorded during the flip's check hold another state than the one they should:\n\t%s", len(failures),
			strings.Join(failures[:min(len(failures), 24)], "\n\t"))
	}
	r.applyAllStaged(t, nil)
	r.settle(t)
	expectTruth(t, "once the refresher settled", r.storedFigures(t), r.truthFigures(t))
}

// eachStatement is a tracer (storetest.TracedStore) that runs do as each statement whose text is
// marker starts on the pool it traces, on the goroutine that sends it.
type eachStatement struct {
	marker string
	do     func()
}

func (e *eachStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == e.marker {
		e.do()
	}
	return ctx
}

func (e *eachStatement) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestAFlipsFirstTransactionCompletesOnceNoDefinitionChangeArrivesWhileItRuns (T0's bound): over
// EVAL's logged review-latency (seedLoggedQuantile) beside the batched flip's history
// (seedFlipHistory), a release's flip whose first three first transactions (T0) each meet a
// definition change that arrives while it runs: as T0 sends its first statement (flipRowRead), a
// register write folds review-latency's minutes by another agg (its largest value, its quantile,
// its largest value), which moves its fold key and records the project for the rebuild
// (recordDefinitionRefold), and commits before T0's check. Each of those T0s counts the record and
// rolls back (errRefoldsQueued), the rebuild unflipped, and the next pass queues the record's end
// days (queueRefolds), folds them again and begins the next T0; the fourth meets no definition
// change and commits. The loop counts four begun, three rolled back for refold records
// (flipAttempts.redefined), none cancelled and none held back. The log holds a line for each T0
// begun, one for each rollback for records, stating its attempt, the number of records it found
// (one, the project's) and how many rolled back so far, and the flip's line, stating attempt 4.
// So the flip completes once no definition change arrives for one T0's length, as it does once no
// person's write arrives for one (TestAFlipsFirstTransactionCompletesOnceNoWriteArrivesWhileItRuns).
// Red where T0 checks no refold record: the first T0 commits with the record standing. Not
// parallel: it reads the default logger's records.
func TestAFlipsFirstTransactionCompletesOnceNoDefinitionChangeArrivesWhileItRuns(t *testing.T) {
	const redefined = 3
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	r := newRefresherRig(t)
	r.seedLoggedQuantile(t)
	r.seedFlipHistory(t)
	plain := r.registry
	aggs := []string{AggMax, AggQuantile, AggMax}
	writes := 0
	r.registry = r.tracedStore(t, &eachStatement{marker: flipRowRead, do: func() {
		if writes == redefined {
			return
		}
		registered, err := plain.Register(t.Context(), r.registerLatencyAgg(aggs[writes]))
		if err != nil || !registered.Wrote {
			t.Fatalf("fold review-latency's minutes by %s: %+v (%v)", aggs[writes], registered, err)
		}
		writes++
	}})
	r.release("redefined-flip-build")
	for passes := 1; r.count(t, rebuildsFlipped) == 0; passes++ {
		if passes > 100 {
			t.Fatalf("%d passes of the release left its rebuild unflipped", passes-1)
		}
		r.pass(t)
		if flips := r.seeds.flips; r.count(t, rebuildsFlipped) == 0 && flips.redefined != flips.began {
			t.Fatalf("the pass of first transaction %d left the rebuild unflipped, %d of them rolled back for refold records; want each rolled back for them", flips.began, flips.redefined)
		}
	}
	r.registry = plain
	if flips := r.seeds.flips; writes != redefined || flips.began != redefined+1 || flips.redefined != redefined || flips.cancelled != 0 || flips.held != 0 {
		t.Fatalf("after %d definition changes the loop counted %d first transactions begun, %d rolled back for refold records, %d cancelled and %d held back; want %d, %d, 0 and 0",
			writes, flips.began, flips.redefined, flips.cancelled, flips.held, redefined+1, redefined)
	}
	intOf := func(line map[string]slog.Value, key string) int64 {
		if value, held := line[key]; held && value.Kind() == slog.KindInt64 {
			return value.Int64()
		}
		return -1
	}
	records := recorder.Records()
	begun, rolledBack, flippedLines := logLines(records, flipBegan), logLines(records, flipRolledBackForRecords), logLines(records, flipCommitted)
	if len(begun) != redefined+1 || len(rolledBack) != redefined || len(flippedLines) != 1 {
		t.Fatalf("the log holds %d lines of first transactions begun, %d of rollbacks for refold records and %d of flips; want %d, %d and 1",
			len(begun), len(rolledBack), len(flippedLines), redefined+1, redefined)
	}
	for index, line := range rolledBack {
		if intOf(line, "attempt") != int64(index+1) || intOf(line, "records") != 1 || intOf(line, "attempts_rolled_back_for_records") != int64(index+1) || intOf(line, "transaction_ms") < 0 {
			t.Errorf("rollback %d states attempt %s, records %s, attempts_rolled_back_for_records %s and transaction_ms %s; want %d, 1, %d and the milliseconds it was open",
				index+1, line["attempt"], line["records"], line["attempts_rolled_back_for_records"], line["transaction_ms"], index+1, index+1)
		}
	}
	if flip := flippedLines[0]; intOf(flip, "attempt") != redefined+1 || intOf(flip, "attempts_cancelled") != 0 || intOf(flip, "held") != 0 {
		t.Errorf("the flip's line states attempt %s, attempts_cancelled %s and held %s; want %d, 0 and 0", flip["attempt"], flip["attempts_cancelled"], flip["held"], redefined+1)
	}
	t.Logf("compared %d writes (%d register writes, each during a first transaction of the flip, and the %d first transactions), %d log lines; the flip's line: %v; the rollbacks: %v",
		writes+redefined+1, writes, redefined+1, len(begun)+len(rolledBack)+len(flippedLines), flippedLines[0], rolledBack)
}

// TestARefoldRecordAProcessLeftIsQueuedByTheNextPass (a record left standing by a process that
// ended): over seedPierAndQuay's history, settled, a release's first pass to reach the flip holds
// its first transaction (T0) back for a person's write (holdBeforeFlip), the rebuild building.
// PIER's default then moves to acme/quay, and the page that publishes it commits a refold record of
// each project whose cut it marks (recordMovedRefolds), and its queue of them ends before its
// commit (refoldQueueHook answers an error), as a process that ends between the page's commit and
// that queue leaves them: the page answers the error, and the records stand. The next pass queues
// them at its start: as its check run begins (reverifyRead), before that run's own queue
// (queueRefolds), no refold record stands, and each project a record named has every end day queued,
// from the queue's start of it (refoldStart) through FigureLead days after today. That pass's T0
// then commits, the first T0 begun, none rolled back for refold records, and once the refresher
// settles every stored figure is the fold of the rows that stand. It logs the records and end days
// it compared, and fails where any is none. Red where a pass queues no record at its start: the
// records stand as the check run begins. Not parallel: it sets refoldQueueHook, which every pass's
// queue calls.
func TestARefoldRecordAProcessLeftIsQueuedByTheNextPass(t *testing.T) {
	r := newRefresherRig(t)
	ctx := t.Context()
	seedPierAndQuay(t, r)
	r.settle(t)
	plain := r.registry
	r.release("left-record-build")
	r.holdBeforeFlip(t)

	r.exec(t, "move PIER's default repository", `update projects set default_repo = $1 where key = 'PIER'`, quayRepo)
	ended := errors.New("the process ended before the queue of the refold records committed")
	refoldQueueHook = func(context.Context, pgx.Tx) error { return ended }
	t.Cleanup(func() { refoldQueueHook = nil })
	if _, err := r.horizon.Await(ctx); err != nil {
		t.Fatalf("await the event log's safe horizon: %v", err)
	}
	if _, err := delivery.DrainPending(ctx, r.database.Pool); err != nil {
		t.Fatalf("drain the change log's outbox: %v", err)
	}
	pass := r.registry.newRefresh(r.build, r.now, r.batch)
	if err := pass.load(ctx, r.seeds); err != nil {
		t.Fatalf("load the move's pass: %v", err)
	}
	safe, err := r.horizon.SafeOrAwait(ctx)
	if err != nil {
		t.Fatalf("read the event log's safe horizon: %v", err)
	}
	for {
		more, err := pass.page(ctx, safe, refresherPage)
		if errors.Is(err, ended) {
			break
		}
		if err != nil {
			t.Fatalf("the move's page failed otherwise than at the queue of its refold records: %v", err)
		}
		if !more {
			t.Fatal("no page queued a refold record, and the check needs the move's page to")
		}
	}
	refoldQueueHook = nil
	type record struct {
		project string
		day     time.Time
	}
	rows, err := r.database.Pool.Query(ctx, `select project_key, day from eval_rebuild_reverify where family = 'refold' order by project_key collate "C"`)
	if err != nil {
		t.Fatalf("read the refold records: %v", err)
	}
	left, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record, error) {
		var one record
		return one, row.Scan(&one.project, &one.day)
	})
	if err != nil {
		t.Fatalf("read the refold records: %v", err)
	}
	if len(left) == 0 {
		t.Fatal("the move's page left no refold record standing, and the check needs the ones its ended queue left")
	}

	last := refresherToday.AddDate(0, 0, FigureLead)
	recordsAtCheck, checked := -1, false
	queuedAtCheck, wantQueued := map[string]int{}, map[string]int{}
	r.registry = r.tracedStore(t, &beforeStatement{marker: reverifyRead, do: func() {
		checked = true
		recordsAtCheck = r.count(t, refoldRecordsStanding)
		for _, one := range left {
			queuedAtCheck[one.project] = r.count(t, `select count(*) from eval_rebuild_reverify q join eval_rebuilds b on b.id = q.rebuild_id and b.state = 'building'
				where q.family = $1 and q.project_key = $2 and q.day >= $3 and q.day <= $4`, walkFigures, one.project, refoldFirst, last)
		}
	}})
	var rb int64
	if err := r.database.Pool.QueryRow(ctx, `select id from eval_rebuilds where state = 'building'`).Scan(&rb); err != nil {
		t.Fatalf("read the rebuild that is building: %v", err)
	}
	for _, one := range left {
		start, _, err := plain.refoldStart(ctx, rb, one.project, "")
		if err != nil {
			t.Fatal(err)
		}
		// The queue drops the record of a project with no row and no figure.
		if start != nil {
			wantQueued[one.project] = int(last.Sub(*start)/(24*time.Hour)) + 1
		}
	}
	r.pass(t)
	r.registry = plain
	var failures []string
	if !checked {
		failures = append(failures, "the pass after the move ran no check run")
	}
	if recordsAtCheck != 0 {
		failures = append(failures, fmt.Sprintf("as the pass's check run began, before its own queue, %d refold records stood", recordsAtCheck))
	}
	queued := 0
	for project, want := range wantQueued {
		if queuedAtCheck[project] < want {
			failures = append(failures, fmt.Sprintf("as the pass's check run began, %d end days of %s stood queued, and its record queues %d, its first figures end day through %s",
				queuedAtCheck[project], project, want, last.Format(time.DateOnly)))
		}
		queued += queuedAtCheck[project]
	}
	if flips := r.seeds.flips; r.count(t, rebuildsFlipped) != 1 || flips.began != 1 || flips.redefined != 0 {
		failures = append(failures, fmt.Sprintf("the pass after the move left %d rebuilds flipped, %d first transactions begun and %d rolled back for refold records; want 1, 1 and 0",
			r.count(t, rebuildsFlipped), flips.began, flips.redefined))
	}
	t.Logf("compared %d refold records the ended queue left, of %d projects, and %d end days queued as the next pass's check run began (%v, of %v wanted)",
		len(left), len(wantQueued), queued, queuedAtCheck, wantQueued)
	if len(wantQueued) == 0 || queued == 0 {
		t.Errorf("compared %d projects' records and %d queued end days, and the check needs some of each", len(wantQueued), queued)
	}
	if len(failures) > 0 {
		t.Fatalf("%d checks of the refold records a process left hold another state than the one they should:\n\t%s", len(failures), strings.Join(failures, "\n\t"))
	}
	r.settle(t)
	expectTruth(t, "once the refresher settled", r.storedFigures(t), r.truthFigures(t))
}

// TestAFlipsFirstTransactionThatMeetsARefoldRecordRollsBackAndCommitsOnceItIsQueued (T0 meets a
// standing record): over EVAL's Legion history and its logged review-latency (seedLegionEval,
// seedLoggedQuantile), settled, every stored figure of EVAL is put under another fold key
// (foldOtherwise), so a release's rebuild stages every one, review-latency's by its quantile. As
// the pass that flips reads the cuts its first transaction (T0) marks (stagedMarksRead), after its
// check run queued and folded the queue, a register write folds review-latency's minutes by their
// largest value, which records the project for the rebuild (recordDefinitionRefold). T0 counts the
// record and rolls back (errRefoldsQueued): the rebuild stands building, the record standing, one
// T0 begun and one rolled back for refold records. The next pass queues the record's end days
// (queueRefolds), folds them again and flips: two T0s begun, one rolled back, no record left. From
// that T0's commit the flip's staging of EVAL, laid over the stored figures, is bit for bit the fold
// of the day rows that stand under the definitions that stand, review-latency's by its largest
// value (flipStagingFailures); every first paint of the eval's two cuts (stagingReads), in one
// snapshot as the eval list reads, states the fold of the day rows that stand (DayWindowIn), from
// the stored figures; the same after each batch of the apply; and once every batch has committed
// every stored figure is the fold of the rows that stand. It logs the writes, cuts and answers it
// compared, and fails where any is none. Red where T0 checks no refold record: the first T0 commits
// with the record standing, and its staging keeps review-latency's quantile.
func TestAFlipsFirstTransactionThatMeetsARefoldRecordRollsBackAndCommitsOnceItIsQueued(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	r.seedLegionEval(t)
	r.seedLoggedQuantile(t)
	r.settle(t)
	r.foldOtherwise(t, r.project)
	through := r.figuresFolded(t)[r.project]
	cuts, reads, plain := r.stagingCuts(), stagingReads(through), r.registry
	wrote := false
	r.registry = r.tracedStore(t, &beforeStatement{marker: stagedMarksRead, do: func() {
		registered, err := plain.Register(t.Context(), r.registerLatencyAgg(AggMax))
		if err != nil || !registered.Wrote {
			t.Fatalf("fold review-latency's minutes by their largest value: %+v (%v)", registered, err)
		}
		wrote = true
	}})
	r.release("met-record-build")
	for passes := 0; r.seeds.flips.began == 0; passes++ {
		if passes == 100 {
			t.Fatal("100 passes of the release began no first transaction of its flip")
		}
		r.pass(t)
	}
	r.registry = plain
	var failures []string
	if flips := r.seeds.flips; !wrote || flips.began != 1 || flips.redefined != 1 || r.count(t, rebuildsFlipped) != 0 || r.count(t, refoldRecordsStanding) != 1 {
		failures = append(failures, fmt.Sprintf("the pass whose first transaction met the register write's record left wrote %t, %d first transactions begun, %d rolled back for refold records, %d rebuilds flipped and %d records standing; want true, 1, 1, 0 and 1",
			wrote, flips.began, flips.redefined, r.count(t, rebuildsFlipped), r.count(t, refoldRecordsStanding)))
	}
	for passes := 0; r.count(t, rebuildsFlipped) == 0; passes++ {
		if passes == 10 {
			t.Fatal("10 passes after the first transaction that met the record left the rebuild unflipped")
		}
		r.pass(t)
	}
	rb := r.flippedRebuildID(t)
	if flips := r.seeds.flips; flips.began != 2 || flips.redefined != 1 || r.count(t, refoldRecordsStanding) != 0 {
		failures = append(failures, fmt.Sprintf("the flip began %d first transactions, %d rolled back for refold records, and left %d records standing; want 2, 1 and 0",
			flips.began, flips.redefined, r.count(t, refoldRecordsStanding)))
	}
	wrong, laid := r.flipStagingFailures(t, "once the flip's first transaction committed", rb, r.project, r.storedFigures(t), r.truthFigures(t))
	failures = append(failures, wrong...)
	entries := r.entriesOf(t, cuts)
	what := "once the flip's first transaction committed"
	flipped := snapshotPaints(t, what, plain, cuts, reads, entries)
	failures = append(failures, paintFailures(what, flipped, nil)...)
	compared := len(flipped.stated)
	batches, fellBack := r.applyAllStaged(t, func(what string) {
		got := snapshotPaints(t, what, plain, cuts, reads, entries)
		failures = append(failures, paintFailures(what, got, &flipped)...)
		compared += len(got.stated)
	})
	t.Logf("compared %d writes (the register write, the two first transactions of the flip and the %d batches of its apply, %d of them folded from the rows), %d cuts of the write, %d staged figures laid over the stored ones, and %d answers of first paints",
		3+batches, batches, fellBack, len(cuts), laid, compared)
	if laid == 0 || compared == 0 {
		t.Errorf("compared %d staged figures and %d answers, and the check needs some of each", laid, compared)
	}
	if len(failures) > 0 {
		t.Fatalf("%d checks of the first transaction that met a refold record hold another state than the one they should:\n\t%s", len(failures),
			strings.Join(failures[:min(len(failures), 24)], "\n\t"))
	}
	expectTruth(t, "once every batch committed", r.storedFigures(t), r.truthFigures(t))
}
