//go:build unix

package intaketest

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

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
		identity, err := d.Identity()
		if err != nil {
			panic(err)
		}
		d.Object = delivery.ObjectName(identity, d.Attempt)
	}
	return d
}

func Identity(t testing.TB, d delivery.Delivery) delivery.Identity {
	t.Helper()
	identity, err := d.Identity()
	if err != nil {
		t.Fatalf("make the delivery identity: %v", err)
	}
	return identity
}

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
