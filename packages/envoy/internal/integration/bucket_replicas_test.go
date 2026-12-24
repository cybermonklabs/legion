package integration

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
)

// On a three-copy deployment (an in-process three-server cluster the provisioning step made at
// three copies), each of the five buckets a library opener opens keeps its three copies once the
// opener its program calls has opened it: interests and role claims (store.Open), sessions
// (session.OpenSessionRegistry), CI state (cistore.Open) and webhook redelivery
// (redeliver.OpenState). No opener makes or changes a bucket, so each opens the provisioning's
// bucket as it is. The sixth bucket Envoy opens, the listener's spent-proof bucket
// (bus.DPoPProofBucket), has its opener in cmd/listener and is covered by that package's own tests.
func TestEveryBucketOpensAtTheProvisionedThreeCopies(t *testing.T) {
	t.Parallel()
	const replicas = 3
	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	if err := bustest.Provision(conn, replicas); err != nil {
		t.Fatalf("provision the cluster at three copies: %v", err)
	}
	js, err := conn.JetStream(natsgo.MaxWait(10 * time.Second))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}

	registry, err := store.Open(t.Context(), conn)
	if err != nil {
		t.Fatalf("open the interest and role registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	sessions, err := session.OpenSessionRegistry(t.Context(), conn)
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	ci, err := cistore.Open(t.Context(), conn, logging.New("test"))
	if err != nil {
		t.Fatalf("open the CI store: %v", err)
	}
	t.Cleanup(ci.StopWatch)
	if _, err := redeliver.OpenState(t.Context(), conn, js); err != nil {
		t.Fatalf("open the webhook redelivery state: %v", err)
	}

	for _, bucket := range []string{bus.InterestBucket, bus.RoleClaimBucket, bus.SessionBucket, bus.CIStateBucket, bus.WebhookRedeliveryBucket} {
		testnats.AwaitStreamCopies(t, js, "KV_"+bucket, replicas)
	}
}
