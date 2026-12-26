// Package clock stands in for the module's clock: its Clock interface and a function that takes a
// narrower interface of the package's own.
package clock

import (
	"context"
	"time"
)

type Clock interface {
	Now() time.Time
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
	WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc)
}

type Timeouts interface {
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

func WithShownTimeout(c Timeouts, ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return c.WithTimeout(ctx, d)
}
