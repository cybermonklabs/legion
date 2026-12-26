package events

import (
	"context"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

type deliverySeries struct {
	count   int64
	sum     float64
	buckets map[string]int64
}

func deliverySeriesOf(t *testing.T, registry *metrics.Registry, path DeliveryPath) deliverySeries {
	t.Helper()
	series := deliverySeries{buckets: map[string]int64{}}
	label := `path="` + string(path) + `"`
	for line := range strings.SplitSeq(string(registry.Text(LiveDeliveryMetric)), "\n") {
		cut := strings.LastIndexByte(line, ' ')
		if cut < 0 || strings.HasPrefix(line, "#") || !strings.Contains(line, label) {
			continue
		}
		name, value := line[:cut], line[cut+1:]
		switch {
		case strings.HasPrefix(name, LiveDeliveryMetric+"_bucket"):
			bound := name[strings.Index(name, `le="`)+4 : len(name)-2]
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("the bucket line %q: %v", line, err)
			}
			series.buckets[bound] = count
		case strings.HasPrefix(name, LiveDeliveryMetric+"_count"):
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("the count line %q: %v", line, err)
			}
			series.count = count
		case strings.HasPrefix(name, LiveDeliveryMetric+"_sum"):
			sum, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("the sum line %q: %v", line, err)
			}
			series.sum = sum
		}
	}
	return series
}

// The stamp of a commit whose notification arrives late still times the frame that waited for
// it from the commit: a frame written 100 ms after a commit whose stamp reaches the framing
// process 2 s after that commit is observed at 0.1 s, neither at the 2 s the stamp took nor at
// nothing. The committing process and the framing process are two timers of live deliveries on
// one database, the stamp going through Postgres on store.CommitsChannel as between two servers; one
// fake clock is both processes' clock, and the stamp's send is held until the fake reaches 2 s.
func TestALateStampStillTimesFromTheCommit(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	fake := clocktest.New(time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC))
	framingRegistry := metrics.New()
	framing := NewLiveDelivery(framingRegistry, fake)
	listening, stopListening := context.WithCancel(context.Background())
	listened := make(chan struct{})
	go func() {
		defer close(listened)
		(&pglisten.Listener{Owner: "dispatch", Dial: database.Pool.Listener, Channels: []string{store.CommitsChannel}, OnNotify: framing.Heard}).Run(listening)
	}()
	t.Cleanup(func() {
		stopListening()
		<-listened
	})
	send := func(ctx context.Context, payloads []string) error {
		return store.NotifyCommits(ctx, database.Pool, payloads)
	}
	const probeID = -1
	testwait.Until(t, "the framing process to hear a probe stamp on its LISTEN", func() (error, bool) {
		if err := send(context.Background(), encodeStamps([]commitStamp{{at: fake.Now(), ids: []int64{probeID}}})); err != nil {
			return err, false
		}
		framing.mu.Lock()
		_, heard := framing.stamps[probeID]
		framing.mu.Unlock()
		return nil, heard
	})

	committing := NewLiveDelivery(metrics.New(), fake)
	held := make(chan struct{})
	runSender(t, committing, func(ctx context.Context, payloads []string) error {
		<-held
		return send(ctx, payloads)
	})
	const id = 41
	committing.committed([]int64{id})
	fake.Advance(100 * time.Millisecond)
	framing.Delivered(DeliveredSocket, id, time.Time{}, framing.Now())
	if waiting := framing.Waiting(); waiting != 1 {
		t.Fatalf("the frame written before its stamp came: %d deliveries wait, want 1", waiting)
	}
	fake.Advance(1900 * time.Millisecond)
	close(held)
	testwait.Until(t, "the late stamp to reach the framing process", func() (int, bool) {
		waiting := framing.Waiting()
		return waiting, waiting == 0
	})
	series := deliverySeriesOf(t, framingRegistry, DeliveredSocket)
	if series.count != 1 || math.Abs(series.sum-0.1) > 1e-6 || series.buckets["0.075"] != 0 || series.buckets["0.1"] != 1 {
		t.Fatalf("the frame was observed %d times summing %g s (buckets %v), want once at 0.1 s, the frame's time less the commit's", series.count, series.sum, series.buckets)
	}
}

