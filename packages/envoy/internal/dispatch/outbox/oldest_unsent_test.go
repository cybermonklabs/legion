package outbox

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireOldestUnsent(t *testing.T, unsent *oldestUnsent, want int64, sampled bool, state string) {
	t.Helper()
	if got, ok := unsent.value(); ok != sampled || (sampled && got != want) {
		t.Fatalf("%s: the gauge reads %d (sampled %v), want %d (sampled %v)", state, got, ok, want, sampled)
	}
}

// The gauge of the oldest unsent event is the age of the oldest event the outbox owes, on the
// holder's clock: 0 with none owed; an event owed 12 s is 12; the only owed event, backed off with
// its next attempt 30 s ahead, is its age still; one that reached a destination of its own and
// owes another is counted while it owes it; a drained outbox is 0 again. A process that no longer
// holds the publisher hold serves no sample, nor does one whose last read failed or is older than
// 30 s. Every read is the outbox's own, on the database, and every moment the fake clock's, set
// from the event's own created_at.
func TestOldestUnsentIsTheOldestOwedEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	var began time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&began); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	fake := clocktest.New(began)
	unsent := newOldestUnsent(fake)
	requireOldestUnsent(t, unsent, 0, false, "before the holder's loop runs")
	unsent.serve(true)
	unsent.readIfDue(ctx, database.Pool, fake.Now())
	requireOldestUnsent(t, unsent, 0, true, "no event owed")

	event := appendEvent(t, database, events.NewBroker(), model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "owed"},
	})
	var created time.Time
	if err := database.Pool.QueryRow(ctx, `select created_at from events where id = $1`, event.ID).Scan(&created); err != nil {
		t.Fatalf("read the event's created_at: %v", err)
	}
	step := func(after time.Duration, statement string) {
		t.Helper()
		if statement != "" {
			if _, err := database.Pool.Exec(ctx, statement, event.ID); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		fake.Set(created.Add(after))
		unsent.readIfDue(ctx, database.Pool, fake.Now())
	}
	step(12*time.Second, "")
	requireOldestUnsent(t, unsent, 12, true, "one event owed for 12 s")
	step(18*time.Second, `update events set next_attempt_at = now() + interval '30 seconds', attempt_count = 1 where id = $1`)
	requireOldestUnsent(t, unsent, 18, true, "the only owed event backed off 30 s ahead")
	step(24*time.Second, `update events set published_destinations = array['notifications.dispatch.issue.T-1.message.created'] where id = $1`)
	requireOldestUnsent(t, unsent, 24, true, "an event that reached one destination and owes another")
	step(30*time.Second, `update events set published_at = now(), next_attempt_at = null where id = $1`)
	requireOldestUnsent(t, unsent, 0, true, "the outbox drained")

	unsent.serve(false)
	requireOldestUnsent(t, unsent, 0, false, "this process no longer holding the publisher hold")
	unsent.serve(true)
	failed, cancel := context.WithCancel(ctx)
	cancel()
	fake.Set(created.Add(36 * time.Second))
	unsent.readIfDue(failed, database.Pool, fake.Now())
	requireOldestUnsent(t, unsent, 0, false, "the last read failed")
	fake.Set(created.Add(42 * time.Second))
	unsent.readIfDue(ctx, database.Pool, fake.Now())
	requireOldestUnsent(t, unsent, 0, true, "the read after it answered")
	fake.Set(created.Add(42*time.Second + oldestUnsentStale + time.Second))
	requireOldestUnsent(t, unsent, 0, false, "the last read older than 30 s")

	registry := metrics.New()
	_, url := testnats.Start(t)
	process := startProcessWith(t, "holder", database, url, &sendCounter{}, func(_ *bus.Client, deps *Deps) {
		deps.Metrics, deps.UnsentReads = registry, database.Pool
	}, nil)
	waitFor(t, "the outbox taking the publisher hold", process.outbox.Publishing)
	testwait.Until(t, "the holder's gauge to have a sample", func() (string, bool) {
		text := string(registry.Text(OldestUnsentMetric))
		return text, strings.Contains(text, "\n"+OldestUnsentMetric+" 0\n")
	})
	process.stop()
	if text := string(registry.Text(OldestUnsentMetric)); strings.Contains(text, "\n"+OldestUnsentMetric+" ") {
		t.Fatalf("a stopped outbox still serves a sample:\n%s", text)
	}
}

