//go:build testhooks

package delivery

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const durableGapHead = "dddddddddddddddddddddddddddddddddddddddd"

type durableGapRig struct {
	*ciRig
	client *bus.Client
	leases DurableLeases
	meters *metrics.Registry
}

func newDurableGapRig(t *testing.T, ackWait time.Duration) *durableGapRig {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	r := &durableGapRig{ciRig: newCIRigOn(t, cluster.URLs()[0], cievents.Default(), ciRigOptions{noDurable: true})}
	if _, err := r.js.AddStream(&natsgo.StreamConfig{Name: cievidence.CopiesStream, Subjects: []string{cievidence.CopiesSubjects},
		Storage: natsgo.FileStorage, Replicas: 3, MaxAge: time.Hour, Duplicates: time.Minute}); err != nil {
		t.Fatalf("make the three-replica copy stream: %v", err)
	}
	if _, err := r.js.AddConsumer(cievidence.CopiesStream, durableGapConsumer(ackWait)); err != nil {
		t.Fatalf("make the copy durable: %v", err)
	}
	client, err := bus.Connect(cluster.URLs(), bus.WithName(ciIntakeConnectionName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	r.client, r.leases, r.meters = client, storetest.RawLeases(t, r.pool), metrics.New()
	return r
}

func durableGapConsumer(ackWait time.Duration) *natsgo.ConsumerConfig {
	return &natsgo.ConsumerConfig{Durable: bus.DispatchCIDurable, FilterSubject: cievidence.CopiesSubjects,
		AckPolicy: natsgo.AckExplicitPolicy, AckWait: ackWait, MaxDeliver: -1, Replicas: 3}
}

func (r *durableGapRig) run() (stop func()) {
	r.t.Helper()
	ctx, cancel := context.WithCancel(r.t.Context())
	lane := dedicatedCILanes[0]
	intake := newCILane(r.tuning, r.client, r.pool, r.leases, r.registry, lane.stream, lane.durable, lane.positionKey)
	meters := metrics.New()
	intake.metrics = registerCIIntakeMetrics(meters, intake.heldCount, intake.replayer.Attempts)
	intake.windowFailures = ciIntakeWindowFailures(meters)
	r.meters = meters
	done := make(chan struct{})
	go func() {
		defer close(done)
		intake.Run(ctx)
	}()
	stop = sync.OnceFunc(func() {
		cancel()
		<-done
	})
	r.t.Cleanup(stop)
	return stop
}

func (r *durableGapRig) copy(id int64) uint64 {
	r.t.Helper()
	seq, err := r.publishCopy(id)
	if err != nil {
		r.t.Fatal(err)
	}
	return seq
}

// publishCopy returns its failure, so a hook on the lane's goroutine can call it.
func (r *durableGapRig) publishCopy(id int64) (uint64, error) {
	item := ciEnvelope(contracts.GithubCheckRun, fmt.Sprintf("durable-gap-%d", id), checkRunBodyAt(id, durableGapHead, "success"))
	item.Topic = contracts.GitHubCICopyReferenceStreamSubject(item.Topic)
	ack, err := r.js.PublishMsg(ciMessage(r.t, item))
	if err != nil || ack.Stream != cievidence.CopiesStream {
		return 0, fmt.Errorf("publish copy %d: %+v, %v", id, ack, err)
	}
	return ack.Sequence, nil
}

func (r *durableGapRig) awaitFloor(seq uint64) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("the copy durable to acknowledge %d", seq), func() (string, bool) {
		info, err := r.js.ConsumerInfo(cievidence.CopiesStream, bus.DispatchCIDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("ack floor %d, delivered %d, %d pending", info.AckFloor.Stream, info.Delivered.Stream, info.NumAckPending),
			info.AckFloor.Stream >= seq
	})
}

func (r *durableGapRig) expire(through uint64) {
	r.t.Helper()
	r.setMaxAge(time.Second)
	testwait.Until(r.t, fmt.Sprintf("every replica to drop copies through %d", through), func() (string, bool) {
		stream, err := r.js.StreamInfo(cievidence.CopiesStream)
		if err != nil {
			return err.Error(), false
		}
		info, err := r.js.ConsumerInfo(cievidence.CopiesStream, bus.DispatchCIDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("stream first %d, durable pending %d", stream.State.FirstSeq, info.NumPending),
			stream.State.FirstSeq > through && info.NumPending == 0
	})
	r.setMaxAge(time.Hour)
}

func (r *durableGapRig) setMaxAge(age time.Duration) {
	r.t.Helper()
	stream, err := r.js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		r.t.Fatal(err)
	}
	config := stream.Config
	config.MaxAge, config.Duplicates = age, min(age, time.Minute)
	if _, err := r.js.UpdateStream(&config); err != nil {
		r.t.Fatalf("set the copy stream's age limit to %s: %v", age, err)
	}
}

func (r *durableGapRig) leaderFirst(first uint64) {
	report := func(uint64) uint64 { return first }
	r.tuning.streamFirst.Store(&report)
}

type durableGapRange struct{ first, last int64 }

func (r *durableGapRig) ranges(table string) []durableGapRange {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select first_seq, last_seq from `+table+` order by first_seq, last_seq`)
	if err != nil {
		r.t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (durableGapRange, error) {
		var g durableGapRange
		return g, row.Scan(&g.first, &g.last)
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return found
}

func (r *durableGapRig) awaitRanges(want ...durableGapRange) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("ci_event_gaps and ci_loss_recovery to hold exactly %v", want), func() (string, bool) {
		gaps, loss := r.ranges("ci_event_gaps"), r.ranges("ci_loss_recovery")
		return fmt.Sprintf("gaps %v, loss ranges %v", gaps, loss), slices.Equal(gaps, want) && slices.Equal(loss, want)
	})
	var proved int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from ci_loss_recovery where ci_loss_proved(stream_epoch, first_seq, last_seq)`).Scan(&proved); err != nil || proved != len(want) {
		r.t.Fatalf("%d of %d loss ranges are marked as the durable's proof (%v)", proved, len(want), err)
	}
}

func (r *durableGapRig) requireNoRanges() {
	r.t.Helper()
	if gaps, loss := r.ranges("ci_event_gaps"), r.ranges("ci_loss_recovery"); len(gaps) != 0 || len(loss) != 0 {
		r.t.Fatalf("gaps %v and loss ranges %v for copies the durable delivered, want none\n%s", gaps, loss, r.logs.String())
	}
	if strings.Contains(r.logs.String(), ciGapsLost) {
		r.t.Fatalf("the intake logged %q for copies the durable delivered\n%s", ciGapsLost, r.logs.String())
	}
}

func (r *durableGapRig) requireRecorded(ids ...int64) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("the record to hold check runs %v", ids), func() (string, bool) {
		var held int
		err := r.pool.QueryRow(r.t.Context(), `select count(*) from ci_check_runs where check_run_id = any($1)`, ids).Scan(&held)
		return fmt.Sprintf("%d of %d (%v)", held, len(ids), err), err == nil && held == len(ids)
	})
}

func TestACopyTheDurableStillDeliversIsNoGapWhenTheLeaderReportsItGone(t *testing.T) {
	t.Parallel()
	r := newDurableGapRig(t, time.Minute)
	stop := r.run()
	r.awaitFloor(r.copy(91001))
	stop()
	var last uint64
	for _, id := range []int64{91002, 91003, 91004} {
		last = r.copy(id)
	}
	r.leaderFirst(last + 1)
	r.run()
	r.awaitFloor(last)
	r.requireRecorded(91002, 91003, 91004)
	r.requireNoRanges()
}

func TestACopyTheDurableSkipsIsAGapWhileTheLeaderStillReportsIt(t *testing.T) {
	t.Parallel()
	r := newDurableGapRig(t, time.Minute)
	stop := r.run()
	floor := r.copy(91011)
	r.awaitFloor(floor)
	stop()
	first := r.copy(91012)
	r.copy(91013)
	last := r.copy(91014)
	r.expire(last)
	retained := r.copy(91015)
	r.leaderFirst(floor + 1)
	r.run()
	r.awaitFloor(retained)
	r.requireRecorded(91015)
	r.awaitRanges(durableGapRange{int64(first), int64(last)})
}

