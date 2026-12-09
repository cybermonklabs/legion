package refs

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The checks of the report hold R6's "the worker reports the age of its oldest unacknowledged
// mark as a metric and in its log once a minute" and decision 11: each report's row holds the age
// the worker's own computation made and the age the fixed query of the queue read, in one snapshot
// and at one time, and the two agree within a millisecond; the line is the form the queue-age alert
// reads, with the age of the row's own computation; and a live process's report keeps its
// definition from being retired whatever its worker does. The reporter runs on the check's own
// ticker (RunBacklinkReport), so a minute is a tick the check sends, and every wait for an age is
// a wait on the database's clock.

// backlinkQueueLineForm is the queue line as the alert reads it, word for word, as slog's text
// handler writes it.
var backlinkQueueLineForm = regexp.MustCompile(`^time=\S+ level=INFO msg="dispatch: backlink count queue" definition=([0-9a-f]{64}) oldest_mark_age_ms=([0-9]+) issue_marks=([0-9]+) marks_untaken=([0-9]+)$`)

// backlinkReporterStartedForm is the line a reporter logs once as it starts.
var backlinkReporterStartedForm = regexp.MustCompile(`^time=\S+ level=INFO msg="dispatch: backlink count reporter started" process=(\S+) definition=([0-9a-f]{64})$`)

// backlinkGaugeSample is the gauge's sample as /metrics writes it.
var backlinkGaugeSample = regexp.MustCompile(`(?m)^envoy_dispatch_backlink_mark_oldest_seconds ([0-9]+)$`)

// backlinkQueueLine is what one queue line says.
type backlinkQueueLine struct {
	definition               string
	age, issueMarks, untaken int64
}

// parseBacklinkQueueLine holds line to the form the alert reads, and answers what it says.
func parseBacklinkQueueLine(t *testing.T, line string) backlinkQueueLine {
	t.Helper()
	match := backlinkQueueLineForm.FindStringSubmatch(line)
	if match == nil {
		t.Fatalf("the queue line %q is not the form the alert reads, %s", line, backlinkQueueLineForm)
	}
	number := func(text string) int64 {
		n, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			t.Fatalf("the queue line %q holds %q: %v", line, text, err)
		}
		return n
	}
	return backlinkQueueLine{definition: match[1], age: number(match[2]), issueMarks: number(match[3]), untaken: number(match[4])}
}

// backlinkReportRow is one row of backlink_count_reports.
type backlinkReportRow struct {
	reportedAt                                    time.Time
	workerAge, queryAge, issueMarks, marksUntaken int64
}

