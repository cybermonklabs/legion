//go:build !testhooks

package api

import "time"

type suggestionScheduleTestHooks struct{}

func (*suggestionScheduleTestHooks) beforeWait() func(at time.Time, ok bool) { return nil }
