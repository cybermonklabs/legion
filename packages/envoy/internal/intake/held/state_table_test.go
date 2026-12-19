//go:build unix

package held_test

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/stretchr/testify/require"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The delivery the rows hold: a GitHub delivery whose body maps to two envelopes.
const (
	heldEvent   = "workflow_run"
	heldFixture = "workflow-run-default-branch-push.json"
)

// refusedPublisher is a publisher NATS refuses each envelope of for good (bus.ErrRefused), as a
// grant that refuses the subject or a size rule does, until the row repairs the cause.
type refusedPublisher struct{}

func (refusedPublisher) PublishEachWithin(context.Context, contracts.Envelope, func(string, bool, bool)) error {
	return fmt.Errorf("%w: the envelope's subject is one the grant refuses", bus.ErrRefused)
}

// refused is a ProcessorSetup's publisher that takes the processor's own out of the path.
func refused(processor.Publisher) processor.Publisher { return refusedPublisher{} }

// heldRig is one row's webhook intake (proctest.Rig) with its receiver, its durables'
// acknowledgement wait 1 second.
type heldRig struct {
	*proctest.Rig
	receiver *intaketest.Receiver
}

func newHeldRig(t *testing.T, options ...intaketest.Option) *heldRig {
	t.Helper()
	rig := proctest.NewRig(t, append([]intaketest.Option{intaketest.AckWait(time.Second)}, options...)...)
	return &heldRig{Rig: rig, receiver: rig.StartReceiver(t, intaketest.ReceiverSetup{})}
}

// send stores the delivery of id, which must be answered 2xx.
func (r *heldRig) send(t *testing.T, id string, body []byte) {
	t.Helper()
	status := intaketest.Send(t, intaketest.GitHubRequest(t, r.receiver.URL(t, delivery.GitHub), heldEvent, id, body, nil))
	require.True(t, status >= 200 && status < 300, "the delivery %s was answered %d", id, status)
}

// records is every held record, through the held bucket's own reader.
func (r *heldRig) records(t *testing.T) []held.Record {
	t.Helper()
	store := openHeld(t, r.Rig, clocktest.New(time.Now()))
	records, err := store.List(t.Context())
	require.NoError(t, err, "list the held records")
	return records
}

// revision is the revision of the held record of id.
func (r *heldRig) revision(t *testing.T, id string) uint64 {
	t.Helper()
	kv, err := r.JS.KeyValue(bus.IntakeHeldBucket)
	require.NoError(t, err)
	entry, err := kv.Get("github." + bus.SenderToken(id))
	require.NoError(t, err, "read the held record of %s", id)
	return entry.Revision()
}

// awaitHeld waits until the held bucket holds n records and the delivery stream no delivery.
// Processed and held counters can advance after the stream empties;
// awaitHeld does not wait for them.
func (r *heldRig) awaitHeld(t *testing.T, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d held records and every delivery acknowledged", n), func() (string, bool) {
		keys, stored := r.HeldKeys(t), r.Stored(t)
		return fmt.Sprintf("held %q, stored %d", keys, stored), len(keys) == n && stored == 0
	})
}

// freeHeldBucket raises the held bucket's byte limit to the declaration's within the test server.
func (r *heldRig) freeHeldBucket(t *testing.T) {
	t.Helper()
	info, err := r.JS.StreamInfo("KV_" + bus.IntakeHeldBucket)
	require.NoError(t, err)
	config := info.Config
	config.MaxBytes = 16 << 20
	testnats.UpdateStream(t, r.JS, config)
}

// errorLines is each line of the rig at ERROR that names the held bucket.
func (r *heldRig) errorLines() []map[string]any {
	var found []map[string]any
	for line := range strings.Lines(r.Logs.String()) {
		var decoded map[string]any
		if json.Unmarshal([]byte(line), &decoded) == nil && decoded["level"] == "ERROR" && strings.Contains(line, bus.IntakeHeldBucket) {
			found = append(found, decoded)
		}
	}
	return found
}

