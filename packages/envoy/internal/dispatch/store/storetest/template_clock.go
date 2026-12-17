package storetest

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

// templateMigrationClock is the clock the build of Open's template runs this tree's migration
// runner on (Store.MigrateOn). WithTimeout and WithTimeoutCause end at deadline, the test binary's
// give-up, or after the duration the runner asks for if that ends later (bound). WithDeadline ends
// at the give-up regardless of the requested moment, or at once if the give-up has passed. The
// runner's lock watch calls it for each reading before an attempt's cut (pgmigrate.Locking.ForRun).
// Store.MigrateOn sets the run's retry budget to its lock_timeout, which lasts to the give-up, so
// that cut falls no earlier than the give-up and such a reading ends no later than the cut it asks
// for. Under -timeout 0, none of these methods sets a deadline.
// These bounds guard work that load on the machine only slows, such as pgmigrate's one-second
// restore of the session settings. The diagnosis of the sessions a lock wait that ran to the
// give-up was queued behind, and the restore after it, still run inside the margin the binary
// keeps past its give-up. Its timers and ticks are the wall clock's, so the lock
// watch still ticks and the migration key retry pause stays real. Sleep runs on the wall clock
// unless the pause would end past deadline. A deployment's Store.Migrate keeps every bound on the
// wall clock.
type templateMigrationClock struct {
	clock.Clock
	deadline clock.Deadline
}

// templateClock is a templateMigrationClock whose bounds end at end, or have no end when bounded is
// false (clock.DeadlineAt).
func templateClock(end time.Time, bounded bool) clock.Clock {
	return templateMigrationClock{Clock: clock.Real(), deadline: clock.DeadlineAt(end, bounded)}
}

// bound is the span of a bound armed now for the duration d the runner asks: to deadline, or d
// where that ends later, and false under -timeout 0, where the bound has no end.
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
// with context.DeadlineExceeded. Only retryLockTimeouts arms a pause through Sleep: between
// attempts of a migration or version-table step whose lock wait ran out
// (pgmigrate.LockTimeoutRetryPause). lockMigrations arms After between tries of the migration key,
// which this clock does not change.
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