// The holder reads its oldest owed event on a ticker of its own, beside its publish loop, so a
// send that waits for its acknowledgement does not stop the gauge: while the one owed event's send
// is held unanswered, each tick of the gauge's clock reads it again, and the gauge's age rises with
// every step, still served past the 30 s after which a read is too old to serve. The fake clock
// drives those ticks alone, at the database's moments, and a tick's read is done once the tick
// after it is armed. Once the send is answered, the next tick reads the drained outbox as 0. The
// outbox runs on the test's one pool with no Deps.UnsentReads, so the gauge reads through it.
func TestTheOldestUnsentAgeRisesWhileASendIsHeld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	var began time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&began); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	fake := clocktest.New(began)
	broker := events.NewBroker()
	publisher := &heldPublisher{}
	outbox := outboxOn(database, publisher, broker)
	outbox.unsent.clock = fake
	stop := runOn(t, outbox)
	defer stop()
	waitFor(t, "the outbox taking the publisher hold", outbox.Publishing)
	tick := began.Add(oldestUnsentReadEvery)
	fake.AwaitArmedAt(t, "the gauge's tick after its read at the hold's start", tick)
	requireOldestUnsent(t, outbox.unsent, 0, true, "the holder's first read, with no event owed")

	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: "0f3e9b3c-6a43-4d55-9d0e-2b8f1c7a5e61", IssueKey: new("T-1"), Body: "held"},
	})
	waitFor(t, "the event's send made and held unanswered", func() bool { return len(publisher.sent()) > 0 })
	var created time.Time
	if err := database.Pool.QueryRow(ctx, `select created_at from events where id = $1`, event.ID).Scan(&created); err != nil {
		t.Fatalf("read the event's created_at: %v", err)
	}
	for !tick.After(created) {
		tick = tick.Add(oldestUnsentReadEvery)
	}
	previous := int64(-1)
	for {
		fake.Set(tick)
		fake.AwaitArmedAt(t, "the gauge's tick after its read at "+tick.Format(time.RFC3339Nano), tick.Add(oldestUnsentReadEvery))
		held := tick.Sub(created)
		if age, sampled := outbox.unsent.value(); !sampled || age <= previous {
			t.Fatalf("the event's send held %v: the gauge reads %d (sampled %v), want a sample above the last step's %d", held, age, sampled, previous)
		}
		requireOldestUnsent(t, outbox.unsent, int64(held/time.Second), true, fmt.Sprintf("the event's send held %v", held))
		previous = int64(held / time.Second)
		if held > 35*time.Second {
			break
		}
		tick = tick.Add(oldestUnsentReadEvery)
	}
	if publishedAt(t, database, event.ID) != nil {
		t.Fatal("the event was marked published while its send was held unanswered")
	}

	answered := 0
	waitFor(t, "the event marked published once its sends were answered", func() bool {
		sent := len(publisher.sent())
		publisher.accept(answered, sent)
		answered = sent
		return publishedAt(t, database, event.ID) != nil
	})
	tick = tick.Add(oldestUnsentReadEvery)
	fake.Set(tick)
	fake.AwaitArmedAt(t, "the gauge's tick after its read once the send was answered", tick.Add(oldestUnsentReadEvery))
	requireOldestUnsent(t, outbox.unsent, 0, true, "the outbox drained")
	stop()
}

