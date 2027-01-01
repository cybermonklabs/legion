//go:build testhooks

package events

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestStreamDropsASubscriberThatCannotKeepUp(t *testing.T) {
	t.Parallel()
	const buffer = 8
	stream := NewStream[model.Event]()
	subscription, cancel := stream.Subscribe(buffer)
	defer cancel()

	for sequence := 1; sequence <= buffer+1; sequence++ {
		stream.Publish(model.Event{Seq: sequence})
	}
	if count := stream.SubscriberCount(); count != 0 {
		t.Fatalf("subscriber count after overflow = %d, want 0", count)
	}
	for sequence := 1; sequence <= buffer; sequence++ {
		event, open := <-subscription
		if !open || event.Seq != sequence {
			t.Fatalf("event %d = %#v (open=%t), want the buffered events in order", sequence, event, open)
		}
	}
	if _, open := <-subscription; open {
		t.Fatal("overflowed subscriber remained open")
	}
}

func TestStreamBuffersAsManyValuesAsItsSubscriberAsked(t *testing.T) {
	t.Parallel()
	stream := NewStream[int]()
	small, cancelSmall := stream.Subscribe(1)
	defer cancelSmall()
	large, cancelLarge := stream.Subscribe(4)
	defer cancelLarge()

	for value := 1; value <= 4; value++ {
		stream.Publish(value)
	}
	if count := stream.SubscriberCount(); count != 1 {
		t.Fatalf("subscriber count after a burst of 4 = %d, want the 4-slot subscriber alone", count)
	}
	if value, open := <-small; !open || value != 1 {
		t.Fatalf("1-slot subscriber received %d (open=%t), want 1 before it was dropped", value, open)
	}
	if _, open := <-small; open {
		t.Fatal("1-slot subscriber remained open after the burst overflowed it")
	}
	for want := 1; want <= 4; want++ {
		if value := <-large; value != want {
			t.Fatalf("4-slot subscriber received %d, want %d", value, want)
		}
	}
}

func TestStreamCloseAllEndsEverySubscription(t *testing.T) {
	t.Parallel()
	stream := NewStream[model.Event]()
	first, cancelFirst := stream.Subscribe(1)
	defer cancelFirst()
	second, cancelSecond := stream.Subscribe(1)
	defer cancelSecond()
	if count := stream.SubscriberCount(); count != 2 {
		t.Fatalf("subscriber count = %d, want 2", count)
	}

	stream.CloseAll()

	for name, subscription := range map[string]<-chan model.Event{"first": first, "second": second} {
		if _, open := <-subscription; open {
			t.Fatalf("%s subscription stayed open after CloseAll", name)
		}
	}
	if count := stream.SubscriberCount(); count != 0 {
		t.Fatalf("subscriber count after CloseAll = %d, want 0", count)
	}
}
