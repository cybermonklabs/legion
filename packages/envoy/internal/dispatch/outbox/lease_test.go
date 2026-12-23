package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/envoy/testnatsstream"
)

const stagedAhead = 24 * time.Hour

func bareOutbox(deps Deps, instance uuid.UUID) *Outbox {
	return &Outbox{deps: deps, instance: instance}
}

func stagePublisherHold(t *testing.T, database *store.Store, holder uuid.UUID) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `
		update duty_holds set expires_at = now() + $3::interval where name = $1 and holder = $2
	`, publisherHold, holder, stagedAhead)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("stage %s's publisher hold: updated %d rows, error %v", holder, tag.RowsAffected(), err)
	}
}

func standbyWaits(o *Outbox) func() int64 {
	var mu sync.Mutex
	var listening bool
	var waits atomic.Int64
	o.afterListening = func() {
		mu.Lock()
		defer mu.Unlock()
		if !listening {
			listening = true
			o.signalStandby()
		}
	}
	o.afterStandbyWait = func() {
		mu.Lock()
		defer mu.Unlock()
		if listening && len(o.standbyWake) == 0 {
			waits.Add(1)
		}
	}
	return waits.Load
}

func requireHoldLive(t *testing.T, hold *duty.Hold, what string) {
	t.Helper()
	select {
	case <-hold.Lost():
		t.Fatalf("the publisher hold was lost %s", what)
	default:
	}
}

func advanceRenewal(t *testing.T, fake *clocktest.Fake, move func(time.Time), hold *duty.Hold, check func()) {
	t.Helper()
	next := fake.Now().Add(publisherHoldOptions.Renew)
	fake.AwaitArmedAt(t, "the holder's next renewal tick", next)
	move(next)
	deadline := next.Add(publisherHoldOptions.TTL - publisherHoldOptions.Margin)
	waitFor(t, "the publisher hold's renewal confirmed", func() bool {
		requireHoldLive(t, hold, "before its renewal was confirmed")
		check()
		return hold.Deadline().Equal(deadline)
	})
}

