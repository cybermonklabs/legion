//go:build testhooks

package events

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
)

type relayTestHooks struct {
	wakes      func(ctx context.Context)
	aroundPage func() (ended func())
	aroundRead func() (ended func())
	afterRead  func(safe int64, gap Gap)
}

func (h *relayTestHooks) beforePage() (ended func()) { return begun(h.aroundPage) }

func (h *relayTestHooks) beforeRead() (ended func()) { return begun(h.aroundRead) }

func (h *relayTestHooks) runWakes(ctx context.Context, running *duty.Work) {
	if h.wakes != nil {
		running.Go(func() { h.wakes(ctx) })
	}
}

func (h *relayTestHooks) runAfterRead(safe int64, gap Gap) {
	if h.afterRead != nil {
		h.afterRead(safe, gap)
	}
}

func begun(around func() (ended func())) (ended func()) {
	if around != nil {
		if ended := around(); ended != nil {
			return ended
		}
	}
	return func() {}
}
