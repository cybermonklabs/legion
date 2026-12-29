//go:build unix

package intaketest

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

type Option func(*stores.Store)

func AckWait(wait time.Duration) Option {
	return func(store *stores.Store) {
		for i := range store.Consumers {
			store.Consumers[i].AckWait = wait
		}
	}
}

func DuplicateWindow(window time.Duration) Option {
	return func(store *stores.Store) {
		if store.Stream != nil && store.Stream.Name == bus.IntakeDeliveriesStream {
			store.Stream.Duplicates = window
		}
	}
}

func DeliveriesLimit(bytes int64) Option {
	return func(store *stores.Store) {
		if store.Stream != nil && store.Stream.Name == bus.IntakeDeliveriesStream {
			store.Stream.MaxBytes = bytes
		}
	}
}

func DeliveriesMessages(n int64) Option {
	return func(store *stores.Store) {
		if store.Stream != nil && store.Stream.Name == bus.IntakeDeliveriesStream {
			store.Stream.MaxMsgs = n
		}
	}
}

func BodiesLimit(bytes int64) Option {
	return func(store *stores.Store) {
		if store.Object != nil && store.Object.Bucket == bus.IntakeBodiesBucket {
			store.Object.MaxBytes = bytes
		}
	}
}

func Unacknowledged(route delivery.Route, n int) Option {
	return func(store *stores.Store) {
		for i := range store.Consumers {
			if store.Consumers[i].Durable == delivery.Durable(route) {
				store.Consumers[i].MaxAckPending = n
			}
		}
	}
}

const testBytes = 16 << 20

func withinTheTestServer(store *stores.Store) {
	limit := func(declared *int64) {
		if *declared > testBytes {
			*declared = testBytes
		}
	}
	switch {
	case store.Stream != nil:
		limit(&store.Stream.MaxBytes)
	case store.KeyValue != nil:
		limit(&store.KeyValue.MaxBytes)
	case store.Object != nil:
		limit(&store.Object.MaxBytes)
	}
}

func MakeStores(t testing.TB, conn *natsgo.Conn, options ...Option) {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	declared := stores.Declared(1)
	if len(declared) == 0 {
		t.Fatal("stores.Declared names no store")
	}
	for _, store := range declared {
		withinTheTestServer(&store)
		for _, option := range options {
			option(&store)
		}
		switch {
		case store.Stream != nil:
			testnats.CreateStreamOn(t, conn, *store.Stream)
			for _, consumer := range store.Consumers {
				if _, err := js.AddConsumer(store.Stream.Name, &consumer); err != nil {
					t.Fatalf("make the durable %s of %s: %v", consumer.Durable, store.Stream.Name, err)
				}
			}
		case store.KeyValue != nil:
			testnats.CreateKeyValueOn(t, conn, store.KeyValue)
		case store.Object != nil:
			testnats.CreateObjectStoreOn(t, conn, store.Object)
		default:
			t.Fatalf("the declaration's store %s is neither a stream, a bucket nor an object store", store.Name)
		}
	}
}
