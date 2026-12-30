//go:build testhooks

package storetest

import (
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func setLockingDeadline(database *store.Store, end clock.Deadline) {
	database.SetLockingDeadlineForTest(end)
}
