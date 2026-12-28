package textversions

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const DefaultPauseBackends = 2

const pauseAskEvery = time.Second

type LoadSignal interface {
	Read(ctx context.Context) (int, error)
}

// PauseLines are the log lines of one fill's pause: its start, its end and a load read that failed.
type PauseLines struct {
	Paused, Continues, ReadError string
}

var keywordPauseLines = PauseLines{
	Paused:    "dispatch: the keyword fill paused: database load reached the bound",
	Continues: "dispatch: the keyword fill continues: database load fell below the bound",
	ReadError: "dispatch: the keyword fill could not read database load",
}

// NewPause returns the wait a fill makes before each batch: it returns once signal reads fewer than
// bound busy clients, and reads signal at most once a second. A read that fails counts as load.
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
				p.logger.LogAttrs(ctx, slog.LevelWarn, p.lines.ReadError, slog.Any("error", err))
			}
			p.backends = backends
		}
		if p.backends < p.bound {
			if !pausedAt.IsZero() {
				p.logger.LogAttrs(ctx, slog.LevelInfo, p.lines.Continues,
					slog.Int("backends", p.backends), slog.Int("bound", p.bound),
					slog.Int64("paused_ms", p.clock.Now().Sub(pausedAt).Milliseconds()))
			}
			return nil
		}
		if pausedAt.IsZero() {
			pausedAt = p.clock.Now()
			p.logger.LogAttrs(ctx, slog.LevelInfo, p.lines.Paused,
				slog.Int("backends", p.backends), slog.Int("bound", p.bound))
		}
		if err := p.clock.Sleep(ctx, p.nextRead.Sub(p.clock.Now())); err != nil {
			return err
		}
	}
}
