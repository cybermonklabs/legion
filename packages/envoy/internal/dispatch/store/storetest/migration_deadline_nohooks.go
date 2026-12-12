//go:build !testhooks

package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// withTestDeadline answers database as it is: the production build's store has no way to set its
// lock-discipline Deadline (store.Store.SetLockingDeadlineForTest is the testhooks build's alone), so
// a store storetest makes here keeps production's, the zero value.
func withTestDeadline(_ testing.TB, database *store.Store) *store.Store { return database }

// withBuildDeadline is withTestDeadline for a store of a template's build: it answers database as it
// is.
func withBuildDeadline(database *store.Store) *store.Store { return database }
