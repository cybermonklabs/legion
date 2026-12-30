// Package runlimit carries a request's time limit into work that outlives its client.
package runlimit

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
)

type key struct{}

// Limit is the original request's end on its clock.
type Limit struct {
	Clock clock.Clock
	Until time.Time
}

type limitedContext struct {
	context.Context
	unlimited context.Context
}

func (c limitedContext) Deadline() (time.Time, bool) { return c.unlimited.Deadline() }

// Of returns the limit carried by ctx.
func Of(ctx context.Context) (Limit, bool) {
	limit, limited := ctx.Value(key{}).(Limit)
	return limit, limited
}

// End ends work at the limit, while leaving its own deadline visible to operations that set shorter bounds.
func (limit Limit) End(work context.Context) (context.Context, context.CancelFunc) {
	ended, cancel := limit.Clock.WithDeadline(context.WithValue(work, key{}, limit), limit.Until)
	return limitedContext{Context: ended, unlimited: work}, cancel
}

// Without masks the carried limit.
func Without(ctx context.Context) context.Context {
	return context.WithValue(ctx, key{}, nil)
}

// Within applies request's original limit to work.
func Within(request, work context.Context) (context.Context, context.CancelFunc) {
	if limit, limited := Of(request); limited {
		return limit.End(work)
	}
	return work, func() {}
}

// Outliving drops client cancellation and retains the original request's limit.
func Outliving(ctx context.Context) (context.Context, context.CancelFunc) {
	return Within(ctx, context.WithoutCancel(ctx))
}

// OutlivingFor also applies the operation's own shorter bound on its clock.
func OutlivingFor(ctx context.Context, timing clock.Timeouts, bound time.Duration) (context.Context, context.CancelFunc) {
	outlived, end := Outliving(ctx)
	bounded, cancel := timing.WithTimeout(outlived, bound)
	return bounded, func() {
		cancel()
		end()
	}
}

// SettlingFor gives settlement a bound of its own from now, also once the request's limit has passed.
// Settlement only gives back what a request holds or records how its work ended: it writes no text of a
// project, publishes nothing and starts no work. All of that belongs under Outliving.
func SettlingFor(ctx context.Context, timing clock.Timeouts, bound time.Duration) (context.Context, context.CancelFunc) {
	return timing.WithTimeout(Without(context.WithoutCancel(ctx)), bound)
}

// Before returns the earlier of at and the request's limit.
func Before(ctx context.Context, at time.Time) time.Time {
	if limit, limited := Of(ctx); limited && limit.Until.Before(at) {
		return limit.Until
	}
	return at
}
