package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func requireOldestUnsent(t *testing.T, unsent *oldestUnsent, want int64, sampled bool, state string) {
	t.Helper()
	if got, ok := unsent.value(); ok != sampled || (sampled && got != want) {
		t.Fatalf("%s: the gauge reads %d (sampled %v), want %d (sampled %v)", state, got, ok, want, sampled)
	}
}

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
	requireOldestUnsent(t, unsent, 0, false, "before the first read")
	unsent.readAt(ctx, database.Pool, fake.Now())
	requireOldestUnsent(t, unsent, 0, true, "no event owed")

	event := appendEvent(t, database, events.NewBroker(), model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "owed"}},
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
		unsent.readAt(ctx, database.Pool, fake.Now())
	}
	step(100*time.Millisecond, "")
	fake.Set(created.Add(4100 * time.Millisecond))
	requireOldestUnsent(t, unsent, 0, true, "an event 100 ms old at the read, 4 s after that read")
	step(12*time.Second, "")
	requireOldestUnsent(t, unsent, 12, true, "one event owed for 12 s")
	step(18*time.Second, `update event_delivery_state set next_attempt_at = now() + interval '30 seconds', attempt_count = 1 where id = $1`)
	requireOldestUnsent(t, unsent, 18, true, "the only owed event backed off 30 s ahead")
	step(24*time.Second, `update event_delivery_state set published_destinations = array['notifications.dispatch.issue.TT.T-1.message.created'] where id = $1`)
	requireOldestUnsent(t, unsent, 24, true, "an event that reached one destination and owes another")
	step(28*time.Second, `update event_delivery_state set published_at = now(), next_attempt_at = null where id = $1`)
	requireOldestUnsent(t, unsent, 0, true, "the outbox drained, read 4 s after the read before it")

	failed, cancel := context.WithCancel(ctx)
	cancel()
	fake.Set(created.Add(36 * time.Second))
	unsent.readAt(failed, database.Pool, fake.Now())
	requireOldestUnsent(t, unsent, 0, false, "the last read failed")
	fake.Set(created.Add(42 * time.Second))
	unsent.readAt(ctx, database.Pool, fake.Now())
	requireOldestUnsent(t, unsent, 0, true, "the read after it answered")
	fake.Set(created.Add(42*time.Second + oldestUnsentStale + time.Second))
	requireOldestUnsent(t, unsent, 0, false, "the last read older than 30 s")

	registry := metrics.New()
	_, url := testnats.Start(t)
	process := startProcessWith(t, "holder", database, url, &sendCounter{}, func(_ *envoybustest.Client, deps *Deps) {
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

func TestAReadOfTheOldestUnsentAgeThatGetsNoAnswerEndsAndIsMadeAgain(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	database := storetest.Open(t)
	silent, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder of the queue: %v", err)
	}
	defer func() { _ = silent.Rollback(context.Background()) }()
	if _, err := silent.Exec(ctx, `lock table event_delivery_queue in access exclusive mode`); err != nil {
		t.Fatalf("lock the queue: %v", err)
	}
	began := time.Now()
	fake := clocktest.New(began)
	unsent := newOldestUnsent(fake)
	var reader sync.WaitGroup
	reader.Go(func() { unsent.readEvery(ctx, database.Pool) })
	defer reader.Wait()
	defer cancel()

	ended := began.Add(oldestUnsentStale)
	fake.AwaitArmedAt(t, "the limit of the read that gets no answer", ended)
	fake.Set(ended)
	fake.AwaitArmedAt(t, "the limit of the read after it", ended.Add(oldestUnsentStale))
	requireOldestUnsent(t, unsent, 0, false, "no read has answered")
	if err := silent.Rollback(ctx); err != nil {
		t.Fatalf("release the queue: %v", err)
	}
	fake.AwaitArmedAt(t, "the tick after the read that is answered", ended.Add(oldestUnsentReadEvery))
	requireOldestUnsent(t, unsent, 0, true, "the read after the one without an answer")
}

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
	fake.AwaitArmedAt(t, "the gauge's tick after its first read", tick)
	requireOldestUnsent(t, outbox.unsent, 0, true, "the first read, with no event owed")

	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "0f3e9b3c-6a43-4d55-9d0e-2b8f1c7a5e61", IssueKey: new("T-1"), Body: "held"}},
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

