package textversions

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

const DefaultPauseBackends = 12

const pauseAskEvery = time.Second

type LoadSignal interface {
	Read(ctx context.Context) (int, error)
}

// PauseLines are the log lines of one fill's pause: its start, its end and a load read that failed.
type PauseLines struct {
	Paused, Continues, ReadError string
}

// NewPause returns the wait a fill makes before each batch: it returns once signal reads fewer than
// bound busy clients, and reads signal at most once a second. A read that fails counts as load. A wait
// that the deadline of its context cuts goes on at the next call, so the pause writes each of its
// lines once however often a caller cuts it, and paused_ms leaves out the time between the calls.
func NewPause(signal LoadSignal, bound int, c clock.Clock, logger *slog.Logger, lines PauseLines) func(context.Context) error {
	p := &pauser{signal: signal, bound: bound, clock: c, logger: logger, lines: lines}
	return p.waitUntilBelowBound
}

type pauser struct {
	signal LoadSignal
	bound  int
	clock  clock.Clock
	logger *slog.Logger
	lines  PauseLines

	nextRead time.Time
	backends int
	pausedAt time.Time
	cutAt    time.Time
}

func (p *pauser) waitUntilBelowBound(ctx context.Context) error {
	if !p.pausedAt.IsZero() {
		p.pausedAt = p.pausedAt.Add(p.clock.Now().Sub(p.cutAt))
	}
	err := p.wait(ctx)
	p.cutAt = p.clock.Now()
	if !errors.Is(err, context.DeadlineExceeded) {
		p.pausedAt = time.Time{}
	}
	return err
}

func (p *pauser) wait(ctx context.Context) error {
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
				p.logger.LogAttrs(ctx, slog.LevelWarn, p.lines.ReadError, slog.Any("error", err))
			}
			p.backends = backends
		}
		if p.backends < p.bound {
			if !p.pausedAt.IsZero() {
				p.logger.LogAttrs(ctx, slog.LevelInfo, p.lines.Continues,
					slog.Int("backends", p.backends), slog.Int("bound", p.bound),
					slog.Int64("paused_ms", p.clock.Now().Sub(p.pausedAt).Milliseconds()))
			}
			return nil
		}
		if p.pausedAt.IsZero() {
			p.pausedAt = p.clock.Now()
			p.logger.LogAttrs(ctx, slog.LevelInfo, p.lines.Paused,
				slog.Int("backends", p.backends), slog.Int("bound", p.bound))
		}
		if err := p.clock.Sleep(ctx, p.nextRead.Sub(p.clock.Now())); err != nil {
			return err
		}
	}
}
