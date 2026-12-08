package integration

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/redeliver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	natsgo "github.com/nats-io/nats.go"
)

// On a three-copy deployment (an in-process three-server cluster, replica count 3), each of the
// five buckets a library opener creates is created at three copies by the opener its program
// calls: interests and role claims (store.Open), sessions (session.OpenSessionRegistry), CI state
// (cistore.Open) and webhook redelivery (redeliver.OpenState). The sixth bucket Envoy opens, the
// listener's spent-proof bucket (bus.DPoPProofBucket), has its opener in cmd/listener and is
// covered by that package's own tests.
func TestEveryBucketIsCreatedAtThreeCopiesOnAThreeCopyDeployment(t *testing.T) {
	t.Parallel()
	const replicas = 3
	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(natsgo.MaxWait(10 * time.Second))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}

	registry, err := store.Open(t.Context(), conn, store.WithReplicas(replicas))
	if err != nil {
		t.Fatalf("open the interest and role registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	sessions, err := session.OpenSessionRegistry(t.Context(), conn, session.WithSessionReplicas(replicas))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	ci, err := cistore.Open(t.Context(), conn, logging.New("test"), cistore.WithReplicas(replicas))
	if err != nil {
		t.Fatalf("open the CI store: %v", err)
	}
	t.Cleanup(ci.StopWatch)
	if _, err := redeliver.OpenState(t.Context(), conn, js, replicas); err != nil {
		t.Fatalf("open the webhook redelivery state: %v", err)
	}

	for _, bucket := range []string{bus.InterestBucket, bus.RoleClaimBucket, bus.SessionBucket, bus.CIStateBucket, bus.WebhookRedeliveryBucket} {
		testnats.AwaitStreamCopies(t, js, "KV_"+bucket, replicas)
	}
}