// A tick that the gauge's reader takes late skips no read: reads are spaced on the ticker's grid,
// so the tick after a late one, taken on time, still reads. The reader takes its tick at began+5 s
// 2 s late, an event is committed after that read, and the tick at began+10 s must find it. Were
// the spacing measured on the clock's reading at each read, that tick would come 3 s after the
// late read, skip its read, and the gauge would still read 0.
func TestALateTickOfTheGaugeSkipsNoRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	var began time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&began); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	fake := clocktest.New(began)
	unsent := newOldestUnsent(fake)
	unsent.serve(true)
	reads, endReads := context.WithCancel(ctx)
	var reader sync.WaitGroup
	reader.Go(func() { unsent.readEvery(reads, database.Pool) })
	defer func() {
		endReads()
		reader.Wait()
	}()
	late := began.Add(oldestUnsentReadEvery)
	fake.AwaitArmedAt(t, "the tick after the reader's first read", late)
	fake.Set(late.Add(2 * time.Second))
	next := late.Add(oldestUnsentReadEvery)
	fake.AwaitArmedAt(t, "the tick after the read taken 2 s late", next)
	requireOldestUnsent(t, unsent, 0, true, "no event owed at the late tick")

	event := appendEvent(t, database, events.NewBroker(), model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: "8d2b6f0e-3c1a-4e57-9b84-6a0f2d9c7e13", IssueKey: new("T-1"), Body: "owed"},
	})
	var created time.Time
	if err := database.Pool.QueryRow(ctx, `select created_at from events where id = $1`, event.ID).Scan(&created); err != nil {
		t.Fatalf("read the event's created_at: %v", err)
	}
	fake.Set(next)
	fake.AwaitArmedAt(t, "the tick after the read taken on time", next.Add(oldestUnsentReadEvery))
	requireOldestUnsent(t, unsent, int64(next.Sub(created)/time.Second), true, "the event committed after the late tick, read by the tick after it")
}

func busSeries(t *testing.T, registry *metrics.Registry) (int64, float64) {
	t.Helper()
	var count int64
	var sum float64
	for line := range strings.SplitSeq(string(registry.Text(events.LiveDeliveryMetric)), "\n") {
		cut := strings.LastIndexByte(line, ' ')
		if cut < 0 {
			continue
		}
		switch line[:cut] {
		case events.LiveDeliveryMetric + `_count{path="bus"}`:
			count, _ = strconv.ParseInt(line[cut+1:], 10, 64)
		case events.LiveDeliveryMetric + `_sum{path="bus"}`:
			sum, _ = strconv.ParseFloat(line[cut+1:], 64)
		}
	}
	return count, sum
}

func TestABusPublishIsTimedFromCommitToItsAck(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	deliveries := clocktest.New(time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC))
	registry := metrics.New()
	broker.TimeDelivery(events.NewLiveDelivery(registry, deliveries))
	seedIssue(t, database, "T-1", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "subscription.removed", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: map[string]any{
			"session_id": "planner",
			"by":         map[string]any{"kind": "user", "id": "alice"},
			"topics":     []any{"notifications.dispatch.issue.T-1.>"},
		},
	})
	broker.Publish(event)
	publisher := &recordingPublisher{failTopic: "notifications.agent.planner", attempt: make(chan struct{}, 1)}
	outbox := outboxOn(database, publisher, broker)
	settled := make(chan struct{}, 1)
	notifySettled := notify(settled)
	outbox.afterRetryArmed = func(time.Duration) { notifySettled() }
	stop, retryNow := startRetryTest(t, outbox)
	defer stop()
	testwait.Receive(t, "the failed author-route publication", publisher.attempt)
	testwait.Receive(t, "the failed attempt's settlement and delivery observation", settled)
	if row := readEventRow(t, database, event.ID); row.attempts != 1 || row.nextAttempt == nil || row.publishedAt != nil {
		t.Fatalf("the failed author route left %+v, want one backed-off, unpublished attempt", row)
	}
	if sent := len(publisher.all()); sent != 2 {
		t.Fatalf("the failed attempt sent %d envelopes, want both issue subjects before the author-route retry", sent)
	}
	if count, _ := busSeries(t, registry); count != 0 {
		t.Fatalf("a failed attempt observed %d bus deliveries, want none", count)
	}
	deliveries.Advance(3 * time.Second)
	publisher.setFailTopic("")
	retryNow(event.ID)
	waitFor(t, "the retry to publish the event", func() bool { return publishedAt(t, database, event.ID) != nil })
	var count int64
	var sum float64
	waitFor(t, "the publish's observation", func() bool {
		count, sum = busSeries(t, registry)
		return count > 0
	})
	stop()
	count, sum = busSeries(t, registry)
	if count != 1 || math.Abs(sum-3) > 1e-9 {
		t.Fatalf("the publish was observed %d times summing %g s, want once at 3 s from its commit", count, sum)
	}
}

