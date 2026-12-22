package refs

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/metrics"
)

// The report of the count kept in the background. Once a minute each process reports how long
// the oldest mark of its definition that no count has acknowledged has waited: as a row of
// issue_backlink_count_reports, as the gauge envoy_dispatch_backlink_mark_oldest_seconds and as a
// line the queue-age alert reads; and it refreshes its definition's seen_at, so a definition a live
// process holds is never retired (retireBacklinkDefinitions), whatever its worker does. It counts
// nothing and takes no lease: each process reports its own queue, so two processes write two rows
// and two lines a minute. Each report is two transactions:
//
//   - a REPEATABLE READ transaction that writes only its own new row. Its first statement,
//     `select clock_timestamp()`, takes the transaction's snapshot and reads the time T after it,
//     so every mark the snapshot holds committed before T and has an at before T, and no age is
//     negative; now(), the transaction's start, comes before the snapshot and is not used. In that
//     snapshot and at that T the age is read twice: (a) by the worker's own computation, in Go,
//     from two statements of its own (backlinkOldestUntakenSQL, backlinkOldestIssueMarkSQL), and
//     (b) by the fixed query of the queue (backlink_queue_age.sql), which shares no code with (a);
//     then (c) both ages and the counts of (a) are inserted as one row and committed. A row whose
//     two ages differ by more than a millisecond shows that one of them is wrong. A serialization
//     failure or a deadlock is tried again at once in a new transaction, with a new snapshot and a
//     new T, up to backlinkReportTries tries.
//   - a READ COMMITTED transaction, which another process's report cannot make fail, that (d)
//     deletes the definition's report rows older than backlinkReportsKept and (e) moves its seen_at
//     to now. It runs whether or not a try of the first committed, since the process is live
//     either way.
//
// Then, where a try committed, it sets the gauge and writes the line with the age of (a). A queue-
// age alert outside this repository reads the line through a log-based metric: the value is
// `oldest_mark_age_ms=([0-9]+)` and the series `definition=([0-9a-f]{64})`. So the line is written
// at INFO, by slog's text handler on stderr (cmd/dispatch/startup_http.go, prepareServer), in
// exactly this form, and no word of it changes without that alert:
//
//	msg="dispatch: backlink count queue" definition=<id> oldest_mark_age_ms=<n> issue_marks=<n> marks_untaken=<n>
//
// The id is the definition's 64 lower-case hex digits, the age a whole number of milliseconds
// (Duration.Milliseconds), 0 when no mark waits, and the two counts whole numbers. A report whose
// tries all fail writes no row and no line, and logs the error of each.

// BacklinkReportTick is how often each process reports its definition's queue (RunBacklinkReport).
const BacklinkReportTick = 2 * time.Minute

// backlinkReportTries is how many REPEATABLE READ transactions one report tries, each after a
// serialization failure or a deadlock of the one before, within its minute.
const backlinkReportTries = 5

// backlinkReportsKept is how long a definition's report rows are kept: each report deletes the
// older ones of its definition, every process's.
const backlinkReportsKept = `interval '2 hours'`

// backlinkQueueAgeSQL is the report's (b), the fixed query of the queue: the age in whole
// milliseconds at $2, the report's T, of the oldest mark definition $1 has not acknowledged, 0 for
// none.
//
//go:embed backlink_queue_age.sql
var backlinkQueueAgeSQL string

// backlinkOldestUntakenSQL and backlinkOldestIssueMarkSQL are the two statements of the report's
// (a): the oldest at, read with no lock, of the raw marks definition $1 has not taken, those of the
// shared inbox that no distribution has moved yet and those pending in its own queue, and of its
// issue marks, null where there is none, each with how many there are. Neither reads another
// definition's rows: each reads the definition's own through a function of migration
// 20261221090000 that sets enable_seqscan = off for its call alone (issue_backlink_queue_oldest,
// issue_backlink_issue_marks_oldest), which the fixed query does not call.
const (
	backlinkOldestUntakenSQL = `
		select least((select m.at from public.issue_backlink_marks m order by m.at limit 1), q.oldest_at),
			(select pg_catalog.count(*) from public.issue_backlink_marks) + q.marks
		from public.issue_backlink_queue_oldest($1) q`
	backlinkOldestIssueMarkSQL = `
		select i.oldest_at, i.marks from public.issue_backlink_issue_marks_oldest($1) i`
)

