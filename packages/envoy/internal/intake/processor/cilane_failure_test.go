//go:build unix

package processor_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/bodies"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/handover"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/pending"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// laneFault is one way the CI lane fails: the rig and the processor's setup it runs on, and the
// fault, made and lifted.
type laneFault struct {
	name  string
	start func(t *testing.T, options ...intaketest.Option) (rig *proctest.Rig, setup proctest.ProcessorSetup, fail, repair func())
}

// laneFaults are the three failures of the lane: a full CI stream (bus.ErrCIStreamFull), a grant
// that really denies the CI subjects (bus.ErrPublishDenied), and a CI stream that does not answer,
// whose publishes a proxy drops so each waits out its bound.
var laneFaults = []laneFault{
	{"a full CI stream", func(t *testing.T, options ...intaketest.Option) (*proctest.Rig, proctest.ProcessorSetup, func(), func()) {
		rig := stateRig(t, options...)
		var repair func()
		return rig, proctest.ProcessorSetup{}, func() { repair = fillCIEvents(t, rig) }, func() { repair() }
	}},
	{"a grant that denies the CI subjects", func(t *testing.T, options ...intaketest.Option) (*proctest.Rig, proctest.ProcessorSetup, func(), func()) {
		rig, granted := proctest.NewGrantedRig(t, natsgrant.IntakeProcessor(), append([]intaketest.Option{intaketest.AckWait(time.Second)}, options...)...)
		denying := natsgrant.IntakeProcessor()
		denying.PublishDeny = []string{bus.CISubjects + ".>"}
		return rig, granted.Setup(proctest.ProcessorSetup{}),
			func() { granted.Regrant(t, denying) },
			func() { granted.Regrant(t, natsgrant.IntakeProcessor()) }
	}},
	{"a CI stream that does not answer", func(t *testing.T, options ...intaketest.Option) (*proctest.Rig, proctest.ProcessorSetup, func(), func()) {
		rig := stateRig(t, options...)
		proxy := proctest.StartWireProxy(t, rig.URL)
		return rig, proctest.ProcessorSetup{URL: proxy.URL()},
			func() {
				proxy.Set(func(msg *natsgo.Msg) bool { return !strings.HasPrefix(msg.Subject, bus.CISubjects+".") }, nil)
			},
			func() { proxy.Set(nil, nil) }
	}},
}

// ciGUIDs is n delivery GUIDs of the row name.
func ciGUIDs(name string, n int) []string {
	guids := make([]string, n)
	for i := range guids {
		guids[i] = fmt.Sprintf("ci-lane-%s-%02d", strings.ReplaceAll(name, " ", "-"), i)
	}
	return guids
}

// The CI lane's state table (R20, and R7's acknowledgement of a delivery that carries CI-lane
// publications): its six runs of ip-v-ci-lane, each with the real publisher on ENVOY_CI_EVENTS
// (proctest.CIEvents), the GitHub and Slack lanes beside it, and the processor on a fake clock, so
// the probe's pace is read on it.
func TestACILaneFailureStopsNoOtherNotification(t *testing.T) {
	t.Parallel()
	for _, fault := range laneFaults {
		t.Run("the lane failed by "+fault.name, func(t *testing.T) {
			t.Parallel()
			laneFailsAndDrains(t, fault)
		})
	}
	t.Run("a full and then a silent pending stream", func(t *testing.T) {
		t.Parallel()
		pendingFullThenSilent(t)
	})
	t.Run("a refused projection beside a valid delivery", func(t *testing.T) {
		t.Parallel()
		refusedBesideValid(t)
	})
	t.Run("a repaired lane with a refused copy and a copy with no pending body", func(t *testing.T) {
		t.Parallel()
		repairedWithGapCopies(t)
	})
	t.Run("a deleted pending durable", func(t *testing.T) {
		t.Parallel()
		deletedDurable(t)
	})
	t.Run("a full pending body store", func(t *testing.T) {
		t.Parallel()
		fullPendingBodies(t)
	})
	t.Run("before the hand-over: no marker and no record", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		p := rig.StartProcessor(t, proctest.ProcessorSetup{})
		d := ciDelivery(t, "ci-lane-before-the-hand-over")
		sendAndAwait(t, rig, rig.StartReceiver(t, intaketest.ReceiverSetup{}), d)
		require.Len(t, ciMessagesOf(t, rig, d.id), 1, "the lane waited for the hand-over")
		awaitCount(t, p.Metrics, pending.PublishedMetric, map[string]string{"kind": d.event}, 1)
		for bucket, key := range map[string]string{bus.WebhookRedeliveryBucket: handover.MarkerKey, bus.IntakeStateBucket: handover.RecordKey} {
			kv, err := rig.JS.KeyValue(bucket)
			require.NoError(t, err)
			_, err = kv.Get(key)
			require.ErrorIs(t, err, natsgo.ErrKeyNotFound, "%s holds %s, so the row is not before the hand-over", bucket, key)
		}
	})
}

