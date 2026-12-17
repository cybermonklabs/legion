package sessionanswers

import (
	"context"
	"log/slog"
	"time"
)

// PauseAskEvery is how often a paused fill asks again whether the answers reads are slow.
const PauseAskEvery = time.Second

// PauseLines are the two lines a fill's pause logs, in the fill's own words: Paused as the pause
// begins, Continues as it ends. Each names the threshold it holds to by its attributes, slow_read
// (SlowRead) and slow_within (SlowWithin), so its text stays the same when they change, and
// Continues says how long the fill paused (paused_ms).
type PauseLines struct {
	Paused, Continues string
}

// Pause is the pause a fill asks before each batch, on the statistic of the answers reads this
// process serves (Latency), which the answers routes of both versions record and the fills share.
// The keyword fill (textversions), the BM25 counts fill (api.RunBM25CountsFill) and the search
// items refresh (api.RunSearchItemsRefresh) pause on it, each logging its own lines to its own
// logger.
//
// The pause asks whether a read that took longer than SlowRead ended within the last SlowWithin,
// or one has run longer than that and not ended (Latency.Slow). While neither holds it returns at
// once. Otherwise it logs lines.Paused, and the fill writes nothing while the pause asks again each
// PauseAskEvery; it logs lines.Continues and returns once neither has held for the last
// SlowWithin. ctx ending ends the pause with its error. It is asked between batches alone, so a
// batch that runs as a read turns slow is not interrupted: it commits, and the pause holds the
// next.
//
// now and wait are the fill's clock: the moment the pause asks Slow at, and its wait between asks,
// which returns ctx's error once ctx ends first (clock.Clock's Now and Sleep). Latency.Slow
// compares that now with the times latency records on its own clock, so the two must be one clock.
// In a serving process both are the wall clock (cmd/dispatch builds NewLatency(time.Now) and runs
// each fill on clock.Real); a test that gives a fill a fake clock and records reads on latency gives
// latency that clock too.
func Pause(latency *Latency, now func() time.Time, wait func(ctx context.Context, d time.Duration) error,
	logger *slog.Logger, lines PauseLines) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		paused := now()
		if !latency.Slow(paused) {
			return nil
		}
		logger.Info(lines.Paused, "slow_read", SlowRead, "slow_within", SlowWithin)
		for {
			if err := wait(ctx, PauseAskEvery); err != nil {
				return err
			}
			if at := now(); !latency.Slow(at) {
				logger.Info(lines.Continues, "paused_ms", at.Sub(paused).Milliseconds(),
					"slow_read", SlowRead, "slow_within", SlowWithin)
				return nil
			}
		}
	}
}
