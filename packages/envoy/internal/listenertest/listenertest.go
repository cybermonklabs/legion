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

func OpenCIStore(t testing.TB, conn *natsgo.Conn, opts ...cistore.Option) *cistore.Store {
	t.Helper()
	opened, err := cistore.Open(testwait.Context(t), conn, logging.New("listener"), opts...)
	if err != nil {
		t.Fatalf("open the listener's CI store: %v", err)
	}
	t.Cleanup(opened.StopWatch)
	return opened
}

func OpenRoleRegistry(t testing.TB, conn *natsgo.Conn) *store.Registry {
	t.Helper()
	opened, err := store.Open(testwait.Context(t), conn)
	if err != nil {
		t.Fatalf("open the listener's role registry: %v", err)
	}
	t.Cleanup(opened.StopWatch)
	return opened
}

func OpenSessionRegistry(t testing.TB, conn *natsgo.Conn, opts ...session.SessionRegistryOption) *session.SessionRegistry {
	t.Helper()
	opened, err := session.OpenSessionRegistry(testwait.Context(t), conn, opts...)
	if err != nil {
		t.Fatalf("open the listener's session registry: %v", err)
	}
	t.Cleanup(opened.StopWatch)
	return opened
}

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