func TestTheOldestUnsentAgeRisesWhileNATSIsDown(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	proxy := testnats.StartProxy(t, url)
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	var began time.Time
	if err := database.Pool.QueryRow(t.Context(), `select now()`).Scan(&began); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	registry := metrics.New()
	gauge, timers, holdClock := clocktest.New(began), clocktest.New(time.Time{}), clocktest.New(time.Time{})
	lost := startProcessWith(t, "lost", database, proxy.URL(), &sendCounter{}, func(_ *envoybustest.Client, deps *Deps) {
		deps.Metrics, deps.UnsentReads = registry, database.Pool
	}, func(o *Outbox) {
		o.clock, o.holdClock, o.unsent.clock = timers, holdClock, gauge
	}, envoybustest.WithWindowClock(holdClock))
	waitFor(t, "the process taking the publisher hold", lost.outbox.Publishing)
	stagePublisherHold(t, database, lost.outbox.instance)
	tick := began.Add(oldestUnsentReadEvery)
	gauge.AwaitArmedAt(t, "the gauge's tick after its first read", tick)
	requireServed := func(state string, want int64) {
		t.Helper()
		if text := string(registry.Text(OldestUnsentMetric)); !strings.Contains(text, fmt.Sprintf("\n%s %d\n", OldestUnsentMetric, want)) {
			t.Fatalf("%s: the process does not serve an age of %d s:\n%s", state, want, text)
		}
	}

	proxy.Cut()
	graceEnd := timers.Now().Add(natsLossGrace)
	timers.AwaitArmedAt(t, "the holder's NATS loss grace", graceEnd)
	timers.Set(graceEnd)
	waitFor(t, "the process giving the publisher hold up at the end of the grace", func() bool { return lost.outbox.hold.Load() == nil })
	requireServed("the hold given up with NATS down", 0)

	event := writeMessage(t, lost, "written while NATS is down")
	var created time.Time
	if err := database.Pool.QueryRow(t.Context(), `select created_at from events where id = $1`, event.ID).Scan(&created); err != nil {
		t.Fatalf("read the event's created_at: %v", err)
	}
	for !tick.After(created) {
		tick = tick.Add(oldestUnsentReadEvery)
	}
	for ; tick.Sub(created) <= oldestUnsentStale+2*oldestUnsentReadEvery; tick = tick.Add(oldestUnsentReadEvery) {
		gauge.Set(tick)
		gauge.AwaitArmedAt(t, "the gauge's tick after its read at "+tick.Format(time.RFC3339Nano), tick.Add(oldestUnsentReadEvery))
		requireServed(fmt.Sprintf("NATS down and an event owed for %v", tick.Sub(created)), int64(tick.Sub(created)/time.Second))
	}
	if lost.outbox.hold.Load() != nil {
		t.Fatal("the process took the publisher hold back with NATS down, so nothing here is tested")
	}
}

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
		Payload: model.MessageEventPayload{Message: model.Message{ID: "8d2b6f0e-3c1a-4e57-9b84-6a0f2d9c7e13", IssueKey: new("T-1"), Body: "owed"}},
	})
	var created time.Time
	if err := database.Pool.QueryRow(ctx, `select created_at from events where id = $1`, event.ID).Scan(&created); err != nil {
		t.Fatalf("read the event's created_at: %v", err)
	}
	fake.Set(next)
	fake.AwaitArmedAt(t, "the tick after the read taken on time", next.Add(oldestUnsentReadEvery))
	requireOldestUnsent(t, unsent, int64(next.Sub(created)/time.Second), true, "the event committed after the late tick, read by the tick after it")
	endReads()
	reader.Wait()
	requireOldestUnsent(t, unsent, 0, false, "the reader ended")
}