// backlinkReportRows is every report row of definition by process, read through q, oldest first.
func backlinkReportRows(t *testing.T, q store.Queryer, definition, process string) []backlinkReportRow {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select reported_at, worker_age_ms, query_age_ms, issue_marks, marks_untaken from backlink_count_reports
		where definition_id = $1 and process = $2 order by reported_at
	`, definition, process)
	if err != nil {
		t.Fatalf("read the report rows of %s by %s: %v", definition, process, err)
	}
	var report []backlinkReportRow
	var row backlinkReportRow
	if _, err := pgx.ForEachRow(rows, []any{&row.reportedAt, &row.workerAge, &row.queryAge, &row.issueMarks, &row.marksUntaken}, func() error {
		report = append(report, row)
		return nil
	}); err != nil {
		t.Fatalf("read the report rows of %s by %s: %v", definition, process, err)
	}
	return report
}

// backlinkReporting is the reporter of one process as a check drives it: RunBacklinkReport on the
// check's own ticker, the lines it writes through slog's text handler, and the registry its gauge
// is on.
type backlinkReporting struct {
	database *store.Store
	process  string
	ticks    chan time.Time
	logs     *logtest.Buffer
	registry *metrics.Registry
}

// startBacklinkReporting starts the reporter of process over database until the check ends, each
// point of its tries told to at where at is not nil.
func startBacklinkReporting(t *testing.T, database *store.Store, process *backlinkProcess, at func(ctx context.Context, point backlinkPoint, tx pgx.Tx) error) *backlinkReporting {
	t.Helper()
	reporting := &backlinkReporting{database: database, process: process.identity.process, ticks: make(chan time.Time),
		logs: &logtest.Buffer{}, registry: metrics.New()}
	reporter := NewBacklinkReporter(process.identity, reporting.registry, slog.New(slog.NewTextHandler(reporting.logs, nil)))
	reporter.at = at
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		RunBacklinkReport(ctx, reporter, reporting.ticks)
	}()
	t.Cleanup(func() {
		cancel()
		<-stopped
	})
	return reporting
}

// tick is a minute of the check's clock: the reporter takes it once it has done with the minute
// before.
func (r *backlinkReporting) tick(t *testing.T) {
	t.Helper()
	testwait.Returns(t, "the reporter to take the check's tick", func() { r.ticks <- time.Now() })
}

// rowCount is how many report rows of definition the reporter's process has recorded.
func (r *backlinkReporting) rowCount(t *testing.T, definition string) int {
	t.Helper()
	return len(backlinkReportRows(t, r.database.Pool, definition, r.process))
}

// reported waits for the reporter's next queue line and answers the one row of definition its
// report added to the before its process had, both held to each other: the row's two ages equal
// within 1 ms, and the line's age and counts the row's own computation's.
func (r *backlinkReporting) reported(t *testing.T, definition string, before int) backlinkReportRow {
	t.Helper()
	line := parseBacklinkQueueLine(t, testwait.Next(t, "the reporter's queue line", r.logs.Stream(), func(line string) bool {
		return strings.Contains(line, `msg="dispatch: backlink count queue"`)
	}))
	rows := backlinkReportRows(t, r.database.Pool, definition, r.process)
	if len(rows) != before+1 {
		t.Fatalf("the report of %s by %s left %d rows, want the %d before it and its own", definition, r.process, len(rows), before)
	}
	row := rows[len(rows)-1]
	if line.definition != definition {
		t.Errorf("the queue line names the definition %s, want %s", line.definition, definition)
	}
	if difference := row.workerAge - row.queryAge; difference < -1 || difference > 1 {
		t.Errorf("the report at %s recorded the worker's age %d ms and the fixed query's %d ms, want them equal within 1",
			row.reportedAt, row.workerAge, row.queryAge)
	}
	if line.age != row.workerAge || line.issueMarks != row.issueMarks || line.untaken != row.marksUntaken {
		t.Errorf("the queue line says the age %d ms, %d issue marks and %d raw marks untaken, want its row's own %d ms, %d and %d",
			line.age, line.issueMarks, line.untaken, row.workerAge, row.issueMarks, row.marksUntaken)
	}
	return row
}

// report is one minute of the reporter's, the row its report adds of definition and the line it
// writes held to each other (reported).
func (r *backlinkReporting) report(t *testing.T, definition string) backlinkReportRow {
	t.Helper()
	before := r.rowCount(t, definition)
	r.tick(t)
	return r.reported(t, definition, before)
}

// gauge is the value the reporter's gauge reads now.
func (r *backlinkReporting) gauge(t *testing.T) int64 {
	t.Helper()
	text := string(r.registry.Text("envoy_dispatch_backlink_mark_oldest_seconds"))
	match := backlinkGaugeSample.FindStringSubmatch(text)
	if match == nil {
		t.Fatalf("the registry holds no sample of envoy_dispatch_backlink_mark_oldest_seconds: %q", text)
	}
	value, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

// requireNothingWaits fails t unless row reports no mark: both ages 0 and both counts 0.
func requireNothingWaits(t *testing.T, row backlinkReportRow, when string) {
	t.Helper()
	if row.workerAge != 0 || row.queryAge != 0 || row.issueMarks != 0 || row.marksUntaken != 0 {
		t.Errorf("%s the report holds the ages %d and %d ms, %d issue marks and %d raw marks untaken, want nothing waiting",
			when, row.workerAge, row.queryAge, row.issueMarks, row.marksUntaken)
	}
}

// requireReportedAge fails t unless row's age is that of a mark whose at is at, at the row's T,
// within 1 ms.
func requireReportedAge(t *testing.T, row backlinkReportRow, at time.Time, when string) {
	t.Helper()
	if want := row.reportedAt.Sub(at).Milliseconds(); row.workerAge < want-1 || row.workerAge > want+1 {
		t.Errorf("%s the report at %s holds the age %d ms, want %d, its time less the oldest mark's at %s",
			when, row.reportedAt, row.workerAge, want, at)
	}
}

// requireReportCounts fails t unless row counts issueMarks issue marks and untaken raw marks.
func requireReportCounts(t *testing.T, row backlinkReportRow, issueMarks, untaken int64, when string) {
	t.Helper()
	if row.issueMarks != issueMarks || row.marksUntaken != untaken {
		t.Errorf("%s the report counts %d issue marks and %d raw marks untaken, want %d and %d", when, row.issueMarks, row.marksUntaken, issueMarks, untaken)
	}
}

// backlinkMarkAt is the at of raw mark id, read through q.
func backlinkMarkAt(t *testing.T, q store.Queryer, id int64) time.Time {
	t.Helper()
	var at time.Time
	if err := q.QueryRow(context.Background(), `select at from backlink_marks where id = $1`, id).Scan(&at); err != nil {
		t.Fatalf("read the at of raw mark %d: %v", id, err)
	}
	return at
}

// markBacklinkIssue commits one raw mark naming issue alone, as the repairs write one.
func markBacklinkIssue(t *testing.T, database *store.Store, issue string) time.Time {
	t.Helper()
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		execFixture(t, tx, "mark "+issue, `select backlink_mark_issues(array[$1], 'check')`, issue)
	})
	return backlinkMarkAt(t, database.Pool, lastMark(t, database.Pool))
}

// awaitMarkAge waits until the database's clock reads more than d past at, a mark's at.
func awaitMarkAge(t *testing.T, database *store.Store, at time.Time, d time.Duration) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the mark written at %s to have waited %s", at, d), func() (time.Duration, bool) {
		var now time.Time
		if err := database.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&now); err != nil {
			t.Fatalf("read the database's clock: %v", err)
		}
		return now.Sub(at), now.Sub(at) > d
	})
}

// standAt stands a reporter's try at hold until the check releases it, or until the reporter's
// ctx ends, as when the check ends with the try standing there.
func standAt(ctx context.Context, hold *backlinkHold) error {
	hold.once.Do(func() { close(hold.standing) })
	select {
	case <-hold.freed:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// reportedBacklinkSeed is a database of its own with the correctness seed and a process of this
// build that has filled its definition and settled, with the process's reporter running on the
// check's ticker, its tries told to at.
func reportedBacklinkSeed(t *testing.T, at func(ctx context.Context, point backlinkPoint, tx pgx.Tx) error) (*store.Store, markSeed, string, *BacklinkWorker, *backlinkReporting) {
	t.Helper()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	process := newBacklinkProcess(t, database, "backlink-reporter", thisBacklinkBuild())
	worker := process.fill(t, database)
	return database, seed, process.current(t).ID, worker, startBacklinkReporting(t, database, process, at)
}

// TestQueueAge holds each report's row and line to the queue as the snapshot it read holds it:
//
//   - while-counter-paused: a count of ACME-4 stands before its commit, its acknowledgment of the
//     issue mark made and not committed, and the reported age of that mark, read from its at,
//     passes 6 s, and so does the gauge; once the count commits nothing waits;
//   - survives-expansion-and-skipped-claim: a node mark that reaches ACME-2 and ACME-4 keeps its
//     age from the raw mark to the issue marks the take makes of it, and in ACME-2's issue mark
//     after a pass that skipped ACME-2's claim, another transaction's;
//   - empty-is-zero: with nothing waiting both ages and both counts are 0, the line says so, and
//     so does the gauge;
//   - separated-by-definition: two definitions over one database each report only their own
//     marks;
//   - report-row-ages-agree: the age is that of the older of the oldest issue mark and the oldest
//     raw mark untaken, whichever of the two is older;
//   - late-commit-between-reports: a write whose transaction a second connection holds 10 s
//     commits between two reports; the report before the commit counts its mark in neither age,
//     the one after it in both, each at least 10,000 ms;
//   - rows-kept-two-hours: a report deletes its definition's rows older than two hours, every
//     process's, and keeps a younger one and another definition's;
//   - mark-committed-before-the-first-statement: a mark that commits while a report stands between
//     its BEGIN and its first statement is in the report's snapshot, with both ages 0 or more.
//
// In each, every row's two ages are equal within 1 ms and the line's age is the row's own
// computation's (backlinkReporting.reported).
func TestQueueAge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("while-counter-paused", func(t *testing.T) {
		t.Parallel()
		database, _, definition, worker, reporting := reportedBacklinkSeed(t, nil)
		hold := newBacklinkHold()
		worker.at = func(_ context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
			if point == backlinkCountAfterStoreAndDelete && issue == "ACME-4" {
				hold.stand()
			}
			return nil
		}
		at := markBacklinkIssue(t, database, "ACME-4")
		passed := make(chan error, 1)
		finished := make(chan struct{})
		t.Cleanup(func() {
			hold.release()
			testwait.Receive(t, "the paused counter's pass to finish during cleanup", finished)
		})
		go func() {
			defer close(finished)
			_, err := worker.Pass(ctx)
			passed <- err
		}()
		testwait.Receive(t, "the count of ACME-4 to stand before its commit", hold.standing)
		row := reporting.report(t, definition)
		requireReportCounts(t, row, 1, 0, "with the count of ACME-4 paused before its commit,")
		requireReportedAge(t, row, at, "with the count of ACME-4 paused before its commit,")
		awaitMarkAge(t, database, at, 6100*time.Millisecond)
		row = reporting.report(t, definition)
		if row.workerAge <= 6000 {
			t.Errorf("with the count paused for more than 6 s the report holds the age %d ms, want past 6000", row.workerAge)
		}
		requireReportedAge(t, row, at, "with the count paused for more than 6 s,")
		if gauge := reporting.gauge(t); gauge != row.workerAge/1000 || gauge < 6 {
			t.Errorf("with the count paused for more than 6 s the gauge reads %d s, want the report's %d ms in whole seconds", gauge, row.workerAge)
		}
		hold.release()
		if err := testwait.Receive(t, "the pass to commit its count of ACME-4", passed); err != nil {
			t.Fatalf("the pass whose count of ACME-4 stood: %v", err)
		}
		worker.at = nil
		settleBacklinks(t, database, worker)
		requireNothingWaits(t, reporting.report(t, definition), "once the count committed,")
		if gauge := reporting.gauge(t); gauge != 0 {
			t.Errorf("once the count committed the gauge reads %d s, want 0", gauge)
		}
	})
	t.Run("survives-expansion-and-skipped-claim", func(t *testing.T) {
		t.Parallel()
		database, seed, definition, worker, reporting := reportedBacklinkSeed(t, nil)
		commitBacklinkWrite(t, database, func(tx pgx.Tx) {
			execFixture(t, tx, "cite ACME-4 from the spec's block too", `
				insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
				values ($1::uuid, 'b1', $2, 'issue', 'ACME-4', 'mentions', 1)
			`, seed.specID, seed.specBlock)
		})
		settleBacklinks(t, database, worker)
		mark := lastMark(t, database.Pool)
		commitBacklinkWrite(t, database, func(tx pgx.Tx) {
			execFixture(t, tx, "reserve the spec's block for carol", `
				update graph_nodes set visibility = 'author', made_by = $2 where kind = 'block' and id = $1
			`, seed.specBlock, backlinkCarolMadeBy)
		})
		marks := markIDsAbove(t, database.Pool, mark)
		if len(marks) != 1 {
			t.Fatalf("the reservation left the raw marks %v, want its one node mark", marks)
		}
		at := backlinkMarkAt(t, database.Pool, marks[0])
		row := reporting.report(t, definition)
		requireReportCounts(t, row, 0, 1, "before the take,")
		requireReportedAge(t, row, at, "before the take,")
		takeBacklinks(t, worker)
		row = reporting.report(t, definition)
		requireReportCounts(t, row, 2, 0, "once the take turned the node mark into ACME-2's and ACME-4's issue marks,")
		requireReportedAge(t, row, at, "once the take turned the node mark into issue marks,")
		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the claim's holder: %v", err)
		}
		defer holder.Rollback(ctx)
		if tag, err := holder.Exec(ctx, `select 1 from backlink_count_claims where issue_key = 'ACME-2' for update`); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("hold ACME-2's claim: %v (%d rows)", err, tag.RowsAffected())
		}
		pass, err := worker.Pass(ctx)
		if err != nil {
			t.Fatalf("the pass with ACME-2's claim held: %v", err)
		}
		if pass.Counted != 1 || pass.Skipped != 1 {
			t.Fatalf("the pass with ACME-2's claim held counted %d and skipped %d, want ACME-4 counted and ACME-2 skipped", pass.Counted, pass.Skipped)
		}
		row = reporting.report(t, definition)
		requireReportCounts(t, row, 1, 0, "once a pass skipped ACME-2's held claim,")
		requireReportedAge(t, row, at, "once a pass skipped ACME-2's held claim,")
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("let ACME-2's claim go: %v", err)
		}
		settleBacklinks(t, database, worker)
		requireNothingWaits(t, reporting.report(t, definition), "once the worker counted ACME-2,")
	})
	t.Run("empty-is-zero", func(t *testing.T) {
		t.Parallel()
		_, _, definition, _, reporting := reportedBacklinkSeed(t, nil)
		requireNothingWaits(t, reporting.report(t, definition), "with the worker settled")
		if gauge := reporting.gauge(t); gauge != 0 {
			t.Errorf("with the worker settled the gauge reads %d s, want 0", gauge)
		}
	})
	t.Run("separated-by-definition", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		newBacklinkSeed(t, database)
		a := newBacklinkProcess(t, database, "backlink-reporter-a", backlinkTestBuild("definition-a"))
		b := newBacklinkProcess(t, database, "backlink-reporter-b", backlinkTestBuild("definition-b"))
		aWorker, bWorker := a.fill(t, database), b.fill(t, database)
		settleBacklinks(t, database, aWorker, bWorker)
		aReporting, bReporting := startBacklinkReporting(t, database, a, nil), startBacklinkReporting(t, database, b, nil)
		at := markBacklinkIssue(t, database, "ACME-4")
		settleBacklinks(t, database, aWorker)
		requireNothingWaits(t, aReporting.report(t, aWorker.Definition), "with A settled and B owing the raw mark,")
		row := bReporting.report(t, bWorker.Definition)
		requireReportCounts(t, row, 0, 1, "with B owing the raw mark A took,")
		requireReportedAge(t, row, at, "with B owing the raw mark A took,")
		takeBacklinks(t, bWorker)
		requireNothingWaits(t, aReporting.report(t, aWorker.Definition), "with A settled and B owing its issue mark,")
		row = bReporting.report(t, bWorker.Definition)
		requireReportCounts(t, row, 1, 0, "with B owing its issue mark,")
		requireReportedAge(t, row, at, "with B owing its issue mark,")
		for _, wrong := range []struct{ definition, process string }{{aWorker.Definition, bReporting.process}, {bWorker.Definition, aReporting.process}} {
			if rows := backlinkReportRows(t, database.Pool, wrong.definition, wrong.process); len(rows) != 0 {
				t.Errorf("%s recorded %d report rows of %s, a definition it does not hold", wrong.process, len(rows), wrong.definition)
			}
		}
	})
	t.Run("report-row-ages-agree", func(t *testing.T) {
		t.Parallel()
		database, _, definition, worker, reporting := reportedBacklinkSeed(t, nil)
		// The oldest issue mark is older than the oldest raw mark untaken.
		issueMarkAt := markBacklinkIssue(t, database, "ACME-4")
		takeBacklinks(t, worker)
		markBacklinkIssue(t, database, "ACME-5")
		row := reporting.report(t, definition)
		requireReportCounts(t, row, 1, 1, "with ACME-4's issue mark and ACME-5's raw mark,")
		requireReportedAge(t, row, issueMarkAt, "with ACME-4's issue mark older than ACME-5's raw mark,")
		settleBacklinks(t, database, worker)

		// The oldest raw mark untaken is older than the oldest issue mark: its write began before a
		// later write and committed after the later one's mark was taken.
		early, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the early write: %v", err)
		}
		defer early.Rollback(ctx)
		execFixture(t, early, "mark ACME-4 in the early write", `select backlink_mark_issues(array['ACME-4'], 'check')`)
		earlyAt := backlinkMarkAt(t, early, lastMark(t, early))
		laterAt := markBacklinkIssue(t, database, "ACME-5")
		takeBacklinks(t, worker)
		if err := early.Commit(ctx); err != nil {
			t.Fatalf("commit the early write: %v", err)
		}
		if !earlyAt.Before(laterAt) {
			t.Fatalf("the early write's mark at %s is not before the later write's at %s", earlyAt, laterAt)
		}
		row = reporting.report(t, definition)
		requireReportCounts(t, row, 1, 1, "with ACME-5's issue mark and the early write's raw mark,")
		requireReportedAge(t, row, earlyAt, "with the early write's raw mark older than ACME-5's issue mark,")
	})
	t.Run("late-commit-between-reports", func(t *testing.T) {
		t.Parallel()
		database, seed, definition, _, reporting := reportedBacklinkSeed(t, nil)
		write, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the held write: %v", err)
		}
		defer write.Rollback(ctx)
		execFixture(t, write, "cite ACME-4 in the held write", `
			insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-4', 'mentions')
		`, seed.comment)
		at := backlinkMarkAt(t, write, lastMark(t, write))
		awaitMarkAge(t, database, at, 10*time.Second)
		requireNothingWaits(t, reporting.report(t, definition), "with the write held 10 s and not committed,")
		if err := write.Commit(ctx); err != nil {
			t.Fatalf("commit the held write: %v", err)
		}
		row := reporting.report(t, definition)
		if row.workerAge < 10000 || row.queryAge < 10000 {
			t.Errorf("once the write held 10 s committed the report holds the ages %d and %d ms, want each at least 10000", row.workerAge, row.queryAge)
		}
		requireReportCounts(t, row, 0, 1, "once the held write committed,")
		requireReportedAge(t, row, at, "once the held write committed,")
	})
	t.Run("rows-kept-two-hours", func(t *testing.T) {
		t.Parallel()
		database, _, definition, _, reporting := reportedBacklinkSeed(t, nil)
		other := registerBacklinkTestDefinition(t, database, backlinkTestBuild("definition-other"))
		const elsewhere = "backlink-elsewhere"
		var older, younger time.Time
		if err := database.Pool.QueryRow(ctx, `select now() - interval '2 hours 1 minute', now() - interval '1 hour 59 minutes'`).Scan(&older, &younger); err != nil {
			t.Fatalf("read the rows' times: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into backlink_count_reports (definition_id, process, reported_at, worker_age_ms, query_age_ms, issue_marks, marks_untaken)
			values ($1, $3, $4, 0, 0, 0, 0), ($1, $3, $5, 0, 0, 0, 0), ($2, $3, $4, 0, 0, 0, 0)
		`, definition, other.ID, elsewhere, older, younger); err != nil {
			t.Fatalf("record the old report rows: %v", err)
		}
		requireNothingWaits(t, reporting.report(t, definition), "with the worker settled")
		if rows := backlinkReportRows(t, database.Pool, definition, elsewhere); len(rows) != 1 || !rows[0].reportedAt.Equal(younger) {
			t.Errorf("after the report the definition keeps the rows %+v of another process, want the one at %s, 1 h 59 min old, alone", rows, younger)
		}
		if rows := backlinkReportRows(t, database.Pool, other.ID, elsewhere); len(rows) != 1 {
			t.Errorf("the report of one definition left another definition %d rows, want its one", len(rows))
		}
	})
	t.Run("mark-committed-before-the-first-statement", func(t *testing.T) {
		t.Parallel()
		hold := newBacklinkHold()
		var held atomic.Bool
		database, _, definition, _, reporting := reportedBacklinkSeed(t, func(ctx context.Context, point backlinkPoint, _ pgx.Tx) error {
			if point == backlinkReportBegun && held.CompareAndSwap(false, true) {
				return standAt(ctx, hold)
			}
			return nil
		})
		before := reporting.rowCount(t, definition)
		reporting.tick(t)
		testwait.Receive(t, "the report to stand between its BEGIN and its first statement", hold.standing)
		at := markBacklinkIssue(t, database, "ACME-4")
		hold.release()
		row := reporting.reported(t, definition, before)
		requireReportCounts(t, row, 0, 1, "with a mark committed after the report's BEGIN and before its first statement,")
		if row.workerAge < 0 || row.queryAge < 0 {
			t.Errorf("the report of a mark committed before its first statement holds the ages %d and %d ms, want each 0 or more", row.workerAge, row.queryAge)
		}
		requireReportedAge(t, row, at, "with a mark committed before the report's first statement,")
	})
}

