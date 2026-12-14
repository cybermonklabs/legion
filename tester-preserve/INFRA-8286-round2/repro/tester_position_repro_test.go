package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A listener whose census pin moves to another listener stops serving
// envoy_service_durable_ack_floor at once: docs/architecture.md says only the census holder serves
// it, and only while it holds the pin. The former holder is held before its fetch while the
// consumer's leader moves and the other listener gains the pin, then released; once it has
// pulled again (its fetch answered 423, a loss of the hold), it serves no position.
func TestTesterReproFormerHolderServesNoPosition(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	env := []string{bus.ReplicasEnvVar + "=3", config.StreamCensusListIntervalEnvVar + "=2s"}
	a := startCensusListener(t, cluster.URL(), "repro-a", env...)
	url := cluster.Servers[0].URL()
	wire := newCensusWire(t, url, nil)
	wire.caughtUp(t)
	b := startCensusListener(t, cluster.URL(), "repro-b", env...)
	wire.caughtUp(t)
	requireCensusReplicated(t, wire)
	holder, other := censusHolderOf(t, wire, a, b)
	holder.ListReadNow(t)
	if before := servedPositions(t, holder); len(before) == 0 {
		t.Fatalf("the holder %s serves no position after its list read", holder.machineID)
	}
	t.Logf("before the move: holder %s serves %v, other %s serves %v", holder.machineID, servedPositions(t, holder), other.machineID, servedPositions(t, other))

	fetch, _ := holder.Control.HeldAt(t, listenertest.BarrierCensusBeforeFetch)
	otherFrom := other.counted(t)
	seq := other.Control.Seq(t)
	cluster.StepDownConsumer(t, testnats.Connect(t, url), bus.Stream, bus.CensusDurable)
	wire.stored(t)
	other.Control.Await(t, seq, "the other listener's census-after-start report once the consumer's leader moved", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPassed && event.Barrier == listenertest.BarrierCensusAfterStart
	})
	other.awaitCounted(t, otherFrom+1)

	seq = holder.Control.Seq(t)
	holder.Control.Release(t, fetch.ID)
	holder.Control.Await(t, seq, "the former holder to pull again", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPassed && event.Barrier == listenertest.BarrierCensusBeforeFetch
	})
	other.ListReadNow(t)
	former, current := servedPositions(t, holder), servedPositions(t, other)
	t.Logf("after the move: former holder %s serves %v, new holder %s serves %v", holder.machineID, former, other.machineID, current)
	if len(former) != 0 {
		t.Fatalf("the former holder %s still serves the positions %v after its pin moved to %s, which serves %v", holder.machineID, former, other.machineID, current)
	}
}
