package storetest

import (
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// withBuildDeadline sets the deadline for a store of a template's build, which has no t: the end
// is the moment a wait in TestMain gives up (testwait.MainGiveUpAt). A build TestMain makes runs
// before testing arms its alarm, so a restore that never answers there ends at that moment and
// fails the build with an error that names the migration, rather than holding the binary until
// cmd/go's kill.
func withBuildDeadline(database *store.Store) *store.Store {
	database.SetLockingDeadlineForTest(clock.DeadlineAt(testwait.MainGiveUpAt()))
	return database
}