func recordAttemptMoment(t *testing.T, database *store.Store) func(id int64) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		create table test_outbox_attempts (id bigint primary key, attempted_at timestamptz not null);
		create function test_outbox_attempt() returns trigger language plpgsql as $$
		begin
			insert into test_outbox_attempts values (new.id, now())
				on conflict (id) do update set attempted_at = excluded.attempted_at;
			return new;
		end $$;
		create trigger test_outbox_attempt after update on events for each row
			when (new.attempt_count > old.attempt_count) execute function test_outbox_attempt();
	`); err != nil {
		t.Fatalf("record the database moment of each failed attempt: %v", err)
	}
	return func(id int64) {
		t.Helper()
		var attempt int
		var attemptedAt, due time.Time
		if err := database.Pool.QueryRow(t.Context(), `
			select e.attempt_count, a.attempted_at, e.next_attempt_at
			from events e join test_outbox_attempts a using (id) where e.id = $1
		`, id).Scan(&attempt, &attemptedAt, &due); err != nil {
			t.Fatalf("read event %d's failed attempt and back-off: %v", id, err)
		}
		if want := attemptedAt.Add(retry.Delay(attempt)); attempt != 1 || !due.Equal(want) {
			t.Fatalf("event %d has attempt %d due at %s, want attempt 1 due at %s (attempt's database moment + retry delay)",
				id, attempt, due, want)
		}
	}
}

func startRetryTest(t *testing.T, outbox *Outbox) (stop func(), retryNow func(id int64)) {
	t.Helper()
	outbox.deps.Store, _ = frozenDatabaseClock(t, outbox.deps.Store)
	database := outbox.deps.Store
	check := recordAttemptMoment(t, database)
	timers := clocktest.New(time.Time{})
	stop, atRest := runResting(t, outbox, timers)
	return stop, func(id int64) {
		t.Helper()
		atRest("the holder resting after recording the failed attempt")
		check(id)
		plantRetry(t, database, timers, id)
	}
}

func plantRetry(t *testing.T, database *store.Store, timers *clocktest.Fake, ids ...int64) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `update events set next_attempt_at = now() where id = any($1)`, ids); err != nil {
		t.Fatalf("make events %v due: %v", ids, err)
	}
	waitFor(t, fmt.Sprintf("the holder's armed retry timer for events %v", ids), func() bool {
		return fireNext(timers)
	})
}

func fireNext(timers *clocktest.Fake) bool {
	_, moved := timers.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) == 0 {
			return now, false
		}
		return armed[0], true
	})
	return moved
}

type process struct {
	name    string
	outbox  *Outbox
	store   *store.Store
	broker  *events.Broker
	sending *sendCounter
	stop    func()
}

type sendCounter struct {
	mu    sync.Mutex
	sends map[string]int
}

func (c *sendCounter) add(item contracts.Envelope) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sends == nil {
		c.sends = map[string]int{}
	}
	c.sends[item.SourceEventID+" "+item.Topic]++
}

func (c *sendCounter) of(event int64) (total, most int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, count := range c.sends {
		if strings.HasPrefix(key, fmt.Sprint(event)+" ") {
			total += count
			most = max(most, count)
		}
	}
	return total, most
}

func (c *sendCounter) forSubject(event int64, subject string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sends[fmt.Sprint(event)+" "+subject]
}

type countingClient struct {
	*bus.Client
	counter *sendCounter
}

func (c countingClient) WindowUntil(deadline func() time.Time) bus.Sender {
	return countingSender{Sender: c.Client.WindowUntil(deadline), counter: c.counter}
}

type countingSender struct {
	bus.Sender
	counter *sendCounter
}

func (s countingSender) PublishAsync(item contracts.Envelope) <-chan error {
	s.counter.add(item)
	return s.Sender.PublishAsync(item)
}

func (s countingSender) Request(subject string, item contracts.Envelope, opts bus.RequestOptions) <-chan error {
	s.counter.add(item)
	return s.Sender.Request(subject, item, opts)
}

func startProcess(t *testing.T, name string, database *store.Store, url string, counter *sendCounter) *process {
	t.Helper()
	return startProcessWith(t, name, database, url, counter, nil, nil)
}

func startProcessWith(t *testing.T, name string, database *store.Store, url string, counter *sendCounter, with func(*bus.Client, *Deps), set func(*Outbox), options ...bus.ConnectOption) *process {
	t.Helper()
	client, err := bus.Connect([]string{url}, options...)
	if err != nil {
		t.Fatalf("connect %s's NATS client: %v", name, err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	pool, err := database.Pool.Outbox()
	if err != nil {
		t.Fatalf("open %s's outbox pool: %v", name, err)
	}
	p := &process{name: name, store: database, broker: events.NewBroker(), sending: counter}
	deps := Deps{
		Store:     &store.Store{Pool: pool},
		Publisher: countingClient{Client: client, counter: counter},
		Broker:    p.broker,
		Listen:    database.Pool.Listener,
	}
	if with != nil {
		with(client, &deps)
	}
	p.outbox = New(deps)
	if set != nil {
		set(p.outbox)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.outbox.Run(ctx); close(done) }()
	var once sync.Once
	p.stop = func() {
		once.Do(func() {
			cancel()
			testwait.Receive(t, name+"'s outbox Run to return once its context ended", done)
		})
	}
	t.Cleanup(p.stop)
	return p
}

func publishing(processes ...*process) []string {
	var names []string
	for _, p := range processes {
		if p.outbox.Publishing() {
			names = append(names, p.name)
		}
	}
	return names
}

func writeMessage(t *testing.T, p *process, body string) model.Event {
	t.Helper()
	event := appendEvent(t, p.store, p.broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: body},
	})
	p.broker.Publish(event)
	return event
}

func waitForPublished(t *testing.T, database *store.Store, counter *sendCounter, event model.Event) {
	t.Helper()
	waitFor(t, fmt.Sprintf("event %d published", event.ID), func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	if total, most := counter.of(event.ID); total == 0 || most != 1 {
		t.Fatalf("event %d: %d envelopes sent, at most %d to one subject, want each of its subjects sent once", event.ID, total, most)
	}
}

func restReading(t *testing.T, outbox *Outbox) func(what string) {
	var restMu sync.Mutex
	listening := false
	var restingAt atomic.Int64
	restingAt.Store(-1)
	outbox.afterListening = func() {
		restMu.Lock()
		defer restMu.Unlock()
		listening = true
		outbox.signal()
	}
	outbox.afterServeWait = func() {
		restMu.Lock()
		defer restMu.Unlock()
		if listening && len(outbox.wake) == 0 {
			restingAt.Store(outbox.claims.Load())
		}
	}
	return func(what string) {
		t.Helper()
		waitFor(t, what, func() bool { return restingAt.Load() == outbox.claims.Load() })
	}
}

// An idle outbox scans nothing: no claim runs while no event is written and no retry falls due.
// An event another process commits - which reaches this one only through the database, not its
// broker - is claimed at once by the LISTEN on dispatch_events, and a back-off is claimed when it
// falls due, by the one timer armed to it, with nothing else waking the outbox in between. Every
// step is read from what the outbox and the database recorded - the waits armed, the claims made,
// the moment the database marked the event published - and never from how long a step took.
func TestTheOutboxDoesNotScanWhileIdle(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	other := storetest.SecondProcess(t, database)
	seedIssue(t, database, "T-1", nil)
	holdClock := clocktest.New(time.Time{})
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := bus.Connect([]string{url}, bus.WithWindowClock(holdClock))
	if err != nil {
		t.Fatalf("connect the outbox's NATS client: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	outbox := New(Deps{Store: database, Publisher: client, Broker: events.NewBroker(), Listen: database.Pool.Listener})
	timers := clocktest.New(time.Time{})
	outbox.holdClock, outbox.clock = holdClock, timers
	type armedWait struct {
		wait   time.Duration
		claims int64
	}
	var armedMu sync.Mutex
	var armed []armedWait
	outbox.afterRetryArmed = func(wait time.Duration) {
		armedMu.Lock()
		defer armedMu.Unlock()
		armed = append(armed, armedWait{wait: wait, claims: outbox.claims.Load()})
	}
	armedWaits := func() []armedWait {
		armedMu.Lock()
		defer armedMu.Unlock()
		return slices.Clone(armed)
	}
	atRest := restReading(t, outbox)
	t.Cleanup(runOn(t, outbox))

	waitFor(t, "the outbox taking the publisher hold", outbox.Publishing)
	stagePublisherHold(t, database, outbox.instance)
	atRest("the outbox resting after the hold's first scan and the LISTEN connection's catch-up")
	idleFrom := outbox.claims.Load()
	testwait.Span(t, 12*time.Second, "a periodic scan could use a wall-clock timer that no outbox state exposes; there is no later action whose effect proves it did not run")
	if claims := outbox.claims.Load() - idleFrom; claims != 0 {
		t.Fatalf("an idle outbox ran %d claims in 12 s, want 0", claims)
	}
	if armed := timers.Armed(); len(armed) != 0 {
		t.Fatalf("the idle outbox armed timers for %v, want none", armed)
	}

	fresh := appendEvent(t, other, events.NewBroker(), model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: "fresh", IssueKey: new("T-1"), Body: "fresh"},
	})
	waitFor(t, "the event another process committed claimed", func() bool {
		return outbox.claims.Load() != idleFrom
	})
	waitFor(t, "the other process's event published", func() bool { return publishedAt(t, database, fresh.ID) != nil })
	atRest("the outbox resting after the other process's event")

	armedBefore := len(armedWaits())
	waitsSince := func() []armedWait { return armedWaits()[armedBefore:] }
	backedOff, _ := appendBackedOffEvent(t, other, stagedAhead)
	waitFor(t, "the retry timer armed for the inserted back-off", func() bool { return len(waitsSince()) > 0 })
	atRest("the holder resting with the back-off's timer armed")
	since := waitsSince()
	if len(since) != 1 || since[0].wait <= 0 || since[0].wait > stagedAhead {
		t.Fatalf("the outbox armed %v for the inserted back-off, want one positive wait no longer than %s", since, stagedAhead)
	}
	var left int64
	if err := database.Pool.QueryRow(t.Context(), `
		select (extract(epoch from next_attempt_at - now()) * 1000000)::bigint from events where id = $1
	`, backedOff.ID).Scan(&left); err != nil {
		t.Fatalf("read the back-off's remaining time: %v", err)
	}
	if remaining := time.Duration(left) * time.Microsecond; since[0].wait < remaining {
		t.Fatalf("the outbox armed a %s retry for a back-off with %s still left, want at least that", since[0].wait, remaining)
	}
	deadline := timers.Now().Add(since[0].wait)
	timers.AwaitArmedAt(t, "the timer covering the back-off", deadline)
	var due time.Time
	crossDeadline(timers, deadline, func() {
		if at, beforeDue := backOffState(t, database, backedOff.ID); at != nil || !beforeDue {
			t.Fatalf("one tick before retry the back-off is published at %v, still ahead: %v; want unpublished and ahead", at, beforeDue)
		}
		makeDue(t, other, backedOff)
		if err := database.Pool.QueryRow(t.Context(), `select next_attempt_at from events where id = $1`, backedOff.ID).Scan(&due); err != nil {
			t.Fatalf("read the planted back-off deadline: %v", err)
		}
		if made := outbox.claims.Load() - since[0].claims; made != 0 {
			t.Fatalf("the outbox made %d claims before the back-off's timer fired, want none", made)
		}
	})
	var published *time.Time
	waitFor(t, "the back-off published by its retry timer", func() bool {
		published = publishedAt(t, database, backedOff.ID)
		return published != nil
	})
	atRest("the holder resting once its retry published the event")
	if got := len(waitsSince()); got != 1 {
		t.Fatalf("the outbox armed %d waits between the back-off's insert and its publish, want 1", got)
	}
	if published.Before(due) {
		t.Fatalf("the back-off was published at %s, %s before the %s the database made it due, want no sooner than due",
			published, due.Sub(*published).Round(time.Millisecond), due)
	}
}

func appendBackedOffEvent(t *testing.T, database *store.Store, wait time.Duration) (model.Event, time.Time) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin event transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	event, err := events.NewBroker().Append(ctx, tx, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: "backed-off", IssueKey: new("T-1"), Body: "backed off"},
	})
	if err != nil {
		t.Fatalf("append event: %v", err)
	}
	var due time.Time
	if err := tx.QueryRow(ctx, `update events set next_attempt_at = now() + make_interval(secs => $2), attempt_count = 1 where id = $1 returning next_attempt_at`,
		event.ID, wait.Seconds()).Scan(&due); err != nil {
		t.Fatalf("back the event off: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit event: %v", err)
	}
	return event, due
}

func backOffState(t *testing.T, database *store.Store, eventID int64) (published *time.Time, beforeDue bool) {
	t.Helper()
	var ahead *bool
	if err := database.Pool.QueryRow(context.Background(),
		`select published_at, now() < next_attempt_at from events where id = $1`, eventID).Scan(&published, &ahead); err != nil {
		t.Fatalf("read the event's back-off state: %v", err)
	}
	return published, ahead != nil && *ahead
}

// Two processes' outboxes on one database: exactly one publishes at every moment, and every event
// either process writes is sent once, by whichever holds the publisher hold.
func TestOnlyOneOutboxPublishesAtATime(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	epoch := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	fake := clocktest.New(epoch)
	database, move := databaseMoment(t, storetest.Open(t), fake)
	seedIssue(t, database, "T-1", nil)
	counter := &sendCounter{}
	start := func(name string, database *store.Store, tracer *statementTracer) (*process, func() int64) {
		var rests func() int64
		p := startProcessWith(t, name, database, url, counter, func(_ *bus.Client, deps *Deps) {
			deps.Store = tracedStore(t, deps.Store, tracer)
		}, func(o *Outbox) {
			o.holdClock, o.clock = fake, fake
			rests = standbyWaits(o)
		}, bus.WithWindowClock(fake))
		return p, rests
	}
	firstSQL, secondSQL := &statementTracer{}, &statementTracer{}
	first, _ := start("first", database, firstSQL)
	waitFor(t, "the first process holding the publisher hold", first.outbox.Publishing)
	second, standbyRest := start("second", storetest.SecondProcess(t, database), secondSQL)
	hold := first.outbox.hold.Load()
	waitFor(t, "the standby's initial refused take and drained LISTEN wake", func() bool {
		return standbyRest() > 0 || second.outbox.Publishing()
	})
	requireExclusive := func() {
		t.Helper()
		if names := publishing(first, second); !slices.Equal(names, []string{"first"}) {
			t.Fatalf("at %s, publishing %v, want only the first outbox", fake.Now(), names)
		}
	}
	requireExclusive()
	lapse := epoch.Add(publisherHoldOptions.TTL)
	fake.AwaitArmedAt(t, "the standby's timer to the first take's database lapse", lapse)
	takes := func() int { return len(secondSQL.matching("insert into duty_holds")) }
	initial := takes()
	if initial == 0 {
		t.Fatal("the standby did not try the live publisher hold before waiting")
	}
	rest := standbyRest()
	for tick := 1; tick <= 10; tick++ {
		requireExclusive()
		if fake.Now().Add(publisherHoldOptions.Renew).Equal(lapse) {
			fake.AwaitArmedCountAt(t, "the renewal tick and standby lapse armed for the same moment", lapse, 2)
		}
		advanceRenewal(t, fake, move, hold, requireExclusive)
		if fake.Now().Equal(lapse) {
			waitFor(t, "the standby refused the publisher hold again after its lapse timer fired", func() bool {
				requireExclusive()
				return standbyRest() > rest
			})
			if got := takes() - initial; got != 1 {
				t.Fatalf("the standby tried the hold %d times at its lapse timer, want one refused take", got)
			}
		}
		for writer, p := range []*process{first, second} {
			event := writeMessage(t, p, fmt.Sprintf("message %d from writer %d", tick, writer))
			waitForPublished(t, database, counter, event)
		}
		requireExclusive()
	}
	if got := len(firstSQL.matching("update duty_holds set expires_at")); got != 10 {
		t.Fatalf("the holder sent %d renewals, want 10", got)
	}
}

// A process that stops gracefully releases the publisher hold, and the other takes it over at once
// rather than when the hold would have lapsed.
//
//nolint:paralleltest // neither process's timer clock moves; only a wake can let the standby try before its lapse timer.
func TestAStoppedOutboxHandsThePublisherToTheOtherAtOnce(t *testing.T) {
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	counter := &sendCounter{}
	first := startProcessWith(t, "first", database, url, counter, nil, func(o *Outbox) {
		o.clock = clocktest.New(time.Time{})
	})
	waitFor(t, "the first outbox taking the publisher hold", first.outbox.Publishing)
	timers := clocktest.New(time.Time{})
	var waits func() int64
	standby := startProcessWith(t, "second", storetest.SecondProcess(t, database), url, counter, nil, func(o *Outbox) {
		o.clock = timers
		waits = standbyWaits(o)
	})
	waitFor(t, "the standby resting after the LISTEN catch-up", func() bool { return waits() > 0 })
	start, armed := timers.Now(), timers.Armed()
	if len(armed) != 1 || !armed[0].After(start) || !first.outbox.Publishing() || standby.outbox.Publishing() {
		t.Fatalf("before release: standby timers %v, publishers %v; want a pending lapse and only first publishing", armed, publishing(first, standby))
	}

	first.stop()
	waitFor(t, "the standby publishing on the release wake alone", standby.outbox.Publishing)
	if !timers.Now().Equal(start) {
		t.Fatal("the standby's clock moved during the hand-over")
	}
	event := writeMessage(t, standby, "after the hand-over")
	waitForPublished(t, database, counter, event)
}

func holdEndOf(recorder *logtest.Recorder, p *process) (holdEnd, bool) {
	instance := p.outbox.instance.String()
	for _, record := range recorder.Records() {
		released := strings.HasSuffix(record.Message, "released the publisher hold")
		if !released && !strings.HasSuffix(record.Message, "lost the publisher hold") {
			continue
		}
		end, named := holdLost, false
		record.Attrs(func(attribute slog.Attr) bool {
			switch attribute.Key {
			case "instance":
				named = attribute.Value.String() == instance
			case "reason":
				if released {
					end = holdEnd(attribute.Value.String())
				}
			}
			return true
		})
		if named {
			return end, true
		}
	}
	return "", false
}

func requireReleasedForNATSLost(t *testing.T, recorder *logtest.Recorder, lost *process) {
	t.Helper()
	var end holdEnd
	waitFor(t, "the line that ends "+lost.name+"'s turn as the holder", func() bool {
		var written bool
		end, written = holdEndOf(recorder, lost)
		return written
	})
	if end != natsLost {
		t.Fatalf("%s gave the publisher hold up for %q, want %q; the log says %q", lost.name, end, natsLost, loggedMessages(recorder))
	}
}

func requireTakenOverAfterCut(t *testing.T, recorder *logtest.Recorder, cut, working *process, event model.Event) {
	t.Helper()
	requireReleasedForNATSLost(t, recorder, cut)
	waitForPublished(t, working.store, working.sending, event)
	if !working.outbox.Publishing() || cut.outbox.Publishing() {
		t.Fatalf("publishing %v after the cut, want only the process whose NATS works", publishing(cut, working))
	}
}

type probeClock struct {
	clock.Clock
	fake   *clocktest.Fake
	holder atomic.Pointer[Outbox]

	mu          sync.Mutex
	startedAt   time.Time
	waits       int
	confirmedAt time.Time
	retry       atomic.Pointer[standbyRetryCheck]
}

func (c *probeClock) Now() time.Time {
	if o := c.holder.Load(); o != nil {
		return o.holdTime().Now()
	}
	return c.Clock.Now()
}

type standbyRetryCheck struct {
	at      time.Time
	checked chan struct{}
}

func (c *probeClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	timed, cancel := c.Clock.WithTimeout(ctx, d)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.fake.Now()
	if ctx != context.Background() {
		c.confirmedAt = now
	} else if d == probeTimeout {
		if !now.Equal(c.startedAt) {
			c.startedAt, c.waits = now, 0
		}
		c.waits++
	}
	return timed, cancel
}

func (c *probeClock) awaitConfirmedReadFlush(t *testing.T) {
	t.Helper()
	at := c.fake.Now()
	waitFor(t, "the held read entering its confirmed flush", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.confirmedAt.Equal(at)
	})
}

func (c *probeClock) flushingSince(at time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.startedAt.Equal(at) && c.waits >= 2
}

func (c *probeClock) setOutbox(o *Outbox) {
	o.clock = c.fake
	o.afterStandbyWait = func() {
		if retry := c.retry.Load(); retry != nil && c.fake.Now().Equal(retry.at) {
			<-retry.checked
		}
	}
}

func (c *probeClock) setOutboxWithHoldClock(o *Outbox) {
	c.holder.Store(o)
	c.setOutbox(o)
}

func requireNoTakeBackWhileSilent(t *testing.T, recorder *logtest.Recorder, silent, working *process, probes *probeClock) {
	t.Helper()
	requireReleasedForNATSLost(t, recorder, silent)
	working.stop()
	fake := probes.fake
	now := fake.Now()
	probeEnd := now.Add(probeTimeout)
	waitFor(t, "the silent standby probing or taking the free publisher hold", func() bool {
		return silent.outbox.hold.Load() != nil || probes.flushingSince(now)
	})
	requireSilentStandby(t, silent, working)
	fake.AwaitArmedAt(t, "the silent standby's flush probe", probeEnd)
	retry := &standbyRetryCheck{at: probeEnd, checked: make(chan struct{})}
	probes.retry.Store(retry)
	defer close(retry.checked)
	fake.Set(probeEnd)
	retryAt := probeEnd.Add(holdRetry)
	waitFor(t, "the silent standby arming a retry instead of taking the free publisher hold", func() bool {
		requireSilentStandby(t, silent, working)
		return slices.ContainsFunc(fake.Armed(), retryAt.Equal)
	})
	requireSilentStandby(t, silent, working)
}

func requireSilentStandby(t *testing.T, silent, working *process) {
	t.Helper()
	if silent.outbox.hold.Load() != nil {
		t.Fatalf("%s took the publisher hold while its NATS connection stays silent, after %s released it", silent.name, working.name)
	}
}

// A holder whose NATS connection is cut releases the publisher hold once it has been without NATS
// for natsLossGrace, and the other process, whose NATS works, takes the hold and publishes what is
// written after the cut.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAnOutboxThatLosesNATSReleasesThePublisher(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	proxy := testnats.StartProxy(t, url)
	timers, holdClock := clocktest.New(time.Time{}), clocktest.New(time.Time{})
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	counter := &sendCounter{}
	cut := startProcessWith(t, "cut", database, proxy.URL(), counter, nil, func(o *Outbox) {
		o.clock, o.holdClock = timers, holdClock
	}, bus.WithWindowClock(holdClock))
	waitFor(t, "the first process taking the publisher hold", cut.outbox.Publishing)
	stagePublisherHold(t, database, cut.outbox.instance)
	var waits func() int64
	working := startProcessWith(t, "working", storetest.SecondProcess(t, database), url, counter, nil, func(o *Outbox) {
		o.clock = clocktest.New(time.Time{})
		waits = standbyWaits(o)
	})
	waitFor(t, "the working standby waiting for the release", func() bool { return waits() > 0 })

	proxy.Cut()
	graceEnd := timers.Now().Add(natsLossGrace)
	timers.AwaitArmedAt(t, "the cut holder's NATS loss grace", graceEnd)
	crossDeadline(timers, graceEnd, func() {
		if !cut.outbox.Publishing() || working.outbox.Publishing() {
			t.Fatalf("before NATS loss grace ended, publishing %v, want only the cut holder", publishing(cut, working))
		}
	})
	waitFor(t, "the cut process releasing the publisher hold at the end of the grace", func() bool {
		return cut.outbox.hold.Load() == nil
	})
	event := writeMessage(t, working, "after the cut")
	requireTakenOverAfterCut(t, recorder, cut, working, event)
}

// A holder whose NATS connection goes silent - still connected, nothing answering - finds out when
// a batch's sends go unanswered and a probe of their connection fails, and gives the publisher hold
// up for NATS lost. It does not take the hold back while its connection stays silent, although the
// connection still reports itself connected, also once the other process, whose NATS works, has
// taken the hold, published the event and stopped. How soon the other process publishes is
// TestAPublisherCutFromNATSHandsOverWithin10Seconds's subject (cmd/dispatch/multiprocess_test.go),
// which bounds it at 10 s across two processes.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAnOutboxWhoseNATSGoesSilentGivesThePublisherToTheOther(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	proxy := testnats.StartProxy(t, url)
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	counter := &sendCounter{}
	fake := clocktest.New(time.Time{})
	ack := clocktest.New(time.Time{})
	probes := &probeClock{Clock: fake, fake: fake}
	silent := startProcessWith(t, "silent", database, proxy.URL(), counter, nil, probes.setOutboxWithHoldClock,
		bus.WithWindowClock(probes), bus.WithPublishAcknowledgementClock(ack))
	waitFor(t, "the first process taking the publisher hold", silent.outbox.Publishing)
	working := startProcess(t, "working", storetest.SecondProcess(t, database), url, counter)

	proxy.Freeze()
	t.Cleanup(proxy.Restore)
	event := writeMessage(t, working, "after the silence")
	requireStillHeld := func(what string) {
		t.Helper()
		if !silent.outbox.Publishing() || working.outbox.Publishing() ||
			!silent.outbox.deps.Publisher.Connected() || publishedAt(t, database, event.ID) != nil {
			t.Fatalf("before %s ended, publishing %v, silent client connected %t, event published at %v; want the connected silent holder and no publication",
				what, publishing(silent, working), silent.outbox.deps.Publisher.Connected(), publishedAt(t, database, event.ID))
		}
	}
	ackEnd := ack.Now().Add(windowAckWait)
	ack.AwaitArmedAt(t, "the silent holder waiting for the batch acknowledgement", ackEnd)
	crossDeadline(ack, ackEnd, func() { requireStillHeld("the acknowledgement wait") })
	probeEnd := fake.Now().Add(probeTimeout)
	fake.AwaitArmedAt(t, "the silent holder's probe after the batch sends go unanswered", probeEnd)
	crossDeadline(fake, probeEnd, func() { requireStillHeld("the probe") })
	waitFor(t, "the working process publishing the event", func() bool {
		return working.outbox.Publishing() && publishedAt(t, database, event.ID) != nil
	})
	requireNoTakeBackWhileSilent(t, recorder, silent, working, probes)
}

// A killed holder cannot notify the standby. The standby must arm its own timer
// to the lapse it reads and try again when that timer fires.
func TestAStandbyTakesTheHoldOfAHolderThatStoppedRenewingOnceItsRowLapses(t *testing.T) {
	t.Parallel()
	database, frozen := frozenDatabaseClock(t, storetest.Open(t))
	ctx := testwait.Context(t)
	killed := uuid.New()
	if _, err := database.Pool.Exec(ctx, `
		insert into duty_holds (name, holder, expires_at) values ($1, $2, $3)
	`, publisherHold, killed, frozen.Add(stagedAhead)); err != nil {
		t.Fatalf("write the killed holder's last renewal: %v", err)
	}
	outbox := New(Deps{
		Store: database, Publisher: &recordingPublisher{}, Broker: events.NewBroker(), Listen: database.Pool.Listener,
	})
	timers := clocktest.New(time.Time{})
	outbox.clock = timers
	waits := standbyWaits(outbox)
	stop := runOn(t, outbox)
	defer stop()
	deadline := timers.Now().Add(stagedAhead)
	timers.AwaitArmedAt(t, "the standby's timer to the killed holder's lapse", deadline)
	if outbox.Publishing() {
		t.Fatal("the standby took the publisher hold while the killed holder's row was live")
	}
	waitFor(t, "the standby waiting for the dead holder's lapse after the LISTEN catch-up", func() bool {
		if outbox.Publishing() {
			t.Fatal("the standby took the publisher hold while the killed holder's row was live")
		}
		return waits() > 0
	})
	if _, err := database.Pool.Exec(ctx, `
		update duty_holds set expires_at = now() where name = $1 and holder = $2
	`, publisherHold, killed); err != nil {
		t.Fatalf("lapse the killed holder's row: %v", err)
	}
	crossDeadline(timers, deadline, func() {
		timers.AwaitArmedAt(t, "the lapse timer still armed one tick short", deadline)
		if outbox.Publishing() {
			t.Fatal("the standby took the hold before its lapse timer fired")
		}
	})
	waitFor(t, "the standby taking the lapsed hold when its timer fires", outbox.Publishing)
	if holder := holdingProcess(t, database); holder != outbox.instance {
		t.Fatalf("the hold names %s after the lapse timer fired, want the standby %s", holder, outbox.instance)
	}
}

// A standby waits for the hold to be released or to lapse, or for its NATS connection
// to change. With those wakes excluded, 100 commits must cause no take or expiry read.
func TestAStandbyDoesNotTryTheHoldForEveryEventTheHolderWrites(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	counter := &sendCounter{}
	holdClock := clocktest.New(time.Time{})
	holder := startProcessWith(t, "holder", database, url, counter, nil, func(o *Outbox) {
		o.holdClock = holdClock
	}, bus.WithWindowClock(holdClock))
	waitFor(t, "the holder taking the publisher hold", holder.outbox.Publishing)
	stagePublisherHold(t, database, holder.outbox.instance)

	client, err := bus.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect the standby's NATS client: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	tracer := &statementTracer{}
	standby := New(Deps{
		Store:     tracedStore(t, storetest.SecondProcess(t, database), tracer),
		Publisher: client,
		Broker:    events.NewBroker(),
		Listen:    database.Pool.Listener,
	})
	standby.clock = clocktest.New(time.Time{})
	waits := standbyWaits(standby)
	t.Cleanup(runOn(t, standby))
	waitFor(t, "the standby waiting with no LISTEN catch-up wake pending", func() bool { return waits() > 0 })
	takes, reads := len(tracer.matching("insert into duty_holds")), len(tracer.matching("from duty_holds where name"))
	var last model.Event
	for index := range 100 {
		last = writeMessage(t, holder, fmt.Sprintf("message %d", index))
	}
	waitForPublished(t, database, counter, last)
	if standby.Publishing() {
		t.Fatal("the standby publishes while the holder holds the publisher hold")
	}
	takes = len(tracer.matching("insert into duty_holds")) - takes
	reads = len(tracer.matching("from duty_holds where name")) - reads
	if takes != 0 || reads != 0 {
		t.Fatalf("the standby sent %d takes and %d lapse reads while the holder wrote 100 events, want zero of each", takes, reads)
	}
}

type fenceAfterFirstSend struct {
	recordingPublisher
	passed atomic.Bool
}

func (p *fenceAfterFirstSend) WindowUntil(deadline func() time.Time) bus.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

func (p *fenceAfterFirstSend) PublishAsync(item contracts.Envelope) <-chan error {
	p.passed.Store(true)
	return p.recordingPublisher.PublishAsync(item)
}

func (p *fenceAfterFirstSend) Deadline() time.Time {
	if p.passed.Load() {
		return passedDeadline
	}
	return openDeadline
}

// A batch checks the publisher hold's deadline before every send: once a send has met it the
// batch sends nothing more, counts no attempt, writes nothing, and reports the hold lost. The
// record is not checked against the in-process clock a second time - a batch whose sends all
// went out under the hold records what they came to - and whether its back-offs may still be
// scheduled is the record's own check, on the database's clock (recordBatch).
func TestABatchPastThePublisherHoldsDeadlineSendsAndRecordsNothingMore(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	for index := range 3 {
		appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.Message{ID: fmt.Sprintf("message-%d", index), IssueKey: new("T-1"), Body: "fenced"},
		})
	}
	publisher := &fenceAfterFirstSend{}
	batch, err := scanBatch(context.Background(), Deps{Store: database, Publisher: publisher}, publisher, uuid.New())
	if err != nil {
		t.Fatalf("scan the batch: %v", err)
	}
	if !batch.fenced || batch.sent != 1 {
		t.Fatalf("batch = %+v, want it fenced after its first event", batch)
	}
	if sent := publisher.all(); len(sent) != 1 {
		t.Fatalf("the batch sent %d envelopes, want only the one before the deadline passed", len(sent))
	}
	var published, attempted int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) filter (where published_at is not null), count(*) filter (where attempt_count <> 0) from events
	`).Scan(&published, &attempted); err != nil {
		t.Fatalf("read the events: %v", err)
	}
	if published != 0 || attempted != 0 {
		t.Fatalf("%d events marked published and %d backed off past the deadline, want none written", published, attempted)
	}
	end := New(Deps{Store: database, Publisher: &recordingPublisher{}}).scan(context.Background(), publisher)
	if !end.fenced {
		t.Fatalf("a scan under a hold past its deadline ended %+v, want fenced before any claim", end)
	}
}

