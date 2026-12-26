package sessionanswers

import (
	"context"
	"log/slog"
	"time"
)

// PauseAskEvery is the interval between checks of slow answers reads.
const PauseAskEvery = time.Second

// PauseLines identifies the beginning and end of a wait.
type PauseLines struct {
	Paused, Continues string
}

// Pause waits until latency reports no running or recent slow answers read, or ctx ends.
// now and wait must use the same clock as latency. Dispatch's fills use the shared database
// load signal in internal/dispatch/textversions instead.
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
