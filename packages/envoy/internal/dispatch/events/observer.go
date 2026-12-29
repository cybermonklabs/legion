package events

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type committedObserverKey struct{}

func WithCommittedObserver(ctx context.Context, observe func(int64)) context.Context {
	return context.WithValue(ctx, committedObserverKey{}, observe)
}

func ObserveCommitted(ctx context.Context, committed ...model.Event) {
	if observe, ok := ctx.Value(committedObserverKey{}).(func(int64)); ok {
		for _, event := range committed {
			if event.ID != 0 {
				observe(event.ID)
			}
		}
	}
}

func ObserveCommittedID(ctx context.Context, id int64) {
	if id == 0 {
		return
	}
	if observe, ok := ctx.Value(committedObserverKey{}).(func(int64)); ok {
		observe(id)
	}
}
