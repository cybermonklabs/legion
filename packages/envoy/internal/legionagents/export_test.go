package legionagents

import (
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

// WrapBucket replaces the bucket's jetstream handle with the one wrap builds over it. The wrapper
// sees the gets and writes the store makes through that handle (bus.KeyValue's GetWithin,
// CreateWithin, UpdateWithin and PutWithin) and a listing's watch, so a test can hold or fail a
// call NATS would answer: two writes that both read before either claims, a write that ends
// partway, a reply held back, or a watch that delivers no key and no end-of-existing-keys marker.
// It does not see CreateWithin's marker probe, an edge handle's GetFromLeader, or a listing's
// ReadStreamState and GetFromLeader, which go through the connection's legacy JetStream context.
func (s *Store) WrapBucket(wrap func(jetstream.KeyValue) jetstream.KeyValue) {
	s.kvMu.Lock()
	defer s.kvMu.Unlock()
	s.kv = bus.NewKeyValue(s.kv.Legacy(), wrap(s.kv.WatchHandle()), s.kv.Streams())
}