// laneFailsAndDrains is the first run: the lane fails by fault while the test sends three times
// the GitHub deliveries the delivery stream holds at its limit, one of them large, and a Slack
// event. Each delivery is acknowledged and gone, with its GitHub-lane envelopes published and no
// held record, and a copy of each is in the pending stream; only the delivery in flight when the
// lane failed tried it, and after that the pending durable tries one copy at most once every
// ProbeInterval on the processor's clock. Once the lane works again, each copy's publication is
// published in the copies' order and counted, the copies are acknowledged and gone, the gauge of
// copies goes from their count back to 0, the large delivery's object of the body store went with
// its processing and its pending body with its copy, and the GitHub durable tries the lane again.
func laneFailsAndDrains(t *testing.T, fault laneFault) {
	const holds = 4
	rig, setup, fail, repair := fault.start(t, intaketest.DeliveriesMessages(holds))
	clk := clocktest.New(time.Now())
	tries := &ciTries{clock: clk}
	setup.Clock, setup.CIPublisher = clk, tries.wrap
	fail()
	p := rig.StartProcessor(t, setup)
	at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	guids := ciGUIDs(fault.name, 3*holds)
	var sent []githubDelivery
	for i, guid := range guids {
		d := ciDelivery(t, guid)
		if i == 2 {
			d = large(t, d)
		}
		sendAndAwait(t, rig, at, d)
		sent = append(sent, d)
		if i == holds {
			sendSlackID(t, at, "Ev"+strings.ReplaceAll(fault.name, " ", ""))
		}
	}
	require.Equal(t, 1, tries.count(), "a delivery after the first failure tried the lane")
	first, firstGUID := tries.try(0)
	require.Equal(t, guids[0], firstGUID)
	copies := awaitCopies(t, rig, len(guids))
	for i, guid := range guids {
		require.True(t, strings.HasPrefix(copies[i].Subject, bus.IntakeCIPendingSubjects+".github."+delivery.Token(guid)+"."), "the copies are not in the deliveries' order: %s", copies[i].Subject)
	}
	awaitCount(t, p.Metrics, pending.PendingCopiesMetric, nil, int64(len(guids)))
	require.Empty(t, rig.HeldKeys(t), "a CI-lane failure wrote the held bucket")
	require.Zero(t, rig.Stored(t))
	var ids []string
	for _, d := range sent {
		ids = append(ids, d.publicationIDs(t)...)
	}
	awaitPublished(t, rig, ids)
	require.True(t, slackPublished(t, rig, "Ev"+strings.ReplaceAll(fault.name, " ", "")), "the Slack event was not published while the CI lane failed")
	awaitObjects(t, rig, 0)
	bodiesHeld := awaitPendingBodies(t, rig, 1)
	require.True(t, strings.HasPrefix(bodiesHeld[0], "github."+delivery.Token(guids[2])+"."+sent[2].digest()+"."), "the pending body %s is not the large copy's", bodiesHeld[0])
	require.Zero(t, intaketest.Count(p.Metrics, pending.PublishedMetric, nil), "a publication the stream did not acknowledge was counted")

	clk.AwaitArmedAt(t, "the probe's pace", first.Add(pending.ProbeInterval))
	require.Equal(t, 1, tries.count(), "the pending durable tried a copy before the probe's pace")
	clk.Advance(pending.ProbeInterval)
	tries.awaitTries(t, 2)
	probe, probeGUID := tries.try(1)
	require.Equal(t, first.Add(pending.ProbeInterval), probe)
	require.Equal(t, guids[0], probeGUID, "the probe did not take the first copy")
	clk.AwaitArmedAt(t, "the next probe", probe.Add(pending.ProbeInterval))
	require.Equal(t, 2, tries.count(), "the lane was tried more than once in a probe's pace")

	repair()
	clk.Advance(pending.ProbeInterval)
	awaitCopies(t, rig, 0)
	awaitCount(t, p.Metrics, pending.PublishedMetric, map[string]string{"kind": cilaneKind(sent[0])}, int64(len(guids)))
	awaitCount(t, p.Metrics, pending.PendingCopiesMetric, nil, 0)
	for guid, n := range ciPublicationsOf(t, rig, guids) {
		require.Equal(t, 1, n, "the copy of %s published %d times", guid, n)
	}
	var order []string
	for _, msg := range rig.CIPublished(t) {
		for _, guid := range guids {
			if strings.Contains(string(msg.Data), `"source_event_id":"`+guid+`"`) {
				order = append(order, guid)
			}
		}
	}
	require.Equal(t, guids, order, "the copies did not publish in their stored order")
	awaitPendingBodies(t, rig, 0)
	require.Equal(t, 2+len(guids), tries.count(), "a copy was tried more than once once the lane worked")

	testwait.Until(t, "the lane restored", func() (int, bool) {
		n := len(intaketest.LinesOf(t, rig.Logs, pending.LaneRestoredLine))
		return n, n >= 1
	})
	after := ciDelivery(t, "ci-lane-"+strings.ReplaceAll(fault.name, " ", "-")+"-after")
	sendAndAwait(t, rig, at, after)
	require.Equal(t, 1, tries.of(after.id), "the GitHub durable did not try the lane again once the copies drained")
	require.Len(t, ciMessagesOf(t, rig, after.id), 1)
	require.Empty(t, copiesOf(t, rig, after.id), "a delivery after the drain was copied")
	require.Zero(t, intaketest.Count(p.Metrics, pending.GapsMetric, nil))
}