type reconnectedQuietly struct {
	recordingPublisher
	connected atomic.Bool
}

func (p *reconnectedQuietly) Connected() bool { return p.connected.Load() }

func (p *reconnectedQuietly) WindowUntil(deadline func() time.Time) bus.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

// A holder whose client reads connected again when natsLossGrace runs out serves on, though no
// connection event came: it reads the client's status as the grace ends, keeps the hold and scans,
// rather than giving the hold up for a loss that is over.
func TestAHolderConnectedAgainWhenTheGraceEndsKeepsTheHold(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	publisher := &reconnectedQuietly{}
	outbox := New(Deps{Store: database, Publisher: publisher})
	epoch := time.Time{}
	timers := clocktest.New(epoch)
	outbox.clock = timers
	waiting := make(chan struct{}, 1)
	outbox.afterServeWait = notify(waiting)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hold, _ := outbox.tryHold(ctx)
	if hold == nil {
		t.Fatal("the outbox did not take the publisher hold")
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })

	ended := make(chan holdEnd, 1)
	go func() { ended <- outbox.serve(ctx, hold) }()
	testwait.Receive(t, "the disconnected holder entering its serve wait", waiting)
	deadline := epoch.Add(natsLossGrace)
	timers.AwaitArmedAt(t, "the end of the NATS loss grace", deadline)
	crossDeadline(timers, deadline, func() {
		select {
		case end := <-ended:
			t.Fatalf("serve ended %s before the grace expired", end)
		default:
		}
		if outbox.claims.Load() != 0 {
			t.Fatal("the holder scanned while its client read disconnected")
		}
		publisher.connected.Store(true)
	})
	var stopped *holdEnd
	waitFor(t, "the holder scanning or ending its serve once the grace ends", func() bool {
		select {
		case end := <-ended:
			stopped = &end
			return true
		default:
			return outbox.claims.Load() != 0
		}
	})
	if stopped != nil {
		t.Fatalf("the holder stopped serving (%s) though its client read connected when the grace ended", *stopped)
	}
	cancel()
	if end := testwait.Receive(t, "serve to end once ctx ended", ended); end != stopping {
		t.Fatalf("serve ended %s once ctx ended, want %s", end, stopping)
	}
}

