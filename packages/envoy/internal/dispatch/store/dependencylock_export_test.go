package store

import (
	"context"
	"testing"
)

// The fleet test uses processes.Deregister and storetest's lock wait helper, which both import
// store. Expose the context setter and the migrated fixture to that external test package only.
var WithAfterFirstFleetReadForTest = withAfterFirstFleetReadForTest

func withAfterFirstFleetReadForTest(ctx context.Context, hook func()) context.Context {
	return context.WithValue(ctx, afterFirstFleetReadKey{}, hook)
}

func OpenDependencyLockTestStore(t *testing.T) *Store {
	t.Helper()
	return openMigratedTestStore(t, latestVersion)
}
