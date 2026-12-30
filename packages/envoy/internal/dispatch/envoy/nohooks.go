//go:build !testhooks

package envoy

import (
	"time"

	"github.com/sjawhar/envoy/clock"
)

type clientTestHooks struct{}

func (clientTestHooks) transportTimeout(window time.Duration, _ clock.Clock, _ clock.Deadline) time.Duration {
	return window
}
