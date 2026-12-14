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

// Copied buckets are created only on a fixture's connection (bustest.Connect), never by a deployed
// opener. This checks the copies each opener requests, including the census store's background open.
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
