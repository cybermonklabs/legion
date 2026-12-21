//go:build unix

package intaketest

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/testnats"
)

// Delivery is a whole delivery of body from senderID on route, as one attempt of a receiver makes
// it: an attempt id of its own, its received time now, its body's digest and size, and, for a body
// above delivery.InlineLimit, the name of its attempt's object. A row sets its hook and its event.
func Delivery(route delivery.Route, senderID string, body []byte) delivery.Delivery {
	sum := sha256.Sum256(body)
	d := delivery.Delivery{
		Route:    route,
		Attempt:  nuid.Next(),
		SenderID: senderID,
		Received: time.Now(),
		Digest:   hex.EncodeToString(sum[:]),
		Size:     int64(len(body)),
		Body:     body,
	}
	if len(body) > delivery.InlineLimit {
		identity, err := delivery.NewIdentity(route, senderID, d.Digest)
		if err != nil {
			panic(err) // A fixture must describe an identity the receiver can store.
		}
		d.Object = delivery.ObjectName(identity, d.Attempt)
	}
	return d
}

// Identity constructs a validated receipt identity for a test's expected addresses.
func Identity(t testing.TB, route delivery.Route, senderID, digest string) delivery.Identity {
	t.Helper()
	identity, err := delivery.NewIdentity(route, senderID, digest)
	if err != nil {
		t.Fatalf("make the delivery identity: %v", err)
	}
	return identity
}

// Take is n stored deliveries of route, read through route's durable in stream order as the
// processor takes them, none of them acknowledged. Each pull waits with the test's own deadline
// (testnats.Context) for the deliveries it asks, which a test has stored before it takes them.
func Take(t testing.TB, js natsgo.JetStreamContext, route delivery.Route, n int) []*natsgo.Msg {
	t.Helper()
	durable := delivery.Durable(route)
	sub, err := js.PullSubscribe(delivery.Filter(route), durable, natsgo.Bind(bus.IntakeDeliveriesStream, durable))
	if err != nil {
		t.Fatalf("bind the durable %s: %v", durable, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	taken := make([]*natsgo.Msg, 0, n)
	for len(taken) < n {
		batch, err := sub.Fetch(n-len(taken), natsgo.Context(testnats.Context(t)))
		if err != nil {
			t.Fatalf("take %d deliveries through %s, %d taken: %v", n, durable, len(taken), err)
		}
		taken = append(taken, batch...)
	}
	return taken
}
