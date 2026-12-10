package storetest

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// pastAnyRun is the span of each bound a migrationClock arms: the farthest a time.Duration
// reaches, longer than any -timeout a test binary runs under and than any span the runner asks
// for.
const pastAnyRun = time.Duration(math.MaxInt64)

// migrationClock is the Clock of the lock discipline of each store storetest makes
// (store.Store.SetLockingClockForTest). The migration runner arms its bounds on it through
// WithTimeout: the one second (pgmigrate's diagnosisCleanupTimeout) in which a concurrent build or
// drop gives its session's settings back, the five seconds (pgmigrate.LockTimeout) of the reads of
// a lock holder's diagnosis, and the one second of that diagnosis's cleanup. On this clock each of
// them lasts pastAnyRun where the test binary has a deadline, so none ends while the binary runs,
// and has no end at all where the binary has none (-timeout 0). Load on the machine only slows
// those statements, so a test that checks a schema or a recorded identity fails on what its
// migration did, not on how long a loaded server took to answer the restore. A statement that
// never answers is ended by the binary's deadline, where it has one, as any test is.
//
// Every other method is the wall clock's own: the time the runner reads and its retry budget
// spends, the timers and ticks of its lock watch, its pause between two attempts (Sleep), the pause
// between two tries of the migration key (After), the lock watch's reading that ends at the cut of
// the run's retry budget (WithDeadline), and the held time and the retry pause of the store's
// fills. A context WithTimeout answers ends when its parent ends too, with the parent's error and
// cause.
type migrationClock struct {
	clock.Clock
	// bounded is whether the test binary has a deadline: false under -timeout 0.
	bounded bool
}

// WithTimeout is ctx bounded after pastAnyRun, which no span the runner asks for outlasts, or
// bounded only by ctx where the test binary has no deadline.
func (c migrationClock) WithTimeout(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
	if !c.bounded {
		return context.WithCancel(ctx)
	}
	return c.Clock.WithTimeout(ctx, pastAnyRun)
}

// withMigrationClock gives database, a store storetest made for t, a migrationClock of its own,
// bounded where t has a deadline (testwait.GiveUpAt, whose moment it does not read), and answers
// database. Each clone Open, OpenFrom, OpenFilled and OpenBuilt return takes it, and so does each
// store Reopened, TracedStore and SentStore open on the database of another.
func withMigrationClock(t testing.TB, database *store.Store) *store.Store {
	_, bounded := testwait.GiveUpAt(t)
	database.SetLockingClockForTest(migrationClock{Clock: clock.Real(), bounded: bounded})
	return database
}

// withBuildMigrationClock gives database, a store of a template's build, a migrationClock of its
// own, bounded where the test binary's -timeout flag sets a deadline (testwait.MainGiveUpAt, whose
// moment it does not read), and answers database. A build has no t: TestMain makes it, before
// testing arms its alarm, or the first test that asks does. Both stores of a Filled's build take
// it, the one throughStore opens and the one Fill writes through (fillThroughStore).
func withBuildMigrationClock(database *store.Store) *store.Store {
	_, bounded := testwait.MainGiveUpAt()
	database.SetLockingClockForTest(migrationClock{Clock: clock.Real(), bounded: bounded})
	return database
}