// TestACopyTheDurableSkipsWithNothingAfterItIsAnUnprovedTail pins copies that leave the stream
// while the durable has nothing after them to deliver. No delivery proves them lost yet, so the
// lane records the span as a gap row and a loss range the durable did not prove, and the heads it
// may hold read as incomplete, never as whole. The next copy's delivery proves the span, and the
// loss range becomes the durable's proof. Mutant: nothing recorded until the next copy (fails).
func TestACopyTheDurableSkipsWithNothingAfterItIsAnUnprovedTail(t *testing.T) {
	t.Parallel()
	r := newDurableGapRig(t, time.Minute)
	stop := r.run()
	floor := r.copy(91021)
	r.awaitFloor(floor)
	stop()
	first := r.copy(91022)
	last := r.copy(91023)
	r.expire(last)
	r.run()
	r.awaitUnprovedSpan(first, last)
	retained := r.copy(91024)
	r.awaitFloor(retained)
	want := []durableGapRange{{int64(first), int64(last)}}
	testwait.Until(t, "the next copy to prove the tail", func() (string, bool) {
		gaps, loss := r.proved("ci_event_gaps"), r.proved("ci_loss_recovery")
		return fmt.Sprintf("proved gaps %v, proved loss ranges %v", gaps, loss), slices.Equal(gaps, want) && slices.Equal(loss, want)
	})
}

// TestAQuietDurableBelowAFalseFirstSequenceIsAnUnprovedTail pins the tail rule against a leader that
// reports the stream's first sequence past copies the stream still holds. The lane's saved position
// is put back below two copies it applied, so the durable is quiet while the lane holds less than
// the stream reports gone: the lane cannot tell this from a real expiry, and must record the span
// as a gap the durable did not prove, never as clean and never as the durable's proof. The copies
// it names stay applied. Mutant: nothing recorded for a quiet durable (fails).
func TestAQuietDurableBelowAFalseFirstSequenceIsAnUnprovedTail(t *testing.T) {
	t.Parallel()
	r := newDurableGapRig(t, time.Minute)
	stop := r.run()
	floor := r.copy(91131)
	r.awaitFloor(floor)
	first := r.copy(91132)
	last := r.copy(91133)
	r.awaitFloor(last)
	r.requireRecorded(91132, 91133)
	stop()
	r.rewind(floor)
	r.leaderFirst(last + 1)
	r.run()
	r.awaitUnprovedSpan(first, last)
	if gaps, loss := r.proved("ci_event_gaps"), r.proved("ci_loss_recovery"); len(gaps) != 0 || len(loss) != 0 {
		t.Fatalf("a quiet durable below a reported first sequence proved gaps %v and loss ranges %v, want none", gaps, loss)
	}
}

// rewind puts the copy lane's saved position and delivery back at seq, the durable's first
// delivery, as a position that lags the copies the lane applied.
func (r *durableGapRig) rewind(seq uint64) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.t.Context(), `update ci_event_positions set fetched_seq = $2, last_applied_seq = $2,
		delivered_seq = $2, delivered_consumer_seq = 1 where durable = $1 and worker = 0`,
		bus.DispatchCICopiesPosition, int64(seq)); err != nil {
		r.t.Fatal(err)
	}
}

// awaitUnprovedSpan waits for a gap row the durable did not prove that holds first..last, and a loss
// range of exactly first..last that the durable did not prove.
func (r *durableGapRig) awaitUnprovedSpan(first, last uint64) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("an unproved gap row and loss range over %d..%d", first, last), func() (string, bool) {
		var gap, loss bool
		err := r.pool.QueryRow(r.t.Context(), `select
			exists (select 1 from ci_event_gaps where not durable_proved and first_seq <= $1 and last_seq >= $2),
			exists (select 1 from ci_loss_recovery where not ci_loss_proved(stream_epoch, first_seq, last_seq)
				and first_seq = $1 and last_seq = $2)`,
			int64(first), int64(last)).Scan(&gap, &loss)
		return fmt.Sprintf("gap %t, loss range %t (%v): gaps %v, loss ranges %v", gap, loss, err,
			r.ranges("ci_event_gaps"), r.ranges("ci_loss_recovery")), err == nil && gap && loss
	})
}

func TestOneCopyMissingBelowAnAppliedCopyIsAGapAcrossARebind(t *testing.T) {
	t.Parallel()
	r := newDurableGapRig(t, time.Minute)
	stop := r.run()
	r.awaitFloor(r.copy(91061))
	stop()
	// The stream keeps its first sequence and the lane applies the copy above the lost one, so
	// only the durable's own deliveries can show that the copy between them is gone.
	lost := r.copy(91062)
	above := r.copy(91063)
	if err := r.js.DeleteMsg(cievidence.CopiesStream, lost); err != nil {
		t.Fatalf("remove copy %d from the middle of the stream: %v", lost, err)
	}
	r.run()
	r.awaitFloor(above)
	r.requireRecorded(91063)
	r.awaitRanges(durableGapRange{int64(lost), int64(lost)})
}

func (r *durableGapRig) awaitQuiet() {
	r.t.Helper()
	testwait.Until(r.t, "the copy lane to fetch from an empty durable twice", func() (string, bool) {
		info, err := r.js.ConsumerInfo(cievidence.CopiesStream, bus.DispatchCIDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d pending, %d watches", info.NumPending, r.watches.Load()), info.NumPending == 0 && r.watches.Load() >= 2
	})
}

func TestCopiesAnEarlierHolderLeftPendingAreNoGap(t *testing.T) {
	t.Parallel()
	r := newDurableGapRig(t, 2*time.Second)
	stop := r.run()
	r.awaitFloor(r.copy(91031))
	stop()
	r.copy(91032)
	r.copy(91033)
	r.leaveUnacknowledged(2)
	last := r.copy(91034)
	r.run()
	r.awaitFloor(last)
	r.requireRecorded(91032, 91033, 91034)
	r.requireNoRanges()
}

func TestCopiesAnEarlierHolderLeftPendingThatExpireAreCountedAsUnproved(t *testing.T) {
	t.Parallel()
	r := newDurableGapRig(t, 8*time.Second)
	stop := r.run()
	r.awaitFloor(r.copy(91041))
	stop()
	first := r.copy(91042)
	r.copy(91043)
	r.leaveUnacknowledged(2)
	last := r.copy(91044)
	r.expire(last)
	retained := r.copy(91045)
	r.run()
	r.awaitFloor(retained)
	r.requireRecorded(91045)
	r.awaitUnproved(1)
	// The earlier holder's deliveries leave the durable's unacknowledged set once they expire; the
	// next watch then finds no reader that could still deliver the span.
	testwait.Until(t, "the durable to hold no unacknowledged delivery", func() (string, bool) {
		info, err := r.js.ConsumerInfo(cievidence.CopiesStream, bus.DispatchCIDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d unacknowledged", info.NumAckPending), info.NumAckPending == 0
	})
	r.awaitFloor(r.copy(91046))
	r.awaitUnprovedSpan(first, last)
	if gaps, loss := r.proved("ci_event_gaps"), r.proved("ci_loss_recovery"); len(gaps) != 0 || len(loss) != 0 {
		t.Fatalf("an unattributable jump proved gaps %v and loss ranges %v, want none", gaps, loss)
	}
}

func TestAStopLongerThanTheCopyAgeIsNoGapWhileTheDurableDeliversEveryCopy(t *testing.T) {
	t.Parallel()
	r := newDurableGapRig(t, time.Minute)
	stop := r.run()
	r.awaitFloor(r.copy(91051))
	stop()
	// The lane was last caught up longer ago than the copies' age limit, as a process stopped
	// for half a day leaves it.
	if _, err := r.pool.Exec(r.t.Context(), `update ci_event_positions
		set behind_since = now() - interval '2 hours', last_applied_published_at = now() - interval '2 hours'
		where durable = $1 and worker = 0`, bus.DispatchCICopiesPosition); err != nil {
		t.Fatal(err)
	}
	last := r.copy(91052)
	r.run()
	r.awaitFloor(last)
	r.requireRecorded(91052)
	r.requireNoRanges()
}

func (r *durableGapRig) awaitUnproved(want int64) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("the lane to count %d unattributable jump", want), func() (string, bool) {
		counted := ciMetricValue(r.t, r.meters, "envoy_dispatch_ci_intake_gap_unproved_total")
		open := ciMetricValue(r.t, r.meters, "envoy_dispatch_ci_intake_gap_unproved_open")
		return fmt.Sprintf("counted %d, open %d, ranges %v", counted, open, r.ranges("ci_loss_recovery")),
			counted >= want && open == 1
	})
}