// A held delivery (R7 of dispatch://INFRA-8421), one row for each of its states and events: a
// delivery an envelope of which NATS refuses for good is written whole to the held bucket with its
// reason, its count of tries and its next try, and acknowledged only after; a processor killed
// between the two; a copy of a held delivery; a try refused again, whose backoff grows to at most
// an hour; the cause repaired, so the next due try publishes and deletes the record with its
// object; the timer's lease holder dying; the held bucket full, which leaves the delivery
// unacknowledged, logged at ERROR once and counted, and its freeing; the route's bound of
// unacknowledged deliveries filled with such deliveries, which stops the route and drops nothing;
// and more records due than the timer's workers start, whose rest wait in due order, none dropped
// or deleted while its tries still fail, the gauge at the oldest waiting record's lag. Each row
// runs a receiver and processors, or the held records' timer, on a real NATS server, on the
// stores of the declaration on an account of its own (proctest.Rig), the timers on fake clocks.
func TestTheHeldRecordStateTable(t *testing.T) {
	t.Parallel()

	t.Run("refused for good: the whole delivery written with its reason, tries 0 and its next try, then acknowledged", func(t *testing.T) {
		t.Parallel()
		rig := newHeldRig(t)
		id := "b1d2c3e4-0000-4000-8000-000000000001"
		body := intaketest.GitHubFixture(t, heldFixture)
		rig.send(t, id, body)
		now := time.Now()
		running := rig.StartProcessor(t, proctest.ProcessorSetup{Publisher: refused, Clock: clocktest.New(now)})
		rig.awaitHeld(t, 1)
		records := rig.records(t)
		require.Len(t, records, 1)
		require.Equal(t, id, records[0].Delivery.SenderID, "the record holds the sender's id")
		require.Equal(t, body, records[0].Delivery.Body, "the record holds the whole delivery")
		require.NotEmpty(t, records[0].Reason)
		require.Zero(t, records[0].Tries)
		require.True(t, records[0].NextTry.After(now), "the record's next try %s is not after it was written", records[0].NextTry)
		testwait.Until(t, "the refused delivery counted held", func() (int64, bool) {
			n := intaketest.Count(running.Metrics, processor.ProcessedMetric, map[string]string{"route": "github", "outcome": processor.Held})
			return n, n == 1
		})
		require.Equal(t, int64(1), intaketest.Count(running.Metrics, held.HeldMetric, map[string]string{"route": "github"}))
	})

	for name, stored := range map[string]func(t *testing.T, rig *heldRig, id string, body []byte){
		// The killed processor wrote the record and never acknowledged the delivery, which
		// comes back to the next.
		"processor killed between the record's write and the acknowledgement": func(t *testing.T, rig *heldRig, id string, body []byte) {
			rig.send(t, id, body)
			store := openHeld(t, rig.Rig, clocktest.New(time.Now()))
			d := intaketest.Delivery(delivery.GitHub, id, body)
			d.Event = heldEvent
			written, err := store.Hold(t.Context(), d, "refused")
			require.NoError(t, err)
			require.True(t, written)
		},
		// GitHub sends the held delivery again after the stream's duplicate window.
		"a copy of a held delivery arrives": func(t *testing.T, rig *heldRig, id string, body []byte) {
			rig.send(t, id, body)
			holding := rig.StartProcessor(t, proctest.ProcessorSetup{Holder: "first", Publisher: refused})
			rig.awaitHeld(t, 1)
			holding.Kill(t)
			time.Sleep(1500 * time.Millisecond) // The stream's own duplicate window, on its clock.
			rig.send(t, id, body)
		},
	} {
		t.Run(name+": nothing more written, the delivery acknowledged", func(t *testing.T) {
			t.Parallel()
			rig := newHeldRig(t, intaketest.DuplicateWindow(time.Second))
			id := "b1d2c3e4-0000-4000-8000-00000000000" + map[bool]string{true: "2", false: "3"}[strings.HasPrefix(name, "processor")]
			body := intaketest.GitHubFixture(t, heldFixture)
			stored(t, rig, id, body)
			before := rig.revision(t, id)
			require.Equal(t, uint64(1), rig.Stored(t), "the delivery is not waiting in its durable")
			rig.StartProcessor(t, proctest.ProcessorSetup{Holder: "second", Publisher: refused})
			rig.awaitHeld(t, 1)
			require.Equal(t, before, rig.revision(t, id), "the copy of a held delivery wrote its record again")
		})
	}

	t.Run("a try refused again: the backoff grows, to at most an hour", func(t *testing.T) {
		t.Parallel()
		rig := newHeldRig(t)
		rig.send(t, "b1d2c3e4-0000-4000-8000-000000000004", intaketest.GitHubFixture(t, heldFixture))
		clock := clocktest.New(time.Now())
		holding := rig.StartProcessor(t, proctest.ProcessorSetup{Publisher: refused, Clock: clock})
		rig.awaitHeld(t, 1)
		// Drive passes explicitly below; do not race the production timer when
		// advancing the same fake clock to its due time.
		holding.Kill(t)
		timer := rig.NewProcessor(t, proctest.ProcessorSetup{Publisher: refused, Clock: clock})
		var last time.Duration
		for try := 1; try <= 20; try++ {
			record := rig.records(t)[0]
			clock.Set(record.NextTry.Add(time.Second))
			if try == 1 {
				// A kill does not give up its lease. The isolated timer starts
				// only after that dead holder's deadline.
				clock.Set(record.NextTry.Add(held.LeaseTerm + time.Second))
			}
			report, err := timer.TryHeld(t.Context())
			require.NoError(t, err)
			require.Equal(t, 1, report.Tried, "try %d tried no record", try)
			after := rig.records(t)[0]
			require.Equal(t, try, after.Tries)
			wait := after.NextTry.Sub(clock.Now())
			require.LessOrEqual(t, wait, held.MaxBackoff, "try %d waits %s, past the most of %s", try, wait, held.MaxBackoff)
			require.GreaterOrEqual(t, wait, last, "try %d waits %s, less than the try before's %s", try, wait, last)
			last = wait
		}
		require.Equal(t, held.MaxBackoff, last, "20 refused tries did not grow the backoff to an hour")
	})

	t.Run("the cause repaired: the next due try publishes, the record deleted with its object", func(t *testing.T) {
		t.Parallel()
		rig := newHeldRig(t)
		id := "b1d2c3e4-0000-4000-8000-000000000005"
		var body map[string]any
		require.NoError(t, json.Unmarshal(intaketest.GitHubFixture(t, heldFixture), &body))
		body["intake_test_padding"] = strings.Repeat("x", delivery.InlineLimit+64<<10)
		padded, err := json.Marshal(body)
		require.NoError(t, err)
		rig.send(t, id, padded)
		holding := rig.StartProcessor(t, proctest.ProcessorSetup{Holder: "refusing", Publisher: refused})
		rig.awaitHeld(t, 1)
		holding.Kill(t)
		require.Len(t, rig.Objects(t), 1, "the held delivery's object went")
		record := rig.records(t)[0]
		repaired := rig.NewProcessor(t, proctest.ProcessorSetup{Holder: "repaired", Clock: clocktest.New(record.NextTry.Add(held.LeaseTerm + time.Second))})
		report, err := repaired.TryHeld(t.Context())
		require.NoError(t, err)
		require.Equal(t, 1, report.Published)
		var ids []string
		for _, item := range contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: heldEvent, Delivery: id, Body: body, EventID: "e", TraceID: "t"}, "") {
			ids = append(ids, bus.ForwardMsgID(item.DedupeKey, item.Topic))
		}
		published := rig.PublicationIDs(t)
		for _, want := range ids {
			require.Equal(t, 1, published[want], "the repaired record's envelope %s", want)
		}
		require.Empty(t, rig.HeldKeys(t), "the published record was not deleted")
		require.Empty(t, rig.Objects(t), "the published record's object was not deleted")
		require.Equal(t, int64(1), intaketest.Count(repaired.Metrics, processor.ProcessedMetric, map[string]string{"route": "github", "outcome": processor.Processed}))
	})

	t.Run("the timer's lease holder dies: another process takes the lease at its deadline and tries", func(t *testing.T) {
		t.Parallel()
		rig := newHeldRig(t)
		rig.send(t, "b1d2c3e4-0000-4000-8000-000000000006", intaketest.GitHubFixture(t, heldFixture))
		holding := rig.StartProcessor(t, proctest.ProcessorSetup{Holder: "refusing", Publisher: refused})
		rig.awaitHeld(t, 1)
		holding.Kill(t)
		due := rig.records(t)[0].NextTry.Add(held.LeaseTerm + time.Second)
		first, second := clocktest.New(due), clocktest.New(due)
		a := rig.NewProcessor(t, proctest.ProcessorSetup{Holder: "processor-a", Publisher: refused, Clock: first})
		b := rig.NewProcessor(t, proctest.ProcessorSetup{Holder: "processor-b", Publisher: refused, Clock: second})
		report, err := a.TryHeld(t.Context())
		require.NoError(t, err)
		require.True(t, report.Leased)
		report, err = b.TryHeld(t.Context())
		require.NoError(t, err)
		require.False(t, report.Leased, "two processes ran the timer at once")
		require.Zero(t, report.Tried)
		// processor-a dies holding the lease; processor-b takes it once its deadline has passed,
		// and tries the record, whose next try processor-a's refused try moved on.
		deadline, next := due.Add(held.LeaseTerm), rig.records(t)[0].NextTry
		if next.After(deadline) {
			deadline = next
		}
		second.Set(deadline.Add(time.Second))
		report, err = b.TryHeld(t.Context())
		require.NoError(t, err)
		require.True(t, report.Leased, "the lease of a dead holder did not end at its deadline")
		require.Equal(t, 1, report.Tried)
	})

	t.Run("the held bucket full: the delivery stays unacknowledged, logged at ERROR once, counted; the bucket frees: held", func(t *testing.T) {
		t.Parallel()
		rig := newHeldRig(t, intaketest.HeldLimit(1<<10))
		rig.send(t, "b1d2c3e4-0000-4000-8000-000000000007", intaketest.GitHubFixture(t, heldFixture))
		running := rig.StartProcessor(t, proctest.ProcessorSetup{Publisher: refused})
		full := map[string]string{"store": bus.IntakeHeldBucket}
		testwait.Until(t, "two refusals of the full held bucket counted", func() (int64, bool) {
			n := intaketest.Count(running.Metrics, processor.StoreFullMetric, full)
			return n, n >= 2
		})
		require.Equal(t, uint64(1), rig.Stored(t), "a delivery the full held bucket refused was acknowledged")
		require.Empty(t, rig.HeldKeys(t))
		require.Len(t, rig.errorLines(), 1, "the full held bucket was logged at ERROR other than once:\n%s", rig.Logs.String())
		rig.freeHeldBucket(t)
		rig.awaitHeld(t, 1)
	})

	t.Run("the route's bound of unacknowledged deliveries filled with such deliveries: the route stops, says so, drops nothing", func(t *testing.T) {
		t.Parallel()
		rig := newHeldRig(t, intaketest.HeldLimit(1<<10), intaketest.Unacknowledged(delivery.GitHub, 2))
		for i := 1; i <= 3; i++ {
			rig.send(t, fmt.Sprintf("b1d2c3e4-0000-4000-8000-00000000010%d", i), intaketest.GitHubFixture(t, heldFixture))
		}
		rig.StartProcessor(t, proctest.ProcessorSetup{Publisher: refused})
		lines := testwait.Until(t, "the line that says the route stopped", func() ([]map[string]any, bool) {
			lines := intaketest.LinesOf(t, rig.Logs, "intake route stopped: held bucket full")
			return lines, len(lines) > 0
		})
		stopped := lines[0]
		require.Equal(t, "WARN", stopped["level"])
		require.Equal(t, string(delivery.GitHub), stopped["route"])
		require.Equal(t, bus.IntakeHeldBucket, stopped["store"])
		require.Equal(t, float64(2), stopped["unacknowledged_bound"])
		require.Equal(t, uint64(3), rig.Stored(t), "the stopped route dropped a delivery")
		rig.freeHeldBucket(t)
		rig.awaitHeld(t, 3)
	})

	t.Run("more records due than the workers start: the rest wait in due order, none dropped or deleted, the lag reported", func(t *testing.T) {
		t.Parallel()
		rig := newHeldRig(t)
		base := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
		clk := clocktest.New(base)
		store := openHeld(t, rig.Rig, clk)
		// Three records more than a route's workers, each due a second after the one before.
		ids := make([]string, held.ConcurrentTriesPerRoute+3)
		due := func(i int) time.Time { return base.Add(time.Duration(i+1) * time.Second) }
		for i := range ids {
			ids[i] = fmt.Sprintf("more-due-%02d", i)
			d := intaketest.Delivery(delivery.GitHub, ids[i], nil)
			_, err := store.Hold(t.Context(), d, "refused")
			require.NoError(t, err)
			require.NoError(t, store.SetNextTry(t.Context(), intaketest.Identity(t, d.Route, d.SenderID, d.Digest), due(i)))
		}
		// Each try fails, its worker held 9 seconds (slowPublisher).
		pub := newSlowPublisher(clk, func(string) bool { return false })
		timer, registry := timerWithMetrics(t, rig.Rig, store, clk, pub.publish)
		every := due(len(ids) - 1)
		clk.Set(every)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- timer.Run(ctx) }()
		defer func() {
			cancel()
			require.NoError(t, testwait.Receive(t, "the timer stopped", done))
		}()

		clk.AwaitArmedCountAt(t, "every worker holding the oldest due records' tries", every.Add(9*time.Second), held.ConcurrentTriesPerRoute)
		waiting := testwait.Until(t, "the records the workers did not start waiting", func() ([]string, bool) {
			var waiting []string
			for _, r := range timer.Waiting(delivery.GitHub) {
				waiting = append(waiting, r.Key)
			}
			return waiting, len(waiting) == 3
		})
		var newestKeys []string
		for _, id := range ids[held.ConcurrentTriesPerRoute:] {
			newestKeys = append(newestKeys, "github."+bus.SenderToken(id))
		}
		require.Equal(t, newestKeys, waiting, "the records waiting are other than the newest due, in due order")
		for _, id := range ids[:held.ConcurrentTriesPerRoute] {
			_, started := pub.started(id)
			require.True(t, started, "the older due record %s waits while a newer one runs", id)
		}
		wantLag := int64(every.Sub(due(held.ConcurrentTriesPerRoute)) / time.Second)
		testwait.Until(t, "the lag of the oldest waiting record", func() (int64, bool) {
			lag := intaketest.Count(registry, held.RetryLagMetric, map[string]string{"route": string(delivery.GitHub)})
			return lag, lag == wantLag
		})
		require.Len(t, rig.HeldKeys(t), len(ids), "a record left the held bucket while its tries failed")

		// The workers come free: the waiting records start in due order, and every record whose
		// tries still fail stays held.
		clk.Set(every.Add(9 * time.Second))
		clk.AwaitArmedCountAt(t, "the waiting records' tries", every.Add(18*time.Second), 3)
		var order []string
		for _, line := range intaketest.LinesOf(t, rig.Logs, "intake held try") {
			if id, _ := line["delivery"].(string); slices.Contains(ids[held.ConcurrentTriesPerRoute:], id) && !slices.Contains(order, id) {
				order = append(order, id)
			}
		}
		require.Equal(t, ids[held.ConcurrentTriesPerRoute:], order, "the waiting records started out of due order")
		require.Len(t, rig.HeldKeys(t), len(ids), "a record left the held bucket while its tries failed")
		testwait.Until(t, "each record of the first wave tried once and kept", func() (map[string]int, bool) {
			tries := map[string]int{}
			for _, record := range rig.records(t) {
				tries[record.Delivery.SenderID] = record.Tries
			}
			for _, id := range ids[:held.ConcurrentTriesPerRoute] {
				if tries[id] != 1 {
					return tries, false
				}
			}
			return tries, len(tries) == len(ids)
		})
	})
}
