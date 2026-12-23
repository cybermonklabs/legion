package textversions

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

const DefaultPauseBackends = 2

const (
	pauseAskEvery = time.Second

	pausedMessage    = "dispatch: the keyword fill paused: database load reached the bound"
	continuesMessage = "dispatch: the keyword fill continues: database load fell below the bound"
	signalError      = "dispatch: the keyword fill could not read database load"
)

type LoadSignal interface {
	Read(ctx context.Context) (int, error)
}

type pauser struct {
	signal LoadSignal
	bound  int
	clock  clock.Clock
	logger *slog.Logger

	nextRead time.Time
	backends int
}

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
