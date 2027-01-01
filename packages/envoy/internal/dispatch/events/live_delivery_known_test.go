package events

import (
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func TestAKnownCommitTimeOutlastsTheWaitForOne(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	registry := metrics.New()
	delivery := NewLiveDelivery(registry, fake)
	delivery.Listening()
	committed := fake.Now()
	stamp := func(id int64) string {
		return fmt.Sprintf("[[%d,%d,%d]]", committed.UnixMicro(), id, committed.UnixMicro())
	}
	delivery.Heard(stamp(1))
	delivery.Heard(stamp(2))
	fake.Advance(stampWait + 30*time.Second)
	delivery.giveUpOverdue()
	now := fake.Now()
	delivery.Delivered(DeliveredSocket, 1, committed, now.Add(-time.Second), now)
	delivery.Delivered(DeliveredBus, 2, committed, time.Time{}, now)
	fake.Advance(stampWait)
	delivery.giveUpOverdue()

	if got := deliverySample(t, registry, fmt.Sprintf(`%s{path="socket",reason="replay"}`, LiveDeliveryUntimedMetric)); got != 1 {
		t.Errorf("%g socket deliveries are counted as replays, want the one of an event from before its page subscribed", got)
	}
	if got := delivered(t, registry, DeliveredSocket, "+Inf"); got != 0 {
		t.Errorf("%g replays are observed as live deliveries, want none", got)
	}
	if got := deliverySample(t, registry, LiveDeliveryMetric+`_sum{path="bus"}`); got != 90 {
		t.Errorf("the bus deliveries took %g s in all, want the one of 90 s", got)
	}
	for _, path := range DeliveryPaths {
		if got := deliverySample(t, registry, fmt.Sprintf(`%s{path=%q}`, LiveDeliveryUnstampedMetric, string(path))); got != 0 {
			t.Errorf("%g deliveries on the path %s are counted as without a commit time, want none: both times came", got, path)
		}
	}
}

func TestAFullListForgetsATimedEventBeforeOneStillWaitedFor(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	registry := metrics.New()
	delivery := NewLiveDelivery(registry, fake)
	delivery.bound = 2
	delivery.Listening()
	committed := fake.Now()
	stamp := func(id int64) string {
		return fmt.Sprintf("[[%d,%d,%d]]", committed.UnixMicro(), id, committed.UnixMicro())
	}
	delivery.Heard(stamp(1))
	fake.Advance(stampWait + time.Second)
	delivery.giveUpOverdue()

	now := fake.Now()
	delivery.Delivered(DeliveredBus, 2, committed, time.Time{}, now)
	delivery.Heard(stamp(3))
	if len(delivery.events) != 2 || delivery.waiting != 1 {
		t.Errorf("a timed event, one waited for and a third at a bound of 2: %d events and %d deliveries held, want 2 and 1", len(delivery.events), delivery.waiting)
	}
	delivery.Heard(stamp(2))
	if got := deliverySample(t, registry, LiveDeliveryMetric+`_sum{path="bus"}`); got != 61 {
		t.Errorf("the bus delivery took %g s, want the 61 s from its commit", got)
	}
}