// A direct message outside an issue has an event with no owner, which the outbox records published
// at once, and the intent pass delivers the message. While the listener answers with an outage the
// gauge reads that delivery's age, from the intent's own created_at and not the event's, so a Retry
// of an old message starts at 0. Once the delivery settles the gauge reads 0.
func TestTheOldestUnsentAgeCountsADeliveryStillOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const session = "s-owed"
	listener := newStandInListener(t, map[string]string{session: answersOutage}, nil)
	rig := newRelayRig(t, listener)
	timers := clocktest.New(time.Time{})
	rig.runRelay(t, timers)

	message := rig.directMessage(t, session, "s-owed, while the listener is down.")
	intent := requireCommittedIntents(t, rig.database, message, 1)[0]
	awaitFailedTry(t, rig.database, intent.ID, 1)
	event := eventOfPost(t, rig.database, "comment.created", message)
	waitFor(t, "the message's event published", func() bool { return publishedAt(t, rig.database, event) != nil })
	if _, err := rig.database.Pool.Exec(ctx, `update events set created_at = created_at - interval '1 hour' where id = $1`, event); err != nil {
		t.Fatalf("put the message's event an hour back: %v", err)
	}
	fake := clocktest.New(intent.CreatedAt.Add(12 * time.Second))
	unsent := newOldestUnsent(fake)
	unsent.readAt(ctx, rig.database.Pool, fake.Now())
	requireOldestUnsent(t, unsent, 12, true, "a delivery owed for 12 s whose event is published")

	listener.answer(session, answersStored)
	dueIntent(t, rig.database, intent.ID)
	awaitFiring(t, timers, "the gauge to fall to 0 with the delivery settled and its own event published", func() bool {
		unsent.readAt(ctx, rig.database.Pool, fake.Now())
		age, sampled := unsent.value()
		return sampled && age == 0
	})
}

// The gauge counts a direct post that waits unsent, the one kind of comment with neither an issue
// nor a document, so a condition that leaves such a comment's delivery out hides it.
func TestTheOldestUnsentAgeCountsADirectPostThatWaits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const session = "s-direct"
	rig := newRelayRig(t, newStandInListener(t, map[string]string{session: answersOutage}, nil))
	post := rig.directPost(t, session, "s-direct, while nothing sends.")
	intent := requireCommittedIntents(t, rig.database, post, 1)[0]
	var direct bool
	if err := rig.database.Pool.QueryRow(ctx, `
		select c.direct_session_id = $2 and c.issue_key is null and c.artifact_id is null and d.state = 'pending'
		from comments c join comment_deliveries d on d.comment_id = c.id
		where c.id = $1
	`, post, session).Scan(&direct); err != nil || !direct || intent.PostKind != model.IntentPostComment {
		t.Fatalf("the direct post holds the intent %+v, its rows a direct post's with a pending attempt: %v (%v)", intent, direct, err)
	}
	seedExec(t, rig.database, "the publish of every event, each an hour old", `
		with published as (
			update event_delivery_state set published_at = now() where published_at is null returning id
		)
		update events set created_at = created_at - interval '1 hour' where id in (select id from published)
	`)

	unsent := newOldestUnsent(clocktest.New(intent.CreatedAt.Add(12 * time.Second)))
	unsent.readAt(ctx, rig.database.Pool, unsent.clock.Now())
	requireOldestUnsent(t, unsent, 12, true, "a direct post that has waited for 12 s")

	seedExec(t, rig.database, "the end of the direct post's delivery", `
		update delivery_intents set state = 'sent', settled_at = now() where id = $1
	`, intent.ID)
	unsent.readAt(ctx, rig.database.Pool, unsent.clock.Now())
	requireOldestUnsent(t, unsent, 0, true, "nothing owed beside the direct post, whose delivery ended")
}

