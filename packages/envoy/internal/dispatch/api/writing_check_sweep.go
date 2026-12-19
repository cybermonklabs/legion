package api

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const writingCheckEventSweepInterval = 24 * time.Hour

// RunWritingCheckEventSweep takes no lease: its deletes are idempotent, so two processes that
// sweep at once delete each expired row once between them.
func RunWritingCheckEventSweep(ctx context.Context, database *store.Store, clk clock.Clock) {
	ticks := clock.NewTicker(clk, writingCheckEventSweepInterval, true)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C():
			ticks.Took()
			if _, err := database.SweepWritingCheckEvents(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("dispatch: writing check event sweep failed", "error", err)
			}
			ticks.Next()
		}
	}
}
