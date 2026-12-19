package integration

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/censusstate"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
)

// On a three-copy deployment (an in-process three-server cluster, replica count 3), each of the
// eight buckets a library opener creates is created at three copies by the opener its program
// calls: interests and role claims (store.Open), sessions (session.OpenSessionRegistry), known
// sessions (session.OpenKnownSessions), the Legion agent registry (legionagents.Open), CI state
// (cistore.Open), webhook redelivery (redeliver.OpenState) and the census bucket
// (censusstate.Store.Open). The interests, role claims, sessions, known sessions and CI state are
// buckets a listener copies (bus.CopiedBuckets), which an opener creates only on a fixture's
// connection (bustest.Connect), as here, and never in a deployment, where `envoy-infra buckets`
// creates them; the replica count the opener asks for is the one under test. The ninth bucket
// Envoy opens, the listener's spent-proof bucket (bus.DPoPProofBucket), has its opener in
// cmd/listener and is covered by that package's own tests.
func TestEveryBucketIsCreatedAtThreeCopiesOnAThreeCopyDeployment(t *testing.T) {
	t.Parallel()
	const replicas = 3
	cluster := testnats.StartCluster(t, 3)
	conn := bustest.Connect(t, cluster.URL())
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
	// The known-session store and the census store open their buckets in the background where a
	// first attempt does not (each logs it): the copies are awaited below either way.
	known, err := session.OpenKnownSessions(t.Context(), conn, session.WithKnownSessionReplicas(replicas))
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	if _, err := legionagents.Open(t.Context(), conn, legionagents.WithReplicas(replicas)); err != nil {
		t.Fatalf("open the Legion agent registry: %v", err)
	}
	ci, err := cistore.Open(t.Context(), conn, logging.New("test"), cistore.WithReplicas(replicas))
	if err != nil {
		t.Fatalf("open the CI store: %v", err)
	}
	t.Cleanup(ci.StopWatch)
	if _, err := redeliver.OpenState(t.Context(), conn, js, replicas); err != nil {
		t.Fatalf("open the webhook redelivery state: %v", err)
	}
	census, err := censusstate.New(conn, censusstate.WithReplicas(replicas))
	if err != nil {
		t.Fatalf("build the census store: %v", err)
	}
	t.Cleanup(census.StopWatch)
	census.Open(t.Context())

	for _, bucket := range []string{bus.InterestBucket, bus.RoleClaimBucket, bus.SessionBucket, bus.KnownSessionBucket, bus.LegionAgentBucket, bus.CIStateBucket, bus.WebhookRedeliveryBucket, bus.CensusBucket} {
		testnats.AwaitStreamCopies(t, js, "KV_"+bucket, replicas)
	}
}