// cilaneKind is d's event, the kind its publication is counted under.
func cilaneKind(d githubDelivery) string { return d.event }

// pendingFullThenSilent is the second run: the lane fails, the pending stream holds its test limit
// of copies, and then it does not answer. Each delivery the pending stream refuses as full, and
// then each whose copy it does not store, is acknowledged, counted as its gap and, when full, in
// the count of full stores by store, the first of the run logged at ERROR, and the GitHub and Slack
// lanes published.
func pendingFullThenSilent(t *testing.T) {
	rig := stateRig(t)
	proxy := proctest.StartWireProxy(t, rig.URL)
	fillCIEvents(t, rig)
	setPendingStream(t, rig, func(config *natsgo.StreamConfig) { config.MaxMsgs = 2 })
	p := rig.StartProcessor(t, proctest.ProcessorSetup{URL: proxy.URL(), Clock: clocktest.New(time.Now())})
	at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	guids := ciGUIDs("pending full", 5)
	var ids []string
	for i, guid := range guids {
		if i == 4 {
			proxy.Set(func(msg *natsgo.Msg) bool {
				return !strings.HasPrefix(msg.Subject, bus.IntakeCIPendingSubjects+".github.")
			}, nil)
		}
		d := ciDelivery(t, guid)
		sendAndAwait(t, rig, at, d)
		ids = append(ids, d.publicationIDs(t)...)
	}
	sendSlackID(t, at, "EvPendingFull")
	require.Len(t, pendingCopies(t, rig), 2)
	for _, guid := range guids[2:4] {
		require.Empty(t, copiesOf(t, rig, guid), "a copy the full pending stream refused is held")
	}
	awaitCount(t, p.Metrics, pending.GapsMetric, map[string]string{"reason": pending.PendingFull}, 2)
	awaitCount(t, p.Metrics, processor.StoreFullMetric, map[string]string{"store": bus.IntakeCIPendingStream}, 2)
	awaitCount(t, p.Metrics, pending.GapsMetric, map[string]string{"reason": pending.PendingUnstored}, 1)
	full := gapLines(t, rig, pending.PendingFull)
	require.Len(t, full, 2)
	require.Equal(t, "ERROR", full[0]["level"], "the first write of the run that failed")
	require.Equal(t, guids[2], full[0]["delivery"])
	require.Equal(t, "WARN", full[1]["level"], "a later write of the same run")
	unstored := gapLines(t, rig, pending.PendingUnstored)
	require.Len(t, unstored, 1)
	require.Equal(t, guids[4], unstored[0]["delivery"])
	require.Empty(t, rig.HeldKeys(t))
	awaitPublished(t, rig, ids)
	testwait.Until(t, "the Slack event published", func() (bool, bool) { ok := slackPublished(t, rig, "EvPendingFull"); return ok, ok })
}