// TestTheQueueLineIsTheFormTheAlertReads holds the line the queue-age alert reads to its form,
// word for word: two reporters of one definition over one database, each writing through slog's
// text handler and taking no lease, each log once that it started, naming the process of its rows
// and the definition, and then one queue line a minute in the form the alert reads: 0 for the age
// and both counts while nothing waits, and an age of at least 2000 ms while a mark has waited 2 s.
func TestTheQueueLineIsTheFormTheAlertReads(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	newBacklinkSeed(t, database)
	first := newBacklinkProcess(t, database, "backlink-reporter-a", thisBacklinkBuild())
	first.fill(t, database)
	second := newBacklinkProcess(t, database, "backlink-reporter-b", thisBacklinkBuild())
	definition := first.current(t).ID
	if other := second.current(t).ID; other != definition {
		t.Fatalf("two processes of one build over one database hold the definitions %s and %s", definition, other)
	}
	reportings := []*backlinkReporting{startBacklinkReporting(t, database, first, nil), startBacklinkReporting(t, database, second, nil)}
	for _, reporting := range reportings {
		line := testwait.Next(t, "the reporter's start line", reporting.logs.Stream(), func(line string) bool {
			return strings.Contains(line, `msg="dispatch: backlink count reporter started"`)
		})
		match := backlinkReporterStartedForm.FindStringSubmatch(line)
		switch {
		case match == nil:
			t.Errorf("the reporter's start line %q is not the form %s", line, backlinkReporterStartedForm)
		case match[1] != reporting.process || match[2] != definition:
			t.Errorf("the reporter's start line names the process %s and the definition %s, want its rows' process %s and %s", match[1], match[2], reporting.process, definition)
		}
	}
	const quietMinutes = 2
	for range quietMinutes {
		for _, reporting := range reportings {
			requireNothingWaits(t, reporting.report(t, definition), "with nothing owed")
		}
	}
	at := markBacklinkIssue(t, database, "ACME-4")
	awaitMarkAge(t, database, at, 2*time.Second)
	for _, reporting := range reportings {
		row := reporting.report(t, definition)
		if row.workerAge < 2000 {
			t.Errorf("with a mark owed for 2 s %s reports the age %d ms, want at least 2000", reporting.process, row.workerAge)
		}
		requireReportCounts(t, row, 0, 1, "with a mark owed for 2 s,")
	}
	for _, reporting := range reportings {
		lines := strings.Split(strings.TrimSuffix(reporting.logs.Lines(`msg="dispatch: backlink count queue"`), "\n"), "\n")
		if len(lines) != quietMinutes+1 {
			t.Errorf("%s wrote %d queue lines in %d minutes, want one a minute", reporting.process, len(lines), quietMinutes+1)
		}
		for _, line := range lines {
			parseBacklinkQueueLine(t, line)
		}
		if rows := backlinkReportRows(t, database.Pool, definition, reporting.process); len(rows) != quietMinutes+1 {
			t.Errorf("%s recorded %d report rows in %d minutes, want one a minute", reporting.process, len(rows), quietMinutes+1)
		}
	}
}