// A record that finds the publisher hold another's ends the holder as one that lost the hold,
// with the hold's loss deadline still ahead. The holder stops that hold's renewal there and then:
// its Lost is closed, it sends no renewal across the first tick that follows, and the other's row
// is left alone. This is also the one path that touches the hold not at all, so its deadline says
// nothing about when the process stopped publishing: the line that ends the turn has to date the
// stop at serve's return rather than at a deadline still seconds ahead. That makes it the one
// path in this package's rows where the line's two bounds, stopped and stopped_by, are not both
// that deadline but bracket the store that turned Publishing() false, so this is the row that
// holds their order.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAHolderWhoseRecordFindsTheHoldAnothersStopsItsRenewal(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)

	ctx := testwait.Context(t)
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	tracer := &statementTracer{}
	renewals := steppingClock{clocktest.New(time.Time{})}
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := bus.Connect([]string{url}, bus.WithWindowClock(renewals))
	if err != nil {
		t.Fatalf("connect the outbox's NATS client: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	outbox := New(Deps{Store: tracedStore(t, database, tracer), Publisher: client})
	outbox.holdClock = renewals
	hold, _ := outbox.tryHold(ctx)
	if hold == nil {
		t.Fatal("the outbox did not take the publisher hold")
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	deadline := hold.Deadline()
	other := uuid.New()
	holdRow(t, database, other)
	appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "recorded under another's hold"},
	})

	began := renewals.Now()
	if end := outbox.publish(ctx, hold); end != holdLost {
		t.Fatalf("publish ended %s, want %s", end, holdLost)
	}
	returned := renewals.Now()
	if got := len(tracer.matching("update duty_holds set expires_at")); got != 0 {
		t.Fatalf("%d renewals ran before the record found the hold another's, want none", got)
	}
	select {
	case <-hold.Lost():
	default:
		t.Fatal("the lost hold's Lost is still open: its renewal runs on")
	}
	var holder uuid.UUID
	if err := database.Pool.QueryRow(ctx, `select holder from duty_holds where name = $1`, publisherHold).Scan(&holder); err != nil || holder != other {
		t.Fatalf("the hold's row names %s (%v), want the other process's %s left alone", holder, err, other)
	}

	stopped, ok := timeIn(t, recorder, "lost the publisher hold", "stopped")
	if !ok {
		t.Fatalf("no record of the log says %q; it says %q", "lost the publisher hold", loggedMessages(recorder))
	}
	stoppedBy, _ := timeIn(t, recorder, "lost the publisher hold", "stopped_by")
	if !began.Before(stopped) {
		t.Errorf("the line dates the stop at %s, before publish was called at %s",
			stopped.Format(time.RFC3339Nano), began.Format(time.RFC3339Nano))
	}
	if !stopped.Before(stoppedBy) {
		t.Errorf("the line bounds the stop above by %s, before the %s it bounds it below by",
			stoppedBy.Format(time.RFC3339Nano), stopped.Format(time.RFC3339Nano))
	}
	if !stoppedBy.Before(returned) {
		t.Errorf("the line bounds the stop above by %s, after the turn ended at %s",
			stoppedBy.Format(time.RFC3339Nano), returned.Format(time.RFC3339Nano))
	}
	if !stoppedBy.Before(deadline) {
		t.Errorf("the line bounds the stop above by %s, at or past the loss deadline of %s",
			stoppedBy.Format(time.RFC3339Nano), deadline.Format(time.RFC3339Nano))
	}

	if armed := renewals.Armed(); len(armed) != 0 {
		t.Fatalf("the lost hold left timers armed at %v, want no renewal tick or loss timer", armed)
	}
}

