package legion

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The Legion state intake counts each acknowledgement it sends its durable under
// legion-state-events (delivery.IntakeCounts, through delivery.HeldMessage.Ack): two state messages
// of a project with no Legion setting, which it drops, and one whose payload names no project,
// which does not decode, are each acknowledged once. The count is the three acknowledgements the
// server holds, with nothing pending, and nothing counts terminal or as a give-up.
func TestDispatchCountsEachAcknowledgementOfItsDurables(t *testing.T) {
	t.Parallel()
	r := newIntakeRig(t)
	met := metrics.New()
	r.counts = delivery.NewIntakeCounts(met)
	r.start()
	r.publish("UNSET", change(1, "UNSET-1", moved(changePhase, "design")))
	r.publish("UNSET", change(2, "UNSET-1", moved(changePhase, "build")))
	r.publishMessage("UNSET", map[string]any{"run": rigRun})
	r.settled()

	sample := func(metric, labels string) float64 {
		series := metric + "{" + labels + "}"
		value, served := listenertest.SampleOf(t, string(met.Text(metric)), series)
		if !served {
			t.Fatalf("the intake's registry serves no %s", series)
		}
		return value
	}
	durable := fmt.Sprintf("durable=%q", bus.DispatchLegionStateDurable)
	const want = 3
	acked := testwait.Until(t, "the intake to count its acknowledgements", func() (float64, bool) {
		acked := sample(bus.DurableAcksMetric, durable+`,outcome="acked"`)
		return acked, acked >= want
	})
	if terminal, givenUp := sample(bus.DurableAcksMetric, durable+`,outcome="terminal"`), sample(delivery.IntakeGiveUpsMetric, durable); acked != want || terminal != 0 || givenUp != 0 {
		t.Fatalf("%s counts %v acked, %v terminal and %v given up, want the %d acknowledgements the server holds and nothing else",
			bus.DispatchLegionStateDurable, acked, terminal, givenUp, want)
	}
}
