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

	"github.com/sjawhar/envoy/internal/clock"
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
		probe.committed([]int64{probeID})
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
}

// stampLate stamps id as a notification of another process would, at the delivery clock's now.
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
			if got, ok := d.stamps[id]; !ok || !got.Equal(stamp.at) {
				t.Fatalf("event %d read back stamped %v (%v), want %v", id, got, ok, stamp.at)
			}
		}
	}
}

// listeningProcess is a serving process's timer of live deliveries on c, nil being the real clock,
// with the stamp listener cmd/dispatch holds, a LISTEN on store.CommitsChannel on database, which a
// probe stamp sent on that channel has reached.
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

// loggedStore is a store on database's own database whose connections keep the shared pool's
// tracer, commit hooks included, and also report every statement to log.
func loggedStore(t *testing.T, database *store.Store, log *statementLog) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, log)
	})
}

// commitEvents appends events through broker in one transaction on database and commits it, and
// publishes none of them.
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

// priorityUpdated is an event with no owner row, which any database at the newest schema takes.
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
// from that commit, 0.1 s on a clock 0.1 s ahead. Publish, which a writer calls once its Commit
// returned, stamps nothing.
func TestAnEventATimedBrokerCommitsIsStampedThoughNeverPublished(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	at := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	framing, registry := listeningProcess(t, database, clocktest.New(at.Add(100*time.Millisecond)))
	committing := NewLiveDelivery(metrics.New(), clocktest.New(at))
	broker := NewBroker()
	broker.TimeDelivery(committing)
	log := &statementLog{}
	logged := loggedStore(t, database, log)
	since := log.mark()
	appended := commitEvents(t, logged, broker, priorityUpdated("first"), priorityUpdated("second"))
	if notices := log.count(since, store.CommitsChannel); notices != 0 {
		t.Fatalf("the committing connection sent %d notifications on %s, want none: the timer's sender sends the stamp", notices, store.CommitsChannel)
	}
	broker.Publish(eventWithID(99))
	committing.mu.Lock()
	stamps, queued := maps.Clone(committing.stamps), slices.Clone(committing.outgoing)
	committing.mu.Unlock()
	for _, event := range appended {
		if stamp, ok := stamps[event.ID]; !ok || !stamp.Equal(at) {
			t.Fatalf("event %d is stamped %v (%t), want the commit's moment %v", event.ID, stamp, ok, at)
		}
	}
	if _, ok := stamps[99]; ok {
		t.Fatal("Publish stamped an event")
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

// eventWithID is an event that carries id alone.
func eventWithID(id int64) model.Event { return model.Event{ID: id} }
