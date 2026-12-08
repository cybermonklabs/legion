package events

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type committedObserverKey struct{}

// WithCommittedObserver observes only the events a caller reports after a successful commit.
// The observer runs synchronously and owns its lifetime, including any inherited contexts.
func WithCommittedObserver(ctx context.Context, observe func(int64)) context.Context {
	return context.WithValue(ctx, committedObserverKey{}, observe)
}

// ObserveCommitted reports an existing committed event list. An unobserved context creates
// neither a collector nor a copy of that list.
func ObserveCommitted(ctx context.Context, committed ...model.Event) {
	if observe, ok := ctx.Value(committedObserverKey{}).(func(int64)); ok {
		for _, event := range committed {
			if event.ID != 0 {
				observe(event.ID)
			}
		}
	}
}

// ObserveCommittedID reports the immutable identity a shared producer returns to a waiter.
// Zero is an eventless result, not an unknown audience.
func ObserveCommittedID(ctx context.Context, id int64) {
	if id == 0 {
		return
	}
	if observe, ok := ctx.Value(committedObserverKey{}).(func(int64)); ok {
		observe(id)
	}
}
