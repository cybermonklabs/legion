//go:build !testhooks

package storetest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func watchTurns() {}

// RequireWaitWithoutConnection skips t: only a build with testhooks counts the writers that wait in memory.
func RequireWaitWithoutConnection(t testing.TB, _ *store.Store, _ store.Owner, _ string, _ func(ctx context.Context) error) {
	t.Helper()
	t.Skip("the count of the writers that wait in memory is built with the tag testhooks")
}