type timedBusPublisher struct {
	Publisher
	ctx          context.Context
	acknowledged func()
}

func (p timedBusPublisher) WindowUntil(deadline func() time.Time) bus.Sender {
	return timedBusSender{Sender: p.Publisher.WindowUntil(deadline), ctx: p.ctx, acknowledged: p.acknowledged}
}

type timedBusSender struct {
	bus.Sender
	ctx          context.Context
	acknowledged func()
}

func (s timedBusSender) PublishAsync(item contracts.Envelope) <-chan error {
	err := awaitAnswer(s.ctx, s.Sender.PublishAsync(item))
	if err == nil {
		s.acknowledged()
	}
	return answered(err)
}

func TestEachBusPublishKeepsItsLastAckBeforeItsOwnerSettles(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	ctx := t.Context()
	at := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	fake := clocktest.New(at)
	registry := metrics.New()
	rig.broker.TimeDelivery(events.NewLiveDelivery(registry, fake))
	seedIssue(t, rig.database, "T-1", nil)
	written := appendEvents(t, rig.database, rig.broker,
		model.Event{IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "first"}},
		model.Event{IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "second"}})
	acknowledgements := []time.Duration{10 * time.Millisecond, 50 * time.Millisecond, 1100 * time.Millisecond, 1200 * time.Millisecond}
	acknowledged := 0
	deps := rig.deps()
	deps.Publisher = timedBusPublisher{Publisher: rig.client, ctx: ctx, acknowledged: func() {
		if acknowledged >= len(acknowledgements) {
			t.Fatal("the two events sent more than their two issue subjects each")
		}
		fake.Set(at.Add(acknowledgements[acknowledged]))
		acknowledged++
	}}
	outbox := holding(t, deps)
	result, err := scanBatch(ctx, outbox.deps, unfenced{}, outbox.instance)
	if err != nil {
		t.Fatal(err)
	}
	if acknowledged != 4 || result.published != 2 {
		t.Fatalf("acknowledged %d destinations and published %d events, want 4 and 2", acknowledged, result.published)
	}
	for _, event := range written {
		if publishedAt(t, rig.database, event.ID) == nil {
			t.Errorf("event %d was not marked published", event.ID)
		}
	}
	if count, sum := busSeries(t, registry); count != 2 || math.Abs(sum-1.25) > 1e-9 {
		t.Errorf("the two bus deliveries count %d and sum %g s, want 2 and 1.25 s from their own last acknowledgements", count, sum)
	}
	text := string(registry.Text(events.LiveDeliveryMetric))
	for _, want := range []string{
		events.LiveDeliveryMetric + `_bucket{path="bus",le="0.05"} 1`,
		events.LiveDeliveryMetric + `_bucket{path="bus",le="1"} 1`,
		events.LiveDeliveryMetric + `_bucket{path="bus",le="1.5"} 2`,
	} {
		if !strings.Contains(text, want+"\n") {
			t.Errorf("bus timing lacks %q:\n%s", want, text)
		}
	}
	if result.commitToAck.stamped != 2 || result.commitToAck.slowest != 1200*time.Millisecond || result.commitToAck.slowestID != written[1].ID {
		t.Errorf("the batch's commit-to-ack summary is %+v, want two stamped events, slowest event %d at 1.2 s", result.commitToAck, written[1].ID)
	}
}

func TestEveryEventOfAFastBatchIsTimedFromItsCommit(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	registry := metrics.New()
	scene.broker.TimeDelivery(events.NewLiveDelivery(registry, nil))
	written := scene.append(t, 20, 0, 0, 0)
	result, err := scanBatch(t.Context(), scene.outbox.deps, unfenced{}, scene.outbox.instance)
	if err != nil {
		t.Fatal(err)
	}
	scene.requireOneCoveredBatch(t, 0, written)
	if count, _ := busSeries(t, registry); result.published != 20 || count != 20 {
		t.Fatalf("the batch published %d events and timed %d, want 20 of each", result.published, count)
	}
	if timed := result.commitToAck; timed.stamped != 20 || timed.sentStamped != 20 || timed.unstamped != 0 || timed.slowest <= 0 {
		t.Fatalf("the batch's commit-to-ack summary is %+v, want its 20 events timed", timed)
	}
}

