//go:build testhooks

package storetest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func buildContext() (context.Context, context.CancelFunc) {
	return context.Background(), func() {}
}

func withTestDeadline(t testing.TB, database *store.Store) *store.Store {
	database.SetLockingDeadlineForTest(clock.DeadlineAt(testwait.GiveUpAt(t)))
	return database
}

// WithTestDeadline gives database's migrations t's give-up as their Deadline, for a store that t
// alone uses: it bounds the lock watch's cutting readings, the diagnosis of a lock's holders and a
// non-transactional migration's settings restore, while the migrations' statements run on the
// caller's context. A test with no deadline leaves the Deadline zero, so production's bounds hold.
// storetest's own openers (clone, TracedStore, SentStore, Reopened) use withTestDeadline instead,
// which gives a test with no deadline an unbounded Deadline.
func WithTestDeadline(t testing.TB, database *store.Store) *store.Store {
	database.SetLockingDeadlineForTest(pgmigrate.DeadlineForTest(testwait.GiveUpAt(t)))
	return database
}

// WithBuildDeadline gives database's migrations the binary's give-up as their Deadline, for a
// template its tests share: it bounds the same three as WithTestDeadline, while the migrations'
// statements run on the caller's context. A binary with no deadline leaves the Deadline zero, so
// production's bounds hold.
func WithBuildDeadline(database *store.Store) *store.Store {
	database.SetLockingDeadlineForTest(pgmigrate.DeadlineForTest(testwait.MainGiveUpAt()))
	return database
}
