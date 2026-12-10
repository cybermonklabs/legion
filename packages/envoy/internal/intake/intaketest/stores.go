//go:build unix

// Package intaketest is the test support webhook intake's packages share: the stores a test makes
// from stores.Declared on a NATS account of its own, a signed GitHub or Slack request, the example
// hook list, and the rig that runs a receiver and processors on those stores. A test of a package
// under internal/intake takes these rather than writing them again.
package intaketest

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/testnats"
)

// Option changes one setting of the stores a test makes from the declaration, where the
// declared value is a span or a size a test cannot wait out or fill: each names the setting, so a
// row reads as the declaration but for that one.
type Option func(*stores.Store)

// AckWait is each durable's acknowledgement wait, the delivery stream's two and the pending
// stream's one, so a message a killed processor took comes back within the test rather than after
// the declared 30 seconds.
func AckWait(wait time.Duration) Option {
	return func(store *stores.Store) {
		for i := range store.Consumers {
			store.Consumers[i].AckWait = wait
		}
	}
}

// DuplicateWindow is the delivery stream's duplicate window, so a copy sent after the window
// need not wait out the declared 2 minutes.
func DuplicateWindow(window time.Duration) Option {
	return func(store *stores.Store) {
		if store.Stream != nil && store.Stream.Name == bus.IntakeDeliveriesStream {
			store.Stream.Duplicates = window
		}
	}
}

// HeldLimit is the held bucket's byte limit, so a test can fill it.
func HeldLimit(bytes int64) Option {
	return func(store *stores.Store) {
		if store.KeyValue != nil && store.KeyValue.Bucket == bus.IntakeHeldBucket {
			store.KeyValue.MaxBytes = bytes
		}
	}
}

// CIStateLimit is the byte limit of the CI fold's bucket envoy_ci_state, which the rig makes beside
// the declaration's stores (NewRig), so a test can fill it.
func CIStateLimit(bytes int64) Option {
	return func(store *stores.Store) {
		if store.KeyValue != nil && store.KeyValue.Bucket == bus.CIStateBucket {
			store.KeyValue.MaxBytes = bytes
		}
	}
}

// DeliveriesLimit is the delivery stream's byte limit, so a test can fill it to its bytes.
func DeliveriesLimit(bytes int64) Option {
	return func(store *stores.Store) {
		if store.Stream != nil && store.Stream.Name == bus.IntakeDeliveriesStream {
			store.Stream.MaxBytes = bytes
		}
	}
}

// DeliveriesMessages is the delivery stream's message limit, so a test can fill it to its count.
func DeliveriesMessages(n int64) Option {
	return func(store *stores.Store) {
		if store.Stream != nil && store.Stream.Name == bus.IntakeDeliveriesStream {
			store.Stream.MaxMsgs = n
		}
	}
}

// BodiesLimit is the body store's byte limit, so a test can fill it.
func BodiesLimit(bytes int64) Option {
	return func(store *stores.Store) {
		if store.Object != nil && store.Object.Bucket == bus.IntakeBodiesBucket {
			store.Object.MaxBytes = bytes
		}
	}
}

// PendingBodiesLimit is the pending body store's byte limit, so a test can fill it.
func PendingBodiesLimit(bytes int64) Option {
	return func(store *stores.Store) {
		if store.Object != nil && store.Object.Bucket == bus.IntakeCIPendingBodiesBucket {
			store.Object.MaxBytes = bytes
		}
	}
}

// Unacknowledged is route's durable's bound of unacknowledged deliveries, so a test can fill it.
func Unacknowledged(route delivery.Route, n int) Option {
	return func(store *stores.Store) {
		for i := range store.Consumers {
			if store.Consumers[i].Durable == delivery.Durable(route) {
				store.Consumers[i].MaxAckPending = n
			}
		}
	}
}

// testBytes is the byte limit a store the test makes takes in place of a larger declared one: the
// test's server reserves each file store's limit on its disk when the store is made, and the
// declared 27 GiB of each stream, 3,181 MiB of each body store and 2,500 MiB do not fit a test
// machine's, for one row or for the rows that run beside each other. A row that fills a store sets
// its own limit (HeldLimit).
const testBytes = 16 << 20

// withinTheTestServer caps each byte limit of store at testBytes.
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

// MakeStores makes each store stores.Declared names on conn, with one copy, as the test's
// one-server NATS holds, and each byte limit within the test server (testBytes), as
// the hub's topology provisioning makes them, each changed by options after: a stream and its
// durables, a key-value bucket, an object store.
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
