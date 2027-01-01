package embedqueue

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/serverlog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// ReportLease is the lease under which one worker of the fleet writes each round of the coverage
// report (RunReport).
const ReportLease = "search-coverage-report"

// ReportInterval is the time between two rounds of the coverage report.
const ReportInterval = 15 * time.Minute

const reportTimeout = 30 * time.Second

const (
	reportKindLine   = "dispatch embedqueue: search coverage of a kind"
	reportDoneLine   = "dispatch embedqueue: search coverage reported"
	reportFailedLine = "dispatch embedqueue: search coverage not reported"
)

const (
	causeNoConnection = "no connection to the database"
	causeNoAnswer     = "no answer in time"
	causeRefused      = "the database refused the read"
	causeOther        = "other"
)

var (
	errNeverRecounted = errors.New("no recount of the counts has ended yet")
	errKindWithoutAge = errors.New("a kind lacks items, and the report holds no age for them")
)

// CoverageWindow says when an item has waited too long for its vector: after one and a half times the
// time in which every item could be embedded again at RateItemsPerMinute, and never before
// FloorSeconds.
type CoverageWindow struct {
	RateItemsPerMinute int64
	FloorSeconds       int64
}

// DefaultCoverageWindow is the window of a server whose settings name none.
var DefaultCoverageWindow = CoverageWindow{RateItemsPerMinute: 1782, FloorSeconds: 12 * 60 * 60}

func (w CoverageWindow) seconds(items int64) int64 {
	const marginNumerator, marginDenominator = 3, 2
	perMinute := w.RateItemsPerMinute * marginDenominator
	return max(w.FloorSeconds, (items*60*marginNumerator+perMinute-1)/perMinute)
}

// ReportDeps are what the coverage report runs with. Identity is the configured embedder's, empty
// when there is none. Log takes the lines of a round in one Write, so a log that can lose a write
// loses all of them or none, and the last line never vouches for a line that is gone. It takes the
// lines of the leased loop too. A nil Clock is the real one.
type ReportDeps struct {
	Store    *store.Store
	Leases   duty.Leases
	Identity string
	Window   CoverageWindow
	Interval time.Duration
	Clock    clock.Clock
	Log      io.Writer
}

// RunReport writes the coverage report (Coverage) to the log at the start and then every
// deps.Interval, one worker for each round, until ctx ends: one line for each kind, then one that
// says that the round is whole. Its lines are written for an operator's alert rules, so a change
// of their words or fields needs the rules changed first. A round that could not read the report,
// or that runs before the counts are filled, writes one error and no counts. Once the search upkeep
// answers, its activation has filled them. Until then a recount (RunCounts) must have ended, which
// the round reads in the snapshot that its counts come from (readCoverage). The report counts the
// items of every project for readers who may not see each project, so no line names an item or a
// project or says how many projects there are. For the same reason the error gives its cause from a
// closed list and the SQLSTATE, and never the text of the database's error, which can quote a value.
func RunReport(ctx context.Context, deps ReportDeps) {
	deps.Clock = cmp.Or(deps.Clock, clock.Real())
	duty.RunLeasedOn(ctx, deps.Clock, slog.New(serverlog.NewHandler(deps.Log)), deps.Leases, ReportLease, deps.Interval, duty.TickAtStart, deps.round)
}

func (d ReportDeps) round(ctx context.Context) {
	bounded, cancel := d.Clock.WithTimeout(ctx, reportTimeout)
	defer cancel()
	report, err := d.read(bounded)
	if ctx.Err() == nil {
		d.write(ctx, report, err)
	}
}

func (d ReportDeps) read(ctx context.Context) (model.SearchCoverage, error) {
	return readCoverage(ctx, d.Store, d.Identity, checkRecounted)
}

func checkRecounted(ctx context.Context, tx pgx.Tx) error {
	var recounted bool
	if err := tx.QueryRow(ctx, `select exists (select from search_coverage_counts where kind = $1)`, recountedKind).Scan(&recounted); err != nil {
		return coverageFailed(ctx, fmt.Errorf("read whether a recount has ended: %w", err))
	}
	if !recounted {
		return errNeverRecounted
	}
	return nil
}

func (d ReportDeps) write(ctx context.Context, report model.SearchCoverage, err error) {
	var lines bytes.Buffer
	log := slog.New(serverlog.NewHandler(&lines))
	window := d.Window.seconds(report.Total.Items)
	if err == nil {
		err = logKinds(ctx, log, report, window)
	}
	if err != nil {
		logFailure(ctx, log, err)
	} else {
		log.Info(reportDoneLine, "items", report.Total.Items, "current", report.Total.Current,
			"lacking", report.Total.Lacking, "failed", report.Total.Failed, "window_seconds", window)
	}
	_, _ = d.Log.Write(lines.Bytes())
}

func logKinds(ctx context.Context, log *slog.Logger, report model.SearchCoverage, window int64) error {
	kinds := countsByKind(&report.Kinds)
	var withoutAge error
	for _, kind := range coverageKinds {
		counts := kinds[kind]
		var oldest slog.Attr
		over := false
		if age := counts.OldestLackingSeconds; age != nil {
			oldest = slog.Int64("oldest_lacking_seconds", *age)
			over = *age > window
		} else if counts.Lacking > 0 {
			withoutAge = errKindWithoutAge
		}
		level := slog.LevelInfo
		if over || counts.Failed > 0 {
			level = slog.LevelError
		}
		log.LogAttrs(ctx, level, reportKindLine,
			slog.String("kind", kind), slog.Int64("items", counts.Items), slog.Int64("current", counts.Current),
			slog.Int64("lacking", counts.Lacking), slog.Int64("failed", counts.Failed), oldest,
			slog.Int64("window_seconds", window), slog.Bool("over_window", over))
	}
	return withoutAge
}

func logFailure(ctx context.Context, log *slog.Logger, err error) {
	cause := failureCause(err)
	attrs := []slog.Attr{slog.String("cause", cause)}
	if database := store.ReadSQLState(err).PgError(); database != nil {
		attrs = append(attrs, slog.String("sqlstate", database.Code))
	}
	if cause == causeOther {
		attrs = append(attrs, slog.Any("types", errorTypes(err)))
	}
	log.LogAttrs(ctx, slog.LevelError, reportFailedLine, attrs...)
}

func failureCause(err error) string {
	for _, known := range []error{ErrCoverageTimedOut, ErrCoverageFoldBehind, ErrCoverageNotFilled, errNeverRecounted, errKindWithoutAge} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	if _, unconnected := errors.AsType[*pgconn.ConnectError](err); unconnected {
		return causeNoConnection
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return causeNoAnswer
	}
	if store.ReadSQLState(err).PgError() != nil {
		return causeRefused
	}
	return causeOther
}

func errorTypes(err error) []string {
	types := []string{fmt.Sprintf("%T", err)}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, wrapped := range joined.Unwrap() {
			types = append(types, errorTypes(wrapped)...)
		}
	} else if wrapped := errors.Unwrap(err); wrapped != nil {
		types = append(types, errorTypes(wrapped)...)
	}
	return types
}
