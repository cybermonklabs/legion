//go:build natslive

package scan_test

import (
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// startSkewed runs a replica's arm on a world of one partition, logging to logs, with partition
// 0's authority pass at its activation alone, through a proxy that moves the time of each
// STREAM.INFO answer it gets by the skew the test sets, and waits until the arm owns the partition.
func startSkewed(t *testing.T, logs *logtest.Recorder) (*world, *replica, *fanouttest.ServerClock) {
	t.Helper()
	w := startWorld(t, 1, fanouttest.Options{})
	cfg := w.config("replica-a", unbounded)
	cfg.Authority.PassEvery = time.Hour
	cfg.Logger = slog.New(logs)
	r := w.startArm(t, 0, cfg)
	server := fanouttest.SkewServerClock(t, r.proxy)
	w.awaitOwned(t, r.Arm, "the arm to own its partition")
	return w, r, server
}

// A replica reads its clock's skew from each STREAM.INFO its owner reads at a stream's leader: the
// leader's time in the answer less the replica's clock at the midpoint of the request. Through a
// proxy that delays each request and each answer by half a second, and with every leader's time
// moved past the replica's by 30 seconds less than half the skew bound, the reading is that skew
// within half of what the delay leaves of the round trip, and no alert is logged. With every
// leader's time behind by 30 seconds more than half the bound, the replica logs one alert naming
// the stream and the skew, and holds nothing.
func TestTheScanReplicasSkewIsTheLeadersTimeLessTheRequestsMidpoint(t *testing.T) {
	var logs logtest.Recorder
	_, r, server := startSkewed(t, &logs)

	below := contracts.ClockSkewBound/2 - 30*time.Second
	server.Set(below)
	r.proxy.SetLatency(fanouttest.SkewLatency)
	fanouttest.AwaitSkew(t, r.ClockSkew(), below)
	r.proxy.SetLatency(0)
	if alerts := fanouttest.ClockSkewAlerts(logs.Records()); len(alerts) != 0 {
		t.Fatalf("the replica alerted %v at a skew of %s, below half the bound", alerts, below)
	}

	past := -(contracts.ClockSkewBound/2 + 30*time.Second)
	server.Set(past)
	alerts := testwait.Until(t, "the replica's alert past half the skew bound", func() ([]store.SkewReading, bool) {
		alerts := fanouttest.ClockSkewAlerts(logs.Records())
		return alerts, len(alerts) > 0
	})
	if alert := alerts[0]; !slices.Contains(fanouttest.SkewedStreams, alert.Stream) || (alert.Skew-past).Abs() > time.Second {
		t.Fatalf("the replica alerted %+v, want a stream of the rig's and a skew within a second of %s", alert, past)
	}
	if err := r.ClockSkew().Held(); err != nil {
		t.Fatalf("the replica holds its writes at a skew of %s, within the bound: %v", past, err)
	}
	if holds := fanouttest.ClockSkewHolds(logs.Records()); len(holds) != 0 {
		t.Fatalf("the replica logged the holds %v at a skew of %s, within the bound", holds, past)
	}
}

// Past the skew bound, the replica logs the hold, naming the stream and the skew, and its owner
// stores nothing: with direct mail and a topic source a registered context owes copies of, its
// connection publishes no copy, marker, state batch, checkpoint, fence version or control record,
// the mailbox holds no copy of either, and the checkpoint stays below both. Once every leader's
// time is back on the replica's, the hold ends, and the mailbox holds one copy of each source, in
// order, after the copy made before the hold, and the checkpoint passes both.
func TestPastTheSkewBoundTheScanReplicaStoresNothingUntilAReadingIsBackWithinIt(t *testing.T) {
	var logs logtest.Recorder
	w, r, server := startSkewed(t, &logs)
	a := w.sessionIn(t, "ses_skew", 0)
	w.register(t, a, ctxN(1), alpha)
	w.awaitMarker(t, a, ctxN(1))
	before := w.directMail(t, a)
	w.awaitCopies(t, "before the hold", a, ctxN(1), before)

	past := contracts.ClockSkewBound + time.Minute
	server.Set(past)
	holds := testwait.Until(t, "the replica's hold past the skew bound", func() ([]store.SkewReading, bool) {
		holds := fanouttest.ClockSkewHolds(logs.Records())
		return holds, len(holds) > 0
	})
	if hold := holds[0]; !slices.Contains(fanouttest.SkewedStreams, hold.Stream) || (hold.Skew-past).Abs() > time.Second {
		t.Fatalf("the replica logged the hold %+v, want a stream of the rig's and a skew within a second of %s", hold, past)
	}
	if reading, _ := r.ClockSkew().Reading(); (reading.Skew - past).Abs() > time.Second {
		t.Fatalf("the replica's skew reads %+v while it holds, want within a second of %s", reading, past)
	}
	fanouttest.AwaitWritesHeld(t, r.proxy, 10*time.Second)

	direct := w.directMail(t, a)
	topic := w.topic(t, alpha)
	w.awaitTaken(t, topic)
	if writes := fanouttest.HeldWrites(r.proxy.TakeSubjects(t)); len(writes) != 0 {
		t.Fatalf("the replica published %v past the skew bound", writes)
	}
	w.requireCopies(t, "past the skew bound", a, ctxN(1), before)
	w.requireCheckpointBelow(t, "past the skew bound", direct)

	server.Set(0)
	testwait.Until(t, "the replica's hold to end", func() (error, bool) {
		err := r.ClockSkew().Held()
		return err, err == nil
	})
	w.awaitCheckpoint(t, 0, topic)
	w.requireCopies(t, "once a reading is back within the skew bound", a, ctxN(1), before, direct, topic)
}
