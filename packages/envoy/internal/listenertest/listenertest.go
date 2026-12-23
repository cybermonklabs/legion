// Package listenertest stands in for the listener in tests that run without one: it opens the
// listener's buckets, and stores a send on the stream as the listener's keyed send does.
package listenertest

import (
	"context"
	"encoding/json"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// OpenCIStore opens the listener's CI store and stops its watcher when the test ends.
func OpenCIStore(t testing.TB, conn *natsgo.Conn, opts ...cistore.Option) *cistore.Store {
	t.Helper()
	opened, err := cistore.Open(testwait.Context(t), conn, logging.New("listener"), opts...)
	if err != nil {
		t.Fatalf("open the listener's CI store: %v", err)
	}
	t.Cleanup(opened.StopWatch)
	return opened
}

// OpenRoleRegistry opens the listener's interest and role claim buckets and stops their watchers
// when the test ends.
func OpenRoleRegistry(t testing.TB, conn *natsgo.Conn) *store.Registry {
	t.Helper()
	opened, err := store.Open(testwait.Context(t), conn)
	if err != nil {
		t.Fatalf("open the listener's role registry: %v", err)
	}
	t.Cleanup(opened.StopWatch)
	return opened
}

// OpenSessionRegistry opens the listener's session registry and stops its watcher when the test
// ends.
func OpenSessionRegistry(t testing.TB, conn *natsgo.Conn, opts ...session.SessionRegistryOption) *session.SessionRegistry {
	t.Helper()
	opened, err := session.OpenSessionRegistry(testwait.Context(t), conn, opts...)
	if err != nil {
		t.Fatalf("open the listener's session registry: %v", err)
	}
	t.Cleanup(opened.StopWatch)
	return opened
}

// StoreSend publishes send to js as the listener's keyed send stores it: the envelope
// contracts.AgentSendEnvelope builds, under the message ID the listener publishes that envelope's
// dedupe key on its topic with (bus.ForwardMsgID), so JetStream's duplicate window, not the
// caller, decides whether a repeat is a second copy. It answers the envelope and JetStream's
// acknowledgement.
func StoreSend(ctx context.Context, js natsgo.JetStreamContext, send listenerwire.SendRequest) (contracts.Envelope, *natsgo.PubAck, error) {
	item := contracts.AgentSendEnvelope(send.TargetSession, send.IdempotencyKey, contracts.Message{
		Source: send.Source, SourceSession: send.SourceSession, Text: send.Message, Payload: send.Payload,
	})
	data, err := json.Marshal(item)
	if err != nil {
		return item, nil, err
	}
	ack, err := js.Publish(item.Topic, data, natsgo.MsgId(bus.ForwardMsgID(item.DedupeKey, item.Topic)), natsgo.Context(ctx))
	return item, ack, err
}
