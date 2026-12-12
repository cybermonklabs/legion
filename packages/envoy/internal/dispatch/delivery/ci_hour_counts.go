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
// hold one. Its hours run on the clock and log to the logger its owner gives NewCIHourCounts.
type CIHourCounts struct {
	// line is the message of the hour's line, and names the attribute of each outcome's count on it,
	// in the order of the outcomes.
	line   string
	names  []string
	counts []atomic.Int64
	// on is the clock the hours run on, and logger answers the logger of each line.
	on     clock.Clock
	logger func() *slog.Logger
	// from is where the part of the hour LogTheRest logs starts: the counts' making, until Run sets
	// it, as it returns, to the end of its last line or to its start. LogTheRest moves it to the
	// end of its own line, and IntervalStart reads it.
	from time.Time
}

// NewCIHourCounts makes the counts of the outcomes named in names, in their order, for the hour's
// line whose message is line. Their hours run on c, and each line goes to the logger logger answers
// as the line is logged.
func NewCIHourCounts(line string, names []string, c clock.Clock, logger func() *slog.Logger) *CIHourCounts {
	return &CIHourCounts{line: line, names: names, counts: make([]atomic.Int64, len(names)), on: c, logger: logger, from: c.Now()}
}

// Add adds count to the count of outcome, the index of its name. A nil h counts nothing, as a nil
// metrics.Counter does: the counts of a holder whose hour's line never runs.
func (h *CIHourCounts) Add(outcome int, count int64) {
	if h == nil {
		return
	}
	h.counts[outcome].Add(count)
}

// Run logs one line at the end of each hour on the counts' clock, from the moment it started, with
// that hour's count of each outcome, every outcome named, zeros included, at INFO, to the logger
// the counts' logger answers at that line. The hours tick on a clock.Ticker, so the next hour's end
// is armed once the line of the hour before it is logged. When ctx ends it logs nothing more and
// returns, leaving the part of the hour since its last line to LogTheRest: a producer of its counts
// (Add) can still be adding when its owner's ctx ends.
func (h *CIHourCounts) Run(ctx context.Context) {
	ticks := clock.NewTicker(h.on, time.Hour, false)
	defer ticks.Stop()
	from := h.on.Now()
	for {
		select {
		case <-ctx.Done():
			h.from = from
			return
		case to := <-ticks.C():
			ticks.Took()
			h.log(from, to, true)
			from = to
			ticks.Next()
		}
	}
}

// LogTheRest logs the part of the hour since Run's last line, or its start, to now on the counts'
// clock, where that part counted any outcome, to the counts' logger. The owner calls it once Run
// has returned and the producers of its counts (Add) are done, so the line holds every count a stop
// leaves. A later call logs from the end of the one before.
func (h *CIHourCounts) LogTheRest() {
	to := h.on.Now()
	h.log(h.from, to, false)
	h.from = to
}

// IntervalStart is the start of the remainder after Run returns, without reading or taking
// away any counts. The owner may use it to identify a remainder whose producers never drained.
func (h *CIHourCounts) IntervalStart() time.Time {
	return h.from
}

// log logs the line of the counts from from to to, and takes them away, so the next line counts
// from zero. It logs nothing where every count is zero, unless always.
func (h *CIHourCounts) log(from, to time.Time, always bool) {
	attrs := make([]slog.Attr, 0, 2+len(h.counts))
	attrs = append(attrs, slog.Time("from", from), slog.Time("to", to))
	counted := false
	for outcome := range h.counts {
		count := h.counts[outcome].Swap(0)
		counted = counted || count != 0
		attrs = append(attrs, slog.Int64(h.names[outcome], count))
	}
	if counted || always {
		h.logger().LogAttrs(context.Background(), slog.LevelInfo, h.line, attrs...)
	}
}