// TestTwoReportersInOneMinuteBothRecord holds two reporters of one definition over one database
// to a row and a line each in one minute, each try held after its REPEATABLE READ transaction took
// its snapshot until both stand there, and both released together:
//
//   - snapshots-overlap: the two snapshots overlap and neither report fails the other;
//   - seen-at-between: a third connection moves the definition's seen_at between the two
//     snapshots;
//   - forced-serialization-failure: the first try of A's report fails with 40001, a fault of the
//     check, after a mark committed while both stood; A tries again at once, and its row is of its
//     new snapshot, which holds the mark, while B's snapshot does not. Then every try of a report
//     of A's fails: it logs the error of each of its five tries and writes no row and no line, and
//     the next minute's report writes its row and its line again.
//
// In each the minute has both rows and both lines, each row's two ages equal within 1 ms.
func TestTwoReportersInOneMinuteBothRecord(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"snapshots-overlap", "seen-at-between", "forced-serialization-failure"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			newBacklinkSeed(t, database)
			first := newBacklinkProcess(t, database, "backlink-reporter-a", thisBacklinkBuild())
			first.fill(t, database)
			second := newBacklinkProcess(t, database, "backlink-reporter-b", thisBacklinkBuild())
			definition := first.current(t).ID
			holdA, holdB := newBacklinkHold(), newBacklinkHold()
			// failing is how many of A's next tries the check's fault fails, and tries how many of
			// A's tries took their snapshot.
			var failing, tries atomic.Int32
			if name == "forced-serialization-failure" {
				failing.Store(1)
			}
			a := startBacklinkReporting(t, database, first, func(ctx context.Context, point backlinkPoint, _ pgx.Tx) error {
				if point != backlinkReportSnapshot {
					return nil
				}
				if err := standAt(ctx, holdA); err != nil {
					return err
				}
				tries.Add(1)
				if failing.Add(-1) >= 0 {
					return &pgconn.PgError{Code: "40001", Message: "the check's serialization failure"}
				}
				return nil
			})
			b := startBacklinkReporting(t, database, second, func(ctx context.Context, point backlinkPoint, _ pgx.Tx) error {
				if point == backlinkReportSnapshot {
					return standAt(ctx, holdB)
				}
				return nil
			})
			beforeA, beforeB := a.rowCount(t, definition), b.rowCount(t, definition)
			a.tick(t)
			testwait.Receive(t, "A's report to stand after its snapshot", holdA.standing)
			if name == "seen-at-between" {
				if tag, err := database.Pool.Exec(ctx, `update backlink_count_definitions set seen_at = now() where id = $1`, definition); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("move the definition's seen_at between the snapshots: %v (%d rows)", err, tag.RowsAffected())
				}
			}
			b.tick(t)
			testwait.Receive(t, "B's report to stand after its snapshot", holdB.standing)
			var at time.Time
			if name == "forced-serialization-failure" {
				at = markBacklinkIssue(t, database, "ACME-4")
			}
			holdA.release()
			holdB.release()
			rowA, rowB := a.reported(t, definition, beforeA), b.reported(t, definition, beforeB)
			if name != "forced-serialization-failure" {
				requireNothingWaits(t, rowA, "with nothing owed, A's")
				requireNothingWaits(t, rowB, "with nothing owed, B's")
				return
			}
			if n := tries.Load(); n != 2 {
				t.Errorf("A's report took %d snapshots, want its failed try's and its next", n)
			}
			if logged := strings.Count(a.logs.Lines(`msg="dispatch: record the backlink count queue"`), "SQLSTATE 40001"); logged != 1 {
				t.Errorf("A logged %d serialization failures, want its first try's one:\n%s", logged, a.logs.String())
			}
			requireReportCounts(t, rowA, 0, 1, "after A's failed try, A's new snapshot, which holds the mark committed while both stood,")
			requireReportedAge(t, rowA, at, "after A's failed try,")
			requireNothingWaits(t, rowB, "B's snapshot, taken before the mark committed,")

			before := a.rowCount(t, definition)
			failing.Store(backlinkReportTries)
			a.tick(t)
			for try := 1; try <= backlinkReportTries; try++ {
				testwait.Next(t, fmt.Sprintf("A's error of try %d", try), a.logs.Stream(), func(line string) bool {
					return strings.Contains(line, `msg="dispatch: record the backlink count queue"`) && strings.Contains(line, fmt.Sprintf(" try=%d ", try))
				})
			}
			a.tick(t)
			a.reported(t, definition, before)
			if lines := strings.Count(a.logs.Lines(`msg="dispatch: backlink count queue"`), "\n"); lines != 2 {
				t.Errorf("A wrote %d queue lines in its three minutes, want the first's and the third's, none for the minute whose five tries failed", lines)
			}
		})
	}
}

