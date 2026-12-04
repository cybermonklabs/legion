package store

import (
	"context"
	"testing"
)

// WithAfterFirstFleetReadForTest lets the external fleet test commit an arrival
// between the first read and the gate try.
func WithAfterFirstFleetReadForTest(ctx context.Context, hook func()) context.Context {
	return context.WithValue(ctx, afterFirstFleetReadKey{}, hook)
}

func OpenDependencyLockTestStore(t *testing.T) *Store {
	t.Helper()
	return openMigratedTestStore(t, latestVersion)
}
