//go:build testhooks

package kvwatch

import (
	"context"
	"time"
)

type watcherHooks struct {
	beforeApply func(Read)
	unprobed    bool
}

func WithBeforeApply(before func(Read)) Option {
	return func(w *Watcher) { w.hooks.beforeApply = before }
}

func (h *watcherHooks) scanDelivered(read Read) {
	if h.beforeApply != nil {
		h.beforeApply(read)
	}
}

func (h *watcherHooks) setProbeInterval(interval time.Duration) { h.unprobed = interval == 0 }

func (h *watcherHooks) armProbe(after AfterFunc, interval time.Duration, probe func()) Timer {
	if h.unprobed {
		return nil
	}
	return after(interval, probe)
}

type lastTakeKey struct{}

func beforeLastTake(ctx context.Context) {
	if last, _ := ctx.Value(lastTakeKey{}).(func()); last != nil {
		last()
	}
}
