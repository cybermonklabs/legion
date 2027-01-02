package doctext

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/poolguard"
)

type displayTurns chan struct{}

func (t displayTurns) take(ctx context.Context, wait time.Duration) bool {
	select {
	case t <- struct{}{}:
		return true
	default:
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case t <- struct{}{}:
		return true
	case <-timer.C:
	case <-ctx.Done():
	}
	return false
}

func (t displayTurns) give() { <-t }

func inTurn[Answer any](ctx context.Context, reads *DisplayReads, call func(ctx context.Context) (Answer, error)) (Answer, error) {
	var none Answer
	if !reads.inSnapshot && poolguard.HoldsPooledConnection(ctx) {
		reads.ended = true
		return none, fmt.Errorf("%w: the answer holds a database connection", ErrUnavailable)
	}
	began := time.Now()
	taken := reads.display.turns.take(ctx, reads.wait)
	reads.wait = max(reads.wait-time.Since(began), 0)
	if !taken {
		reads.ended = true
		return none, fmt.Errorf("%w: no turn came in time", ErrUnavailable)
	}
	defer reads.display.turns.give()
	answer, err := call(context.WithoutCancel(ctx))
	if err != nil {
		reads.ended = true
		return none, err
	}
	return answer, nil
}