func TestABusPublishWithNoAcknowledgedDestinationAddsNoTiming(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	fake := clocktest.New(at)
	registry := metrics.New()
	broker := events.NewBroker()
	broker.TimeDelivery(events.NewLiveDelivery(registry, fake))
	broker.Delivery().Heard("", fmt.Sprintf("%d:1", at.UnixMicro()))
	event := &batchEvent{pendingEvent: pendingEvent{event: model.Event{ID: 1, CreatedAt: at}}}
	event.sends = []*chainSend{
		{event: event, state: refused},
		{event: event, state: skipped},
		{event: event, state: reached, dest: destination{forward: &roleForward{skip: "no holder"}}},
	}
	event.outcome = outcome{state: published, reached: []string{"unused role route"}}
	result := observeBusDeliveries(Deps{Broker: broker}, []*batchEvent{event})
	if count, _ := busSeries(t, registry); count != 0 || result.stamped != 0 || result.unstamped != 0 {
		t.Fatalf("an event with no acknowledged destination recorded %d bus observations and %+v, want no timing", count, result)
	}
}

func TestTheSentBatchLineNamesItsSlowestCommitToAck(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	fake := clocktest.New(now)
	broker := events.NewBroker()
	broker.TimeDelivery(events.NewLiveDelivery(metrics.New(), fake))
	broker.Delivery().Heard("", fmt.Sprintf("%d:11,15;%d:12;%d:13;%d:16", now.Add(-100*time.Millisecond).UnixMicro(),
		now.Add(-700*time.Millisecond).UnixMicro(), now.Add(-300*time.Millisecond).UnixMicro(), now.Add(-200*time.Millisecond).UnixMicro()))
	event := func(id int64, created time.Duration, state outcomeState) *batchEvent {
		e := &batchEvent{pendingEvent: pendingEvent{event: model.Event{ID: id, CreatedAt: now.Add(-created)}}}
		e.outcome = outcome{id: id, state: state, reached: []string{"notifications.dispatch.issue.T-1.updated"}}
		e.acked = now.Add(50 * time.Millisecond)
		e.sends = []*chainSend{{event: e, state: reached}, {event: e, state: reached},
			{event: e, dest: destination{forward: &roleForward{skip: "no holder"}}, state: reached}}
		return e
	}
	skipped := event(16, 10*time.Second, published)
	skipped.sends = skipped.sends[2:]
	skipped.acked = time.Time{}
	var batch batchResult
	batch.commitToAck.add(observeBusDeliveries(Deps{Broker: broker}, []*batchEvent{event(11, 5*time.Second, published), event(15, 2*time.Second, owedAgain)}))
	batch.commitToAck.add(observeBusDeliveries(Deps{Broker: broker}, []*batchEvent{event(12, 701*time.Millisecond, published), event(13, 301*time.Millisecond, published),
		event(14, 10*time.Second, published), skipped}))
	batch.sent, batch.published, batch.firstID, batch.lastID = 5, 5, 11, 15
	var line bytes.Buffer
	slog.New(slog.NewTextHandler(&line, nil)).Info(sentBatchMessage, sentBatchAttrs(uuid.Nil, batch)...)
	for _, want := range []string{`msg="dispatch outbox: sent batch"`, " first_id=11 last_id=15 ", " max_commit_to_ack_ms=750 max_commit_to_ack_id=12 ",
		" commit_to_ack_sent_stamped=3 ", "commit_to_ack_unstamped=1"} {
		if !strings.Contains(line.String(), want) {
			t.Errorf("the sent batch line %q does not hold %q", line.String(), want)
		}
	}
	if waiting := broker.Delivery().Waiting(); waiting != 1 {
		t.Errorf("%d deliveries wait for their stamp, want event 14's", waiting)
	}

	var unsent batchResult
	unsent.sent, unsent.published, unsent.firstID, unsent.lastID = 1, 1, 20, 20
	line.Reset()
	slog.New(slog.NewTextHandler(&line, nil)).Info(sentBatchMessage, sentBatchAttrs(uuid.Nil, unsent)...)
	if strings.Contains(line.String(), "commit_to_ack") {
		t.Errorf("a batch that delivered nothing on the bus path names a commit-to-ack time: %q", line.String())
	}
}
