// Package clocktest stands in for the module's fake clock, whose contexts are a struct of its own
// that embeds no context.
package clocktest

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
)

var _ clock.Clock = (*Fake)(nil)

type Fake struct {
	now time.Time
}

func New(start time.Time) *Fake { return &Fake{now: start} }

func (c *Fake) Now() time.Time { return c.now }

func (c *Fake) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return c.withDeadline(ctx, c.now.Add(d))
}

func (c *Fake) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	return c.withDeadline(ctx, at)
}

func (c *Fake) withDeadline(parent context.Context, due time.Time) (context.Context, context.CancelFunc) {
	ctx := &deadlineContext{parent: parent, due: due}
	return ctx, func() {}
}

type deadlineContext struct {
	parent context.Context
	due    time.Time
}

func (d *deadlineContext) Deadline() (time.Time, bool) { return d.due, true }

func (d *deadlineContext) Done() <-chan struct{} { return d.parent.Done() }

func (d *deadlineContext) Err() error { return d.parent.Err() }

func (d *deadlineContext) Value(key any) any { return d.parent.Value(key) }
