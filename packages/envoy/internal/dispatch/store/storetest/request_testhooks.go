//go:build testhooks

package storetest

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// RequestAsOwner carries request viewer settings on owner-authorized connections for differential tests.
func RequestAsOwner(t testing.TB, database *store.Store) *store.Store {
	t.Helper()
	return beside(t, database, store.OpenRequestPoolAsOwnerForTest, func(step func()) { testcleanup.Add(t, step) })
}
