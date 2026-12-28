package storetest

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
)

type templateMigrationClock struct {
	clock.Clock
	deadline clock.Deadline
}

func templateClock(end time.Time, bounded bool) clock.Clock {
	return templateMigrationClock{Clock: clock.Real(), deadline: clock.DeadlineAt(end, bounded)}
}

func (c templateMigrationClock) bound(d time.Duration) (time.Duration, bool) {
	span, bounded := c.deadline.Within(c.Clock, d)
	return max(span, d), bounded
}

func (c templateMigrationClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	span, bounded := c.bound(d)
	if !bounded {
		return context.WithCancel(ctx)
	}
	return c.Clock.WithTimeout(ctx, span)
}

func (c templateMigrationClock) WithTimeoutCause(ctx context.Context, d time.Duration, cause error) (context.Context, context.CancelFunc) {
	span, bounded := c.bound(d)
	if !bounded {
		return context.WithCancel(ctx)
	}
	return c.Clock.WithTimeoutCause(ctx, span, cause)
}

// WithDeadline ends at the give-up, if any, regardless of the requested moment.
func (c templateMigrationClock) WithDeadline(ctx context.Context, _ time.Time) (context.Context, context.CancelFunc) {
	return c.WithTimeout(ctx, 0)
}

// Sleep uses the wall clock unless the pause would end past deadline, when it returns at once
// with context.DeadlineExceeded.
//
// In Open's template build the lock wait runs to the give-up (testdb.LockTimeoutUntil), so an
// attempt after the pause would wait past the binary's deadline. Ending the pause at once fails
// the build at the give-up with the wait's error. A wait in a migration's own statements fails
// with a pgmigrate.LockTimeoutError that names the sessions it was queued behind.
func (c templateMigrationClock) Sleep(ctx context.Context, d time.Duration) error {
	if span, bounded := c.deadline.Within(c.Clock, d); bounded && d > span {
		return context.DeadlineExceeded
	}
	return c.Clock.Sleep(ctx, d)
}
