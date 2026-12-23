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

// BacklinkReportTick is how often each process reports its definition's queue (RunBacklinkReport).
const BacklinkReportTick = 2 * time.Minute

const backlinkReportTries = 5

const backlinkReportsKept = `interval '2 hours'`

//go:embed backlink_queue_age.sql
var backlinkQueueAgeSQL string

const (
	backlinkOldestUntakenSQL = `
		select least((select m.at from public.issue_backlink_marks m order by m.at limit 1), q.oldest_at),
			(select pg_catalog.count(*) from public.issue_backlink_marks) + q.marks
		from public.issue_backlink_queue_oldest($1) q`
	backlinkOldestIssueMarkSQL = `
		select i.oldest_at, i.marks from public.issue_backlink_issue_marks_oldest($1) i`
)

const (
	backlinkReportBegun    backlinkPoint = "report-begun"
	backlinkReportSnapshot backlinkPoint = "report-snapshot"
)

// BacklinkReporter reports the queue of the definition one process holds (RunBacklinkReport).
type BacklinkReporter struct {
	identity *BacklinkIdentity
	log      *slog.Logger
	oldest   atomic.Int64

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

func (r *BacklinkReporter) reach(ctx context.Context, point backlinkPoint, tx pgx.Tx) error {
	if r.at == nil {
		return nil
	}
	return r.at(ctx, point, tx)
}

// RunBacklinkReport logs once that the reporter started, with the process it writes into its rows
// (docs.Service.ProcessID) and the definition the process holds then, so each row can be named to
// the process that wrote it; then it reports at each signal of tick (a BacklinkReportTick ticker in
// a process) until ctx ends. A report whose refresh of seen_at finds no row of the definition wakes
// the process's identity loop (RunBacklinkIdentity), which registers the definition again.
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

type backlinkQueue struct {
	at                       time.Time
	workerAge, queryAge      int64
	issueMarks, marksUntaken int64
}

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
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&queue.at); err != nil {
		return queue, fmt.Errorf("read the time of the backlink count queue's report: %w", err)
	}
	if err := r.reach(ctx, backlinkReportSnapshot, tx); err != nil {
		return queue, err
	}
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
	if err := tx.QueryRow(ctx, backlinkQueueAgeSQL, definition, queue.at).Scan(&queue.queryAge); err != nil {
		return queue, fmt.Errorf("read the backlink count queue of definition %s by its fixed query: %w", definition, err)
	}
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
	sighted, err := tx.Exec(ctx, `update public.issue_backlink_count_definitions set seen_at = pg_catalog.now() where id = $1`, definition)
	if err != nil {
		return fmt.Errorf("record the sight of backlink count definition %s: %w", definition, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("refresh backlink count definition %s: %w", definition, err)
	}
	if sighted.RowsAffected() == 0 {
		r.identity.catalogMoved.signal()
	}
	return nil
}

func backlinkReportRetried(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "40001" || pgErr.Code == "40P01")
}