type steppingClock struct{ *clocktest.Fake }

func (c steppingClock) Now() time.Time {
	c.Advance(time.Nanosecond)
	return c.Fake.Now()
}

type heldRelease struct {
	started   chan struct{}
	goAhead   chan struct{}
	onceStart sync.Once
	onceGo    sync.Once
}

func newHeldRelease() *heldRelease {
	return &heldRelease{started: make(chan struct{}), goAhead: make(chan struct{})}
}

func (h *heldRelease) let() { h.onceGo.Do(func() { close(h.goAhead) }) }

func (h *heldRelease) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "delete from duty_holds") {
		h.onceStart.Do(func() { close(h.started) })
		<-h.goAhead
	}
	return ctx
}

func (h *heldRelease) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func timeIn(t *testing.T, recorder *logtest.Recorder, message, key string) (time.Time, bool) {
	t.Helper()
	for _, record := range recorder.Records() {
		if !strings.Contains(record.Message, message) {
			continue
		}
		value, found := "", false
		record.Attrs(func(attribute slog.Attr) bool {
			if attribute.Key != key {
				return true
			}
			value, found = attribute.Value.String(), true
			return false
		})
		if !found {
			t.Fatalf("the record %q carries no %s attribute", record.Message, key)
		}
		moment, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			t.Fatalf("read the %s attribute %q of the record %q: %v", key, value, record.Message, err)
		}
		return moment, true
	}
	return time.Time{}, false
}

