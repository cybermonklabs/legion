package cireconcile

import (
	"context"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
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

type takenUpKey struct{}

func (r *Reconciler) requestBudget(ctx context.Context, startBy time.Time) (context.Context, func()) {
	clock := r.deadlineClock()
	ctx, cancel := context.WithCancelCause(context.WithValue(ctx, takenUpKey{}, clock.Now()))
	budget := clock.AfterFunc(verifyRequestTimeout, func() { cancel(errVerifyRequestTimeout) })
	var started sync.Once
	permitted := githubapp.WithRESTRequestPermit(ctx, func(attempt context.Context, _ githubapp.RequestAttempt, _ func() error) (func(bool), *githubrate.Ticket, error) {
		r.verifyTurn(attempt)
		started.Do(func() {
			if !startBy.IsZero() && clock.Now().After(startBy) {
				cancel(errVerifyStartLate)
				return
			}
			if budget.Stop() {
				budget.Reset(verifyRequestTimeout)
			}
		})
		if err := context.Cause(ctx); err != nil {
			return nil, nil, err
		}
		return func(bool) {}, nil, attempt.Err()
	})
	return permitted, func() {
		budget.Stop()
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
