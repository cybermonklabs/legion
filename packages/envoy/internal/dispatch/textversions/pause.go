package textversions

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

const (
	pauseAskEvery = time.Second
	pauseWindow   = 10 * time.Second
	pauseBound    = 0.05

	pausedMessage    = "dispatch: the keyword fill paused: shared pool wait reached the bound"
	continuesMessage = "dispatch: the keyword fill continues: shared pool wait fell below the bound"
)

// PoolWait reports the cumulative wait for successful acquisitions from the process's shared
// connection pool. The keyword fill itself uses the lease pool.
type PoolWait interface {
	SharedAcquireWait() time.Duration
}

type waitSample struct {
	at    time.Time
	total time.Duration
}

// pauser samples the shared pool before each batch and each second while paused. Only the
// fill's goroutine uses it. A batch already in flight is not interrupted.
type pauser struct {
	pool   PoolWait
	clock  clock.Clock
	logger *slog.Logger

	samples []waitSample
	first   int // index of the oldest sample still in the window
}

// waitShare is the growth between the oldest and newest samples in the last 10 s, divided by
// 10 s even if there is not yet a full window of samples. A single sample measures no growth.
func (p *pauser) waitShare(now time.Time) float64 {
	total := p.pool.SharedAcquireWait()
	cutoff := now.Add(-pauseWindow)
	for p.first < len(p.samples) && p.samples[p.first].at.Before(cutoff) {
		p.first++
	}
	if p.first > 0 && p.first >= len(p.samples)-p.first {
		p.samples = p.samples[:copy(p.samples, p.samples[p.first:])]
		p.first = 0
	}
	p.samples = append(p.samples, waitSample{at: now, total: total})
	return float64(total-p.samples[p.first].total) / float64(pauseWindow)
}

// waitUntilFast logs each transition and returns once the wait is below the bound or ctx ends.
func (p *pauser) waitUntilFast(ctx context.Context) error {
	paused := p.clock.Now()
	share := p.waitShare(paused)
	if share < pauseBound {
		return nil
	}
	p.logger.LogAttrs(ctx, slog.LevelInfo, pausedMessage,
		slog.Float64("pool_wait_share", share), slog.Float64("bound", pauseBound))
	for {
		if err := p.clock.Sleep(ctx, pauseAskEvery); err != nil {
			return err
		}
		// The timer and cancellation can both be ready when Sleep returns.
		if err := ctx.Err(); err != nil {
			return err
		}
		now := p.clock.Now()
		share := p.waitShare(now)
		if share < pauseBound {
			p.logger.LogAttrs(ctx, slog.LevelInfo, continuesMessage,
				slog.Float64("pool_wait_share", share), slog.Float64("bound", pauseBound),
				slog.Int64("paused_ms", now.Sub(paused).Milliseconds()))
			return nil
		}
	}
}
