package kvwatch_test

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// TestAReadHoldsAWindowKeyOnlyAnotherWriterWrote's order on a real three-member cluster, with the
// bucket's stream on all three: the watcher reads through one member and the other listener
// writes through another. The first window write waits until the consumer's leader reports its
// pause applied: the cluster's pause reply alone acknowledges only a metadata proposal. The read's
// stream read and its read of the newest record are the stream leader's, which answers whichever
// member the request reaches, so the read completes holding K, written only by the other listener.
func TestAReadOnAClusterHoldsAWindowKeyOnlyAnotherWriterWrote(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	cluster.AwaitReady(t)
	kv := clusterBucket(t, cluster.Servers[0].URL())
	other := clusterBucket(t, cluster.Servers[1].URL())
	readHoldsAWindowKeyOnlyAnotherWriterWrote(t, kv, other)
}

// clusterBucket opens the test bucket, with its stream on three members, on the connection of a
// bus client of its own to uri. A cluster's client keeps the wall clock, and its requests, its
// start and the bounds of its bucket reads wait to the test's give-up
// (bustest.AnsweredOnTheWallClock); the bucket's create waits as long as the test's own waits do
// (testnats.MaxWait).
func clusterBucket(t *testing.T, uri string) bus.KeyValue {
	t.Helper()
	conn := bustest.Client(t, uri, bustest.AnsweredOnTheWallClock(t)...).Connection()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := bus.EnsureKeyValue(t.Context(), conn, js, &natsgo.KeyValueConfig{Bucket: testBucketName, Replicas: 3, Storage: natsgo.MemoryStorage})
	if err != nil {
		t.Fatalf("bucket: %v", err)
	}
	return kv
}
