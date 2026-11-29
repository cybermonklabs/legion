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
// the one bound that may end it (INFRA-3149). Its timers, pauses and ticks are the wall clock's, so
// a lock-timeout retry still pauses pgmigrate.LockTimeoutRetryPause and goes on, and the lock watch
// still ticks. A deployment's Store.Migrate keeps every bound on the wall clock.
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
