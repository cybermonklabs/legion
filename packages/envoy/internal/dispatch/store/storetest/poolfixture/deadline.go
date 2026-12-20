package poolfixture

import (
	"testing"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// WithTestDeadline sets the lock-discipline Deadline of database, a store storetest made for t, to
// the moment t's waits give up (testwait.GiveUpAt; store.Store.SetLockingDeadlineForTest). A
// loaded server then only slows the statements that Deadline ends (pgmigrate.Locking.Deadline), so
// a test that checks a schema or a recorded identity fails on what its migration did, not on how
// long the server took to answer. One that never answers ends at that moment, where t would give
// up on it anyway.
func WithTestDeadline(t testing.TB, database *store.Store) *store.Store {
	database.SetLockingDeadlineForTest(clock.DeadlineAt(testwait.GiveUpAt(t)))
	return database
}
