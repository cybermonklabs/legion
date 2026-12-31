package storetest

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func withTestDeadline(t testing.TB, database *store.Store) *store.Store {
	setLockingDeadline(database, clock.DeadlineAt(testwait.GiveUpAt(t)))
	return database
}

// WithTestDeadline gives database's migrations t's give-up as their Deadline, for a store that t
// alone uses: it bounds the lock watch's cutting readings, the diagnosis of a lock's holders and a
// non-transactional migration's settings restore, while the migrations' statements run on the
// caller's context. A test with no deadline, or a build without testhooks, leaves the Deadline zero,
// so production's bounds hold. storetest's own openers (clone, TracedStore, SentStore, Reopened) use
// withTestDeadline instead, which gives a test with no deadline an unbounded Deadline.
func WithTestDeadline(t testing.TB, database *store.Store) *store.Store {
	setLockingDeadline(database, pgmigrate.DeadlineForTest(testwait.GiveUpAt(t)))
	return database
}

// WithBuildDeadline gives database's migrations the binary's give-up as their Deadline, for a
// template its tests share: it bounds the same three as WithTestDeadline, while the migrations'
// statements run on the caller's context. A binary with no deadline, or built without testhooks,
// leaves the Deadline zero, so production's bounds hold.
func WithBuildDeadline(database *store.Store) *store.Store {
	setLockingDeadline(database, pgmigrate.DeadlineForTest(testwait.MainGiveUpAt()))
	return database
}
