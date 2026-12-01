package storetest

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

// templateMigrationClock is the clock the build of Open's template runs this tree's migration
// runner on (Store.MigrateOn). Each bound it arms (WithTimeout, WithTimeoutCause, WithDeadline)
// ends at deadline, the test binary's give-up, or has no end under -timeout 0, rather than after
// the duration the runner asks: those bounds guard work that load on the machine only slows, such
// as pgmigrate's one-second restore of the session settings, and in a test process the give-up is
// the one bound that may end it. Its timers and ticks are the wall clock's, so the lock watch still
// ticks and the migration key retry pause stays real. Sleep runs on the wall clock unless the
// pause would end past deadline. A deployment's Store.Migrate keeps every bound on the wall clock.
type templateMigrationClock struct {
	clock.Clock
	deadline clock.Deadline
}

// templateClock is a templateMigrationClock whose bounds end at end, or have no end when bounded is
// false (clock.DeadlineAt).
func templateClock(end time.Time, bounded bool) clock.Clock {
	return templateMigrationClock{Clock: clock.Real(), deadline: clock.DeadlineAt(end, bounded)}
}

func (c templateMigrationClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return c.deadline.WithTimeout(c.Clock, ctx, d)
}

func (c templateMigrationClock) WithTimeoutCause(ctx context.Context, d time.Duration, cause error) (context.Context, context.CancelFunc) {
	span, bounded := c.deadline.Within(c.Clock, d)
	if !bounded {
		return context.WithCancel(ctx)
	}
	return c.Clock.WithTimeoutCause(ctx, span, cause)
}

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
// the build at the give-up with the lock wait's error, which names the sessions it queued behind.
func (c templateMigrationClock) Sleep(ctx context.Context, d time.Duration) error {
	if span, bounded := c.deadline.Within(c.Clock, d); bounded && d > span {
		return context.DeadlineExceeded
	}
	return c.Clock.Sleep(ctx, d)
}
