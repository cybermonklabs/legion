//go:build !testhooks

package delivery

import (
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

type windowHooks struct{}

func (*windowHooks) passLoopHooks() duty.WokenHooks { return duty.WokenHooks{} }

func (*windowHooks) hearReadinessRests(*duty.WokenLoop, clock.Clock) {}

func (*windowHooks) heardReadinessAsked(int, time.Time) {}
