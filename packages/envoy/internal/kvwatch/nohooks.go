//go:build !testhooks

package kvwatch

import (
	"context"
	"time"
)

type watcherHooks struct{}

func (*watcherHooks) scanDelivered(Read) {}

func (*watcherHooks) setProbeInterval(time.Duration) {}

func (*watcherHooks) armProbe(after AfterFunc, interval time.Duration, probe func()) Timer {
	return after(interval, probe)
}

func beforeLastTake(context.Context) {}
