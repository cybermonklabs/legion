//go:build testhooks

package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// withTestDeadline sets the lock-discipline Deadline of database, a store storetest made for t, to
// the moment t's waits give up (testwait.GiveUpAt; store.Store.SetLockingDeadlineForTest). A
// loaded server then only slows the statements that Deadline ends (pgmigrate.Locking.Deadline), so
// a test that checks a schema or a recorded identity fails on what its migration did, not on how
// long the server took to answer. One that never answers ends at that moment, where t would give
// up on it anyway.
func withTestDeadline(t testing.TB, database *store.Store) *store.Store {
	database.SetLockingDeadlineForTest(clock.DeadlineAt(testwait.GiveUpAt(t)))
	return database
}

// withBuildDeadline is withTestDeadline for a store of a template's build, which has no t: the end
// is the moment a wait in TestMain gives up (testwait.MainGiveUpAt). A build TestMain makes runs
// before testing arms its alarm, so a restore that never answers there ends at that moment and
// fails the build with an error that names the migration, rather than holding the binary until
// cmd/go's kill.
func withBuildDeadline(database *store.Store) *store.Store {
	database.SetLockingDeadlineForTest(clock.DeadlineAt(testwait.MainGiveUpAt()))
	return database
}