func runSender(t *testing.T, d *LiveDelivery, exec func(ctx context.Context, payloads []string) error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.SendCommits(ctx, exec)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// A delivery whose commit time has not come within 60 s is observed in the top bucket, +Inf, with
// the sum kept finite, and counted in the unstamped line, which is written within a second of
// each change and at most once a second; a stamp that comes after that changes nothing. Every
// moment is the fake clock's.
func TestAFrameWithNoStampIn60SecondsIsTopBucket(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC))
	registry := metrics.New()
	d := NewLiveDelivery(registry, fake)
	logged := &logtest.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	d.logger = func() *slog.Logger { return logger }
	unstampedLines := func() []string {
		var totals []string
		for line := range strings.SplitSeq(logged.String(), "\n") {
			if strings.Contains(line, `msg="`+UnstampedMessage+`"`) {
				totals = append(totals, line[strings.Index(line, "total="):])
			}
		}
		return totals
	}

	d.Delivered(DeliveredSocket, 7, time.Time{}, d.Now())
	fake.Advance(StampWait - time.Millisecond)
	if series := deliverySeriesOf(t, registry, DeliveredSocket); series.count != 0 {
		t.Fatalf("a frame 1 ms short of its wait is observed already: %+v", series)
	}
	fake.Advance(time.Millisecond)
	series := deliverySeriesOf(t, registry, DeliveredSocket)
	if series.count != 1 || series.buckets["60"] != 0 || series.buckets["+Inf"] != 1 || math.IsInf(series.sum, 0) {
		t.Fatalf("a frame that waited 60 s for its stamp: %+v, want one observation in +Inf alone with a finite sum", series)
	}
	if lines := unstampedLines(); len(lines) != 1 || lines[0] != "total=1" {
		t.Fatalf("the unstamped lines are %q, want one, total=1, at once", lines)
	}
	d.stampLate(7)
	if series := deliverySeriesOf(t, registry, DeliveredSocket); series.count != 1 {
		t.Fatalf("a stamp that came after the frame's wait observed it again: %+v", series)
	}

	d.Delivered(DeliveredSocket, 8, time.Time{}, d.Now())
	d.Delivered(DeliveredBus, 9, time.Time{}, d.Now())
	fake.Advance(StampWait)
	if bus := deliverySeriesOf(t, registry, DeliveredBus); bus.count != 1 || bus.buckets["+Inf"] != 1 || bus.buckets["60"] != 0 {
		t.Fatalf("a publish that waited 60 s for its stamp: %+v, want one observation in +Inf", bus)
	}
	if lines := unstampedLines(); len(lines) != 2 || lines[1] != "total=2" {
		t.Fatalf("the unstamped lines are %q, want a second, total=2, at once, and the third held for a second", lines)
	}
	fake.Advance(unstampedLogEvery)
	if lines := unstampedLines(); len(lines) != 3 || lines[2] != "total=3" {
		t.Fatalf("the unstamped lines are %q, want a third, total=3, a second after the second", lines)
	}
	if unstamped := d.Unstamped(); unstamped != 3 {
		t.Fatalf("Unstamped = %d, want 3", unstamped)
	}
	for _, delayedExpiry := range []bool{false, true} {
		name := "reversed registration"
		if delayedExpiry {
			name = "reversed registration with a delayed expiry callback"
		}
		t.Run(name, func(t *testing.T) {
			at := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
			fake := clocktest.New(at.Add(4 * time.Second))
			registry := metrics.New()
			d := NewLiveDelivery(registry, fake)
			d.Delivered(DeliveredSocket, 71, time.Time{}, at.Add(4*time.Second))
			d.Delivered(DeliveredSocket, 70, time.Time{}, at)
			if delayedExpiry {
				fake.StepWall(58 * time.Second)
			} else {
				fake.Advance(56*time.Second - time.Millisecond)
				if series := deliverySeriesOf(t, registry, DeliveredSocket); series.count != 0 {
					t.Fatalf("a delivery expired before its own deadline: %+v", series)
				}
				fake.Advance(time.Millisecond)
				if series := deliverySeriesOf(t, registry, DeliveredSocket); series.count != 1 || series.buckets["60"] != 0 || series.buckets["+Inf"] != 1 {
					t.Fatalf("the earlier ACK did not expire at its own deadline: %+v", series)
				}
				fake.Advance(2 * time.Second)
			}
			d.Heard("", strconv.FormatInt(at.UnixMicro(), 10)+":70")
			if series := deliverySeriesOf(t, registry, DeliveredSocket); series.count != 1 || series.buckets["60"] != 0 || series.buckets["+Inf"] != 1 {
				t.Fatalf("a stamp 62 s after its ACK must remain in +Inf: %+v", series)
			}
			if waiting := d.Waiting(); waiting != 1 {
				t.Fatalf("%d deliveries still wait, want the later ACK alone", waiting)
			}
			d.Heard("", strconv.FormatInt(at.UnixMicro(), 10)+":71")
			d.GiveUpWaiting()
			fake.Advance(StampWait)
			if series := deliverySeriesOf(t, registry, DeliveredSocket); series.count != 2 || series.buckets["60"] != 1 || series.buckets["+Inf"] != 2 || math.Abs(series.sum-(unstampedSeconds+4)) > 1e-9 {
				t.Fatalf("the two ACKs were not observed once under their own deadlines: %+v", series)
			}
			if total := d.Unstamped(); total != 1 {
				t.Fatalf("unstamped deliveries %d, want only the earlier ACK", total)
			}
		})
	}
	for _, tc := range []struct {
		name    string
		arrival time.Duration
		stamped bool
	}{
		{"cached stamp just before cutoff", StampWait - time.Nanosecond, true},
		{"cached stamp at cutoff", StampWait, false},
		{"cached stamp after cutoff", StampWait + time.Nanosecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
			fake := clocktest.New(at)
			registry := metrics.New()
			d := NewLiveDelivery(registry, fake)
			payload := strconv.FormatInt(at.Add(-100*time.Millisecond).UnixMicro(), 10) + ":70"
			d.Delivered(DeliveredSocket, 71, time.Time{}, at)
			fake.Advance(tc.arrival)
			d.Heard("", payload+",71")
			fake.Advance(10 * time.Second)
			d.Heard("", strconv.FormatInt(at.Add(-time.Second).UnixMicro(), 10)+":70,71")
			took, stamped := d.Delivered(DeliveredSocket, 70, time.Time{}, at)
			wantTook, wantWithin, wantUnstamped, wantSum := time.Duration(0), int64(0), int64(2), 2*unstampedSeconds
			if tc.stamped {
				wantTook, wantWithin, wantUnstamped, wantSum = 100*time.Millisecond, 2, 0, 0.2
			}
			if took != wantTook || stamped != tc.stamped {
				t.Errorf("cached stamp answers %v (stamped %v), want %v (stamped %v)", took, stamped, wantTook, tc.stamped)
			}
			if waiting := d.Waiting(); waiting != 0 {
				t.Errorf("%d deliveries still wait after their stamp arrived, want none", waiting)
			}
			d.GiveUpWaiting()
			fake.Advance(StampWait)
			d.Heard("", payload+",71")
			if series := deliverySeriesOf(t, registry, DeliveredSocket); series.count != 2 || series.buckets["0.1"] != wantWithin ||
				series.buckets["60"] != wantWithin || series.buckets["+Inf"] != 2 || math.Abs(series.sum-wantSum) > 1e-9 {
				t.Errorf("cached and waiting stamps produced %+v, want two observations, %d at 0.1 s, summing %g s", series, wantWithin, wantSum)
			}
			if total := d.Unstamped(); total != wantUnstamped {
				t.Errorf("unstamped deliveries %d, want %d", total, wantUnstamped)
			}
		})
	}
}

