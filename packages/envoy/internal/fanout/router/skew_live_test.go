//go:build natslive

package router_test

import (
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// startSkewed runs a replica's read-once arm on a world of one partition, logging to logs, with
// partition 0's authority pass at its activation alone, through a proxy that moves the time of
// each STREAM.INFO answer it gets by the skew the test sets, and waits until the arm runs the
// router and owns the partition.
func startSkewed(t *testing.T, logs *logtest.Recorder) (*world, *router.Arm, *running, *fanouttest.ServerClock) {
	t.Helper()
	w := startWorld(t, 1, fanouttest.Options{})
	cfg := w.config("replica-a")
	cfg.Authority.PassEvery = time.Hour
	cfg.Logger = slog.New(logs)
	arm, r := w.startArm(t, 0, cfg)
	server := fanouttest.SkewServerClock(t, r.proxy)
	testwait.Until(t, "the arm to run the router and own its partition", func() (string, bool) {
		routing, owned := arm.Routing(), arm.Owned()
		return fmt.Sprintf("routing %t, owning %v", routing, owned), routing && slices.Equal(owned, []uint32{0})
	})
	return w, arm, r, server
}

// A replica of the read-once arm reads its clock's skew from each STREAM.INFO its router and owner
// read at a stream's leader: the leader's time in the answer less the replica's clock at the
// midpoint of the request. Through a proxy that delays each request and each answer by half a
// second, and with every leader's time moved past the replica's by 30 seconds less than half the
// skew bound, the reading is that skew within half of what the delay leaves of the round trip, and
// no alert is logged. With every leader's time behind by 30 seconds more than half the bound, the
// replica logs one alert naming the stream and the skew, and holds nothing.
func TestTheRouterReplicasSkewIsTheLeadersTimeLessTheRequestsMidpoint(t *testing.T) {
	var logs logtest.Recorder
	_, arm, r, server := startSkewed(t, &logs)

	below := contracts.ClockSkewBound/2 - 30*time.Second
	server.Set(below)
	r.proxy.SetLatency(fanouttest.SkewLatency)
	fanouttest.AwaitSkew(t, arm.ClockSkew(), below)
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
	if err := arm.ClockSkew().Held(); err != nil {
		t.Fatalf("the replica holds its writes at a skew of %s, within the bound: %v", past, err)
	}
	if holds := fanouttest.ClockSkewHolds(logs.Records()); len(holds) != 0 {
		t.Fatalf("the replica logged the holds %v at a skew of %s, within the bound", holds, past)
	}
}

// Past the skew bound, the read-once replica logs the hold, naming the stream and the skew, and
// neither its router nor its owner stores anything: with direct mail and a topic source a
// registered context owes copies of, its connection publishes no copy, marker, state batch,
// checkpoint, fence version or control record through three checkpoint intervals, only reads,
// routes and their answers, the mailbox holds no copy of either source, and neither the owner's
// checkpoint nor the router's passes the first: the router's commit step waits on the owner's
// held checkpoint, so it may route neither source while the hold lasts. Once every leader's time
// is back on the replica's, the hold ends, the mailbox holds one copy of each source, in order,
// after the copy made before the hold, and the router's checkpoint passes both.
func TestPastTheSkewBoundTheRouterReplicaStoresNothingUntilAReadingIsBackWithinIt(t *testing.T) {
	var logs logtest.Recorder
	w, arm, r, server := startSkewed(t, &logs)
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
	if reading, _ := arm.ClockSkew().Reading(); (reading.Skew - past).Abs() > time.Second {
		t.Fatalf("the replica's skew reads %+v while it holds, want within a second of %s", reading, past)
	}
	routes := []string{router.RoutePrefix, store.InboxPrefix}
	fanouttest.AwaitWritesHeld(t, r.proxy, 10*time.Second, routes...)

	direct := w.directMail(t, a)
	topic := w.topic(t, alpha)
	testwait.Span(t, 3*store.CheckpointEvery, "the proof is an absence of writes past the bound: no later state reaches it, since the router, "+
		"whose commit step waits on the owner's held checkpoint, may route neither source until the hold ends, so the test watches "+
		"the connection for three checkpoint intervals, in each of which the router asks the owner for a checkpoint again")
	if writes := fanouttest.HeldWrites(r.proxy.TakeSubjects(t), routes...); len(writes) != 0 {
		t.Fatalf("the replica published %v past the skew bound", writes)
	}
	w.requireCopies(t, "past the skew bound", a, ctxN(1), before)
	for _, slot := range []uint32{0, listenerwire.RouterSlot} {
		if got := w.checkpointOf(t, slot); got >= direct {
			t.Fatalf("past the skew bound the checkpoint %s is at %d, want it below %d", listenerwire.CheckpointKey(slot), got, direct)
		}
	}

	server.Set(0)
	testwait.Until(t, "the replica's hold to end", func() (error, bool) {
		err := arm.ClockSkew().Held()
		return err, err == nil
	})
	w.awaitCheckpoint(t, listenerwire.RouterSlot, topic)
	w.requireCopies(t, "once a reading is back within the skew bound", a, ctxN(1), before, direct, topic)
}
