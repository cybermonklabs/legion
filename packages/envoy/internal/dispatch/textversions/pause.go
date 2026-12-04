package textversions

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

// DefaultPauseBackends is the transaction count at which the keyword fill pauses: the smallest
// count that at most 1 % of the one-second readings of the load-test calibration reached, so the
// fill steps aside only in seconds busier than 99 in 100 of `main`'s load. The calibration
// replayed production's write mix on `main` at 9b729523 (rate 0.05, seed 1, GOMAXPROCS 2), steps
// cal-1 to cal-3, 7,020 readings: p50 0, p95 1, p99 1, max 3; 1 or more in 5.84 % of the seconds
// and 2 or more in 0.56 %. Its archives and calibration.json are in the build bucket under
// out/INFRA-7301/infra7301-cal-260de79b/3b1b88fb-b540-426b-8c84-47b67af30219/.
const DefaultPauseBackends = 2

const (
	pauseAskEvery = time.Second

	pausedMessage    = "dispatch: the keyword fill paused: database load reached the bound"
	continuesMessage = "dispatch: the keyword fill continues: database load fell below the bound"
	signalError      = "dispatch: the keyword fill could not read database load"
)

// LoadSignal reads the number of other client backends in a transaction on the same database.
type LoadSignal interface {
	Read(ctx context.Context) (int, error)
}

// pauser checks database load before each batch and each second while paused. Only the fill's
// goroutine uses it. A batch already in flight is not interrupted.
type pauser struct {
	signal LoadSignal
	bound  int
	clock  clock.Clock
	logger *slog.Logger

	nextRead time.Time
	backends int
}

// waitUntilBelowBound returns once the signal is below the bound or ctx ends.
func (p *pauser) waitUntilBelowBound(ctx context.Context) error {
	var pausedAt time.Time
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		now := p.clock.Now()
		if !now.Before(p.nextRead) {
			backends, err := p.signal.Read(ctx)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			p.nextRead = now.Add(pauseAskEvery)
			if err != nil {
				backends = p.bound
				p.nextRead = p.clock.Now().Add(pauseAskEvery)
				p.logger.LogAttrs(ctx, slog.LevelWarn, signalError, slog.Any("error", err))
			}
			p.backends = backends
		}
		if p.backends < p.bound {
			if !pausedAt.IsZero() {
				p.logger.LogAttrs(ctx, slog.LevelInfo, continuesMessage,
					slog.Int("backends", p.backends), slog.Int("bound", p.bound),
					slog.Int64("paused_ms", p.clock.Now().Sub(pausedAt).Milliseconds()))
			}
			return nil
		}
		if pausedAt.IsZero() {
			pausedAt = p.clock.Now()
			p.logger.LogAttrs(ctx, slog.LevelInfo, pausedMessage,
				slog.Int("backends", p.backends), slog.Int("bound", p.bound))
		}
		if err := p.clock.Sleep(ctx, p.nextRead.Sub(p.clock.Now())); err != nil {
			return err
		}
	}
}