func loggedMessages(recorder *logtest.Recorder) []string {
	records := recorder.Records()
	messages := make([]string, 0, len(records))
	for _, record := range records {
		messages = append(messages, record.Message)
	}
	return messages
}

// A holder whose row is taken from under it loses the hold at once: the deadline is pulled back
// to that moment, and the line that ends the turn says so. The line is written before the
// release, which is a database round trip the job this came from took a second over, so it is
// already in the log while the release's own statement is still running, and its stopped
// attribute names the moment the process stopped publishing rather than the moment it was
// written.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestTheLostLineIsWrittenBeforeTheReleaseAndDatesTheStop(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)

	ctx := context.Background()
	database := storetest.Open(t)
	held := newHeldRelease()
	defer held.let()
	outbox := New(Deps{Store: tracedStore(t, database, held), Publisher: &recordingPublisher{}})
	fake := clocktest.New(time.Time{})
	outbox.holdClock = fake
	firstTick := fake.Now().Add(publisherHoldOptions.Renew)
	hold, _ := outbox.tryHold(ctx)
	if hold == nil {
		t.Fatal("the outbox did not take the publisher hold")
	}
	ended := make(chan holdEnd, 1)
	go func() { ended <- outbox.publish(ctx, hold) }()

	if _, err := database.Pool.Exec(ctx, `delete from duty_holds where name = $1`, publisherHold); err != nil {
		t.Fatalf("take the hold's row away: %v", err)
	}
	fake.AwaitArmedAt(t, "the first renewal after taking the publisher hold", firstTick)
	crossDeadline(fake, firstTick, func() { requireHoldLive(t, hold, "before its first renewal") })
	testwait.Receive(t, "the hold lost at its first renewal after its row went", hold.Lost())

	testwait.Receive(t, "the holder running the release", held.started)
	if _, ok := timeIn(t, recorder, "lost the publisher hold", "stopped"); !ok {
		t.Fatalf("the holder's release is running and it has not logged that it lost the hold yet; it logged %q", loggedMessages(recorder))
	}
	held.let()
	if end := testwait.Receive(t, "publish to end once the release was let go", ended); end != holdLost {
		t.Fatalf("publish ended %s, want %s", end, holdLost)
	}

	stopped, ok := timeIn(t, recorder, "lost the publisher hold", "stopped")
	if !ok {
		t.Fatalf("no record of the log says %q; it says %q", "lost the publisher hold", loggedMessages(recorder))
	}
	deadline := hold.Deadline()
	stoppedBy, _ := timeIn(t, recorder, "lost the publisher hold", "stopped_by")
	if !deadline.Equal(firstTick) || !stopped.Equal(deadline) || !stoppedBy.Equal(deadline) {
		t.Errorf("the lost hold's deadline is %s and the line dates the stop at %s through %s, want all at the first renewal %s",
			deadline, stopped, stoppedBy, firstTick)
	}
}

