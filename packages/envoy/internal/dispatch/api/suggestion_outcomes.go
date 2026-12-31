package api

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

const suggestionOutcomePage = 1000

type suggestionSchedule struct {
	minGap  time.Duration
	settle  time.Duration
	page    int
	clock   clock.Clock
	waiting func(at time.Time, ok bool)
}

func (s suggestionSchedule) timerClock() clock.Clock {
	if s.clock != nil {
		return s.clock
	}
	return clock.Real()
}

var suggestionOutcomeSchedule = suggestionSchedule{minGap: time.Minute, settle: time.Minute, page: suggestionOutcomePage}

func sweepSuggestionOutcomePages(ctx context.Context, pool *store.Pool, safe int64, page int, settle time.Duration) (settlesIn time.Duration, err error) {
	for {
		full, settlesIn, err := judgeSuggestionPageInTransaction(ctx, pool, safe, page, settle)
		if err != nil {
			return 0, err
		}
		if !full {
			return settlesIn, nil
		}
	}
}

func judgeSuggestionPageInTransaction(ctx context.Context, pool *store.Pool, safe int64, page int, settle time.Duration) (full bool, settlesIn time.Duration, err error) {
	tx, err := beginSuggestionPage(ctx, pool)
	if err != nil {
		return false, 0, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	full, settlesIn, err = asks.JudgeSuggestions(ctx, tx, safe, page, settle)
	if err != nil {
		return false, 0, err
	}
	return full, settlesIn, tx.Commit(ctx)
}

const suggestionPageStatementTimeout = 140 * time.Second

func beginSuggestionPage(ctx context.Context, pool *store.Pool) (pgx.Tx, error) {
	return core.BeginBounded(ctx, pool, suggestionPageStatementTimeout)
}

func suggestionOutcomePass(ctx context.Context, pool *store.Pool, horizon *events.Horizon, schedule suggestionSchedule) (time.Time, error) {
	safe, err := horizon.SafeOrAwait(ctx)
	if err != nil {
		return time.Time{}, err
	}
	settlesIn, err := sweepSuggestionOutcomePages(ctx, pool, safe, schedule.page, schedule.settle)
	if err != nil {
		return time.Time{}, err
	}
	if horizon.HeldBack(safe) {
		return schedule.timerClock().Now().Add(schedule.minGap), nil
	}
	if settlesIn == 0 {
		return time.Time{}, nil
	}
	return schedule.timerClock().Now().Add(settlesIn), nil
}

func RunSuggestionOutcomeSweep(ctx context.Context, pool *store.Pool, horizon *events.Horizon, wake <-chan struct{}, period time.Duration) {
	schedule := suggestionOutcomeSchedule
	if period > 0 {
		schedule.minGap, schedule.settle = period, period
	}
	runSuggestionOutcomeSweep(ctx, pool, horizon, wake, schedule)
}

func runSuggestionOutcomeSweep(ctx context.Context, pool *store.Pool, horizon *events.Horizon, wake <-chan struct{}, schedule suggestionSchedule) {
	ctx = poolguard.WithTransactionTracking(ctx)
	duty.RunWoken(ctx, duty.WokenLoop{
		Wake:    wake,
		MinGap:  schedule.minGap,
		Clock:   schedule.clock,
		Waiting: schedule.waiting,
		Pass: func(ctx context.Context) time.Time {
			next, err := suggestionOutcomePass(ctx, pool, horizon, schedule)
			if err != nil && ctx.Err() == nil {
				slog.Warn("dispatch: suggestion outcome sweep failed", "error", err)
				next = schedule.timerClock().Now().Add(schedule.minGap)
			}
			if ctx.Err() != nil {
				return time.Time{}
			}
			return next
		},
	})
}
