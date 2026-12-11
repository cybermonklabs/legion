package testnats

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

// CIRevisions takes intake's CI revisions stream and Dispatch's durable from topology.Declared.
// Both use one replica because the callers run a single-node fixture; every other protocol value,
// including the stream's byte limit and metadata, stays as declared. Declared returns fresh
// configurations, so this adaptation changes no production value or other caller's fixture.
func CIRevisions(t testing.TB) (natsgo.StreamConfig, natsgo.ConsumerConfig) {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Stream == nil || store.Stream.Name != topology.CIRevisionsStream {
			continue
		}
		for _, consumer := range store.Consumers {
			if consumer.Config.Durable == topology.DispatchCIRevisionsDurable {
				stream, durable := *store.Stream, consumer.Config
				stream.Replicas, durable.Replicas = 1, 1
				return stream, durable
			}
		}
	}
	t.Fatalf("topology.Declared holds no stream %s with durable %s", topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable)
	return natsgo.StreamConfig{}, natsgo.ConsumerConfig{}
}
