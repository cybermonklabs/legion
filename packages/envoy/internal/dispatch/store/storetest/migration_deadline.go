package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// withTestDeadline gives database, a store storetest made for t, the moment t's waits give up
// (testwait.GiveUpAt) as the end of three bounds of the migration runner, in place of their
// durations (store.Store.SetLockingDeadlineForTest): the restore of a concurrent build's or drop's
// session settings, and the reads and the rollback and close of a lock holder's diagnosis. It
// answers database. A loaded server then only slows those statements, so a test that checks a
// schema or a recorded identity fails on what its migration did, not on how long the server took
// to answer. One that never answers ends at that moment, where t would give up on it anyway, and
// under -timeout 0, where the binary has no deadline, the runner arms none of the three. Every
// other bound and timer of the store keeps its own.
func withTestDeadline(t testing.TB, database *store.Store) *store.Store {
	database.SetLockingDeadlineForTest(clock.DeadlineAt(testwait.GiveUpAt(t)))
	return database
}

// withBuildDeadline is withTestDeadline for a store of a template's build, which has no t: the end
// is the moment a wait in TestMain gives up (testwait.MainGiveUpAt), the -timeout flag's deadline
// counted from the process's start less testwait's margin, no later than any test's, and none
// under -timeout 0. A build TestMain makes runs before testing arms its alarm, so a restore that
// never answers there ends at that moment and fails the build with an error that names the
// migration, rather than holding the binary until cmd/go's kill.
func withBuildDeadline(database *store.Store) *store.Store {
	database.SetLockingDeadlineForTest(clock.DeadlineAt(testwait.MainGiveUpAt()))
	return database
}
