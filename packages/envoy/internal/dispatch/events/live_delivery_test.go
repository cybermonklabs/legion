package events

import (
	"context"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

// deliverySeries is what LiveDeliveryMetric holds for one path: its count, its sum, and the
// cumulative count at each bound, "+Inf" among them.
type deliverySeries struct {
	count   int64
	sum     float64
	buckets map[string]int64
}

// deliverySeriesOf reads path's series of LiveDeliveryMetric off registry's exposition text.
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
	// A probe stamp from a third process says the framing process's LISTEN is up.
	probe := NewLiveDelivery(metrics.New(), fake)
	runSender(t, probe, send)
	const probeID = -1
	testwait.Until(t, "the framing process to hear a probe stamp on its LISTEN", func() (bool, bool) {
		probe.committed(fake.Now(), []int64{probeID})
		framing.mu.Lock()
		_, heard := framing.stamps[probeID]
		framing.mu.Unlock()
		return heard, heard
	})

	committing := NewLiveDelivery(metrics.New(), fake)
	held := make(chan struct{})
	runSender(t, committing, func(ctx context.Context, payloads []string) error {
		<-held
		return send(ctx, payloads)
	})
	const id = 41
	committing.committed(fake.Now(), []int64{id})
	fake.Advance(100 * time.Millisecond)
	framing.Delivered(DeliveredSocket, id, framing.Now())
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

// runSender runs d's sender with exec until the test ends.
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

	d.Delivered(DeliveredSocket, 7, d.Now())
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

	d.Delivered(DeliveredSocket, 8, d.Now())
	d.Delivered(DeliveredBus, 9, d.Now())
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
}

// stampLate stamps id as a notification of another process would, at the delivery clock's now.
func (d *LiveDelivery) stampLate(id int64) {
	now := d.clock.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stampLocked(id, now.Add(-time.Minute), now)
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
			if got, ok := d.stamps[id]; !ok || !got.Equal(stamp.at) {
				t.Fatalf("event %d read back stamped %v (%v), want %v", id, got, ok, stamp.at)
			}
		}
	}
}

// The broker stamps every event of one Publish with the commit time it is handed, the moment the
// writer's commit returned, not the later moment of the call, and queues one stamp for the sender;
// a broker given no timer stamps nothing and sends nothing.
func TestTheBrokerStampsEachCommitItPublishes(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC))
	d := NewLiveDelivery(metrics.New(), fake)
	broker := NewBroker()
	broker.Publish(fake.Now(), eventWithID(1))
	broker.TimeDelivery(d)
	committedAt := broker.Now()
	fake.Advance(3 * time.Second)
	broker.Publish(committedAt, eventWithID(2), eventWithID(3))
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, stamped := d.stamps[1]; stamped {
		t.Fatal("an event published before the broker was given its timer is stamped")
	}
	if len(d.outgoing) != 1 || len(d.outgoing[0].ids) != 2 || !d.outgoing[0].at.Equal(committedAt) {
		t.Fatalf("the queued stamps are %+v, want one of events 2 and 3 at the commit's moment %v", d.outgoing, committedAt)
	}
	if stamp := d.stamps[2]; !stamp.Equal(committedAt) {
		t.Fatalf("event 2 is stamped %v, want its commit's moment %v and not the publish's 3 s later", stamp, committedAt)
	}
}

// eventWithID is an event that carries id alone.
func eventWithID(id int64) model.Event { return model.Event{ID: id} }
