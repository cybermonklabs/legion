package logread

import (
	"errors"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func TestReaderReplacesOnlyInterruptedConsumers(t *testing.T) {
	for _, err := range []error{jetstream.ErrNoHeartbeat, jetstream.ErrConsumerDeleted, jetstream.ErrConsumerNotFound, jetstream.ErrConsumerLeadershipChanged, nats.ErrNoResponders, errDeliveryOrder} {
		if !replaceConsumer(err) {
			t.Errorf("interrupted consumer %v was not replaced", err)
		}
	}
	if replaceConsumer(errors.New("permission denied")) {
		t.Fatal("unrelated error recreates a consumer")
	}
}
