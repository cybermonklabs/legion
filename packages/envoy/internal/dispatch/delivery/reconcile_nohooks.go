//go:build !testhooks

package delivery

import "time"

type reconcileHooks struct{}

func (reconcileHooks) afterRepairLimit(limit time.Duration) time.Duration { return limit }
