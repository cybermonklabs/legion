package events

import (
	"context"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestCommittedObserversAreRequestLocal(t *testing.T) {
	t.Parallel()
	var first, second []int64
	one := WithCommittedObserver(context.Background(), func(id int64) { first = append(first, id) })
	two := WithCommittedObserver(context.Background(), func(id int64) { second = append(second, id) })
	ObserveCommitted(one, model.Event{ID: 1}, model.Event{ID: 2})
	ObserveCommitted(two, model.Event{ID: 3})
	ObserveCommitted(context.Background(), model.Event{ID: 4})
	if !slices.Equal(first, []int64{1, 2}) || !slices.Equal(second, []int64{3}) {
		t.Fatalf("request observations crossed: %v, %v", first, second)
	}
}
