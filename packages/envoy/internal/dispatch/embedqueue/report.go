package embedqueue

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

var errKindWithoutAge = errors.New("a kind lacks items, and the report holds no age for them")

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
// when there is none. A nil Clock is the real one, and a nil Logger the default one.
type ReportDeps struct {
	Store    *store.Store
	Leases   duty.Leases
	Identity string
	Window   CoverageWindow
	Interval time.Duration
	Clock    clock.Clock
	Logger   *slog.Logger
}

// RunReport writes the coverage report (Coverage) to the log at the start and then every
// deps.Interval, one worker for each round, until ctx ends. A deployment's alert rules read these
// lines: one for each kind, then one that says that the round is whole. A round that could not read
// the report writes one error and no counts. The report counts the items of every project for
// readers who may not see each project, so no line names an item or a project or says how many
// projects there are.
func RunReport(ctx context.Context, deps ReportDeps) {
	deps.Clock, deps.Logger = cmp.Or(deps.Clock, clock.Real()), cmp.Or(deps.Logger, slog.Default())
	duty.RunLeasedOn(ctx, deps.Clock, deps.Logger, deps.Leases, ReportLease, deps.Interval, duty.TickAtStart, deps.round)
}

func (d ReportDeps) round(ctx context.Context) {
	bounded, cancel := d.Clock.WithTimeout(ctx, reportTimeout)
	defer cancel()
	report, err := Coverage(bounded, d.Store, d.Identity)
	switch {
	case ctx.Err() != nil:
	case err != nil:
		d.Logger.Error(reportFailedLine, "error", err)
	default:
		d.write(ctx, report)
	}
}

func (d ReportDeps) write(ctx context.Context, report model.SearchCoverage) {
	window := d.Window.seconds(report.Total.Items)
	kinds := countsByKind(&report.Kinds)
	withoutAge := false
	for _, kind := range coverageKinds {
		counts := kinds[kind]
		var oldest slog.Attr
		over := false
		if age := counts.OldestLackingSeconds; age != nil {
			oldest = slog.Int64("oldest_lacking_seconds", *age)
			over = *age > window
		} else if counts.Lacking > 0 {
			withoutAge = true
		}
		level := slog.LevelInfo
		if over || counts.Failed > 0 {
			level = slog.LevelError
		}
		d.Logger.LogAttrs(ctx, level, reportKindLine,
			slog.String("kind", kind), slog.Int64("items", counts.Items), slog.Int64("current", counts.Current),
			slog.Int64("lacking", counts.Lacking), slog.Int64("failed", counts.Failed), oldest,
			slog.Int64("window_seconds", window), slog.Bool("over_window", over))
	}
	if withoutAge {
		d.Logger.Error(reportFailedLine, "error", errKindWithoutAge)
		return
	}
	d.Logger.Info(reportDoneLine, "items", report.Total.Items, "current", report.Total.Current,
		"lacking", report.Total.Lacking, "failed", report.Total.Failed, "window_seconds", window)
}

func countsByKind(kinds *model.SearchCoverageKinds) map[string]*model.SearchCoverageCounts {
	return map[string]*model.SearchCoverageCounts{
		issueKind:        &kinds.Issue,
		"document_block": &kinds.DocumentBlock,
		"comment_block":  &kinds.CommentBlock,
		"message_block":  &kinds.MessageBlock,
		"ask_part":       &kinds.AskPart,
	}
}
