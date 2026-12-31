//go:build testhooks

package storetest

import (
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func setLockingDeadline(database *store.Store, end clock.Deadline) {
	database.SetLockingDeadlineForTest(end)
}