func ciMetricValue(t *testing.T, registry *metrics.Registry, name string) int64 {
	t.Helper()
	total := int64(0)
	for line := range strings.SplitSeq(string(registry.Text(name)), "\n") {
		if !strings.HasPrefix(line, name) {
			continue
		}
		var value int64
		if _, err := fmt.Sscanf(line[strings.LastIndex(line, " ")+1:], "%d", &value); err == nil {
			total += value
		}
	}
	return total
}

func (r *durableGapRig) leaveUnacknowledged(n int) {
	r.t.Helper()
	sub, err := r.js.PullSubscribe(cievidence.CopiesSubjects, bus.DispatchCIDurable, natsgo.Bind(cievidence.CopiesStream, bus.DispatchCIDurable))
	if err != nil {
		r.t.Fatal(err)
	}
	msgs, err := sub.Fetch(n, natsgo.MaxWait(10*time.Second))
	if err != nil || len(msgs) != n {
		r.t.Fatalf("an earlier holder's fetch got %d copies, want %d: %v", len(msgs), n, err)
	}
	if err := sub.Unsubscribe(); err != nil {
		r.t.Fatal(err)
	}
}

func TestTheCopyLaneJudgesLossFromWhatItsDurableDelivers(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	stored := ciPosition{stored: true, epoch: 7, fetchedSeq: 4, lastAppliedSeq: 4, lastAppliedPublishedAt: at, consumerCreated: 7,
		deliveredSeq: 4, deliveredConsumerSeq: 40, deliveredEpoch: 7, deliveredCreated: 7, deliveredKnown: true}
	first := func(seq, consumer uint64) ciDelivery {
		return ciDelivery{seq: seq, consumerSeq: consumer, published: at.Add(time.Duration(seq) * time.Second)}
	}
	again := func(seq, consumer uint64) ciDelivery {
		d := first(seq, consumer)
		d.redelivered = true
		return d
	}
	watch := func(f ciDeliveryFrontier, d ...ciDelivery) (ciDeliveryFrontier, [][2]uint64, int) {
		t.Helper()
		reading := ciStreamReading{epoch: 7, consumerCreated: 7, metadataOnly: true, proveLoss: true, filterCovers: true,
			firstSeq: 1, lastSeq: 20, now: at.Add(time.Minute), deliveries: d}
		finding := findCIGapsFrom(stored, reading, f, at)
		var got [][2]uint64
		for _, gap := range finding.gaps {
			got = append(got, [2]uint64{gap.firstSeq, gap.lastSeq})
		}
		return finding.frontier, got, finding.unattributed
	}
	narrowed := func(f ciDeliveryFrontier, d ...ciDelivery) (ciDeliveryFrontier, [][2]uint64, int, string) {
		t.Helper()
		reading := ciStreamReading{epoch: 7, consumerCreated: 7, metadataOnly: true, proveLoss: true, filterCovers: false,
			firstSeq: 1, lastSeq: 20, now: at.Add(time.Minute), deliveries: d}
		finding := findCIGapsFrom(stored, reading, f, at)
		var got [][2]uint64
		for _, gap := range finding.gaps {
			got = append(got, [2]uint64{gap.firstSeq, gap.lastSeq})
		}
		return finding.frontier, got, finding.unattributed, finding.unattributedReason
	}
	if _, got, unproved := watch(ciDeliveryFrontier{}, first(5, 41), first(6, 42), first(11, 43), first(12, 44)); !slices.Equal(got, [][2]uint64{{7, 10}}) || unproved != 0 {
		t.Errorf("a jump between consecutive deliveries lost %v with %d unproved, want 7..10 and none unproved", got, unproved)
	}
	if _, got, _ := watch(ciDeliveryFrontier{}, first(5, 41), first(6, 42), first(7, 43), first(8, 44)); len(got) != 0 {
		t.Errorf("an unbroken run of deliveries lost %v, want nothing", got)
	}
	if _, got, unproved := watch(ciDeliveryFrontier{}, first(11, 55)); len(got) != 0 || unproved != 1 {
		t.Errorf("a jump after deliveries this holder never saw lost %v with %d unproved, want nothing and one unproved", got, unproved)
	}
	if _, got, unproved := watch(ciDeliveryFrontier{}, again(3, 42), first(7, 43)); len(got) != 0 || unproved != 1 {
		t.Errorf("a first delivery after a break that a lower redelivery revealed lost %v with %d unproved, want nothing and one unproved", got, unproved)
	}
	if _, got, unproved := watch(ciDeliveryFrontier{}, again(5, 41), again(6, 42), first(7, 43)); len(got) != 0 || unproved != 0 {
		t.Errorf("an earlier holder's copies redelivered in order lost %v with %d unproved, want nothing", got, unproved)
	}
	if _, got, unproved := watch(ciDeliveryFrontier{}, again(7, 41), first(8, 42)); len(got) != 0 || unproved != 1 {
		t.Errorf("a redelivery past the last delivery lost %v with %d unproved, want nothing and one unproved", got, unproved)
	}
	held, got, _ := watch(ciDeliveryFrontier{}, first(5, 41))
	if len(got) != 0 {
		t.Fatalf("the first delivery after the stored pair lost %v, want nothing", got)
	}
	if _, got, _ := watch(held, first(9, 42)); !slices.Equal(got, [][2]uint64{{6, 8}}) {
		t.Errorf("a jump across two fetches lost %v, want 6..8", got)
	}
	// The contiguity case: one sequence 5 is missing just below the applied 6, across a rebind.
	if _, got, unproved := watch(ciDeliveryFrontier{}, first(6, 41)); !slices.Equal(got, [][2]uint64{{5, 5}}) || unproved != 0 {
		t.Errorf("one missing sequence below the applied delivery lost %v with %d unproved, want 5..5 and none unproved", got, unproved)
	}
	// A consumer that does not filter the whole stream proves nothing: its jumps are unattributable.
	if _, got, unproved, reason := narrowed(ciDeliveryFrontier{}, first(6, 41)); len(got) != 0 || unproved != 1 || reason != ciGapFilterNarrowed {
		t.Errorf("a narrowed filter's jump lost %v with %d unproved (%s), want nothing, one unproved, and %s", got, unproved, reason, ciGapFilterNarrowed)
	}
	// A frontier from a replacement consumer incarnation does not carry this holder's run: that
	// consumer counts its sequences from its own start. With no saved pair either, the fetched copy
	// stands in as an unchained start, so the jump is unattributable. The control is the same
	// frontier with the incarnation the reading names, which does prove the jump.
	anchorless := stored
	anchorless.deliveredKnown = false
	replacement := func(created int64) ciGapFinding {
		t.Helper()
		reading := ciStreamReading{epoch: 7, consumerCreated: 7, metadataOnly: true, proveLoss: true, filterCovers: true,
			firstSeq: 1, lastSeq: 20, now: at.Add(time.Minute), deliveries: []ciDelivery{first(6, 41)}}
		return findCIGapsFrom(anchorless, reading, ciDeliveryFrontier{epoch: 7, created: created, seq: 4, consumerSeq: 40, chain: true, known: true}, at)
	}
	if finding := replacement(6); len(finding.gaps) != 0 || finding.unattributed != 1 {
		t.Errorf("a jump judged against another consumer incarnation's frontier lost %v with %d unproved, want nothing and one unproved",
			finding.gaps, finding.unattributed)
	}
	if finding := replacement(7); len(finding.gaps) != 1 || finding.gaps[0].firstSeq != 5 || finding.gaps[0].lastSeq != 5 {
		t.Errorf("a jump judged against this consumer incarnation's frontier lost %v, want 5..5", finding.gaps)
	}
	// A saved anchor another writer relabelled, by moving the row's stream or consumer without
	// clearing the anchor, names a stream or a consumer of its own and is refused.
	for _, row := range []struct {
		name           string
		epoch, created int64
	}{{"another stream incarnation", 6, 7}, {"another consumer incarnation", 7, 6}} {
		relabelled := stored
		relabelled.deliveredEpoch, relabelled.deliveredCreated = row.epoch, row.created
		reading := ciStreamReading{epoch: 7, consumerCreated: 7, metadataOnly: true, proveLoss: true, filterCovers: true,
			firstSeq: 1, lastSeq: 20, now: at.Add(time.Minute), deliveries: []ciDelivery{first(6, 41)}}
		if finding := findCIGapsFrom(relabelled, reading, ciDeliveryFrontier{}, at); len(finding.gaps) != 0 {
			t.Errorf("an anchor of %s lost %v, want nothing", row.name, finding.gaps)
		}
	}
	// A loss below an applied copy is still a loss: the rule does not read the checkpoint.
	ahead := stored
	ahead.lastAppliedSeq, ahead.fetchedSeq = 9, 9
	reading := ciStreamReading{epoch: 7, consumerCreated: 7, metadataOnly: true, proveLoss: true, filterCovers: true,
		firstSeq: 1, lastSeq: 20, now: at.Add(time.Minute), deliveries: []ciDelivery{first(6, 41)}}
	if finding := findCIGapsFrom(ahead, reading, ciDeliveryFrontier{}, at); len(finding.gaps) != 1 ||
		finding.gaps[0].firstSeq != 5 || finding.gaps[0].lastSeq != 5 {
		t.Errorf("a jump below the applied checkpoint 9 lost %v, want 5..5", finding.gaps)
	}
}

