//go:build unix

package processor_test

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/bodies"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/pending"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// gapRow makes the fault of one gap reason for the delivery it answers, sent and acknowledged,
// and answers the processor that met it.
type gapRow func(t *testing.T, rig *proctest.Rig, guid string) *proctest.Processor

// failedLane is a processor whose CI lane fails, ENVOY_CI_EVENTS being full, on a fake clock, with
// each try of its lane recorded.
type failedLane struct {
	*proctest.Processor
	clk    *clocktest.Fake
	tries  *ciTries
	repair func()
}

// startFailedLane starts a failedLane on rig, through url where it is not empty.
func startFailedLane(t *testing.T, rig *proctest.Rig, url string) failedLane {
	t.Helper()
	repair := fillCIEvents(t, rig)
	clk := clocktest.New(time.Now())
	tries := &ciTries{clock: clk}
	p := rig.StartProcessor(t, proctest.ProcessorSetup{Clock: clk, URL: url, CIPublisher: tries.wrap})
	return failedLane{Processor: p, clk: clk, tries: tries, repair: repair}
}

// repairAndProbe lifts the lane's fault once the pending durable waits for the probe's pace after
// the lane's first try, and moves the clock to the probe's try.
func (f failedLane) repairAndProbe(t *testing.T) {
	t.Helper()
	first, _ := f.tries.try(0)
	f.clk.AwaitArmedAt(t, "the probe's pace", first.Add(pending.ProbeInterval))
	f.repair()
	f.clk.Advance(pending.ProbeInterval)
}

// gapRows are the rows of TestEveryCIGapReasonIsCountedAndLogged, by reason.
var gapRows = map[string]gapRow{
	pending.TooLarge: func(t *testing.T, rig *proctest.Rig, guid string) *proctest.Processor {
		info, err := rig.JS.StreamInfo(bus.CIEventsStream)
		require.NoError(t, err)
		config := info.Config
		config.MaxMsgSize = 64
		_, err = rig.JS.UpdateStream(&config)
		require.NoError(t, err)
		p := rig.StartProcessor(t, proctest.ProcessorSetup{})
		sendAndAwait(t, rig, rig.StartReceiver(t, intaketest.ReceiverSetup{}), ciDelivery(t, guid))
		return p
	},
	pending.BadSubject: func(t *testing.T, rig *proctest.Rig, guid string) *proctest.Processor {
		// No owner or name a subject token holds makes a subject NATS does not accept, since
		// contracts.SanitizeSubjectSegment replaces each character that would: the bus's refusal
		// is planted, as the bus answers it.
		p := rig.StartProcessor(t, proctest.ProcessorSetup{CIPublisher: func(pending.Publisher) pending.Publisher {
			return ciPublisherFunc(func(_ context.Context, item contracts.Envelope) (bus.StoredAck, error) {
				return bus.StoredAck{}, fmt.Errorf("%w: %q", bus.ErrInvalidSubject, item.Topic)
			})
		}})
		sendAndAwait(t, rig, rig.StartReceiver(t, intaketest.ReceiverSetup{}), ciDelivery(t, guid))
		return p
	},
	pending.ProjectionRefused: func(t *testing.T, rig *proctest.Rig, guid string) *proctest.Processor {
		p := rig.StartProcessor(t, proctest.ProcessorSetup{})
		sendAndAwait(t, rig, rig.StartReceiver(t, intaketest.ReceiverSetup{}), refusedProjection(t, guid))
		return p
	},
	pending.BodyAbsent: func(t *testing.T, rig *proctest.Rig, guid string) *proctest.Processor {
		lane := startFailedLane(t, rig, "")
		at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
		// The first copy is the one the probe holds, read already; the large one waits behind it.
		sendAndAwait(t, rig, at, ciDelivery(t, guid+"-first"))
		sendAndAwait(t, rig, at, large(t, ciDelivery(t, guid)))
		names := awaitPendingBodies(t, rig, 1)
		store, err := bodies.Open(rig.JS, bus.IntakeCIPendingBodiesBucket)
		require.NoError(t, err)
		require.NoError(t, store.Delete(t.Context(), names[0]))
		lane.repairAndProbe(t)
		awaitCopies(t, rig, 0)
		return lane.Processor
	},
	pending.PendingFull: func(t *testing.T, rig *proctest.Rig, guid string) *proctest.Processor {
		setPendingStream(t, rig, func(config *natsgo.StreamConfig) { config.MaxMsgs = 1 })
		p := startFailedLane(t, rig, "").Processor
		at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
		sendAndAwait(t, rig, at, ciDelivery(t, guid+"-fits"))
		awaitCopies(t, rig, 1)
		sendAndAwait(t, rig, at, ciDelivery(t, guid))
		awaitCount(t, p.Metrics, processor.StoreFullMetric, map[string]string{"store": bus.IntakeCIPendingStream}, 1)
		return p
	},
	pending.PendingBodyFull: func(t *testing.T, rig *proctest.Rig, guid string) *proctest.Processor {
		p := startFailedLane(t, rig, "").Processor
		sendAndAwait(t, rig, rig.StartReceiver(t, intaketest.ReceiverSetup{}), large(t, ciDelivery(t, guid)))
		awaitCount(t, p.Metrics, processor.StoreFullMetric, map[string]string{"store": bus.IntakeCIPendingBodiesBucket}, 1)
		return p
	},
	pending.PendingUnstored: func(t *testing.T, rig *proctest.Rig, guid string) *proctest.Processor {
		proxy := proctest.StartWireProxy(t, rig.URL)
		proxy.Set(func(msg *natsgo.Msg) bool {
			return !strings.HasPrefix(msg.Subject, bus.IntakeCIPendingSubjects+".github.")
		}, nil)
		p := startFailedLane(t, rig, proxy.URL()).Processor
		sendAndAwait(t, rig, rig.StartReceiver(t, intaketest.ReceiverSetup{}), ciDelivery(t, guid))
		return p
	},
	pending.PendingBodyUnstored: func(t *testing.T, rig *proctest.Rig, guid string) *proctest.Processor {
		proxy := proctest.StartWireProxy(t, rig.URL)
		proxy.Set(func(msg *natsgo.Msg) bool {
			return !strings.HasPrefix(msg.Subject, "$O."+bus.IntakeCIPendingBodiesBucket+".C.")
		}, nil)
		p := startFailedLane(t, rig, proxy.URL()).Processor
		sendAndAwait(t, rig, rig.StartReceiver(t, intaketest.ReceiverSetup{}), large(t, ciDelivery(t, guid)))
		return p
	},
	pending.DurableAbsent: func(t *testing.T, rig *proctest.Rig, guid string) *proctest.Processor {
		require.NoError(t, rig.JS.DeleteConsumer(bus.IntakeCIPendingStream, bus.IntakeCIPendingDurable))
		p := startFailedLane(t, rig, "").Processor
		testwait.Until(t, "the pull to find the durable gone", func() (int, bool) {
			n := len(intaketest.LinesOf(t, rig.Logs, pending.DurableAbsentLine))
			return n, n == 1
		})
		sendAndAwait(t, rig, rig.StartReceiver(t, intaketest.ReceiverSetup{}), ciDelivery(t, guid))
		return p
	},
}

