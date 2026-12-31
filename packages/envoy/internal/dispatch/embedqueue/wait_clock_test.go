package embedqueue

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
)

type waitClock struct {
	clock.Clock
	waiting func(until time.Time)
}

func (c waitClock) Sleep(ctx context.Context, d time.Duration) error {
	c.waiting(c.Now().Add(d))
	return c.Clock.Sleep(ctx, d)
}
