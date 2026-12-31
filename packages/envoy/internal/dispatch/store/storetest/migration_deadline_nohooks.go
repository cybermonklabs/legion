//go:build !testhooks

package storetest

import (
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func setLockingDeadline(*store.Store, clock.Deadline) {}