// An event for a role nobody holds is published by its copy on the role's lane. Once that copy's hour
// ends the outbox owes another keep, which outlasts the event. While NATS is unavailable for it the
// gauge reads the age of that debt, from its own row, and 0 once a later pass has kept the copy.
func TestTheOldestUnsentAgeCountsAnExpiredRoleCopyStillOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "oldest-unsent-expired"
	event := expiredOnce(t, rig, holding(t, rig.deps()), role)
	deps := rig.deps()
	deps.Publisher = failingKeeps{Client: rig.client, role: role, err: envoybustest.ErrUnavailable}
	holding(t, deps).passKeptExpiries(ctx, unfenced{})
	if publishedAt(t, rig.database, event.ID) == nil {
		t.Fatal("the event is not published, want its first keep to have published it")
	}
	var received time.Time
	if err := rig.database.Pool.QueryRow(ctx, `
		select received_at from outbox_role_copy_expiries where event_id = $1 and settled_at is null
	`, event.ID).Scan(&received); err != nil {
		t.Fatalf("read the expired copy still owed: %v", err)
	}
	fake := clocktest.New(received.Add(12 * time.Second))
	unsent := newOldestUnsent(fake)
	unsent.readAt(ctx, rig.database.Pool, fake.Now())
	requireOldestUnsent(t, unsent, 12, true, "an expired copy owed for 12 s whose event is published")

	if _, err := rig.database.Pool.Exec(ctx, `update outbox_role_copy_expiries set next_attempt_at = now() where event_id = $1`, event.ID); err != nil {
		t.Fatalf("make the expired copy's next keep due: %v", err)
	}
	holding(t, rig.deps()).passKeptExpiries(ctx, unfenced{})
	unsent.readAt(ctx, rig.database.Pool, fake.Now())
	requireOldestUnsent(t, unsent, 0, true, "the expired copy kept again")
}

// A read is as old as its start, whatever moment its tick was due. Each read here waits 20 s for a
// lock on event_delivery_queue, four times the tick's interval, so the second starts 15 s after its tick was due.
// It ends 20 s after its start, inside the 30 s for which the gauge serves a read. A lock queued
// behind each waiting read holds the next one back. The reads share one connection that has read
// once before, since the first statement on a new connection waits for the lock twice: to be
// prepared, then to run.
func TestReadsSlowerThanTheirTickKeepTheOldestUnsentSample(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	database := storetest.Open(t)
	awaitWaiting := func(what, like string) {
		t.Helper()
		testwait.Until(t, what, func() (int, bool) {
			waiting, err := storetest.CountLockWaits(ctx, database, like)
			if err != nil {
				t.Fatalf("count the lock waits: %v", err)
			}
			return waiting, waiting > 0
		})
	}
	queueLock := func() (taken <-chan error, release func()) {
		t.Helper()
		locker, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin a holder of the queue: %v", err)
		}
		answered, returned := make(chan error, 1), make(chan struct{})
		go func() {
			defer close(returned)
			_, err := locker.Exec(ctx, `lock table event_delivery_queue in access exclusive mode`)
			answered <- err
		}()
		t.Cleanup(func() {
			<-returned
			_ = locker.Rollback(context.Background())
		})
		return answered, func() {
			t.Helper()
			if err := locker.Commit(ctx); err != nil {
				t.Fatalf("release the queue: %v", err)
			}
		}
	}
	const readWaiting, lockWaiting = "%from event_delivery_outstanding%", "lock table event_delivery_queue%"

	began := time.Now()
	fake := clocktest.New(began)
	one := storetest.Reopened(t, database, func(config *pgxpool.Config) { config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0 })
	newOldestUnsent(fake).readAt(ctx, one.Pool, began)
	unsent := newOldestUnsent(fake)
	taken, release := queueLock()
	if err := testwait.Receive(t, "the first lock on the queue", taken); err != nil {
		t.Fatalf("lock the queue: %v", err)
	}
	var reader sync.WaitGroup
	reader.Go(func() { unsent.readEvery(ctx, one.Pool) })
	defer reader.Wait()
	defer cancel()
	for read := range 2 {
		awaitWaiting(fmt.Sprintf("read %d to wait for the queue", read+1), readWaiting)
		next, releaseNext := queueLock()
		awaitWaiting(fmt.Sprintf("a lock to queue behind read %d", read+1), lockWaiting)
		fake.Set(began.Add(time.Duration(read+1) * 4 * oldestUnsentReadEvery))
		release()
		if err := testwait.Receive(t, "the lock queued behind the read", next); err != nil {
			t.Fatalf("lock the queue: %v", err)
		}
		release = releaseNext
	}
	awaitWaiting("read 3 to wait for the queue", readWaiting)
	requireOldestUnsent(t, unsent, 0, true, "the second read began 20 s ago and answered")
	release()
}

