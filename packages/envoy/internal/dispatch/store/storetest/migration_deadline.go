package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// WithTestDeadline bounds database's migrations by t's give-up: for a store that t alone uses.
func WithTestDeadline(t testing.TB, database *store.Store) *store.Store {
	database.SetLockingDeadlineForTest(clock.DeadlineAt(testwait.GiveUpAt(t)))
	return database
}

// WithBuildDeadline bounds database's migrations by the binary's give-up: for a template its tests
// share. A binary with no deadline leaves database's Deadline zero, so production's bounds hold.
func WithBuildDeadline(database *store.Store) *store.Store {
	if end, bounded := testwait.MainGiveUpAt(); bounded {
		database.SetLockingDeadlineForTest(clock.DeadlineAt(end, true))
	}
	return database
}