// refusedBesideValid is the third run: with the lane working, a delivery whose projection the
// mapper refuses, a workflow_job with no id, and at once a valid delivery. The valid delivery's
// publication is published at once, with no probe, and the refused one is counted as its gap, with
// no try of the lane and no copy.
func refusedBesideValid(t *testing.T) {
	rig := stateRig(t)
	tries := &ciTries{clock: clocktest.New(time.Now())}
	p := rig.StartProcessor(t, proctest.ProcessorSetup{CIPublisher: tries.wrap, Clock: tries.clock})
	at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	refused := refusedProjection(t, "ci-lane-refused-projection")
	valid := ciCaseDelivery(t, "workflow_job-completed", "ci-lane-valid-beside-refused", nil)
	requireStored(t, send(t, at, refused), "the refused delivery")
	requireStored(t, send(t, at, valid), "the valid delivery")
	awaitAcknowledged(t, rig)
	require.Len(t, ciMessagesOf(t, rig, valid.id), 1)
	require.Equal(t, 1, tries.of(valid.id))
	require.Zero(t, tries.of(refused.id), "a projection the mapper refused was tried")
	requireGap(t, rig, p.Metrics, refused.id, pending.ProjectionRefused, "ERROR")
	require.Empty(t, pendingCopies(t, rig), "a refusal of one delivery was copied")
	require.Empty(t, intaketest.LinesOf(t, rig.Logs, pending.LaneFailedLine), "a refusal of one delivery failed the lane")
	awaitCount(t, p.Metrics, pending.PublishedMetric, map[string]string{"kind": valid.event}, 1)
}

// repairedWithGapCopies is the fourth run: while the lane fails, a valid delivery, a delivery whose
// projection the mapper refuses, a large delivery whose pending body the test then deletes, and a
// valid delivery are copied. Once the lane works, the valid copies are published, and the refused
// copy and the copy with no pending body are counted as gaps and acknowledged, no failure of the
// lane.
func repairedWithGapCopies(t *testing.T) {
	rig := stateRig(t)
	repair := fillCIEvents(t, rig)
	clk := clocktest.New(time.Now())
	tries := &ciTries{clock: clk}
	p := rig.StartProcessor(t, proctest.ProcessorSetup{CIPublisher: tries.wrap, Clock: clk})
	at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	first, second := ciDelivery(t, "ci-lane-repaired-first"), ciDelivery(t, "ci-lane-repaired-second")
	refused := refusedProjection(t, "ci-lane-repaired-refused")
	bodiless := large(t, ciDelivery(t, "ci-lane-repaired-bodiless"))
	for _, d := range []githubDelivery{first, refused, bodiless, second} {
		sendAndAwait(t, rig, at, d)
	}
	awaitCopies(t, rig, 4)
	names := awaitPendingBodies(t, rig, 1)
	store, err := bodies.Open(rig.JS, bus.IntakeCIPendingBodiesBucket)
	require.NoError(t, err)
	require.NoError(t, store.Delete(t.Context(), names[0]))
	firstTry, _ := tries.try(0)
	clk.AwaitArmedAt(t, "the probe's pace", firstTry.Add(pending.ProbeInterval))
	repair()
	clk.Advance(pending.ProbeInterval)
	awaitCopies(t, rig, 0)
	require.Equal(t, map[string]int{first.id: 1, second.id: 1, refused.id: 0, bodiless.id: 0}, ciPublicationsOf(t, rig, []string{first.id, second.id, refused.id, bodiless.id}))
	requireGap(t, rig, p.Metrics, refused.id, pending.ProjectionRefused, "ERROR")
	requireGap(t, rig, p.Metrics, bodiless.id, pending.BodyAbsent, "ERROR")
	awaitCount(t, p.Metrics, pending.PublishedMetric, nil, 2)
	require.Len(t, intaketest.LinesOf(t, rig.Logs, pending.LaneFailedLine), 1, "a refused copy or a copy with no pending body failed the lane")
	require.Zero(t, tries.of(refused.id))
	require.Zero(t, tries.of(bodiless.id))
}

