package cireconcile

import (
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

const RequestPace = 500 * time.Millisecond

const VerifyRequestPace = 200 * time.Millisecond

func (r *Reconciler) pace(ctx context.Context, c *counts) {
	if c.paced && r.Pace > 0 && c.restRequests+c.queries > 0 {
		_ = r.deadlineClock().Sleep(ctx, r.Pace)
	}
}

// verifyTurn waits for the verify loop's turn: at most one request starts each VerifyPace. held is
// the transport's second read of the holds (githubapp.RequestPermit), nil for none. It runs once
// the turn has come and before the turn is taken, as in the CI repair's permit. So a wait there
// for the App call's slot comes before the turn, and the turn starts when the wait ends. An error
// of held refuses the attempt and takes no turn.
func (r *Reconciler) verifyTurn(ctx context.Context, held func() error) error {
	if r.VerifyPace <= 0 {
		return readHeld(held)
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
		if err := readHeld(held); err != nil {
			return err
		}
		r.verifyPaceMu.Lock()
		now := clock.Now()
		at = r.verifyStartedAt.Add(r.VerifyPace)
		if !now.Before(at) {
			r.verifyStartedAt = now
			r.verifyPaceMu.Unlock()
			return nil
		}
		r.verifyPaceMu.Unlock()
	}
	return nil
}

func readHeld(held func() error) error {
	if held == nil {
		return nil
	}
	return held()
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

// requestBudget gives one verify request its permit. Each attempt reads the holds again and waits
// for the App call's slot where it must (verifyTurn), then takes its turn, then checks startBy. A
// wait for the slot thus uses no turn, and a wait past startBy sends nothing.
func (r *Reconciler) requestBudget(ctx context.Context, startBy time.Time) (context.Context, func()) {
	clock := r.deadlineClock()
	ctx, cancel := context.WithCancelCause(context.WithValue(ctx, takenUpKey{}, clock.Now()))
	budget := clock.AfterFunc(verifyRequestTimeout, func() { cancel(errVerifyRequestTimeout) })
	var started sync.Once
	permitted := githubapp.WithRESTRequestPermit(ctx, func(attempt context.Context, _ githubapp.RequestAttempt, held func() error) (func(bool), *githubrate.Ticket, error) {
		if err := r.verifyTurn(attempt, held); err != nil {
			return nil, nil, err
		}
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
