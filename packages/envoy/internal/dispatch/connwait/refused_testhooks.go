//go:build testhooks

package connwait

import (
	"context"
	"sync/atomic"
)

// RefusedWait refuses one wait of a request at once, so that a test reads each answer that a refusal
// gives without holding a pool.
type RefusedWait struct {
	nth   int64
	waits atomic.Int64
}

type refusedWaitKey struct{}

// RefuseWait is ctx whose nth wait for a connection is refused at once, the first being 1. A wait that
// has no bound is not refused.
func RefuseWait(ctx context.Context, nth int) (context.Context, *RefusedWait) {
	refused := &RefusedWait{nth: int64(nth)}
	return context.WithValue(ctx, refusedWaitKey{}, refused), refused
}

// RefusedWaitOf is the wait that RefuseWait refuses under ctx, or nil where none is.
func RefusedWaitOf(ctx context.Context) *RefusedWait {
	refused, _ := ctx.Value(refusedWaitKey{}).(*RefusedWait)
	return refused
}

// Waits is how many bounded waits the request has begun. An nth of 0 refuses none of them.
func (r *RefusedWait) Waits() int { return int(r.waits.Load()) }

// Reached reports whether the request came to the wait that is refused.
func (r *RefusedWait) Reached() bool { return r.waits.Load() >= r.nth }

func (w *Wait) refusedForTest() bool {
	refused := RefusedWaitOf(w)
	return refused != nil && !w.timing.Unbounded() && refused.waits.Add(1) == refused.nth
}
