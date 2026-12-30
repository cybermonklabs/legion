//go:build testhooks

package envoy

import (
	"time"

	"github.com/sjawhar/envoy/clock"
)

type clientTestHooks struct{}

func (clientTestHooks) transportTimeout(window time.Duration, c clock.Clock, deadline clock.Deadline) time.Duration {
	if c != clock.Real() || !deadline.IsZero() {
		return 0
	}
	return window
}
