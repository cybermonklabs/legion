package delivery

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

// CIHourCounts is the count of each outcome of a CI loop since the last line of its hour, the loop
// that logs that line (Run), and the line of the part of the hour a stop leaves (LogTheRest): the
// CI revisions reader (ci_revisions_hour) and the results reads' comparison (ci_parity_hour) each
// hold one.
type CIHourCounts struct {
	// line is the message of the hour's line, and names the attribute of each outcome's count on it,
	// in the order of the outcomes.
	line   string
	names  []string
	counts []atomic.Int64
	// from is where the hour stood when Run's ctx ended: the end of Run's last line, or its start;
	// on and logger are the clock and the logger Run ran on. Run sets the three as it returns, and
	// LogTheRest and IntervalStart read them.
	from   time.Time
	on     clock.Clock
	logger func() *slog.Logger
}

func NewCIHourCounts(line string, names []string) *CIHourCounts {
	return &CIHourCounts{line: line, names: names, counts: make([]atomic.Int64, len(names))}
}

// Add adds count to the count of outcome, the index of its name. A nil h counts nothing, as a nil
// metrics.Counter does: the counts of a holder whose hour's line never runs.
func (h *CIHourCounts) Add(outcome int, count int64) {
	if h == nil {
		return
	}
	h.counts[outcome].Add(count)
}

// Run logs one line at the end of each hour on c, from the moment it started, with that hour's
// count of each outcome, every outcome named, zeros included, at INFO, to the logger logger
// answers at that line. The hours tick on a clock.Ticker, so the next hour's end is armed once the
// line of the hour before it is logged. When ctx ends it logs nothing more and returns, leaving the
// part of the hour since its last line to LogTheRest: a producer of its counts (Add) can still be
// adding when its owner's ctx ends.
func (h *CIHourCounts) Run(ctx context.Context, c clock.Clock, logger func() *slog.Logger) {
	ticks := clock.NewTicker(c, time.Hour, false)
	defer ticks.Stop()
	from := c.Now()
	for {
		select {
		case <-ctx.Done():
			h.from, h.on, h.logger = from, c, logger
			return
		case to := <-ticks.C():
			ticks.Took()
			h.log(logger, from, to, true)
			from = to
			ticks.Next()
		}
	}
}

// LogTheRest logs the part of the hour since Run's last line, or its start, to now on Run's clock,
// where that part counted any outcome, to Run's logger. The owner calls it once Run has returned
// and the producers of its counts (Add) are done, so the line holds every count a stop leaves. A
// later call logs from the end of the one before.
func (h *CIHourCounts) LogTheRest() {
	to := h.on.Now()
	h.log(h.logger, h.from, to, false)
	h.from = to
}

// IntervalStart is the start of the remainder after Run returns, without reading or taking
// away any counts. The owner may use it to identify a remainder whose producers never drained.
func (h *CIHourCounts) IntervalStart() time.Time {
	return h.from
}

// log logs the line of the counts from from to to, and takes them away, so the next line counts
// from zero. It logs nothing where every count is zero, unless always.
func (h *CIHourCounts) log(logger func() *slog.Logger, from, to time.Time, always bool) {
	attrs := make([]slog.Attr, 0, 2+len(h.counts))
	attrs = append(attrs, slog.Time("from", from), slog.Time("to", to))
	counted := false
	for outcome := range h.counts {
		count := h.counts[outcome].Swap(0)
		counted = counted || count != 0
		attrs = append(attrs, slog.Int64(h.names[outcome], count))
	}
	if counted || always {
		logger().LogAttrs(context.Background(), slog.LevelInfo, h.line, attrs...)
	}
}
