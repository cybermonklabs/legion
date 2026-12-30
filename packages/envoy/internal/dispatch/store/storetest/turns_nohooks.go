//go:build !testhooks

package storetest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func watchTurns() {}

const countedWithTesthooks = "the count of the writers that wait in memory is built with the tag testhooks"

// WritersInMemory skips t: only a build with testhooks counts the writers that wait in memory.
func WritersInMemory(t testing.TB, _ *store.Pool) int {
	t.Helper()
	t.Skip(countedWithTesthooks)
	return 0
}

// RequireWaitWithoutConnection skips t: only a build with testhooks counts the writers that wait in memory.
func RequireWaitWithoutConnection(t testing.TB, _ *store.Store, _ store.Owner, _ string, _ func(ctx context.Context) error) {
	t.Helper()
	t.Skip(countedWithTesthooks)
}
