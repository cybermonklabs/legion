//go:build testhooks

package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func withTestDeadline(t testing.TB, database *store.Store) *store.Store {
	database.SetLockingDeadlineForTest(clock.DeadlineAt(testwait.GiveUpAt(t)))
	return database
}

func withBuildDeadline(database *store.Store) *store.Store {
	database.SetLockingDeadlineForTest(clock.DeadlineAt(testwait.MainGiveUpAt()))
	return database
}