func (d *LiveDelivery) stampLate(id int64) {
	now := d.clock.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stampLocked(id, now.Add(-time.Minute), now)
}

// Delivered answers the time from the event's commit to the delivery where the event's stamp is
// here, and nothing where the delivery waits for its stamp, rather than a time of none.
func TestDeliveredAnswersTheCommitTimeOnlyWhereItsStampIsHere(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC))
	d := NewLiveDelivery(metrics.New(), fake)
	d.Heard("", strconv.FormatInt(fake.Now().Add(-250*time.Millisecond).UnixMicro(), 10)+":5")
	if took, stamped := d.Delivered(DeliveredBus, 5, fake.Now().Add(-time.Hour), d.Now()); !stamped || took != 250*time.Millisecond {
		t.Errorf("a delivery whose stamp is here answers %v (stamped %v), want 250ms from its commit", took, stamped)
	}
	if took, stamped := d.Delivered(DeliveredBus, 6, fake.Now().Add(-time.Hour), d.Now()); stamped || took != 0 {
		t.Errorf("a delivery whose stamp has not come answers %v (stamped %v), want nothing", took, stamped)
	}
	if waiting := d.Waiting(); waiting != 1 {
		t.Errorf("%d deliveries wait for their stamp, want the one whose stamp has not come", waiting)
	}
}

