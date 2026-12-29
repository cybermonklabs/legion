package cireconcile

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

const RequestPace = 500 * time.Millisecond

const VerifyRequestPace = 200 * time.Millisecond

func (r *Reconciler) pace(ctx context.Context, c *counts) {
	if c.paced && r.Pace > 0 && c.restRequests+c.queries > 0 {
		_ = r.deadlineClock().Sleep(ctx, r.Pace)
	}
}

func (r *Reconciler) verifyTurn(ctx context.Context) {
	if r.VerifyPace <= 0 {
		return
	}
	clock := r.deadlineClock()
	r.verifyPaceMu.Lock()
	at := clock.Now()
	if at.Before(r.verifySlotAt) {
		at = r.verifySlotAt
	}
	r.verifySlotAt = at.Add(r.VerifyPace)
	r.verifyPaceMu.Unlock()
	for waitUntil(ctx, clock, at) {
		r.verifyPaceMu.Lock()
		now := clock.Now()
		at = r.verifyStartedAt.Add(r.VerifyPace)
		if !now.Before(at) {
			r.verifyStartedAt = now
			r.verifyPaceMu.Unlock()
			return
		}
		r.verifyPaceMu.Unlock()
	}
}

func waitUntil(ctx context.Context, clock clock.Clock, at time.Time) bool {
	if at.After(clock.Now()) {
		wait, cancel := clock.WithDeadline(ctx, at)
		<-wait.Done()
		cancel()
	}
	return ctx.Err() == nil
}

type (
	takenUpKey   struct{}
	budgetEndKey struct{}
)

func (r *Reconciler) requestBudget(ctx context.Context, startBy time.Time) (context.Context, func()) {
	clock := r.deadlineClock()
	var end atomic.Pointer[time.Time]
	ctx, cancel := context.WithCancelCause(context.WithValue(context.WithValue(ctx, takenUpKey{}, clock.Now()), budgetEndKey{}, &end))
	budget := clock.AfterFunc(verifyRequestTimeout, func() { cancel(errVerifyRequestTimeout) })
	var started sync.Once
	permitted := githubapp.WithRESTRequestPermit(ctx, func(attempt context.Context) error {
		r.verifyTurn(attempt)
		started.Do(func() {
			if !startBy.IsZero() && clock.Now().After(startBy) {
				cancel(errVerifyStartLate)
				return
			}
			if budget.Stop() {
				ends := clock.Now().Add(verifyRequestTimeout)
				end.Store(&ends)
				budget.Reset(verifyRequestTimeout)
			}
		})
		if err := context.Cause(ctx); err != nil {
			return err
		}
		return attempt.Err()
	})
	return permitted, func() {
		budget.Stop()
		cancel(nil)
	}
}

func (r *Reconciler) untilWriteReserve(ctx context.Context) (context.Context, func()) {
	end, budgeted := ctx.Value(budgetEndKey{}).(*atomic.Pointer[time.Time])
	if !budgeted || end.Load() == nil {
		return ctx, func() {}
	}
	clock := r.deadlineClock()
	ctx, cancel := context.WithCancelCause(ctx)
	limit := clock.AfterFunc(end.Load().Add(-verifyWriteReserve).Sub(clock.Now()), func() { cancel(errVerifyWriteReserve) })
	return ctx, func() {
		limit.Stop()
		cancel(nil)
	}
}

func (r *Reconciler) placeHeld(ctx context.Context) time.Duration {
	taken, ok := ctx.Value(takenUpKey{}).(time.Time)
	if !ok {
		return 0
	}
	return r.deadlineClock().Now().Sub(taken)
}