// The inventory of envoy_intake_ci_gaps_total's reasons (R20): for each reason of
// pending.GapReasons, a row makes its fault for one delivery, and reads the delivery counted under
// that reason, its ERROR line with its sender's id, the delivery acknowledged and no pending copy of
// it. Its row "a malformed CI-kind body" sends a signed workflow_job whose body does not decode,
// and reads, at the moment the processor acknowledges it, the gap projection_refused counted with
// its ERROR line and the delivery counted malformed with its line, and no copy after.
func TestEveryCIGapReasonIsCountedAndLogged(t *testing.T) {
	t.Parallel()
	for _, reason := range pending.GapReasons() {
		row, found := gapRows[reason]
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			require.True(t, found, "no row makes the gap %s", reason)
			options := []intaketest.Option{}
			if reason == pending.PendingBodyFull {
				options = append(options, intaketest.PendingBodiesLimit(256<<10))
			}
			rig := stateRig(t, options...)
			guid := "ci-gap-" + reason
			p := row(t, rig, guid)
			requireGap(t, rig, p.Metrics, guid, reason, "ERROR")
			require.Zero(t, rig.Stored(t), "the delivery of the gap %s is unacknowledged", reason)
			require.Empty(t, copiesOf(t, rig, guid), "the delivery of the gap %s has a pending copy", reason)
			require.Empty(t, ciMessagesOf(t, rig, guid), "the delivery of the gap %s was published", reason)
		})
	}
	t.Run("a malformed CI-kind body", func(t *testing.T) {
		t.Parallel()
		rig := stateRig(t)
		proxy := proctest.StartWireProxy(t, rig.URL)
		type atAcknowledgement struct {
			gaps, malformed      int64
			gapLine, malformedLn bool
		}
		var running atomic.Pointer[proctest.Processor]
		seen := make(chan atAcknowledgement, 1)
		const guid = "ci-gap-malformed-body"
		proxy.Set(func(msg *natsgo.Msg) bool {
			p := running.Load()
			if p == nil || string(msg.Data) != "+ACK" || !strings.HasPrefix(msg.Subject, "$JS.ACK."+bus.IntakeDeliveriesStream+"."+bus.IntakeGitHubDurable+".") {
				return true
			}
			found := atAcknowledgement{
				gaps:      intaketest.Count(p.Metrics, pending.GapsMetric, map[string]string{"reason": pending.ProjectionRefused}),
				malformed: intaketest.Count(p.Metrics, processor.ProcessedMetric, map[string]string{"outcome": processor.Malformed}),
			}
			for _, line := range intaketest.LinesOf(t, rig.Logs, pending.GapLine) {
				found.gapLine = found.gapLine || (line["delivery"] == guid && line["level"] == "ERROR")
			}
			for _, line := range intaketest.LinesOf(t, rig.Logs, processor.MalformedLine) {
				found.malformedLn = found.malformedLn || line["delivery"] == guid
			}
			select {
			case seen <- found:
			default:
			}
			return true
		}, nil)
		p := rig.StartProcessor(t, proctest.ProcessorSetup{URL: proxy.URL()})
		running.Store(p)
		at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
		requireStored(t, intaketest.Send(t, intaketest.GitHubRequest(t, at.URL(t, delivery.GitHub), "workflow_job", guid, []byte(`{"action":"completed","workflow_job":`), nil)), "the malformed workflow_job")
		got := testwait.Receive(t, "the malformed delivery's acknowledgement", seen)
		require.Equal(t, atAcknowledgement{gaps: 1, malformed: 1, gapLine: true, malformedLn: true}, got, "the acknowledgement came before the gap's and the malformed count and lines")
		awaitAcknowledged(t, rig)
		requireGap(t, rig, p.Metrics, guid, pending.ProjectionRefused, "ERROR")
		require.Equal(t, int64(1), intaketest.Count(p.Metrics, processor.ProcessedMetric, map[string]string{"outcome": processor.Malformed}))
		require.Empty(t, copiesOf(t, rig, guid))
	})
}

