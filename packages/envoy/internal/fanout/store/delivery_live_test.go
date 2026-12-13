//go:build natslive

package store_test

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestACleanStopHandsBackUncommittedDeliveries(t *testing.T) {
	w := startWorld(t, durable(0))
	w.createDurable(t, 0)
	a, ajs, _ := w.acquire(t, 0, config(0, holderA))
	source := w.source(t, 0)
	msg := pull(t, consumer(t, ajs, 0))
	if err := a.Hold(source, store.Delivery{Ack: msg.Ack, Nak: msg.Nak}); err != nil {
		t.Fatal(err)
	}
	a.Release()
	_, bjs, _ := w.acquire(t, 1, config(0, holderB))
	again, err := consumer(t, bjs, 0).Next(jetstream.FetchMaxWait(5 * time.Second))
	if err != nil {
		t.Fatalf("the next owner did not receive the held delivery before its hour-long acknowledgement wait: %v", err)
	}
	meta, err := again.Metadata()
	if err != nil {
		t.Fatal(err)
	}
	if meta.Sequence.Stream != source || meta.NumDelivered < 2 {
		t.Fatalf("the next owner received source %d delivered %d times, want held source %d delivered again", meta.Sequence.Stream, meta.NumDelivered, source)
	}
	if err := again.DoubleAck(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
}
