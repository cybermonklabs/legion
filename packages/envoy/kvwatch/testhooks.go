//go:build testhooks

package kvwatch

import "context"

type watcherHooks struct {
	beforeApply func(Read)
}

func WithBeforeApply(before func(Read)) Option {
	return func(w *Watcher) { w.hooks.beforeApply = before }
}

func (h *watcherHooks) scanDelivered(read Read) {
	if h.beforeApply != nil {
		h.beforeApply(read)
	}
}

type lastTakeKey struct{}

func beforeLastTake(ctx context.Context) {
	if last, _ := ctx.Value(lastTakeKey{}).(func()); last != nil {
		last()
	}
}
