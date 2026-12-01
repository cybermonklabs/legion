package run

import (
	"context"
	"sync"
	"time"
)

// jobClock is a job's timeout-minutes, spent only while one of its steps runs: a local run's
// jobs share a few slots, so a job waits for one where CI's job has a runner of its own, and the
// wait is not the job's time.
type jobClock struct {
	mu    sync.Mutex
	left  time.Duration
	cause error
	// now is the clock the steps' time is read from: time.Now, or a test's.
	now func() time.Time
}

func newJobClock(budget time.Duration, cause error) *jobClock {
	return &jobClock{left: budget, cause: cause, now: time.Now}
}

// step is the context a step runs in, whose deadline is what is left of the job's time and which
// ends with the clock's cause once that is spent, and the func that ends the step and spends
// what it ran.
func (c *jobClock) step(parent context.Context) (context.Context, func()) {
	c.mu.Lock()
	left := c.left
	c.mu.Unlock()
	start := c.now()
	ctx, cancel := context.WithTimeoutCause(parent, max(left, 0), c.cause)
	return ctx, sync.OnceFunc(func() {
		cancel()
		c.mu.Lock()
		c.left -= c.now().Sub(start)
		c.mu.Unlock()
	})
}