func seedFallbackBacklog(t *testing.T, database *store.Store, broker *events.Broker, count int) string {
	t.Helper()
	const body = "a comment the outbox held copies of"
	ctx := context.Background()
	seedIssue(t, database, "T-1", nil)
	alice := model.Actor{Kind: "user", ID: "alice"}
	commentID := seedComment(t, database, "T-1", alice, body, nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: commentID, IssueKey: new("T-1"), Body: body}},
	})
	if _, err := database.Pool.Exec(ctx, `update events set published_at = now() where id = $1`, event.ID); err != nil {
		t.Fatalf("publish the comment's event: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into comment_fallback_copies (comment_id, destination, event_id, session_id)
		select $1, 'notifications.agent.s' || i, $2, 's' || i from generate_series(1, $3::int) i
	`, commentID, event.ID, count); err != nil {
		t.Fatalf("hold %d fallback copies: %v", count, err)
	}
	return commentID
}

func publishedCopies(t *testing.T, database *store.Store, commentID string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from comment_fallback_copies
		where comment_id = $1 and settled_at is not null and published
	`, commentID).Scan(&count); err != nil {
		t.Fatalf("count the published copies: %v", err)
	}
	return count
}

// A pass whose claim filled its batch leaves the holder due again. A row held back by a batch has
// no next_attempt_at, so no retry timer is armed to it (Outbox.nextRetry): were the pass to report
// nothing, the rows past the first batchSize its claim took would wait for an unrelated event's
// insert to wake the holder. The holder scans and passes again instead, as it does after a full
// batch, until nothing is left.
func TestAFallbackPassThatFilledItsClaimLeavesTheHolderDueAgain(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(poolguard.WithTransactionTracking(context.Background()))
	defer cancel()
	database := storetest.Open(t)
	deps := Deps{Store: database, Publisher: &recordingPublisher{}, Broker: events.NewBroker()}
	const copies = batchSize + 1
	commentID := seedFallbackBacklog(t, database, deps.Broker, copies)

	outbox := New(deps)
	hold, _ := outbox.tryHold(ctx)
	if hold == nil {
		t.Fatal("the outbox did not take the free publisher hold")
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	served := make(chan holdEnd, 1)
	go func() { served <- outbox.serve(ctx, hold) }()

	waitFor(t, fmt.Sprintf("all %d held copies published", copies), func() bool {
		return publishedCopies(t, database, commentID) == copies
	})
	cancel()
	if end := testwait.Receive(t, "serve returning once its context ended", served); end != stopping {
		t.Fatalf("serve ended %q, want it to stop with its context", end)
	}
}

// A pass whose claim failed backs the holder off rather than leaving it to pass again at once:
// the claim read no row, so no row's next_attempt_at holds the wait, and a claim that keeps
// failing would re-pass on every wake. The holder waits retry.BaseDelay, as it does after a scan
// whose statement failed.
func TestAFallbackPassWhoseClaimFailedBacksTheHolderOff(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	deps := Deps{Store: database, Publisher: &recordingPublisher{}, Broker: events.NewBroker()}
	outbox := New(deps)
	held, release := poolguard.HoldsConnection(poolguard.WithTransactionTracking(context.Background()))
	defer release()

	full, failed, _ := outbox.publishFallbackCopies(held, unfenced{})

	if full || !failed {
		t.Fatalf("a pass whose claim failed reports full=%v failed=%v, want a failure and no full claim", full, failed)
	}
	if wait, ok := outbox.nextRetry(context.Background(), failed); !ok || wait != retry.BaseDelay {
		t.Fatalf("the holder's next pass is armed to %s (armed=%v), want retry.BaseDelay = %s", wait, ok, retry.BaseDelay)
	}
}

func failEveryFallbackClaim(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		create function fail_the_fallback_claim() returns trigger language plpgsql as $$
		begin
			raise exception 'this test fails every claim of a fallback copy';
		end
		$$
	`); err != nil {
		t.Fatalf("write the function behind the failing claim: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		create trigger fail_the_fallback_claim before update on comment_fallback_copies
		for each row execute function fail_the_fallback_claim()
	`); err != nil {
		t.Fatalf("make every fallback claim fail: %v", err)
	}
}