// A read that waits finds an event that committed while it waited, and that event is as old as it is when the read is
// answered. Here the read begins 10 s before the event is written, and its answer comes 7 s after that. The sample still
// ends 30 s after the read began.
//
// Fault: value counts the age to began, so the gauge reads 0. Fault: the sample ends 30 s after the answer, so the gauge
// still has one at the last check.
func TestAnEventCommittedWhileTheReadWaitsHasItsAgeAtTheAnswer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the event's writer: %v", err)
	}
	var reader sync.WaitGroup
	defer reader.Wait()
	defer func() { _ = writer.Rollback(context.Background()) }()
	if _, err := writer.Exec(ctx, `lock table event_delivery_queue in access exclusive mode`); err != nil {
		t.Fatalf("lock the queue: %v", err)
	}
	var created time.Time
	if err := writer.QueryRow(ctx, `insert into events (issue_key, seq, type, actor, payload, notify)
		values ('T-1', 1, 'comment.created', '{"kind":"user","id":"alice"}', '{}', true) returning created_at`).Scan(&created); err != nil {
		t.Fatalf("write the event: %v", err)
	}

	began := created.Add(-10 * time.Second)
	fake := clocktest.New(began)
	unsent := newOldestUnsent(fake)
	reader.Go(func() { unsent.readAt(ctx, database.Pool, began) })
	testwait.Until(t, "the read to wait for the queue", func() (int, bool) {
		waiting, err := storetest.CountLockWaits(ctx, database, "%from event_delivery_outstanding%")
		if err != nil {
			t.Fatalf("count the lock waits: %v", err)
		}
		return waiting, waiting > 0
	})
	fake.Set(created.Add(7 * time.Second))
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the event: %v", err)
	}
	reader.Wait()
	requireOldestUnsent(t, unsent, 7, true, "an event written 10 s after the read began and 7 s before its answer")
	fake.Set(began.Add(oldestUnsentStale + time.Second))
	requireOldestUnsent(t, unsent, 0, false, "31 s after the read began and 14 s after its answer")
}

type blockedWarning struct {
	message string
	once    sync.Once
	writing chan struct{}
	gate    chan struct{}
}

func (b *blockedWarning) Write(line []byte) (int, error) {
	if strings.Contains(string(line), b.message) {
		b.once.Do(func() { close(b.writing) })
		<-b.gate
	}
	return len(line), nil
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestABlockedLogHoldsNoScrapeOfTheOldestUnsentGauge(t *testing.T) {
	database := storetest.Open(t)
	connections, err := pgxpool.New(context.Background(), database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the pool the gauge's read fails on: %v", err)
	}
	connections.Close()
	log := &blockedWarning{message: "read the oldest unsent event", writing: make(chan struct{}), gate: make(chan struct{})}
	logtest.SetDefault(t, slog.NewTextHandler(log, nil))
	registry := metrics.New()
	outbox := New(withHeldRoles(Deps{
		Store: database, Publisher: &heldPublisher{}, Broker: events.NewBroker(), Listen: database.Pool.Listener,
		Metrics: registry, UnsentReads: store.NewPool(connections),
	}))
	stop := runOn(t, outbox)
	defer stop()
	defer close(log.gate)
	testwait.Receive(t, "the failed read's warning to reach its blocked output", log.writing)
	scraped := make(chan string, 1)
	go func() { scraped <- string(registry.Text(OldestUnsentMetric)) }()
	if text := testwait.Receive(t, "a scrape beside the blocked warning", scraped); strings.Contains(text, "\n"+OldestUnsentMetric+" ") {
		t.Fatalf("the gauge has a sample after its only read failed:\n%s", text)
	}
}
