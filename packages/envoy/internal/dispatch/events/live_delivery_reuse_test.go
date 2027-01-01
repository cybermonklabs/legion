package events

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestAReusedEventIDIsTimedFromItsOwnCommit(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name          string
		deliveryFirst bool
	}{
		{"the commit time first", false},
		{"the delivery first", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newDeliveryRig(t, liveDeliveryBound)
			before := rig.clock.Now()
			rig.writer.Committed(model.Event{ID: 1, Type: "issue.created", CreatedAt: before})
			rig.send(t, stampSendEvery)
			rig.reader.Delivered(DeliveredBus, 1, before, time.Time{}, before.Add(10*time.Millisecond))
			if all, fast := delivered(t, rig.read, DeliveredBus, "+Inf"), delivered(t, rig.read, DeliveredBus, "0.025"); all != 1 || fast != 1 {
				t.Fatalf("before the reset %g deliveries are observed and %g are within 25 ms, want one", all, fast)
			}

			rig.clock.Advance(30 * time.Second)
			reused := rig.clock.Now()
			rig.clock.AwaitArmedAt(t, "the sender's next send", reused.Add(stampSendEvery))
			rig.writer.Committed(model.Event{ID: 1, Type: "issue.created", CreatedAt: reused})
			deliver := func() { rig.reader.Delivered(DeliveredBus, 1, reused, time.Time{}, reused.Add(10*time.Millisecond)) }
			if test.deliveryFirst {
				deliver()
				if got := delivered(t, rig.read, DeliveredBus, "+Inf"); got != 1 {
					t.Errorf("%g deliveries are observed before the reused id's commit time came, want only the first event's", got)
				}
			}
			rig.send(t, stampSendEvery)
			if !test.deliveryFirst {
				deliver()
			}
			if all, fast := delivered(t, rig.read, DeliveredBus, "+Inf"), delivered(t, rig.read, DeliveredBus, "0.025"); all != 2 || fast != 2 {
				t.Errorf("%g deliveries are observed and %g are within 25 ms, want both events' 10 ms deliveries\n%s", all, fast, rig.read.Text(LiveDeliveryMetric))
			}
		})
	}
}