func failedClaims(logged *lockedBuffer) int {
	var count int
	for line := range strings.SplitSeq(logged.String(), "\n") {
		if strings.Contains(line, "dispatch outbox: claim fallback copies") {
			count++
		}
	}
	return count
}

// The holder passes again retry.BaseDelay after a pass whose claim failed, rather than waiting
// for a wake that never comes. A row the claim never reached keeps the next_attempt_at it had -
// none at all, for a row a batch has just held back - so no retry timer is armed to it
// (Outbox.nextRetry), and nothing in this test inserts an event or changes a connection: a serve
// that read the failed claim as an idle pass would leave the held copy unpublished until some
// unrelated event woke it. The pass writes one Error line for every claim that fails, so a
// second such line is the second pass and one line alone is a holder that armed nothing.
//
// The claim fails on a trigger of this test's own database rather than on a table nothing can
// read at all, because nextRetry reads comment_fallback_copies too: a read of it that fails arms
// the timer by itself, its error path answering retry.BaseDelay, whatever serve made of the
// pass's failure.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAFallbackPassWhoseClaimFailedHasTheHolderPassAgain(t *testing.T) {
	var logged lockedBuffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	ctx, cancel := context.WithCancel(poolguard.WithTransactionTracking(context.Background()))
	defer cancel()
	database := storetest.Open(t)
	deps := Deps{Store: database, Publisher: &recordingPublisher{}, Broker: events.NewBroker()}
	seedFallbackBacklog(t, database, deps.Broker, 1)
	failEveryFallbackClaim(t, database)

	outbox := New(deps)
	hold, _ := outbox.tryHold(ctx)
	if hold == nil {
		t.Fatal("the outbox did not take the free publisher hold")
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	served := make(chan holdEnd, 1)
	fake := clocktest.New(time.Time{})
	outbox.clock = fake
	go func() { served <- outbox.serve(ctx, hold) }()

	deadline := fake.Now().Add(retry.BaseDelay)
	fake.AwaitArmedAt(t, "the back-off after the failed fallback claim", deadline)
	crossDeadline(fake, deadline, func() {
		if claims := failedClaims(&logged); claims != 1 {
			t.Fatalf("%d failed claims one tick before retry.BaseDelay, want only the first pass", claims)
		}
	})
	waitFor(t, "a second pass of the claim that keeps failing", func() bool {
		return failedClaims(&logged) >= 2
	})
	cancel()
	if end := testwait.Receive(t, "serve returning once its context ended", served); end != stopping {
		t.Fatalf("serve ended %q, want it to stop with its context", end)
	}
}