// Two pending copies of one stored attempt each have a subject and a pending body of their own
// (R20): a processor copies a large delivery while the lane fails and is killed before its
// acknowledgement reaches the durable, and once the pending stream's duplicate window has passed a
// second processor copies the same attempt again. The two copies have two subjects, of one sender's
// token and one attempt, and name two pending bodies, and the reclaim deletes neither while both
// copies are kept for 2 hours.
func TestEachPendingCopyHasABodyOfItsOwn(t *testing.T) {
	t.Parallel()
	window := time.Second
	rig := stateRig(t)
	setPendingStream(t, rig, func(config *natsgo.StreamConfig) { config.Duplicates = window })
	fillCIEvents(t, rig)
	proxy := proctest.StartWireProxy(t, rig.URL)
	proxy.Set(func(msg *natsgo.Msg) bool {
		return string(msg.Data) != "+ACK" || !strings.HasPrefix(msg.Subject, "$JS.ACK."+bus.IntakeDeliveriesStream+"."+bus.IntakeGitHubDurable+".")
	}, nil)
	clk := clocktest.New(time.Now())
	first := rig.StartProcessor(t, proctest.ProcessorSetup{Holder: "first", URL: proxy.URL(), Clock: clk})
	d := large(t, ciDelivery(t, "ci-lane-two-copies"))
	requireStored(t, send(t, rig.StartReceiver(t, intaketest.ReceiverSetup{}), d), "the large delivery")
	awaitCopies(t, rig, 1)
	first.Kill(t)
	afterTheWindow(window) // The pending stream's own duplicate window, on its clock.
	second := rig.StartProcessor(t, proctest.ProcessorSetup{Holder: "second", Clock: clk})
	awaitAcknowledged(t, rig)
	copies := awaitCopies(t, rig, 2)
	prefix := bus.IntakeCIPendingSubjects + ".github." + bus.SenderToken(d.id) + "."
	require.NotEqual(t, copies[0].Subject, copies[1].Subject, "two copies share a subject")
	attempts := map[string]bool{}
	bodiesNamed := map[string]bool{}
	for _, msg := range copies {
		require.True(t, strings.HasPrefix(msg.Subject, prefix), "the copy %s is not of the delivery's token", msg.Subject)
		attempt, copyID, _ := strings.Cut(strings.TrimPrefix(msg.Subject, prefix), ".")
		require.NotEmpty(t, copyID, "the copy %s has no id of its own", msg.Subject)
		attempts[attempt] = true
		bodiesNamed[msg.Header.Get(pending.BodyHeader)] = true
	}
	require.Len(t, attempts, 1, "the two copies are not of one stored attempt")
	require.Len(t, bodiesNamed, 2, "two copies share a pending body")
	names := awaitPendingBodies(t, rig, 2)
	for _, name := range names {
		require.True(t, bodiesNamed[name], "the pending body %s is no copy's", name)
	}
	reclaimPending(t, second, 0)
	for range 2 {
		clk.Advance(processor.ReclaimAge)
		reclaimPending(t, second, 0)
	}
	store, err := rig.JS.ObjectStore(bus.IntakeCIPendingBodiesBucket)
	require.NoError(t, err)
	for _, name := range names {
		body, err := store.GetBytes(name, natsgo.Context(t.Context()))
		require.NoError(t, err, "the pending body %s of a kept copy went", name)
		require.Equal(t, d.body, body, "the pending body %s does not read back whole", name)
	}
}

// reclaimPending is one pass of p's reclaim of pending bodies, which deletes want of them.
func reclaimPending(t *testing.T, p *proctest.Processor, want int) {
	t.Helper()
	deleted, err := p.ReclaimPending(t.Context())
	require.NoError(t, err)
	require.Equal(t, want, deleted)
}