// The stamps of one statement are split into notifications of at most stampPayloadBytes, every id
// in one of them under its own commit's time, and read back as they were written.
func TestEveryStampOfABigCommitIsSentWithinTheNotificationBound(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 4, 0, 0, 123456000, time.UTC)
	big := commitStamp{at: at, ids: make([]int64, 2000)}
	for index := range big.ids {
		big.ids[index] = int64(1_000_000_000 + index)
	}
	small := commitStamp{at: at.Add(time.Second), ids: []int64{7, 8}}
	payloads := encodeStamps([]commitStamp{big, small})
	if len(payloads) < 2 {
		t.Fatalf("2,002 stamps went in %d notifications, want several", len(payloads))
	}
	fake := clocktest.New(at)
	d := NewLiveDelivery(metrics.New(), fake)
	for _, payload := range payloads {
		if len(payload) > stampPayloadBytes {
			t.Fatalf("a notification of %d bytes, past the %d bound", len(payload), stampPayloadBytes)
		}
		d.Heard(store.CommitsChannel, payload)
	}
	for _, stamp := range []commitStamp{big, small} {
		for _, id := range stamp.ids {
			if got, ok := d.stamps[id]; !ok || !got.commit.Equal(stamp.at) {
				t.Fatalf("event %d read back stamped %v (%v), want %v", id, got.commit, ok, stamp.at)
			}
		}
	}
}

func TestPublishingOrCountingAnEventDoesNotStampIt(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC))
	d := NewLiveDelivery(metrics.New(), fake)
	broker := NewBroker()
	broker.TimeDelivery(d)
	broker.Publish(eventWithID(99))
	broker.Committed(eventWithID(100))
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.stamps) != 0 || len(d.outgoing) != 0 {
		t.Fatalf("publishing or counting an event stamped %v and queued %v, want neither until an append commits", d.stamps, d.outgoing)
	}
}