func TestAProvedRangeIsItsOwnGapRowAndNeverSpansADeliveredCopy(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	reading := ciStreamReading{epoch: 303, consumerCreated: 303, metadataOnly: true, proveLoss: true, filterCovers: true,
		firstSeq: 1, now: now}
	frontier := ciDeliveryFrontier{}
	watch := func() {
		t.Helper()
		finding, _, err := watchCIPositionFrom(ctx, pool, bus.DispatchCICopiesPosition, func(context.Context, ciPosition) (ciStreamReading, error) {
			return reading, nil
		}, frontier, reading.now)
		if err != nil {
			t.Fatal(err)
		}
		frontier = finding.frontier
	}
	watch()
	reading.lastSeq, reading.deliveries = 1, []ciDelivery{{seq: 1, consumerSeq: 1, published: now}}
	watch()
	reading.lastSeq, reading.now = 5, now.Add(time.Minute)
	reading.deliveries = []ciDelivery{{seq: 3, consumerSeq: 2, published: reading.now}, {seq: 5, consumerSeq: 3, published: reading.now}}
	watch()
	// A consumer replaced while the proved rows are open records its own row and widens neither.
	reading.consumerCreated, reading.lastSeq, reading.deliveries = 304, 9, nil
	watch()
	rows, err := pool.Query(ctx, `select first_seq, last_seq from ci_event_gaps order by first_seq, last_seq`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (durableGapRange, error) {
		var g durableGapRange
		return g, row.Scan(&g.first, &g.last)
	})
	want := []durableGapRange{{1, 1}, {2, 2}, {4, 4}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("the gap rows are %v (%v), want %v: a row that spans two proved ranges names delivered copy 3, and the replaced consumer's row is its own at the sequence after the fetched one",
			got, err, want)
	}
}

func TestAConsumerThatPassesOverStoredCopiesProvesNothing(t *testing.T) {
	t.Parallel()
	whole := []string{cievidence.CopiesSubjects}
	for _, row := range []struct {
		name   string
		config natsgo.ConsumerConfig
		want   bool
	}{
		{"the declared filter and policy", natsgo.ConsumerConfig{FilterSubject: cievidence.CopiesSubjects, DeliverPolicy: natsgo.DeliverAllPolicy}, true},
		{"the filter as the only entry of FilterSubjects", natsgo.ConsumerConfig{FilterSubjects: whole, DeliverPolicy: natsgo.DeliverNewPolicy}, true},
		{"a narrower filter", natsgo.ConsumerConfig{FilterSubject: cievidence.CopiesSubjectPrefix + "octo.>", DeliverPolicy: natsgo.DeliverAllPolicy}, false},
		{"no filter", natsgo.ConsumerConfig{DeliverPolicy: natsgo.DeliverAllPolicy}, false},
		{"the last message of each subject", natsgo.ConsumerConfig{FilterSubject: cievidence.CopiesSubjects, DeliverPolicy: natsgo.DeliverLastPerSubjectPolicy}, false},
		{"the stream's last message", natsgo.ConsumerConfig{FilterSubject: cievidence.CopiesSubjects, DeliverPolicy: natsgo.DeliverLastPolicy}, false},
	} {
		if got := ciConsumerCoversStream(row.config, whole); got != row.want {
			t.Errorf("%s covers the stream = %v, want %v", row.name, got, row.want)
		}
	}
	if ciConsumerCoversStream(natsgo.ConsumerConfig{FilterSubject: cievidence.CopiesSubjects, DeliverPolicy: natsgo.DeliverAllPolicy}, nil) {
		t.Error("a stream that reports no subjects covers the stream, want it to prove nothing")
	}
}

func TestDeliveriesAFailedWatchCouldNotJudgeAreJudgedAgain(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	stored := ciPosition{stored: true, epoch: 7, fetchedSeq: 4, lastAppliedSeq: 4, lastAppliedPublishedAt: at, consumerCreated: 7,
		deliveredSeq: 4, deliveredConsumerSeq: 40, deliveredEpoch: 7, deliveredCreated: 7, deliveredKnown: true}
	seven := ciConsumerRead{of: ciDeliveryFrontier{epoch: 7, created: 7}, covers: true}
	eight := ciConsumerRead{of: ciDeliveryFrontier{epoch: 7, created: 8}, covers: true}
	lane := &CIIntake{seen: seven}
	lane.keepUnjudged(seven, []bus.CIMessage{{StreamSeq: 6, ConsumerSeq: 41, Published: at, NumDelivered: 1}})
	again := ciStreamReading{epoch: 7, consumerCreated: 7, metadataOnly: true, proveLoss: true, filterCovers: true,
		firstSeq: 1, lastSeq: 20, now: at.Add(time.Minute),
		deliveries: []ciDelivery{{seq: 6, consumerSeq: 42, published: at, redelivered: true}}}
	if finding := findCIGapsFrom(stored, again, ciDeliveryFrontier{}, at); len(finding.gaps) != 0 {
		t.Fatalf("the redelivery alone lost %v, want nothing: it proves nothing on its own", finding.gaps)
	}
	carried := lane.withUnjudged(again)
	if finding := findCIGapsFrom(stored, carried, ciDeliveryFrontier{}, at); len(finding.gaps) != 1 ||
		finding.gaps[0].firstSeq != 5 || finding.gaps[0].lastSeq != 5 {
		t.Errorf("the kept first delivery lost %v, want 5..5", finding.gaps)
	}
	other := again
	other.consumerCreated = 8
	if got := lane.withUnjudged(other); len(got.deliveries) != 1 {
		t.Errorf("another consumer incarnation took %d kept deliveries, want none of them", len(got.deliveries)-1)
	}
	lane.seen = eight
	lane.keepUnjudged(eight, []bus.CIMessage{{StreamSeq: 9, ConsumerSeq: 1, Published: at, NumDelivered: 1}})
	if got := lane.withUnjudged(again); len(got.deliveries) != 1 {
		t.Errorf("a batch of the replacement left %d deliveries for the old consumer, want none", len(got.deliveries)-1)
	}
	narrowed := ciConsumerRead{of: seven.of}
	narrow := &CIIntake{seen: narrowed}
	narrow.keepUnjudged(narrowed, []bus.CIMessage{{StreamSeq: 6, ConsumerSeq: 41, Published: at, NumDelivered: 1}})
	if got := narrow.withUnjudged(again); len(got.deliveries) != 1 {
		t.Error("a delivery seen under a narrower consumer was kept, want it dropped")
	}
	// The batch was fetched after a read of consumer 7, and the failed watch read consumer 9: either
	// may have delivered it, so the lane keeps nothing.
	nine := ciConsumerRead{of: ciDeliveryFrontier{epoch: 7, created: 9}, covers: true}
	replaced := &CIIntake{seen: nine}
	replaced.keepUnjudged(seven, []bus.CIMessage{{StreamSeq: 6, ConsumerSeq: 41, Published: at, NumDelivered: 1}})
	for _, reading := range []ciStreamReading{again, {epoch: 7, consumerCreated: 9, metadataOnly: true, proveLoss: true, filterCovers: true}} {
		if got := replaced.withUnjudged(reading); len(got.deliveries) != len(reading.deliveries) {
			t.Errorf("a batch whose consumer changed under it was kept for consumer %d", reading.consumerCreated)
		}
	}
	// A pull handed back when the hold is lost, or by a watch that failed before it read the
	// consumer, is kept under the consumer the read before its fetch named.
	partial := &CIIntake{seen: seven}
	partial.keepUnjudged(seven, []bus.CIMessage{{StreamSeq: 6, ConsumerSeq: 41, Published: at, NumDelivered: 1}})
	if finding := findCIGapsFrom(stored, partial.withUnjudged(again), ciDeliveryFrontier{}, at); len(finding.gaps) != 1 ||
		finding.gaps[0].firstSeq != 5 || finding.gaps[0].lastSeq != 5 {
		t.Errorf("a pull handed back with the hold lost proved %v, want 5..5", finding.gaps)
	}
}

