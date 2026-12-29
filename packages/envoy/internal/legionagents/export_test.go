package legionagents

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

func (s *Store) Get(ctx context.Context, sessionID string) (Agent, error) {
	entry, err := s.Entry(ctx, sessionID)
	if err != nil {
		return Agent{}, err
	}
	return s.WithReplacement(ctx, entry)
}

func (s *Store) WrapBucket(wrap func(nats.KeyValue) nats.KeyValue) {
	s.kvMu.Lock()
	defer s.kvMu.Unlock()
	legacy := wrap(s.kv.Legacy())
	watch := s.kv.WatchHandle()
	if twin, ok := legacy.(interface {
		Watching(jetstream.KeyValue) jetstream.KeyValue
	}); ok {
		watch = twin.Watching(watch)
	}
	s.kv = bus.NewKeyValue(legacy, watch, s.kv.Streams())
}

func (s *Store) WrapWatch(wrap func(jetstream.KeyValue) jetstream.KeyValue) {
	s.kvMu.Lock()
	defer s.kvMu.Unlock()
	s.kv = bus.NewKeyValue(s.kv.Legacy(), wrap(s.kv.WatchHandle()), s.kv.Streams())
}
