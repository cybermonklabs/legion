package outbox

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func zzMeter(scene *laneScene) {
	scene.outbox.deps.SendTimes = NewSendTimes(scene.registry)
	scene.outbox.deps.EventsPublished = scene.registry.NewCounter(EventsPublishedMetric, "the events the outbox published")
}

func zzCounts(t *testing.T, scene *laneScene) (times, session, events float64) {
	t.Helper()
	times, _, _ = sendSeries(t, scene.registry, sendOwnerTopic, "1")
	session, _, _ = sendSeries(t, scene.registry, sendSession, "1")
	return times, session, publishedTotal(t, scene.registry)
}

func zzWant(t *testing.T, scene *laneScene, what string, events int) {
	t.Helper()
	times, session, published := zzCounts(t, scene)
	t.Logf("%s: events=%d send times under owner_topic=%v, under session=%v, published total=%v", what, events, times, session, published)
	if want := float64(events * len(laneSubjects())); times != want || session != 0 {
		t.Errorf("%s: %v send times under owner_topic and %v under session, want %v (one for each topic of each event) and 0", what, times, session, want)
	}
	if published != float64(events) {
		t.Errorf("%s: envoy_dispatch_outbox_events_published_total = %v, want %d", what, published, events)
	}
}

func zzDrain(t *testing.T, scene *laneScene) {
	t.Helper()
	for range 10 {
		if unpublishedCount(t, scene.database) == 0 {
			return
		}
		scene.makeDue(t)
		scene.scan(t).await(t)
	}
	t.Fatalf("%d events stay unpublished", unpublishedCount(t, scene.database))
}

// A window of 200 events gives each event's topics one send time each and adds each event once to
// the count of published events, as sending one at a time does.
func TestZZAWindowCountsEachEventOnceAsOneAtATimeDoes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		window int
	}{{"one at a time", 1}, {"a window of 200", 200}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			scene := newLaneScene(t)
			scene.outbox.deps.LaneWindow = row.window
			zzMeter(scene)
			written := scene.append(t, 200, 0, 0, 0)
			zzDrain(t, scene)
			scene.assertStored(t, written, "")
			calls, singles := scene.publisher.snapshot()
			batched := 0
			for _, call := range calls {
				batched += call.outcome.Stored
			}
			t.Logf("batches %d covering %d sends, one at a time %d", len(calls), batched, len(singles))
			if row.window == 1 && len(calls) != 0 || row.window == 200 && (batched != 400 || len(singles) != 0) {
				t.Fatalf("a window of %d made %d batches covering %d sends and %d single ones", row.window, len(calls), batched, len(singles))
			}
			zzWant(t, scene, row.name, 200)
			scene.scan(t).await(t)
			zzWant(t, scene, row.name+", after a scan with nothing to send", 200)
		})
	}
}

// A batch that stops in the middle, whose rest goes again one at a time, counts no event twice and
// none too few.
func TestZZAStoppedWindowCountsEachEventOnce(t *testing.T) {
	t.Parallel()
	t.Run("the 5th message lost on the way", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t)
		zzMeter(scene)
		scene.publisher.firstGate = make(chan struct{})
		written := scene.append(t, 20, 0, 0, 0)
		held := scene.proxy.Withhold(laneSubjects()[0], "lane-event-005-only")
		defer held.Drop()
		run := scene.scanHandingOff(t, 40, held)
		testwait.Receive(t, "the 5th event's legacy send withheld", held.Held())
		call := scene.firstBatch(t, run)
		if !errors.Is(call.outcome.Err, bus.ErrBatchStopped) || call.outcome.Stored > 8 || call.outcome.Sent < 16 {
			t.Fatalf("the batch that lost the 5th = %+v, want stopped with the 8th event handed off", call.outcome)
		}
		held.Drop()
		scene.publisher.releaseFirst()
		run.await(t)
		scene.assertStored(t, written, "")
		_, singles := scene.publisher.snapshot()
		t.Logf("stopped batch: Sent=%d Stored=%d, sent again one at a time %d", call.outcome.Sent, call.outcome.Stored, len(singles))
		zzWant(t, scene, "after the stopped batch's rest", 20)
	})
	t.Run("the stream refuses the 5th", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t)
		zzMeter(scene)
		written := scene.append(t, 20, 0, 5, 0)
		zzRefuseLarge(t, scene, 4096)
		run := scene.scanHandingOff(t, 40)
		if call := scene.firstBatch(t, run); !errors.Is(call.outcome.Err, bus.ErrBatchStopped) {
			t.Fatalf("the batch the stream refused part-way = %+v, want stopped", call.outcome)
		}
		run.await(t)
		scene.assertStored(t, written[:4], "")
		zzWant(t, scene, "with the 5th refused and the rest waiting", 4)
		zzRefuseLarge(t, scene, -1)
		zzDrain(t, scene)
		scene.assertStored(t, written, "")
		zzWant(t, scene, "once the stream takes it", 20)
	})
	t.Run("the commit's answer lost", func(t *testing.T) {
		t.Parallel()
		acknowledgements := clocktest.New(time.Now())
		scene := newLaneScene(t, bus.WithPublishAcknowledgementClock(acknowledgements))
		zzMeter(scene)
		written := scene.append(t, 20, 0, 0, 0)
		held := scene.proxy.WithholdPublishAck(bus.Stream, 40)
		defer held.Release()
		run := scene.scan(t)
		testwait.Receive(t, "the commit's answer withheld after the stream stored all 40", held.Held())
		expireAcknowledgement(t, acknowledgements, "the commit's acknowledgement wait")
		run.await(t)
		times, _, published := zzCounts(t, scene)
		t.Logf("with the commit's answer lost: %v send times, %v published", times, published)
		if want := 2 * published; times < want || times > want+1 {
			t.Errorf("%v send times for %v published events, want two for each and at most one of an event half answered", times, published)
		}
		held.Release()
		zzDrain(t, scene)
		scene.assertStored(t, written, "")
		times, _, published = zzCounts(t, scene)
		t.Logf("once sent again: %v send times, %v published", times, published)
		if published != 20 {
			t.Errorf("published total = %v, want 20", published)
		}
		if times < 40 || times > 41 {
			t.Errorf("%v send times, want 40, or 41 where one topic of a half-answered event went again", times)
		}
	})
}

func zzRefuseLarge(t *testing.T, scene *laneScene, size int32) {
	t.Helper()
	bustest.SetStreamMaxMsgSize(t, scene.conn, size)
}
