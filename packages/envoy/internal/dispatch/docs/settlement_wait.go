package docs

import (
	"cmp"
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WithOneSettlementWait gives the settlements of every SettleIssueDocuments under ctx one limit on
// the time for which they wait, so that a close which begins again waits no longer in all.
func WithOneSettlementWait(ctx context.Context) context.Context {
	if settlementWaitOf(ctx) != nil {
		return ctx
	}
	return withSettlementWait(ctx, &settlementWait{})
}

type settlementWait struct {
	left       time.Duration
	triesUntil time.Time
}

func (s *Service) settlementWaitUnder(ctx context.Context) *settlementWait {
	wait := settlementWaitOf(ctx)
	if wait == nil {
		wait = &settlementWait{}
	}
	if wait.triesUntil.IsZero() {
		*wait = settlementWait{left: s.issueSettleBudget, triesUntil: s.clock.Now().Add(s.issueSettleBudget)}
	}
	return wait
}

func (w *settlementWait) over() bool { return w != nil && w.left <= 0 }

func (w *settlementWait) within(limit time.Duration) time.Duration {
	if w == nil {
		return limit
	}
	return min(w.left, cmp.Or(limit, w.left))
}

func (s *Service) countWait(wait *settlementWait) (waited func()) {
	if wait == nil {
		return func() {}
	}
	began := s.clock.Now()
	return sync.OnceFunc(func() { wait.left -= s.clock.Now().Sub(began) })
}

func (s *Service) limitWait(ctx context.Context, wait *settlementWait) (waiting context.Context, waited func()) {
	if wait == nil {
		return ctx, func() {}
	}
	waiting, stop := s.clock.WithTimeoutCause(ctx, wait.left, store.ErrStepWaited)
	count := s.countWait(wait)
	return waiting, func() { stop(); count() }
}

type settlementWaitKey struct{}

func withSettlementWait(ctx context.Context, wait *settlementWait) context.Context {
	return context.WithValue(ctx, settlementWaitKey{}, wait)
}

func settlementWaitOf(ctx context.Context) *settlementWait {
	wait, _ := ctx.Value(settlementWaitKey{}).(*settlementWait)
	return wait
}

func (st *settlement) isAwaited() bool {
	return settlementWaitOf(st.parent) != nil || onPeerReadLoop(st.parent) || st.service.shuttingDown(st.room)
}
