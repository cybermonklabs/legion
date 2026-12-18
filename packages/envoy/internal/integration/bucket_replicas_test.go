package integration

import (
	"testing"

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

// On a three-copy deployment (an in-process three-server cluster, replica count 3), each of the
// five buckets a library opener creates is created at three copies by the opener its program
// calls: interests and role claims (store.Open), sessions (session.OpenSessionRegistry), CI state
// (cistore.Open) and webhook redelivery (redeliver.OpenState). The first four are buckets a
// listener copies (bus.CopiedBuckets), which an opener creates only on a fixture's connection
// (bustest.Connect), as here, and never in a deployment, where `envoy-infra buckets` creates them;
// the replica count the opener asks for is the one under test. The sixth bucket Envoy opens, the
// listener's spent-proof bucket (bus.DPoPProofBucket), has its opener in cmd/listener and is
// covered by that package's own tests.
func TestEveryBucketIsCreatedAtThreeCopiesOnAThreeCopyDeployment(t *testing.T) {
	t.Parallel()
	const replicas = 3
	cluster := testnats.StartCluster(t, 3)
	conn := bustest.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	// The wait is the ten seconds every production caller opens its context with
	// (bus.RequestTimeout), a bound of one send, and the context serves the redelivery state's
	// start alone (redeliver.OpenState, bus.EnsureKeyValue): on the three-member cluster that start
	// sends again its lookup, its create and its reads of the bucket's stream when the members
	// leave one unanswered, which never draws an answer later, so a send that waited for the test's
	// deadline would hold the start that long.
	js, err := conn.JetStream(natsgo.MaxWait(bus.RequestTimeout))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	// The reads of the buckets' copies below go through a context of their own, which waits to the
	// test's deadline, so the context above serves the start alone: testnats.AwaitStreamCopies
	// bounds each of its reads by a wait it names, and sends it again.
	checks, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream for the checks: %v", err)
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
		testnats.AwaitStreamCopies(t, checks, "KV_"+bucket, replicas)
	}
}