// TestQuietDefinitionStillServes holds decision 12's "a live process refreshes seen_at whatever its
// worker does, so a quiet or stopped worker never retires its definition and its stored counts are
// answered": two definitions whose last sight was more than seven days ago, their workers quiet
// since their fills, one of them held by a process whose reporter reports a minute; at another
// definition's next distribution the reported definition keeps its row and its stored counts,
// which the stored read answers, while the definition no process reported is retired.
func TestQuietDefinitionStillServes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	quiet := newBacklinkProcess(t, database, "backlink-quiet", thisBacklinkBuild())
	quiet.fill(t, database)
	definition := quiet.current(t).ID
	unreported := newBacklinkProcess(t, database, "backlink-unreported", backlinkTestBuild("definition-unreported"))
	unreported.fill(t, database)
	unreportedDefinition := unreported.current(t).ID
	distributing := filledBacklinkWorker(t, database, "definition-distributing")
	if tag, err := database.Pool.Exec(ctx, `
		update backlink_count_definitions set seen_at = now() - interval '8 days' where id = any($1::text[])
	`, []string{definition, unreportedDefinition}); err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("date the quiet definitions' last sight: %v (%d rows)", err, tag.RowsAffected())
	}
	reporting := startBacklinkReporting(t, database, quiet, nil)
	requireNothingWaits(t, reporting.report(t, definition), "with the quiet worker settled")
	var seenNow bool
	if err := database.Pool.QueryRow(ctx, `
		select seen_at > now() - interval '1 minute' from backlink_count_definitions where id = $1
	`, definition).Scan(&seenNow); err != nil {
		t.Fatalf("read the quiet definition's last sight: %v", err)
	}
	if !seenNow {
		t.Error("after its process's report the quiet definition's seen_at is more than a minute old, want the report's moment")
	}
	citeFromTheComment(t, database, seed, "ACME-5")
	settleBacklinks(t, database, distributing)
	if rows := definitionRows(t, database.Pool, unreportedDefinition); rows["backlink_count_definitions"] != 0 {
		t.Errorf("the definition no process reported for eight days was not retired at the next distribution: %v", rows)
	}
	if rows := definitionRows(t, database.Pool, definition); rows["backlink_count_definitions"] != 1 || rows["issue_backlink_counts"] == 0 {
		t.Errorf("the quiet definition its process reported keeps the rows %v, want its row and its stored counts", rows)
	}
	requireStoredRead(t, database, "ACME-2", definition, true, "with the quiet definition's worker stopped and its process reporting,")
}