// deletedDurable is the fifth run: the pending durable is deleted while the lane fails. Once a
// pull finds it gone, each later delivery is acknowledged, counted as the gap durable_absent and
// logged at ERROR, with no copy made.
func deletedDurable(t *testing.T) {
	rig := stateRig(t)
	fillCIEvents(t, rig)
	clk := clocktest.New(time.Now())
	tries := &ciTries{clock: clk}
	p := rig.StartProcessor(t, proctest.ProcessorSetup{CIPublisher: tries.wrap, Clock: clk})
	at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	sendAndAwait(t, rig, at, ciDelivery(t, "ci-lane-durable-before"))
	awaitCopies(t, rig, 1)
	firstTry, _ := tries.try(0)
	clk.AwaitArmedAt(t, "the probe's pace", firstTry.Add(pending.ProbeInterval))
	require.NoError(t, rig.JS.DeleteConsumer(bus.IntakeCIPendingStream, bus.IntakeCIPendingDurable))
	clk.Advance(pending.ProbeInterval)
	testwait.Until(t, "the pull to find the durable gone", func() (int, bool) {
		n := len(intaketest.LinesOf(t, rig.Logs, pending.DurableAbsentLine))
		return n, n == 1
	})
	copied, err := rig.Conn.SubscribeSync(bus.IntakeCIPendingSubjects + ".github.>")
	require.NoError(t, err)
	defer func() { _ = copied.Unsubscribe() }()
	require.NoError(t, rig.Conn.Flush())
	later := []githubDelivery{ciDelivery(t, "ci-lane-durable-after-1"), ciDelivery(t, "ci-lane-durable-after-2")}
	for _, d := range later {
		sendAndAwait(t, rig, at, d)
	}
	for _, d := range later {
		var found []map[string]any
		for _, line := range gapLines(t, rig, pending.DurableAbsent) {
			if line["delivery"] == d.id {
				found = append(found, line)
			}
		}
		require.Len(t, found, 1, "the delivery %s needing a copy with the durable gone was not logged", d.id)
		require.Equal(t, "ERROR", found[0]["level"])
	}
	awaitCount(t, p.Metrics, pending.GapsMetric, map[string]string{"reason": pending.DurableAbsent}, int64(len(later)))
	require.NoError(t, rig.Conn.Flush())
	queued, _, err := copied.Pending()
	require.NoError(t, err)
	require.Zero(t, queued, "a copy was made after the pull found the durable gone")
	awaitCount(t, p.Metrics, pending.PendingCopiesMetric, nil, 0)
}

// fullPendingBodies is the sixth run: the lane fails, and the harness's large bodies, of 2 MiB and
// 25 MiB in turn, are sent until the pending body store at the test's limit refuses one, and then
// two more. Each delivery whose body did not fit is acknowledged and counted as the gap
// pending_body_full and in the count of full stores of the pending body store, with no copy and no
// pending body left of it; no copy names an object of the body store, and the body store holds what
// it held before the run once the deliveries are processed.
func fullPendingBodies(t *testing.T) {
	rig := stateRig(t, intaketest.BodiesLimit(64<<20), intaketest.PendingBodiesLimit(28<<20))
	fillCIEvents(t, rig)
	p := rig.StartProcessor(t, proctest.ProcessorSetup{Clock: clocktest.New(time.Now())})
	at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	before, err := rig.JS.StreamInfo("OBJ_" + bus.IntakeBodiesBucket)
	require.NoError(t, err)
	sizes := []int{2 << 20, 25 << 20}
	var fitted, refused []githubDelivery
	for i := 0; len(refused) < 3; i++ {
		require.Less(t, i, 8, "the pending body store never filled at its limit")
		d := sized(t, ciDelivery(t, fmt.Sprintf("ci-lane-large-%d", i)), sizes[i%len(sizes)])
		sendAndAwait(t, rig, at, d)
		gaps := intaketest.Count(p.Metrics, pending.GapsMetric, map[string]string{"reason": pending.PendingBodyFull})
		if int(gaps) > len(refused) {
			refused = append(refused, d)
		} else {
			require.Empty(t, refused, "a large body fitted the pending body store after it refused one")
			fitted = append(fitted, d)
		}
	}
	require.NotEmpty(t, fitted, "no large body fitted the pending body store")
	copies := awaitCopies(t, rig, len(fitted))
	pendingNames := awaitPendingBodies(t, rig, len(fitted))
	for _, msg := range copies {
		name := msg.Header.Get(pending.BodyHeader)
		require.Contains(t, pendingNames, name, "the copy %s names no pending body", msg.Subject)
		require.Len(t, strings.Split(name, "."), 5, "the copy %s names %s, not a pending body of its own", msg.Subject, name)
	}
	for _, d := range refused {
		require.Empty(t, copiesOf(t, rig, d.id), "a copy whose body did not fit was made")
	}
	awaitCount(t, p.Metrics, pending.GapsMetric, map[string]string{"reason": pending.PendingBodyFull}, int64(len(refused)))
	awaitCount(t, p.Metrics, processor.StoreFullMetric, map[string]string{"store": bus.IntakeCIPendingBodiesBucket}, int64(len(refused)))
	awaitObjects(t, rig, 0)
	after, err := rig.JS.StreamInfo("OBJ_" + bus.IntakeBodiesBucket)
	require.NoError(t, err)
	require.Equal(t, before.State.Bytes, after.State.Bytes, "the body store holds more than before the run")
	require.Equal(t, before.State.Msgs, after.State.Msgs)
}
