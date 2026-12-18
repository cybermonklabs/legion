//go:build !testhooks

package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// withTestDeadline answers database as it is: the production build's store has no lock-discipline
// deadline to set (store.Store.SetLockingDeadlineForTest is the testhooks build's alone). The
// testhooks build's twin sets it to the moment t's waits give up.
func withTestDeadline(_ testing.TB, database *store.Store) *store.Store { return database }

// withBuildDeadline answers database as it is, as withTestDeadline does.
func withBuildDeadline(database *store.Store) *store.Store { return database }