func listeningProcess(t *testing.T, database *store.Store, c clock.Clock) (*LiveDelivery, *metrics.Registry) {
	t.Helper()
	registry := metrics.New()
	framing := NewLiveDelivery(registry, c)
	listening, stopListening := context.WithCancel(context.Background())
	listened := make(chan struct{})
	go func() {
		defer close(listened)
		(&pglisten.Listener{Owner: "dispatch", Dial: database.Pool.Listener, Channels: []string{store.CommitsChannel}, OnNotify: framing.Heard}).Run(listening)
	}()
	t.Cleanup(func() {
		stopListening()
		<-listened
	})
	const probeID = -1
	probe := encodeStamps([]commitStamp{{at: framing.Now(), ids: []int64{probeID}}})
	_ = testwait.Until(t, "the serving process to hear a probe stamp on its LISTEN", func() (error, bool) {
		if err := store.NotifyCommits(context.Background(), database.Pool, probe); err != nil {
			return err, false
		}
		framing.mu.Lock()
		defer framing.mu.Unlock()
		_, heard := framing.stamps[probeID]
		return nil, heard
	})
	return framing, registry
}

func loggedStore(t *testing.T, database *store.Store, log *statementLog) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, log)
	})
}

func commitEvents(t *testing.T, database *store.Store, broker *Broker, events ...model.Event) []model.Event {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	appended := make([]model.Event, len(events))
	for index, event := range events {
		if appended[index], err = broker.Append(ctx, tx, event); err != nil {
			t.Fatalf("append %s: %v", event.Type, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return appended
}

func priorityUpdated(id string) model.Event {
	return model.Event{
		Type: "priority.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.PriorityEventPayload{ID: id, Change: model.PriorityChanged},
	}
}

// An event committed through a broker given no timer, as the boot's throwaway broker and a
// maintenance command's are, and published by no one is stamped all the same: its transaction's
// commit sends one notification on the committing connection, right after the COMMIT, which a
// serving process hears and times each frame of the events from, in a bucket below +Inf.
func TestAnEventCommittedThroughABrokerWithNoTimerIsTimedByAServingProcess(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	framing, registry := listeningProcess(t, database, nil)
	log := &statementLog{}
	logged := loggedStore(t, database, log)
	since := log.mark()
	appended := commitEvents(t, logged, NewBroker(), priorityUpdated("first"), priorityUpdated("second"))
	log.mu.Lock()
	sent := log.statements[since:]
	log.mu.Unlock()
	commit := slices.Index(sent, "commit")
	if notices := log.count(since, store.CommitsChannel); notices != 1 || commit < 0 || commit+1 >= len(sent) || !strings.Contains(sent[commit+1], store.CommitsChannel) {
		t.Fatalf("the transaction sent %d notifications on %s, in %q; want one, right after its commit", notices, store.CommitsChannel, sent)
	}
	for _, event := range appended {
		framing.Delivered(DeliveredSocket, event.ID, time.Time{}, framing.Now())
	}
	testwait.Until(t, "the serving process to hear the stamps of the commit", func() (int, bool) {
		waiting := framing.Waiting()
		return waiting, waiting == 0
	})
	if series := deliverySeriesOf(t, registry, DeliveredSocket); series.count != 2 || series.buckets["60"] != 2 || framing.Unstamped() != 0 {
		t.Fatalf("the two frames were observed %d times, %d of them within 60 s, %d unstamped; want both, each from its commit", series.count, series.buckets["60"], framing.Unstamped())
	}
}

// An event a broker with the process's timer commits is stamped on that timer as its commit is
// answered, though no one publishes it: each event of the transaction at the commit's moment on the
// timer's clock, queued as one stamp for the process's sender, which the committing connection does
// not send as well; and a serving process that hears it from the sender times the event's frame
// from that commit, 0.1 s on a clock 0.1 s ahead. A later Publish or Committed changes no stamp
// and queues no duplicate notification.
func TestAnEventATimedBrokerCommitsIsStampedThoughNeverPublished(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	at := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	framing, registry := listeningProcess(t, database, clocktest.New(at.Add(100*time.Millisecond)))
	committingClock := clocktest.New(at)
	committing := NewLiveDelivery(metrics.New(), committingClock)
	broker := NewBroker()
	broker.TimeDelivery(committing)
	log := &statementLog{}
	logged := loggedStore(t, database, log)
	since := log.mark()
	appended := commitEvents(t, logged, broker, priorityUpdated("first"), priorityUpdated("second"))
	if notices := log.count(since, store.CommitsChannel); notices != 0 {
		t.Fatalf("the committing connection sent %d notifications on %s, want none: the timer's sender sends the stamp", notices, store.CommitsChannel)
	}
	committingClock.Advance(3 * time.Second)
	broker.Publish(appended[0])
	broker.Committed(appended[1])
	broker.Publish(eventWithID(99))
	committing.mu.Lock()
	stamps, queued := maps.Clone(committing.stamps), slices.Clone(committing.outgoing)
	committing.mu.Unlock()
	for _, event := range appended {
		if stamp, ok := stamps[event.ID]; !ok || !stamp.commit.Equal(at) {
			t.Fatalf("event %d is stamped %v (%t), want the commit's moment %v", event.ID, stamp.commit, ok, at)
		}
	}
	if _, stamped := stamps[99]; stamped {
		t.Fatal("Publish stamped an event that was never appended")
	}
	if len(queued) != 1 || !slices.Equal(queued[0].ids, []int64{appended[0].ID, appended[1].ID}) || !queued[0].at.Equal(at) {
		t.Fatalf("the queued stamps are %+v, want one of events %d and %d at %v", queued, appended[0].ID, appended[1].ID, at)
	}
	runSender(t, committing, func(ctx context.Context, payloads []string) error {
		return store.NotifyCommits(ctx, database.Pool, payloads)
	})
	framing.Delivered(DeliveredSocket, appended[0].ID, time.Time{}, framing.Now())
	testwait.Until(t, "the serving process to hear the stamp from the committing process's sender", func() (int, bool) {
		waiting := framing.Waiting()
		return waiting, waiting == 0
	})
	if series := deliverySeriesOf(t, registry, DeliveredSocket); series.count != 1 || math.Abs(series.sum-0.1) > 1e-6 || series.buckets["0.075"] != 0 || series.buckets["0.1"] != 1 {
		t.Fatalf("the frame was observed %d times summing %g s (buckets %v), want once at 0.1 s from its commit", series.count, series.sum, series.buckets)
	}
}

func eventWithID(id int64) model.Event { return model.Event{ID: id} }

func TestDestinationDeliveryKeepsItsSeriesAndNeverUsesTheLiveBeforeStartFallback(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	fake := clocktest.New(at)
	registry := metrics.New()
	d := NewLiveDelivery(registry, fake)
	if err := d.HearFrom(context.Background(), newestEvent(100)); err != nil {
		t.Fatal(err)
	}
	destination := registry.NewHistogram("test_destination_seconds", "Destination delivery times", metrics.LimitBuckets).
		Series([2]string{"destination", "session"})
	d.Delivered(DeliveredBus, 90, at.Add(-3*time.Second), at)
	d.DeliveredOn(destination, 90, at)
	d.DeliveredOn(destination, 95, at.Add(100*time.Millisecond))
	d.Heard("", strconv.FormatInt(at.UnixMicro(), 10)+":95")
	fake.Advance(StampWait)
	var count int64
	var withinMinute, all int64
	var sum float64
	for line := range strings.SplitSeq(string(registry.Text("test_destination_seconds")), "\n") {
		if value, found := strings.CutPrefix(line, `test_destination_seconds_count{destination="session"} `); found {
			read, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			count = read
		}
		if value, found := strings.CutPrefix(line, `test_destination_seconds_sum{destination="session"} `); found {
			read, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatal(err)
			}
			sum = read
		}
		for _, bucket := range [2]struct {
			bound string
			value *int64
		}{{"60", &withinMinute}, {"+Inf", &all}} {
			if value, found := strings.CutPrefix(line, `test_destination_seconds_bucket{destination="session",le="`+bucket.bound+`"} `); found {
				read, err := strconv.ParseInt(value, 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				*bucket.value = read
			}
		}
	}
	if count != 2 || withinMinute != 1 || all != 2 || math.Abs(sum-(unstampedSeconds+0.1)) > 1e-9 {
		t.Errorf("destination observations count %d (%d within a minute, %d total) summing %g s, want two: 0.1 s and the unstamped value", count, withinMinute, all, sum)
	}
	if bus := deliverySeriesOf(t, registry, DeliveredBus); bus.count != 1 || bus.sum != 3 {
		t.Errorf("live bus observations %+v, want only its three-second created_at fallback", bus)
	}
	if total := beforeStartOf(t, registry, DeliveredBus); total != 1 {
		t.Errorf("before-start live deliveries %d, want one", total)
	}
	if total := d.Unstamped(); total != 1 {
		t.Errorf("unstamped deliveries %d, want only the destination send", total)
	}
	for _, delayedExpiry := range []bool{false, true} {
		name := "reversed registration"
		if delayedExpiry {
			name = "reversed registration with a delayed expiry callback"
		}
		t.Run(name, func(t *testing.T) {
			at := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
			fake := clocktest.New(at.Add(4 * time.Second))
			registry := metrics.New()
			d := NewLiveDelivery(registry, fake)
			if err := d.HearFrom(context.Background(), newestEvent(100)); err != nil {
				t.Fatal(err)
			}
			destination := registry.NewHistogram("test_destination_seconds", "Destination delivery times", metrics.LimitBuckets).
				Series([2]string{"destination", "session"})
			d.DeliveredOn(destination, 71, at.Add(4*time.Second))
			d.DeliveredOn(destination, 70, at)
			if delayedExpiry {
				fake.StepWall(58 * time.Second)
			} else {
				fake.Advance(56*time.Second - time.Millisecond)
				if text := string(registry.Text("test_destination_seconds")); strings.Contains(text, "test_destination_seconds_count{") {
					t.Fatalf("a delivery expired before its own deadline:\n%s", text)
				}
				fake.Advance(time.Millisecond)
				if text := string(registry.Text("test_destination_seconds")); !strings.Contains(text, "test_destination_seconds_count{destination=\"session\"} 1\n") ||
					!strings.Contains(text, "test_destination_seconds_bucket{destination=\"session\",le=\"60\"} 0\n") {
					t.Fatalf("the earlier ACK did not expire at its own deadline:\n%s", text)
				}
				fake.Advance(2 * time.Second)
			}
			d.Heard("", strconv.FormatInt(at.UnixMicro(), 10)+":70")
			if text := string(registry.Text("test_destination_seconds")); !strings.Contains(text, "test_destination_seconds_count{destination=\"session\"} 1\n") ||
				!strings.Contains(text, "test_destination_seconds_bucket{destination=\"session\",le=\"60\"} 0\n") ||
				!strings.Contains(text, "test_destination_seconds_bucket{destination=\"session\",le=\"+Inf\"} 1\n") {
				t.Fatalf("a stamp 62 s after its ACK must remain in its destination's +Inf bucket:\n%s", text)
			}
			if waiting := d.Waiting(); waiting != 1 {
				t.Fatalf("%d deliveries still wait, want the later ACK alone", waiting)
			}
			d.Heard("", strconv.FormatInt(at.UnixMicro(), 10)+":71")
			d.GiveUpWaiting()
			fake.Advance(StampWait)
			if text := string(registry.Text("test_destination_seconds")); !strings.Contains(text, "test_destination_seconds_count{destination=\"session\"} 2\n") ||
				!strings.Contains(text, "test_destination_seconds_bucket{destination=\"session\",le=\"60\"} 1\n") ||
				!strings.Contains(text, "test_destination_seconds_bucket{destination=\"session\",le=\"+Inf\"} 2\n") {
				t.Fatalf("the destination's two ACKs were not observed once under their own deadlines:\n%s", text)
			}
			if bus := deliverySeriesOf(t, registry, DeliveredBus); bus.count != 0 {
				t.Errorf("destination sends also entered the live bus series: %+v", bus)
			}
			if total := beforeStartOf(t, registry, DeliveredBus); total != 0 {
				t.Errorf("destination sends used the live before-start fallback %d times", total)
			}
			if total := d.Unstamped(); total != 1 {
				t.Errorf("unstamped deliveries %d, want only the earlier ACK", total)
			}
		})
	}
	for _, tc := range []struct {
		name      string
		arrival   time.Duration
		within    string
		busSum    float64
		before    int64
		unstamped int64
	}{
		{"cached stamp just before cutoff", StampWait - time.Nanosecond, "1", 0.1, 0, 0},
		{"cached stamp at cutoff", StampWait, "0", 3, 1, 1},
		{"cached stamp after cutoff", StampWait + time.Nanosecond, "0", 3, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
			fake := clocktest.New(at)
			registry := metrics.New()
			d := NewLiveDelivery(registry, fake)
			if err := d.HearFrom(context.Background(), newestEvent(100)); err != nil {
				t.Fatal(err)
			}
			destination := registry.NewHistogram("test_destination_seconds", "Destination delivery times", metrics.LimitBuckets).
				Series([2]string{"destination", "session"})
			payload := strconv.FormatInt(at.Add(-100*time.Millisecond).UnixMicro(), 10) + ":90"
			fake.Advance(tc.arrival)
			d.Heard("", payload)
			fake.Advance(10 * time.Second)
			d.Heard("", strconv.FormatInt(at.Add(-time.Second).UnixMicro(), 10)+":90")
			d.Delivered(DeliveredBus, 90, at.Add(-3*time.Second), at)
			d.DeliveredOn(destination, 90, at)
			if waiting := d.Waiting(); waiting != 0 {
				t.Errorf("%d deliveries still wait after their stamp arrived, want none", waiting)
			}
			d.GiveUpWaiting()
			fake.Advance(StampWait)
			d.Heard("", payload)
			text := string(registry.Text("test_destination_seconds"))
			if !strings.Contains(text, "test_destination_seconds_count{destination=\"session\"} 1\n") ||
				!strings.Contains(text, "test_destination_seconds_bucket{destination=\"session\",le=\"0.1\"} "+tc.within+"\n") ||
				!strings.Contains(text, "test_destination_seconds_bucket{destination=\"session\",le=\"60\"} "+tc.within+"\n") ||
				!strings.Contains(text, "test_destination_seconds_bucket{destination=\"session\",le=\"+Inf\"} 1\n") {
				t.Errorf("cached stamp did not retain its destination's deadline and once-only observation:\n%s", text)
			}
			wantSum := 0.1
			if tc.unstamped != 0 {
				wantSum = unstampedSeconds
			}
			var sum float64
			for line := range strings.SplitSeq(text, "\n") {
				if value, found := strings.CutPrefix(line, `test_destination_seconds_sum{destination="session"} `); found {
					var err error
					if sum, err = strconv.ParseFloat(value, 64); err != nil {
						t.Fatal(err)
					}
				}
			}
			if math.Abs(sum-wantSum) > 1e-9 {
				t.Errorf("destination sum %g s, want %g s, never the live created_at fallback:\n%s", sum, wantSum, text)
			}
			if bus := deliverySeriesOf(t, registry, DeliveredBus); bus.count != 1 || math.Abs(bus.sum-tc.busSum) > 1e-9 ||
				bus.buckets["60"] != 1 || bus.buckets["+Inf"] != 1 {
				t.Errorf("live bus observations %+v, want one summing %g s", bus, tc.busSum)
			}
			if total := beforeStartOf(t, registry, DeliveredBus); total != tc.before {
				t.Errorf("before-start live deliveries %d, want %d", total, tc.before)
			}
			if total := d.Unstamped(); total != tc.unstamped {
				t.Errorf("unstamped deliveries %d, want %d", total, tc.unstamped)
			}
		})
	}
}
