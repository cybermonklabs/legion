//go:build odatrace

package topology_test

import (
	"context"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

// The metadata leader is held before it applies the lowering, which the other two members apply and answer.
// Until the hold ends, it refuses the raise by the limits that it has applied itself.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook), a process-wide CompareAndSwap that refuses a second test hooking the server at once.
func TestForcedOrderARaiseIsSentAgainUntilTheMetadataLeaderCountsTheLowerLimit(t *testing.T) {
	h, stores, metaLeader := startRaiseHub(t)
	requireRaiseAloneRefused(t, h.api, stores)
	const parked, decoy = "PARKED", "decoy"
	h.cluster.CreateStream(t, nats.StreamConfig{Name: parked, Subjects: []string{"parked.>"}, Storage: nats.FileStorage, Replicas: 3})
	h.cluster.AwaitMetaApplied(t)
	hooks := testnats.Hook(t)
	hold := hooks.Hold(testnats.MetaApply, testnats.OnServer(h.cluster.Servers[metaLeader]), testnats.Stream(parked), testnats.Consumer(decoy))
	go func() {
		_, _ = h.admin.AddConsumer(parked, &nats.ConsumerConfig{Durable: decoy, AckPolicy: nats.AckExplicitPolicy})
	}()
	t.Logf("held %s", hold.Reached(t))

	refused := 0
	requireLoweredAndRaised(t, requestFunc(func(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
		reply, err := h.api.RequestWithContext(ctx, subject, data)
		if err == nil && subject == "$JS.API.STREAM.UPDATE.RAISED" && strings.Contains(string(reply.Data), "insufficient storage resources available") {
			refused++
			hold.Release()
		}
		return reply, err
	}), stores)
	if refused == 0 {
		t.Fatal("control: the hub took the raise while its metadata leader was held before the lowering")
	}
}
