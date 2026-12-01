package storetest

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

// templateMigrationClock is the clock the build of Open's template runs this tree's migration
// runner on (Store.MigrateOn). Each bound it arms (WithTimeout, WithTimeoutCause, WithDeadline)
// ends at deadline, the test binary's give-up, or has no end under -timeout 0, rather than after
// the duration the runner asks: those bounds guard work that load on the machine only slows, such
// as pgmigrate's one-second restore of the session settings, and in a test process the give-up is
// the one bound that may end it. Its timers and ticks are the wall clock's, so the lock watch still
// ticks, and so is each pause that ends before deadline (Sleep). A deployment's Store.Migrate keeps
// every bound on the wall clock.
type templateMigrationClock struct {
	clock.Clock
	deadline clock.Deadline
}

// templateClock is a templateMigrationClock whose bounds end at end, or have no end when bounded is
// false (clock.DeadlineAt).
func templateClock(end time.Time, bounded bool) clock.Clock {
	return templateMigrationClock{Clock: clock.Real(), deadline: clock.DeadlineAt(end, bounded)}
}

// templateLockTimeout is the lock_timeout of the build of Open's template (Store.MigrateOn): the
// span from now to end, the test binary's give-up, in the whole milliseconds a pgmigrate.Locking
// takes, and the largest lock_timeout Postgres takes where that span is longer or under -timeout 0
// (bounded false). Production's five seconds are not a bound for it: the runner gives up after
// three such waits and two pauses, about 19 s, which a holder that load on the machine slows can
// outlast, and a template build that fails fails every Postgres-backed test of the binary. The span
// is read once, as the build begins: a lock wait that begins then ends at the give-up, and one that
// begins later ends later by as much, inside the 30 s the binary keeps past its give-up while the
// build has taken less than that. Its pause past the give-up then ends at once (Sleep).
func templateLockTimeout(end time.Time, bounded bool) time.Duration {
	// pgmigrate's maxLockTimeout is unexported. Postgres accepts at most this many milliseconds.
	const largest = math.MaxInt32 * time.Millisecond
	if !bounded { // -timeout 0
		return largest
	}
	remaining := time.Until(end)
	if remaining >= largest {
		return largest
	}
	return max(remaining.Truncate(time.Millisecond)+time.Millisecond, time.Millisecond)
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

// Sleep is the wall clock's pause where it ends before deadline. A pause that would end past it
// returns at once with context.DeadlineExceeded. The runner's one pause is its pause between two
// attempts of a migration whose lock wait ran out (pgmigrate.LockTimeoutRetryPause), and in the
// build of Open's template that wait runs to the give-up (templateLockTimeout): an attempt after
// the pause would wait past the binary's deadline, where go test's alarm ends the binary and no
// error names the lock's holder. Ended at once, the pause fails the build at the give-up with the
// lock wait's error, which names the sessions the migration was queued behind.
func (c templateMigrationClock) Sleep(ctx context.Context, d time.Duration) error {
	if span, bounded := c.deadline.Within(c.Clock, d); bounded && d > span {
		return fmt.Errorf("a pause of %s would end past the test binary's give-up: %w", d, context.DeadlineExceeded)
	}
	return c.Clock.Sleep(ctx, d)
}