func (r *durableGapRig) replaceDurable() {
	r.t.Helper()
	old, err := r.js.ConsumerInfo(cievidence.CopiesStream, bus.DispatchCIDurable)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.js.DeleteConsumer(cievidence.CopiesStream, bus.DispatchCIDurable); err != nil {
		r.t.Fatalf("delete the copy durable: %v", err)
	}
	replacement, err := r.js.AddConsumer(cievidence.CopiesStream, durableGapConsumer(old.Config.AckWait))
	if err != nil || !replacement.Created.After(old.Created) {
		r.t.Fatalf("replace the copy durable created at %v: %+v, %v", old.Created, replacement, err)
	}
}

func (r *durableGapRig) publishedAt(seq uint64) time.Time {
	r.t.Helper()
	msg, err := r.js.GetMsg(cievidence.CopiesStream, seq)
	if err != nil {
		r.t.Fatalf("read copy %d: %v", seq, err)
	}
	return msg.Time
}

type durableGapRow struct {
	first, last int64
	from, to    time.Time
	proved      bool
}

// TestAReplacedConsumersGapHoldsEveryCopyItCannotProve pins what the lane records for a consumer
// replacement (design r8 2.9 and POLL ruling A): a replacement counts from its own start, so it
// cannot prove a copy that left the stream before its first delivery. The replacement delivers from
// the stream's first copy, so the lane records it as one guarded gap row (consumer_recreated) that is
// not durable-proved, whose span runs from the sequence after the last fetched copy to the stream's
// last sequence at the watch that saw the new consumer and whose bounds gap_from..gap_to run from
// the position's publish bound to that watch's clock, with a work row of the same span. Both are
// wider than the copies truly lost and must hold each one the new consumer cannot prove, the row by
// its publish time and the work row by its sequence. The lane also saves the replacement's start,
// the last fetched copy and consumer sequence 0, as the delivery it judges the next one against: the
// new consumer's first delivery proves every copy between them lost in an exact row, and a later
// jump proves its own. The guarded work row must stay one the durable's proofs do not contain, since
// the replacement delivered copies inside it. Mutants: the row ends at the new consumer's creation
// time (misses the copy lost after it; fails); the row starts at that creation time (misses the copy
// lost before it; fails); the guarded span ends at the sequence after the fetched one (misses the
// copy lost after the replacement; fails); the replacement clears the saved delivery (no exact row
// for the copies before the first delivery; fails).
func TestAReplacedConsumersGapHoldsEveryCopyItCannotProve(t *testing.T) {
	t.Parallel()
	r := newDurableGapRig(t, time.Minute)
	stop := r.run()
	r.awaitFloor(r.copy(91071))
	stop()
	lost := map[uint64]time.Time{}
	before := r.copy(91072)
	lost[before] = r.publishedAt(before)
	r.expire(before)
	r.replaceDurable()
	after := r.copy(91073)
	lost[after] = r.publishedAt(after)
	r.copy(91074)
	proved := r.copy(91075)
	lost[proved] = r.publishedAt(proved)
	last := r.copy(91076)
	for _, seq := range []uint64{after, proved} {
		if err := r.js.DeleteMsg(cievidence.CopiesStream, seq); err != nil {
			t.Fatalf("remove copy %d from the stream: %v", seq, err)
		}
	}
	r.run()
	r.awaitFloor(last)
	r.requireRecorded(91074, 91076)
	var rows []durableGapRow
	testwait.Until(t, "the replacement's row and the proved row", func() (string, bool) {
		found, err := r.pool.Query(t.Context(), `select first_seq, last_seq, gap_from, gap_to, durable_proved from ci_event_gaps order by id`)
		if err != nil {
			return err.Error(), false
		}
		rows, err = pgx.CollectRows(found, func(row pgx.CollectableRow) (durableGapRow, error) {
			var g durableGapRow
			return g, row.Scan(&g.first, &g.last, &g.from, &g.to, &g.proved)
		})
		exact := func(first, last uint64) func(durableGapRow) bool {
			return func(g durableGapRow) bool { return g.proved && g.first == int64(first) && g.last == int64(last) }
		}
		return fmt.Sprintf("%+v (%v)", rows, err), err == nil && len(rows) == 3 &&
			slices.ContainsFunc(rows, exact(before, after)) && slices.ContainsFunc(rows, exact(proved, proved)) &&
			slices.ContainsFunc(rows, func(g durableGapRow) bool { return !g.proved })
	})
	for seq, at := range lost {
		held := slices.ContainsFunc(rows, func(g durableGapRow) bool {
			if g.proved {
				return seq == proved && g.first <= int64(seq) && int64(seq) <= g.last
			}
			return !at.Before(g.from) && !at.After(g.to)
		})
		if !held {
			t.Errorf("lost copy %d, published at %v, is outside every gap row %+v", seq, at, rows)
		}
	}
	ranges := r.ranges("ci_loss_recovery")
	for seq := range lost {
		if !slices.ContainsFunc(ranges, func(g durableGapRange) bool { return g.first <= int64(seq) && int64(seq) <= g.last }) {
			t.Errorf("lost copy %d is outside every loss range %v, so the repair never reads it", seq, ranges)
		}
	}
	var unproved int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from ci_loss_recovery where not ci_loss_proved(stream_epoch, first_seq, last_seq)
		and first_seq <= $1 and last_seq >= $2`, int64(before), int64(after)).Scan(&unproved); err != nil || unproved != 1 {
		t.Errorf("%d loss ranges the durable did not prove hold copies %d..%d (%v), want one: %v", unproved, before, after, err, ranges)
	}
}

// swapDurable removes the given copies from the stream, replaces the copy durable with consumer,
// and returns the new consumer's creation time as the lane reads it, or 0 after a failure. It
// reports a failure without ending the test, so a hook on the lane's goroutine can call it.
func (r *durableGapRig) swapDurable(consumer *natsgo.ConsumerConfig, remove ...uint64) int64 {
	if err := r.js.DeleteConsumer(cievidence.CopiesStream, bus.DispatchCIDurable); err != nil {
		r.t.Errorf("delete the copy durable: %v", err)
		return 0
	}
	for _, seq := range remove {
		if err := r.js.DeleteMsg(cievidence.CopiesStream, seq); err != nil {
			r.t.Errorf("remove copy %d from the stream: %v", seq, err)
		}
	}
	info, err := r.js.AddConsumer(cievidence.CopiesStream, consumer)
	if err != nil {
		r.t.Errorf("replace the copy durable: %v", err)
		return 0
	}
	return info.Created.UnixMicro()
}

// onceBeforeRead runs act once, on the lane's goroutine, as a watch starts to read the broker: the
// first watch that carries a fetched batch, or with batch false the first that carries none.
func (r *durableGapRig) onceBeforeRead(batch bool, act func()) {
	var done atomic.Bool
	hook := func(fetched int) {
		if (fetched > 0) == batch && done.CompareAndSwap(false, true) {
			act()
		}
	}
	r.tuning.beforeRead.Store(&hook)
}

// failClockOnce fails the stream read that follows the consumer read, as a timeout of it does,
// once: the first time the consumer read names the consumer created at created().
func (r *durableGapRig) failClockOnce(created func() int64) {
	var done atomic.Bool
	hook := func(consumer int64) error {
		if consumer == 0 || consumer != created() || !done.CompareAndSwap(false, true) {
			return nil
		}
		return context.DeadlineExceeded
	}
	r.tuning.beforeClock.Store(&hook)
}

func (r *durableGapRig) proved(table string) []durableGapRange {
	r.t.Helper()
	if table == "ci_loss_recovery" {
		return r.ranges(table + " where ci_loss_proved(stream_epoch, first_seq, last_seq)")
	}
	return r.ranges(table + " where durable_proved")
}

func (r *durableGapRig) consumerSeen() int64 {
	r.t.Helper()
	var created int64
	if err := r.pool.QueryRow(r.t.Context(), `select coalesce(consumer_created, 0) from ci_event_positions
		where durable = $1 and worker = 0`, bus.DispatchCICopiesPosition).Scan(&created); err != nil {
		r.t.Fatal(err)
	}
	return created
}

func (r *durableGapRig) recorded(id int64) bool {
	r.t.Helper()
	var held bool
	if err := r.pool.QueryRow(r.t.Context(), `select exists (select from ci_check_runs where check_run_id = $1)`, id).Scan(&held); err != nil {
		r.t.Fatal(err)
	}
	return held
}

func holdsCopy(ranges []durableGapRange, seq uint64) bool {
	return slices.ContainsFunc(ranges, func(g durableGapRange) bool { return g.first <= int64(seq) && int64(seq) <= g.last })
}

// TestABatchTheReplacedConsumerDeliveredProvesNothingForItsReplacement pins whose deliveries a
// fetched batch is. The lane fetches by the durable's name, so a consumer replaced between the
// fetch and the watch's read of the consumer may have delivered the batch. Consumer A starts past
// two copies and delivers the copy after them as its consumer sequence 1; B replaces A before the
// watch reads the consumer, and can still deliver both copies. A's delivery follows the
// replacement's start in consumer sequence, so judged as B's it proves both copies lost while B
// goes on to deliver them. The lane must take no proof from a batch whose consumer it cannot name,
// whether the watch commits or its last stream read fails after the consumer read. Mutants: the
// batch judged as the consumer the watch read (both copies proved lost; fails the first case); a
// failed watch that keeps the batch for the consumer it read (the next watch proves both lost;
// fails the second case).
func TestABatchTheReplacedConsumerDeliveredProvesNothingForItsReplacement(t *testing.T) {
	t.Parallel()
	for _, failed := range []bool{false, true} {
		name := "the watch commits"
		if failed {
			name = "the stream read after the consumer read fails"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newDurableGapRig(t, time.Minute)
			stop := r.run()
			r.awaitFloor(r.copy(91081))
			stop()
			r.copy(91082)
			r.copy(91083)
			start := r.copy(91084)
			late := durableGapConsumer(time.Minute)
			late.DeliverPolicy, late.OptStartSeq = natsgo.DeliverByStartSequencePolicy, start
			if r.swapDurable(late) == 0 {
				t.FailNow()
			}
			var replacement atomic.Int64
			r.onceBeforeRead(true, func() { replacement.Store(r.swapDurable(durableGapConsumer(time.Minute))) })
			if failed {
				r.failClockOnce(replacement.Load)
			}
			r.run()
			r.requireRecorded(91082, 91083, 91084)
			r.awaitFloor(start)
			if gaps, loss := r.proved("ci_event_gaps"), r.proved("ci_loss_recovery"); len(gaps) != 0 || len(loss) != 0 {
				t.Fatalf("the replaced consumer's batch proved gaps %v and loss ranges %v, want none: its replacement delivered every copy\n%s",
					gaps, loss, r.logs.String())
			}
		})
	}
}

// TestACopyLostAfterAReplacementDuringAFetchIsInALossRange pins the replacement's start when the
// durable is replaced between a fetch and the watch that judges it. The old consumer delivers two
// copies after the last fetched one, and its replacement takes over before the watch reads the
// consumer, after both copies left the stream, so it never delivers them. A copy published after
// that watch then leaves the stream before the replacement's first delivery. Judged as the
// replacement's, the old batch moved the saved delivery off the replacement's start, so that first
// delivery proved nothing and the copy lay in no loss range. Every copy the lane never applied must
// lie in a loss range, and the lost one in a range the durable proved. Mutants: the batch judged as
// the consumer the watch read (the copy is in no range; fails); the replacement clears the saved
// delivery (fails).
func TestACopyLostAfterAReplacementDuringAFetchIsInALossRange(t *testing.T) {
	t.Parallel()
	r := newDurableGapRig(t, time.Minute)
	stop := r.run()
	floor := r.copy(91091)
	r.awaitFloor(floor)
	stop()
	fetched := map[int64]uint64{91092: r.copy(91092), 91093: r.copy(91093)}
	var replacement atomic.Int64
	r.onceBeforeRead(true, func() {
		replacement.Store(r.swapDurable(durableGapConsumer(time.Minute), floor, fetched[91092], fetched[91093]))
	})
	stop = r.run()
	testwait.Until(t, "the lane to record the replacement", func() (string, bool) {
		seen := r.consumerSeen()
		return fmt.Sprintf("consumer %d, replacement %d", seen, replacement.Load()), seen != 0 && seen == replacement.Load()
	})
	stop()
	lost := r.copy(91094)
	if err := r.js.DeleteMsg(cievidence.CopiesStream, lost); err != nil {
		t.Fatalf("remove copy %d from the stream: %v", lost, err)
	}
	first := r.copy(91095)
	r.run()
	r.awaitFloor(first)
	r.requireRecorded(91095)
	ranges := r.ranges("ci_loss_recovery")
	fetched[91094] = lost
	for id, seq := range fetched {
		if !r.recorded(id) && !holdsCopy(ranges, seq) {
			t.Errorf("copy %d was never applied and is outside every loss range %v, so the repair never reads it\n%s", seq, ranges, r.logs.String())
		}
	}
	if proved := r.proved("ci_loss_recovery"); !holdsCopy(proved, lost) {
		t.Errorf("lost copy %d is in no loss range the durable proved %v: the replacement's first delivery proves it", lost, proved)
	}
}

// TestAWatchThatFailsAfterItReadsTheConsumerKeepsThatConsumer pins what a failed watch leaves for
// the next fetch. The durable is replaced while the lane is idle, and the watch that first reads
// the replacement fails at its last stream read, as a timeout does. The replacement then delivers a
// copy, passes one that left the stream, and delivers the next under consecutive consumer
// sequences. The consumer the failed watch read is the one that delivered the next batch, so that
// batch proves the copy lost. Mutant: the lane keeps only a committed watch's read of the consumer
// (the batch cannot be named and is handed back, and nothing proves the copy lost; fails).
func TestAWatchThatFailsAfterItReadsTheConsumerKeepsThatConsumer(t *testing.T) {
	t.Parallel()
	r := newDurableGapRig(t, time.Minute)
	r.run()
	r.awaitFloor(r.copy(91101))
	var replacement atomic.Int64
	var lost, last atomic.Uint64
	r.onceBeforeRead(false, func() {
		var seqs []uint64
		for _, id := range []int64{91102, 91103, 91104} {
			seq, err := r.publishCopy(id)
			if err != nil {
				r.t.Error(err)
				return
			}
			seqs = append(seqs, seq)
		}
		lost.Store(seqs[1])
		last.Store(seqs[2])
		replacement.Store(r.swapDurable(durableGapConsumer(time.Minute), seqs[1]))
	})
	r.failClockOnce(replacement.Load)
	testwait.Until(t, "the idle watch to replace the durable", func() (int64, bool) {
		return replacement.Load(), replacement.Load() != 0
	})
	r.awaitFloor(last.Load())
	r.requireRecorded(91102, 91104)
	want := []durableGapRange{{int64(lost.Load()), int64(lost.Load())}}
	if gaps, loss := r.proved("ci_event_gaps"), r.proved("ci_loss_recovery"); !slices.Equal(gaps, want) || !slices.Equal(loss, want) {
		t.Fatalf("the replacement's batch proved gaps %v and loss ranges %v, want %v\n%s", gaps, loss, want, r.logs.String())
	}
}

// TestALateStartReplacementProvesNothingForTheCopiesItPasses pins the replacement anchor. A
// replacement created to start at a later sequence passes over copies the stream still holds, so
// its first delivery after the saved position proves nothing about them: only a consumer that
// delivers from the stream's first message makes that proof. The copies stay in the stream, on all
// three replicas, while the replacement delivers past them. The lane records the replacement as one
// opaque row at the copy after the fetched one (consumer_recreated_unguarded, no work row), and the
// replacement's first delivery, judged from the fetched copy as an unchained start, jumps the copies
// it passes: an unattributed jump the durable did not prove, with its work row, so the repair reads
// their receipts. Mutants: the anchor for any delivery policy (the two stored copies proved lost;
// fails); no start for a delivery with no saved pair (no jump row; fails).
func TestALateStartReplacementProvesNothingForTheCopiesItPasses(t *testing.T) {
	t.Parallel()
	r := newDurableGapRig(t, time.Minute)
	stop := r.run()
	fetched := r.copy(91111)
	r.awaitFloor(fetched)
	stop()
	stored := []uint64{r.copy(91112), r.copy(91113)}
	start := r.copy(91114)
	late := durableGapConsumer(time.Minute)
	late.DeliverPolicy, late.OptStartSeq = natsgo.DeliverByStartSequencePolicy, start
	if r.swapDurable(late) == 0 {
		t.FailNow()
	}
	r.run()
	r.awaitFloor(start)
	r.requireRecorded(91114)
	want := fmt.Sprintf("%d..%d %s, %d..%d %s", fetched+1, fetched+1, cievents.CIGapConsumerRecreatedUnguarded,
		stored[0], stored[1], cievents.CIGapUnattributedJump)
	testwait.Until(t, "the lane to record the replacement and the copies it passes", func() (string, bool) {
		var got string
		err := r.pool.QueryRow(t.Context(), `select coalesce(string_agg(first_seq || '..' || last_seq || ' ' || coalesce(reason, 'null'),
			', ' order by first_seq, last_seq, id), '') from ci_event_gaps`).Scan(&got)
		return fmt.Sprintf("%q (%v), want %q", got, err, want), err == nil && got == want
	})
	if work := r.ranges("ci_loss_recovery"); !slices.Equal(work, []durableGapRange{{int64(stored[0]), int64(stored[1])}}) {
		t.Errorf("the work rows are %v, want only the jump's %d..%d: the opaque replacement row has none", work, stored[0], stored[1])
	}
	for _, seq := range stored {
		if _, err := r.js.GetMsg(cievidence.CopiesStream, seq); err != nil {
			t.Fatalf("copy %d left the stream: %v", seq, err)
		}
	}
	if gaps, loss := r.proved("ci_event_gaps"), r.proved("ci_loss_recovery"); len(gaps) != 0 || len(loss) != 0 {
		t.Fatalf("a replacement that starts at %d proved gaps %v and loss ranges %v over copies %v the stream still holds, want none\n%s",
			start, gaps, loss, stored, r.logs.String())
	}
}

// TestABatchFetchedBeforeAFilterChangeIsJudgedAsNarrowed pins the plan owner's M5 ruling. The copy
// durable delivers copies a and c, after b left the stream, under consecutive consumer sequences;
// its filter is narrowed to the copies' own subject between that fetch and the watch that judges
// it. The batch is the same consumer's, so the lane applies it and judges it as a narrowed one: the
// jump over b proves nothing, and once no reader can be handed b the lane records it as a gap the
// durable did not prove (consumer_filter_not_the_whole_stream), then goes quiet.
// Red on the parent: the lane applies the batch unjudged, so b is recorded nowhere (no row; fails).
// Mutant: a batch across a filter change left unjudged (no row; fails).
func TestABatchFetchedBeforeAFilterChangeIsJudgedAsNarrowed(t *testing.T) {
	t.Parallel()
	r := newDurableGapRig(t, time.Minute)
	stop := r.run()
	r.awaitFloor(r.copy(91241))
	stop()
	r.copy(91242)
	lost := r.copy(91243)
	last := r.copy(91244)
	if err := r.js.DeleteMsg(cievidence.CopiesStream, lost); err != nil {
		t.Fatalf("remove copy %d from the middle of the stream: %v", lost, err)
	}
	item := ciEnvelope(contracts.GithubCheckRun, "durable-gap-91242", checkRunBodyAt(91242, durableGapHead, "success"))
	narrowed := durableGapConsumer(time.Minute)
	narrowed.FilterSubject = contracts.GitHubCICopyReferenceStreamSubject(item.Topic)
	r.onceBeforeRead(true, func() {
		if _, err := r.js.UpdateConsumer(cievidence.CopiesStream, narrowed); err != nil {
			r.t.Errorf("narrow the copy durable's filter to %s: %v", narrowed.FilterSubject, err)
		}
	})
	r.run()
	r.awaitFloor(last)
	r.requireRecorded(91242, 91244)
	want := fmt.Sprintf("%d..%d %s", lost, lost, cievents.CIGapFilterNarrowed)
	testwait.Until(t, "the lane to record the copy the narrowed batch jumped", func() (string, bool) {
		var got string
		err := r.pool.QueryRow(t.Context(), `select coalesce(string_agg(first_seq || '..' || last_seq || ' ' || coalesce(reason, 'null'),
			', ' order by id), '') from ci_event_gaps`).Scan(&got)
		return fmt.Sprintf("%q (%v), want %q", got, err, want), err == nil && got == want
	})
	if gaps, loss := r.proved("ci_event_gaps"), r.proved("ci_loss_recovery"); len(gaps) != 0 || len(loss) != 0 {
		t.Errorf("a batch judged as narrowed proved gaps %v and loss ranges %v, want none\n%s", gaps, loss, r.logs.String())
	}
}

func TestARestoredFilterCannotProveARetainedCopyLost(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newDurableGapRig(t, time.Minute)
	stop := r.run()
	first := r.copy(91251)
	r.awaitFloor(first)
	stop()

	skipped := ciEnvelope(contracts.GithubCheckSuite, "durable-gap-91252", suiteDeliveryBody)
	skipped.Topic = contracts.GitHubCICopyReferenceStreamSubject(skipped.Topic)
	ack, err := r.js.PublishMsg(ciMessage(t, skipped))
	if err != nil {
		t.Fatal(err)
	}
	last := r.copy(91253)
	if ack.Stream != cievidence.CopiesStream || ack.Sequence != first+1 || last != ack.Sequence+1 {
		t.Fatalf("the copies are %d, %s:%d, %d, want consecutive copies in the copy stream", first, ack.Stream, ack.Sequence, last)
	}

	lane := dedicatedCILanes[0]
	intake := newCILane(r.tuning, r.client, r.pool, r.leases, r.registry, lane.stream, lane.durable, lane.positionKey)
	meters := metrics.New()
	intake.metrics = registerCIIntakeMetrics(meters, intake.heldCount, intake.replayer.Attempts)
	intake.windowFailures = ciIntakeWindowFailures(meters)
	hold := intake.tryBind(ctx)
	if hold == nil {
		t.Fatal("take the copy lane before the filter changes")
	}
	t.Cleanup(func() { intake.releaseNow(hold) })
	from := intake.seen
	before, err := r.js.ConsumerInfo(lane.stream, lane.durable)
	if err != nil || !from.covers {
		t.Fatalf("the pre-fetch read did not see a full filter: %+v, %v", from, err)
	}
	narrowed := before.Config
	narrowed.FilterSubject = contracts.GitHubCICopyReferenceStreamSubject(ciCopySubject(contracts.GithubCheckRun))
	if _, err := r.js.UpdateConsumer(lane.stream, &narrowed); err != nil {
		t.Fatal(err)
	}
	messages, err := r.client.FetchCIFrom(ctx, lane.stream, lane.durable, 1, time.Second)
	if err != nil || len(messages) != 1 || messages[0].StreamSeq != last ||
		messages[0].ConsumerSeq != before.Delivered.Consumer+1 {
		t.Fatalf("the narrowed fetch gave %+v, %v, want copy %d at consumer sequence %d",
			messages, err, last, before.Delivered.Consumer+1)
	}
	restored, err := r.js.UpdateConsumer(lane.stream, &before.Config)
	if err != nil || !restored.Created.Equal(before.Created) {
		t.Fatalf("the full filter was not restored to the same consumer: %+v, %v", restored, err)
	}
	if err := intake.watch(ctx, from, messages...); err != nil {
		t.Fatal(err)
	}
	if !intake.seen.covers || intake.seen.of != from.of {
		t.Fatalf("the two reads must see the same full consumer: %+v then %+v", from, intake.seen)
	}
	if _, err := r.js.GetMsg(lane.stream, ack.Sequence); err != nil {
		t.Fatalf("the skipped copy %d must still be retained: %v", ack.Sequence, err)
	}
	if gaps, loss := r.proved("ci_event_gaps"), r.proved("ci_loss_recovery"); len(gaps) != 0 || len(loss) != 0 {
		t.Errorf("the restored filter proved gap %v and loss %v over retained copy %d, want no proof", gaps, loss, ack.Sequence)
	}
	if want := []durableGapRange{{int64(ack.Sequence), int64(ack.Sequence)}}; !slices.Equal(r.ranges("ci_event_gaps"), want) {
		t.Errorf("the retained copy should keep an unproved gap warning for %v", want)
	}
}

// TestALeaderChangeIsNoGapWhileTheDurableDeliversEveryCopy pins the no-false-gap rule across a
// forced change of the stream's and the durable's leaders on the three-replica stream: once while
// the lane is stopped with copies waiting, once while it runs. The durable delivers every copy, so
// neither table may hold a range. Mutant: a watch that takes the stream's first sequence after a
// leader change as proof (fails if the new leader reports a different first sequence).
func TestALeaderChangeIsNoGapWhileTheDurableDeliversEveryCopy(t *testing.T) {
	t.Parallel()
	r := newDurableGapRig(t, time.Minute)
	stop := r.run()
	r.awaitFloor(r.copy(91141))
	stop()
	var last uint64
	for _, id := range []int64{91142, 91143, 91144} {
		last = r.copy(id)
	}
	r.stepDown()
	r.run()
	r.awaitFloor(last)
	r.stepDown()
	r.awaitFloor(r.copy(91145))
	r.requireRecorded(91142, 91143, 91144, 91145)
	r.awaitQuiet()
	r.requireNoRanges()
}

// stepDown asks the copy stream's and the durable's leaders to step down
// ($JS.API.STREAM.LEADER.STEPDOWN, $JS.API.CONSUMER.LEADER.STEPDOWN) and waits for a new stream
// leader.
func (r *durableGapRig) stepDown() {
	r.t.Helper()
	before, err := r.js.StreamInfo(cievidence.CopiesStream)
	if err != nil || before.Cluster == nil || before.Cluster.Leader == "" {
		r.t.Fatalf("read the copy stream's leader: %+v, %v", before, err)
	}
	for _, subject := range []string{
		"$JS.API.STREAM.LEADER.STEPDOWN." + cievidence.CopiesStream,
		"$JS.API.CONSUMER.LEADER.STEPDOWN." + cievidence.CopiesStream + "." + bus.DispatchCIDurable,
	} {
		msg, err := r.admin.Request(subject, nil, 10*time.Second)
		if err != nil || strings.Contains(string(msg.Data), `"error"`) {
			r.t.Fatalf("%s: %v %s", subject, err, msgData(msg))
		}
	}
	testwait.Until(r.t, "a new copy stream leader", func() (string, bool) {
		info, err := r.js.StreamInfo(cievidence.CopiesStream)
		if err != nil || info.Cluster == nil {
			return fmt.Sprint(err), false
		}
		return info.Cluster.Leader, info.Cluster.Leader != "" && info.Cluster.Leader != before.Cluster.Leader
	})
}

func msgData(msg *natsgo.Msg) string {
	if msg == nil {
		return ""
	}
	return string(msg.Data)
}

// TestASpanHeldForAnotherReadersDeliveriesOutlivesItsHolder pins a jump the lane holds while an
// earlier holder's deliveries are pending. The holder stops before they settle, the copies expire
// unapplied, and the next holder's saved position and delivery are past the span: it must still
// record the span as a gap the durable did not prove, from the holds the stopped holder stored.
// Mutant: held spans kept in process memory only (the next holder records nothing; fails).
func TestASpanHeldForAnotherReadersDeliveriesOutlivesItsHolder(t *testing.T) {
	t.Parallel()
	r := newDurableGapRig(t, time.Minute)
	stop := r.run()
	r.awaitFloor(r.copy(91211))
	stop()
	first := r.copy(91212)
	last := r.copy(91213)
	r.leaveUnacknowledged(2)
	r.copy(91214)
	stop = r.run()
	r.requireRecorded(91214)
	r.awaitUnproved(1)
	r.requireNoRanges()
	stop()
	r.expire(last)
	testwait.Until(t, "the durable to hold no unacknowledged delivery", func() (string, bool) {
		info, err := r.js.ConsumerInfo(cievidence.CopiesStream, bus.DispatchCIDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d unacknowledged", info.NumAckPending), info.NumAckPending == 0
	})
	r.run()
	r.awaitFloor(r.copy(91215))
	r.awaitUnprovedSpan(first, last)
}

// TestAJumpHeldPastTheCopyAgeIsRecordedThoughOthersArePending pins the bound on a held jump. Every
// copy of the span was published before the delivery that jumped it, so once the copy stream's age
// limit has passed since that delivery, no reader can be handed one of them again: the span is
// recorded although unrelated deliveries are still pending, and not a second before.
// Mutant: no bound, the jump waits for every pending delivery to clear (kept; fails).
func TestAJumpHeldPastTheCopyAgeIsRecordedThoughOthersArePending(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	jump := ciGap{epoch: 7, firstSeq: 5, lastSeq: 6, count: 1, from: at.Add(-time.Minute), to: at, reason: ciGapUnattributedJump}
	judge := func(now time.Time) ([]ciJump, []ciGap) {
		finding := ciGapFinding{}
		held := []ciJump{{gap: jump, delivered: map[uint64]bool{}}}
		kept := judgeCIJumps(held, &finding, ciStreamReading{epoch: 7, othersPending: true, maxAge: time.Hour, now: now, ruleNow: now})
		return kept, finding.gaps
	}
	if kept, gaps := judge(at.Add(time.Hour - time.Second)); len(kept) != 1 || len(gaps) != 0 {
		t.Fatalf("a second before the copy age passed the jumping delivery the lane kept %v and recorded %v, want the span held", kept, gaps)
	}
	if kept, gaps := judge(at.Add(time.Hour)); len(kept) != 0 || !slices.Equal(gaps, []ciGap{jump}) {
		t.Fatalf("once the copy age passed the jumping delivery the lane kept %v and recorded %v, want %v recorded", kept, gaps, jump)
	}
}

// TestAHandedBackCopyThatExpiresWithNothingAfterItIsAnUnprovedTail pins a quiet durable whose
// last copies this lane handed back. Their applies fail, they expire before a retry applies them,
// and no later copy arrives: the broker holds nothing for any reader, so the lane's own record of
// the hand-back is stale, and the tail runs from the first copy it handed back.
// The applies fail until the span is recorded: a copy the lane still held when the stream dropped
// it would apply once commits work again, and the tail would rightly start after it.
// Mutants: hand-backs kept until a gap is found (no tail; fails); the tail starting after the
// copies the lane fetched (no tail; fails).
func TestAHandedBackCopyThatExpiresWithNothingAfterItIsAnUnprovedTail(t *testing.T) {
	t.Parallel()
	r := newDurableGapRig(t, time.Minute)
	r.run()
	r.awaitFloor(r.copy(91221))
	failingCommits(r.ciRig)
	first := r.copy(91222)
	last := r.copy(91223)
	testwait.Until(t, "the lane to fetch both copies and hand them back", func() (string, bool) {
		info, err := r.js.ConsumerInfo(cievidence.CopiesStream, bus.DispatchCIDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("delivered %d, %d redelivered", info.Delivered.Stream, info.NumRedelivered),
			info.Delivered.Stream >= last && info.NumRedelivered > 0
	})
	r.expire(last)
	r.awaitUnprovedSpan(first, last)
}

// TestATailAndTheProofOfItsSpanCountTheirCopiesOnce pins a quiet tail that the next copy's delivery
// proves (design r8 4.12, rows as sets that may overlap). The tail and the proof are two
// observations of one extent: two gap rows, the tail's not durable-proved and the proof's
// durable-proved, with one work row of that extent, which the union of proofs then contains
// (ci_loss_proved). The copy counter grows with the union of counted copies, so it counts the span's
// copies once.
// Mutants: the counter adds each row's length (the copies counted twice; fails); the proof not
// stored as durable-proved (the work row reads unproved; fails).
func TestATailAndTheProofOfItsSpanCountTheirCopiesOnce(t *testing.T) {
	t.Parallel()
	r := newDurableGapRig(t, time.Minute)
	stop := r.run()
	floor := r.copy(91231)
	r.awaitFloor(floor)
	stop()
	first := r.copy(91232)
	last := r.copy(91233)
	r.expire(last)
	r.run()
	r.awaitUnprovedSpan(first, last)
	r.awaitFloor(r.copy(91234))
	want := []durableGapRange{{int64(first), int64(last)}}
	testwait.Until(t, "the next copy to prove the tail", func() (string, bool) {
		gaps, loss := r.proved("ci_event_gaps"), r.proved("ci_loss_recovery")
		return fmt.Sprintf("proved gaps %v, proved loss ranges %v", gaps, loss), slices.Equal(gaps, want) && slices.Equal(loss, want)
	})
	if gaps := r.ranges("ci_event_gaps"); !slices.Equal(gaps, []durableGapRange{want[0], want[0]}) {
		t.Errorf("the lane holds gap rows %v for one tail and its proof, want two rows %v", gaps, want[0])
	}
	if loss := r.ranges("ci_loss_recovery"); !slices.Equal(loss, want) {
		t.Errorf("the lane holds work rows %v for one tail and its proof, want one row %v", loss, want)
	}
	if counted := ciMetricValue(t, r.meters, "envoy_dispatch_ci_intake_gap_copies_total"); counted != int64(last-first+1) {
		t.Errorf("the lane counted %d copies for one tail of %d and its proof, want each once", counted, last-first+1)
	}
}