const (
	// backlinkReportBegun is a report try's, after its BEGIN and before its first statement, which
	// takes its snapshot.
	backlinkReportBegun backlinkPoint = "report-begun"
	// backlinkReportSnapshot is a report try's, once its first statement has taken its snapshot and
	// read its T.
	backlinkReportSnapshot backlinkPoint = "report-snapshot"
)

// BacklinkReporter reports the queue of the definition one process holds (RunBacklinkReport).
type BacklinkReporter struct {
	identity *BacklinkIdentity
	log      *slog.Logger
	// oldest is the age of (a), in milliseconds, of the last report a try of which committed: what
	// the gauge reads.
	oldest atomic.Int64

	// at, set only by a test, is told of each point a try reaches, with its transaction; an error it
	// answers ends the try there as a failed statement would, its transaction rolled back.
	at func(ctx context.Context, point backlinkPoint, tx pgx.Tx) error
}

// NewBacklinkReporter is the reporter of identity's process, which writes its lines to logger, or
// to the default logger for nil, and adds to registry the gauge
// envoy_dispatch_backlink_mark_oldest_seconds, with no label: the age of (a) at the last report
// that recorded its row, in whole seconds. A nil registry gets none.
func NewBacklinkReporter(identity *BacklinkIdentity, registry *metrics.Registry, logger *slog.Logger) *BacklinkReporter {
	reporter := &BacklinkReporter{identity: identity, log: logger}
	if registry != nil {
		registry.NewGaugeFunc("envoy_dispatch_backlink_mark_oldest_seconds",
			"How long the oldest mark of this process's backlink count definition had waited for its count at the last report, in whole seconds",
			func() int64 { return reporter.oldest.Load() / 1000 })
	}
	return reporter
}

func (r *BacklinkReporter) logger() *slog.Logger {
	if r.log != nil {
		return r.log
	}
	return slog.Default()
}

// reach tells the test's hook, if one is set, that the try stands at point.
func (r *BacklinkReporter) reach(ctx context.Context, point backlinkPoint, tx pgx.Tx) error {
	if r.at == nil {
		return nil
	}
	return r.at(ctx, point, tx)
}

// RunBacklinkReport logs once that the reporter started, with the process it writes into its rows
// (docs.Service.ProcessID) and the definition the process holds then, so each row can be named to
// the process that wrote it; then it reports at each signal of tick (a BacklinkReportTick ticker in
// a process) until ctx ends.
func RunBacklinkReport(ctx context.Context, reporter *BacklinkReporter, tick <-chan time.Time) {
	definition, _ := reporter.identity.Current()
	reporter.logger().Info("dispatch: backlink count reporter started", "process", reporter.identity.process, "definition", definition.ID)
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
		}
		reporter.report(ctx)
	}
}

// backlinkQueue is what one try of the report read and recorded: its T, the age of (a) and the
// age of (b) in whole milliseconds, and the counts of (a).
type backlinkQueue struct {
	at                       time.Time
	workerAge, queryAge      int64
	issueMarks, marksUntaken int64
}

// report is one report of the definition the process holds, and nothing while it holds none.
func (r *BacklinkReporter) report(ctx context.Context) {
	definition, ok := r.identity.Current()
	if !ok {
		return
	}
	queue, recorded := r.record(ctx, definition.ID)
	if ctx.Err() != nil {
		return
	}
	if err := r.refresh(ctx, definition.ID); err != nil && ctx.Err() == nil {
		r.logger().Error("dispatch: refresh the backlink count definition's last sight", "process", r.identity.process,
			"definition", definition.ID, "error", err)
	}
	if !recorded {
		return
	}
	r.oldest.Store(queue.workerAge)
	r.logger().Info("dispatch: backlink count queue", "definition", definition.ID,
		"oldest_mark_age_ms", queue.workerAge, "issue_marks", queue.issueMarks, "marks_untaken", queue.marksUntaken)
}

// record runs the report's REPEATABLE READ transaction, (a) to (c), and again at once after a
// serialization failure or a deadlock, up to backlinkReportTries tries. It logs the error of each
// try that fails, and answers false where none committed.
func (r *BacklinkReporter) record(ctx context.Context, definition string) (backlinkQueue, bool) {
	for try := 1; ; try++ {
		queue, err := r.recordOnce(ctx, definition)
		if err == nil {
			return queue, true
		}
		if ctx.Err() != nil {
			return backlinkQueue{}, false
		}
		r.logger().Error("dispatch: record the backlink count queue", "process", r.identity.process, "definition", definition,
			"try", try, "error", err)
		if try == backlinkReportTries || !backlinkReportRetried(err) {
			return backlinkQueue{}, false
		}
	}
}

// recordOnce is one try of the report's REPEATABLE READ transaction, from its snapshot to its
// commit.
func (r *BacklinkReporter) recordOnce(ctx context.Context, definition string) (backlinkQueue, error) {
	var queue backlinkQueue
	tx, err := r.identity.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return queue, fmt.Errorf("report the backlink count queue: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := r.reach(ctx, backlinkReportBegun, tx); err != nil {
		return queue, err
	}
	// The snapshot, and T after it.
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&queue.at); err != nil {
		return queue, fmt.Errorf("read the time of the backlink count queue's report: %w", err)
	}
	if err := r.reach(ctx, backlinkReportSnapshot, tx); err != nil {
		return queue, err
	}
	// (a) The worker's own computation: T less the older of the two oldest marks.
	var untaken, issueMark *time.Time
	if err := tx.QueryRow(ctx, backlinkOldestUntakenSQL, definition).Scan(&untaken, &queue.marksUntaken); err != nil {
		return queue, fmt.Errorf("read the oldest backlink mark definition %s has not taken: %w", definition, err)
	}
	if err := tx.QueryRow(ctx, backlinkOldestIssueMarkSQL, definition).Scan(&issueMark, &queue.issueMarks); err != nil {
		return queue, fmt.Errorf("read the oldest issue mark of backlink count definition %s: %w", definition, err)
	}
	oldest := untaken
	if issueMark != nil && (oldest == nil || issueMark.Before(*oldest)) {
		oldest = issueMark
	}
	if oldest != nil {
		queue.workerAge = queue.at.Sub(*oldest).Milliseconds()
	}
	// (b) The fixed query, in the same snapshot and at the same T.
	if err := tx.QueryRow(ctx, backlinkQueueAgeSQL, definition, queue.at).Scan(&queue.queryAge); err != nil {
		return queue, fmt.Errorf("read the backlink count queue of definition %s by its fixed query: %w", definition, err)
	}
	// (c) The row.
	if _, err := tx.Exec(ctx, `
		insert into public.issue_backlink_count_reports (definition_id, process, reported_at, worker_age_ms, query_age_ms, issue_marks, marks_untaken)
		values ($1, $2, $3, $4, $5, $6, $7)
	`, definition, r.identity.process, queue.at, queue.workerAge, queue.queryAge, queue.issueMarks, queue.marksUntaken); err != nil {
		return queue, fmt.Errorf("record the backlink count queue of definition %s: %w", definition, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return queue, fmt.Errorf("record the backlink count queue of definition %s: %w", definition, err)
	}
	return queue, nil
}

// refresh is the report's READ COMMITTED transaction: (d) the definition's report rows older than
// backlinkReportsKept deleted, every process's, and (e) its seen_at moved to now, which keeps the
// definition this live process holds from being retired.
func (r *BacklinkReporter) refresh(ctx context.Context, definition string) error {
	tx, err := r.identity.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("refresh backlink count definition %s: %w", definition, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `
		delete from public.issue_backlink_count_reports where definition_id = $1 and reported_at < pg_catalog.now() - `+backlinkReportsKept+`
	`, definition); err != nil {
		return fmt.Errorf("delete the old report rows of backlink count definition %s: %w", definition, err)
	}
	if _, err := tx.Exec(ctx, `update public.issue_backlink_count_definitions set seen_at = pg_catalog.now() where id = $1`, definition); err != nil {
		return fmt.Errorf("record the sight of backlink count definition %s: %w", definition, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("refresh backlink count definition %s: %w", definition, err)
	}
	return nil
}

// backlinkReportRetried says err is a refusal the report tries again at once in a new
// transaction: a serialization failure (40001) or a deadlock (40P01).
func backlinkReportRetried(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "40001" || pgErr.Code == "40P01")
}
