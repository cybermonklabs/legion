package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// stagedAhead leaves a row live for the whole test, until the test makes it due.
const stagedAhead = 24 * time.Hour

// stagePublisherHold keeps the database row live while the holder's clock stands still.
func stagePublisherHold(t *testing.T, database *store.Store, holder uuid.UUID) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `
		update duty_holds set expires_at = now() + $3::interval where name = $1 and holder = $2
	`, publisherHold, holder, stagedAhead)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("stage %s's publisher hold: updated %d rows, error %v", holder, tag.RowsAffected(), err)
	}
}

// standbyWaits counts waits reached after the LISTEN catch-up wake has drained. Read it
// before moving a lapse timer: an earlier wait can be canceled and its timer re-armed
// relative to the new fake time instead of firing at the deadline the test read.
func standbyWaits(t *testing.T, o *Outbox) func() int64 {
	t.Helper()
	var mu sync.Mutex
	var listening bool
	var waits atomic.Int64
	setAfterListening(t, o, func() {
		mu.Lock()
		defer mu.Unlock()
		if !listening {
			listening = true
			// OnConnected may have sent its wake and the standby consumed it before
			// this callback. Ensure it enters another wait after listening is recorded.
			o.signalStandby()
		}
	})
	setBeforeStandbyWait(t, o, func() {
		mu.Lock()
		defer mu.Unlock()
		if listening && len(o.standbyWake) == 0 {
			waits.Add(1)
		}
	})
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

// advanceRenewal moves one tick, on the database first, and waits for confirmation
// before the caller can move the fake again.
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

// recordAttemptMoment records the same database transaction moment that the back-off uses.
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
		create trigger test_outbox_attempt after update on event_delivery_state for each row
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
			from event_delivery e join test_outbox_attempts a using (id) where e.id = $1
		`, id).Scan(&attempt, &attemptedAt, &due); err != nil {
			t.Fatalf("read event %d's failed attempt and back-off: %v", id, err)
		}
		if want := attemptedAt.Add(retry.Delay(attempt)); attempt != 1 || !due.Equal(want) {
			t.Fatalf("event %d has attempt %d due at %s, want attempt 1 due at %s (attempt's database moment + retry delay)",
				id, attempt, due, want)
		}
	}
}

// startRetryTest holds the retry until the caller has repaired the failed destination: the retry
// timer, which the outbox arms on timers, and the event's back-off, which falls due on the
// database's clock (next_attempt_at against now()). That clock is frozen (frozenDatabaseClock), so
// the event falls due only when plantRetry makes it due. On the moving clock a back-off of a second
// (retry.Delay(1)) passed before the caller read it on a loaded runner, and a batch any wake of the
// outbox started then attempted the event against the repaired destination and published it: in
// #9943's merge group (run 49992374042) TestRunRetriesEventWhenRequiredAuthorRouteFails then read
// the published event's next_attempt_at as NULL.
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

// plantRetry makes the failed event and any rows it blocked due on the database, then fires the
// retry timer that the resting holder already armed. Updating an event does not wake the holder.
func plantRetry(t *testing.T, database *store.Store, timers *clocktest.Fake, ids ...int64) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `update event_delivery_state set next_attempt_at = now() where id = any($1)`, ids); err != nil {
		t.Fatalf("make events %v due: %v", ids, err)
	}
	waitFor(t, fmt.Sprintf("the holder's armed retry timer for events %v", ids), func() bool {
		return fireNext(timers)
	})
}

// fireNext moves to precisely the earliest pending deadline, if there is one.
func fireNext(timers *clocktest.Fake) bool {
	_, moved := timers.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) == 0 {
			return now, false
		}
		return armed[0], true
	})
	return moved
}

// process is one envoy-dispatch process's outbox under test: its own pool, its own events broker
// and its own NATS client, which counts every envelope it sends.
type process struct {
	name    string
	outbox  *Outbox
	store   *store.Store
	broker  *events.Broker
	sending *sendCounter
	stop    func()
}

// sendCounter counts the envelopes every process of a test sends, by event and subject.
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

// of is how many envelopes of event were sent, and the most sent to any one subject.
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

// countingClient is a bus client whose windows count every envelope they send.
type countingClient struct {
	*envoybustest.Client
	counter *sendCounter
}

func (c countingClient) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return countingSender{Sender: c.Client.WindowUntil(deadline), counter: c.counter}
}

type countingSender struct {
	envoybustest.Sender
	counter *sendCounter
}

func (s countingSender) PublishAsync(item contracts.Envelope) <-chan error {
	s.counter.add(item)
	return s.Sender.PublishAsync(item)
}

func (s countingSender) Request(subject string, item contracts.Envelope, opts envoybustest.RequestOptions) <-chan error {
	s.counter.add(item)
	return s.Sender.Request(subject, item, opts)
}

// A batch's outcome says how many of its envelopes went to NATS: a batch the stream refuses sends
// none, and the outbox then sends them one at a time. An outcome answered as the call returns is
// counted and passed on as such, since the outbox reads that stop at once; a later one is counted
// before the outbox reads the batch's outcome, while each of its answers passes on as it comes.
func (s countingSender) PublishBatchAsync(ctx context.Context, items []envoybustest.BatchItem) envoybustest.BatchSends {
	sends := s.Sender.PublishBatchAsync(ctx, items)
	count := func(answered envoybustest.BatchOutcome) {
		for _, item := range storedEnvelopes(items[:min(answered.Sent, len(items))]) {
			s.counter.add(item)
		}
	}
	select {
	case answered := <-sends.Outcome:
		count(answered)
		counted := make(chan envoybustest.BatchOutcome, 1)
		counted <- answered
		return envoybustest.BatchSends{Answers: sends.Answers, Outcome: counted}
	default:
		return relayBatch(sends, count)
	}
}

// startProcess runs an outbox on database's own outbox pool, publishing through a client of its own
// connected to url, until the test ends or stop is called.
func startProcess(t *testing.T, name string, database *store.Store, url string, counter *sendCounter) *process {
	t.Helper()
	return startProcessWith(t, name, database, url, counter, nil, nil)
}

// startProcessWith connects to an already provisioned bus with options, lets with amend the
// process's Deps, and calls set on the constructed outbox before starting Run. Either callback
// can be nil.
func startProcessWith(t *testing.T, name string, database *store.Store, url string, counter *sendCounter, with func(*envoybustest.Client, *Deps), set func(*Outbox), options ...envoybustest.ConnectOption) *process {
	t.Helper()
	client, err := envoybustest.Connect([]string{url}, append([]envoybustest.ConnectOption{envoybustest.WithLogger(envoybustest.Logger(t))}, options...)...)
	if err != nil {
		t.Fatalf("connect %s's NATS client: %v", name, err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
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
		Events:    hubtest.Wakes(t, database, events.EventsChannel)[0],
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
	// The stop runs once, through sync.Once.Do and not sync.OnceFunc: a give-up inside the stop
	// ends its goroutine (runtime.Goexit, from testwait's t.Fatalf), which sync.OnceFunc turns into
	// a panic with a nil argument that ends the whole test binary. Once.Do marks the stop done as
	// the goroutine exits, so the cleanup's second call returns at once and the row fails once,
	// by name.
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

// publishing is the processes that publish now.
func publishing(processes ...*process) []string {
	var names []string
	for _, p := range processes {
		if p.outbox.Publishing() {
			names = append(names, p.name)
		}
	}
	return names
}

// writeMessage commits one message event on issue T-1 through p's store and broker, as a request to
// p would, and returns it.
func writeMessage(t *testing.T, p *process, body string) model.Event {
	t.Helper()
	return appendEvent(t, p.store, p.broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: body}},
	})
}

// waitForPublished waits until event is marked published and was sent to every subject once.
func waitForPublished(t *testing.T, database *store.Store, counter *sendCounter, event model.Event) {
	t.Helper()
	waitFor(t, fmt.Sprintf("event %d published", event.ID), func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	if total, most := counter.of(event.ID); total == 0 || most != 1 {
		t.Fatalf("event %d: %d envelopes sent, at most %d to one subject, want each of its subjects sent once", event.ID, total, most)
	}
}

// restReading installs the hooks that let a test read when outbox rests, and returns atRest, which
// waits for the holder to be waiting with nothing pending and nothing scanned since, a wait it
// entered with the LISTEN connection already up: every catch-up scan - the hold's take and that
// connection's - has run, and only a new event or a timer can wake the outbox again. Call it before
// Run starts, so nothing races the hooks. A wait is a rest only while the outbox's NATS connection
// is up (beforeServeWait), so a test whose publisher reads disconnected cannot use it.
//
// restingAt is the claims the outbox had made when the holder last entered its wait with nothing
// pending and the LISTEN connection already up, and -1 until it enters one. A wait entered with a
// wake pending records nothing, because the scan that wake causes is still to come; a wait entered
// before that connection is up records nothing either, because the connection's own catch-up scan
// is still to come. The holder stores this before it waits and scans only after, so while
// restingAt equals the claims made the holder is waiting and nothing has scanned since - a state
// that holds for as long as the outbox has nothing to do, rather than an edge a reader can arrive
// too late to see.
//
// Both hooks take restMu, and the wait's own queue is read under it rather than handed in, because
// the two facts have to be read together: the holder could otherwise record a rest in the gap
// between the flag going up and the wake that follows it, and the scan that wake causes would then
// land after the reading. Under one lock a wait that runs before the connection is reported is
// refused by the flag, and one that runs while that wake is still queued is refused by the queue.
// A wait after the wake's own scan finds the queue empty and records a rest.
func restReading(t testing.TB, outbox *Outbox) func(what string) {
	var restMu sync.Mutex
	listening := false
	var restingAt atomic.Int64
	restingAt.Store(-1)
	setAfterListening(t, outbox, func() {
		restMu.Lock()
		defer restMu.Unlock()
		listening = true
		// One wake more, so the holder is certain to enter a wait after the flag is set.
		// OnConnected signals before it reports, so the holder may have taken that connection's
		// own wake, scanned and parked again while the flag was still false.
		outbox.signal()
	})
	setBeforeServeWait(t, outbox, func() {
		restMu.Lock()
		defer restMu.Unlock()
		if listening && len(outbox.wake) == 0 {
			restingAt.Store(outbox.claims.Load())
		}
	})
	return func(what string) {
		t.Helper()
		// restingAt is read first, so the claims it is compared with are never older than it: an
		// equal pair is a wait no scan has followed, never a scan this read straddled.
		waitFor(t, what, func() bool { return restingAt.Load() == outbox.claims.Load() })
	}
}

func requireNoScanWhileIdle(t *testing.T, database *store.Store) {
	t.Helper()
	testwait.Bubble(t, func(t testing.TB) {
		outbox := New(Deps{
			Store: storetest.SecondProcess(t, database), Publisher: &replacedConnection{replaced: make(chan struct{})}, Broker: events.NewBroker(), Listen: dialSilentListen,
		})
		atRest := restReading(t, outbox)
		t.Cleanup(runOn(t, outbox))
		waitFor(t, "the outbox taking the publisher hold", outbox.Publishing)
		atRest("the outbox resting after the hold's first scan and the LISTEN connection's catch-up")
		idleFrom := outbox.claims.Load()
		testwait.Idle(t, 2*time.Minute, "every periodic timer of the outbox, its hold, its pool and its LISTEN connection; the connection of its client never changes")
		if claims := outbox.claims.Load() - idleFrom; claims != 0 {
			t.Fatalf("an idle outbox ran %d claims in two minutes, want 0", claims)
		}
		outbox.signal()
		waitFor(t, "a wake to claim", func() bool { return outbox.claims.Load() != idleFrom })
	})
}

func dialSilentListen(ctx context.Context) (*pgx.Conn, error) {
	config, err := pgx.ParseConfig("host=127.0.0.1 user=outbox database=dispatch sslmode=disable")
	if err != nil {
		return nil, err
	}
	config.DialFunc = func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		go serveSilentListen(server)
		return client, nil
	}
	return pgx.ConnectConfig(ctx, config)
}

func serveSilentListen(conn net.Conn) {
	defer conn.Close()
	backend := pgproto3.NewBackend(conn, conn)
	if _, err := backend.ReceiveStartupMessage(); err != nil {
		return
	}
	backend.Send(&pgproto3.AuthenticationOk{})
	for {
		backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		if err := backend.Flush(); err != nil {
			return
		}
		message, err := backend.Receive()
		if err != nil {
			return
		}
		query, ok := message.(*pgproto3.Query)
		if !ok {
			return
		}
		listens := strings.Count(query.String, "listen ")
		for range listens {
			backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("LISTEN")})
		}
		if listens == 0 {
			backend.Send(&pgproto3.EmptyQueryResponse{})
		}
	}
}

// An idle outbox scans nothing: no claim runs while no event is written and no retry falls due.
// An event another process commits - which reaches this one only through its read of the log
// (Deps.Events), not its broker - is claimed on that one wake, and a back-off is claimed when it
// falls due, by the one timer armed to it, with nothing else waking the outbox in between. Every
// step is read from what the outbox and the database recorded - the waits armed, the claims made,
// the moment the database marked the event published - and never from how long a step took.
func TestTheOutboxDoesNotScanWhileIdle(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	other := storetest.SecondProcess(t, database)
	seedIssue(t, database, "T-1", nil)
	requireNoScanWhileIdle(t, database)
	holdClock := clocktest.New(time.Time{})
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := envoybustest.Connect([]string{url}, envoybustest.WithWindowClock(holdClock), envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect the outbox's NATS client: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	log := make(chan struct{}, 1)
	outbox := New(Deps{Store: database, Publisher: client, Broker: events.NewBroker(), Listen: database.Pool.Listener, Events: log})
	timers := clocktest.New(time.Time{})
	outbox.holdClock, outbox.clock = holdClock, timers
	type armedWait struct {
		wait   time.Duration
		claims int64
	}
	var armedMu sync.Mutex
	var armed []armedWait
	setAfterRetryArmed(t, outbox, func(wait time.Duration) {
		armedMu.Lock()
		defer armedMu.Unlock()
		armed = append(armed, armedWait{wait: wait, claims: outbox.claims.Load()})
	})
	// armedWaits copies what has been armed so far, so nothing reads the slice unlocked.
	armedWaits := func() []armedWait {
		armedMu.Lock()
		defer armedMu.Unlock()
		return slices.Clone(armed)
	}
	atRest := restReading(t, outbox)
	t.Cleanup(runOn(t, outbox))

	waitFor(t, "the outbox taking the publisher hold", outbox.Publishing)
	stagePublisherHold(t, database, outbox.instance)
	// The first scan and the LISTEN connection's catch-up run as the hold is taken; the row reads
	// that they are over rather than allowing them a span of time.
	atRest("the outbox resting after the hold's first scan and the LISTEN connection's catch-up")
	idleFrom := outbox.claims.Load()
	if armed := timers.Armed(); len(armed) != 0 {
		t.Fatalf("the idle outbox armed timers for %v, want none", armed)
	}

	// Committed on another process's pool, and published to no broker this outbox hears.
	fresh := appendEvent(t, other, events.NewBroker(), model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "fresh", IssueKey: new("T-1"), Body: "fresh"}},
	})
	log <- struct{}{}
	waitFor(t, "the event another process committed claimed", func() bool {
		return outbox.claims.Load() != idleFrom
	})
	// The claim above is this event's own scan, so a wait that never ends here is a publication
	// that never happens at all.
	waitFor(t, "the other process's event published", func() bool { return publishedAt(t, database, fresh.ID) != nil })
	// The sequence below starts from an outbox at rest: the wait above returns as soon as the
	// other process's event is marked published, while the batch that published it has still to
	// start the batch that follows it and the scan has still to arm whatever comes of that.
	atRest("the outbox resting after the other process's event")

	// The other process's commit wakes the holder, which arms its retry to the back-off's due time.
	armedBefore := len(armedWaits())
	// The waits this back-off's own scan armed, read afresh each time: the slice only grows.
	waitsSince := func() []armedWait { return armedWaits()[armedBefore:] }
	backedOff, _ := appendBackedOffEvent(t, other, stagedAhead)
	log <- struct{}{}
	waitFor(t, "the retry timer armed for the inserted back-off", func() bool { return len(waitsSince()) > 0 })
	atRest("the holder resting with the back-off's timer armed")
	since := waitsSince()
	if len(since) != 1 || since[0].wait <= 0 || since[0].wait > stagedAhead {
		t.Fatalf("the outbox armed %v for the inserted back-off, want one positive wait no longer than %s", since, stagedAhead)
	}
	var left int64
	if err := database.Pool.QueryRow(t.Context(), `
		select (extract(epoch from next_attempt_at - now()) * 1000000)::bigint from event_delivery where id = $1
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
		if err := database.Pool.QueryRow(t.Context(), `select next_attempt_at from event_delivery where id = $1`, backedOff.ID).Scan(&due); err != nil {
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
	// Exact where a margin was a guess: the publication time and the moment the back-off fell due
	// are both the database's own values, so no clock is compared with another and no load can
	// move either. A publication before that moment would be the outbox publishing a back-off that
	// was not yet due.
	if published.Before(due) {
		t.Fatalf("the back-off was published at %s, %s before the %s the database made it due, want no sooner than due",
			published, due.Sub(*published).Round(time.Millisecond), due)
	}
}

// appendBackedOffEvent commits an event on database whose next attempt is due after wait on the
// database's clock, as a back-off leaves it. It returns the event and the next_attempt_at the
// database computed: the moment it falls due, which only the database's own clock can be read
// against.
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
		Payload: model.MessageEventPayload{Message: model.Message{ID: "backed-off", IssueKey: new("T-1"), Body: "backed off"}},
	})
	if err != nil {
		t.Fatalf("append event: %v", err)
	}
	var due time.Time
	if err := tx.QueryRow(ctx, `update event_delivery_state set next_attempt_at = now() + make_interval(secs => $2), attempt_count = 1 where id = $1 returning next_attempt_at`,
		event.ID, wait.Seconds()).Scan(&due); err != nil {
		t.Fatalf("back the event off: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit event: %v", err)
	}
	return event, due
}

// backOffState reads whether the event has been published and whether its back-off is still
// ahead, both on the database's own clock and in one statement: next_attempt_at is a value the
// database computed, so only the database can say whether it has passed. A published event has no
// next_attempt_at left (the publisher clears it), and nothing ahead of the clock either.
func backOffState(t *testing.T, database *store.Store, eventID int64) (published *time.Time, beforeDue bool) {
	t.Helper()
	var ahead *bool
	if err := database.Pool.QueryRow(context.Background(),
		`select published_at, now() < next_attempt_at from event_delivery where id = $1`, eventID).Scan(&published, &ahead); err != nil {
		t.Fatalf("read the event's back-off state: %v", err)
	}
	return published, ahead != nil && *ahead
}

// Two processes' outboxes on one database: exactly one publishes at every moment, and every event
// either process writes is sent once, by whichever holds the publisher hold.
func TestOnlyOneOutboxPublishesAtATime(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	epoch := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	fake := clocktest.New(epoch)
	database, move := databaseMoment(t, storetest.Open(t), fake)
	seedIssue(t, database, "T-1", nil)
	counter := &sendCounter{}
	start := func(name string, database *store.Store, tracer *storetest.StatementArgsRecorder) (*process, func() int64) {
		var rests func() int64
		p := startProcessWith(t, name, database, url, counter, func(_ *envoybustest.Client, deps *Deps) {
			deps.Store = tracedStore(t, deps.Store, tracer)
		}, func(o *Outbox) {
			o.holdClock, o.clock = fake, fake
			rests = standbyWaits(t, o)
		}, envoybustest.WithWindowClock(fake))
		return p, rests
	}
	firstSQL, secondSQL := &storetest.StatementArgsRecorder{}, &storetest.StatementArgsRecorder{}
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
	takes := func() int { return len(secondSQL.Matching("insert into duty_holds")) }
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
	if got := len(firstSQL.Matching("update duty_holds set expires_at")); got != 10 {
		t.Fatalf("the holder sent %d renewals, want 10", got)
	}
}

// A process that stops gracefully releases the publisher hold, and the other takes it over at once
// rather than when the hold would have lapsed.
//
//nolint:paralleltest // neither process's timer clock moves; only a wake can let the standby try before its lapse timer.
func TestAStoppedOutboxHandsThePublisherToTheOtherAtOnce(t *testing.T) {
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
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
		waits = standbyWaits(t, o)
	})
	waitFor(t, "the standby resting after the LISTEN catch-up", func() bool { return waits() > 0 })
	// The lapse timer is pending before release; the release wake stops it, not a clock move.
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

// holdEndOf is why p's turn as the publisher hold's holder ended, as the line that ends the turn
// says it (Outbox.publish): the reason of the first "released the publisher hold" line, or lost
// for a "lost the publisher hold" line, that names p's instance, read from recorder, the default
// logger the row installed before it started p; false while no such line was written.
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

// requireReleasedForNATSLost waits for the line that ends lost's turn as the holder and requires it
// to name NATS lost (natsLost) as the reason.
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

// requireTakenOverAfterCut is what a row checks once the holder it cut from NATS let the publisher
// hold go, within the row's own bound: cut gave the hold up for NATS lost, event - written through
// working after the cut - is published with each of its subjects sent once, and working alone
// publishes. recorder is the default logger the row installed before it started either process.
func requireTakenOverAfterCut(t *testing.T, recorder *logtest.Recorder, cut, working *process, event model.Event) {
	t.Helper()
	requireReleasedForNATSLost(t, recorder, cut)
	waitForPublished(t, working.store, working.sending, event)
	if !working.outbox.Publishing() || cut.outbox.Publishing() {
		t.Fatalf("publishing %v after the cut, want only the process whose NATS works", publishing(cut, working))
	}
}

// probeClock distinguishes an unpinned window's flush from its preceding connection wait.
// Both arm probeTimeout; advancing on the first alone can strand the flush on a later deadline.
// Its waits run on fake. Its Now is the hold clock of the outbox setOutboxWithHoldClock gave it,
// the clock that outbox's hold deadline is on, and fake's moment before that.
type probeClock struct {
	clock.Clock
	fake *clocktest.Fake
	// holder is set once, before its outbox runs, and read by the client's window goroutines.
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

// awaitConfirmedReadFlush waits for the read to enter the bus's confirmed flush, which
// derives its timeout from the read's context instead of starting at context.Background.
func (c *probeClock) awaitConfirmedReadFlush(t *testing.T) {
	t.Helper()
	at := c.fake.Now()
	waitFor(t, "the held read entering its confirmed flush", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.confirmedAt.Equal(at)
	})
}

func (c *probeClock) waitsSince(at time.Time) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.startedAt.Equal(at) {
		return 0
	}
	return c.waits
}

func (c *probeClock) flushingSince(at time.Time) bool { return c.waitsSince(at) >= 2 }

func (c *probeClock) setOutbox(t *testing.T, o *Outbox) {
	t.Helper()
	o.clock = c.fake
	setBeforeStandbyWait(t, o, func() {
		// Keep the retry armed even if a queued release notification would cancel it.
		if retry := c.retry.Load(); retry != nil && c.fake.Now().Equal(retry.at) {
			<-retry.checked
		}
	})
}

// setOutboxWithHoldClock keeps probe waits on the fake but compares window deadlines on the
// outbox's hold clock. startProcessWith calls it before starting the outbox.
func (c *probeClock) setOutboxWithHoldClock(t *testing.T) func(o *Outbox) {
	return func(o *Outbox) {
		t.Helper()
		c.holder.Store(o)
		c.setOutbox(t, o)
	}
}

// requireNoTakeBackWhileSilent follows the standby's failed probe after working stops. Until
// then the working process's live database row could prevent a take even without a probe.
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
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	proxy := testnats.StartProxy(t, url)
	timers, holdClock := clocktest.New(time.Time{}), clocktest.New(time.Time{})
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	counter := &sendCounter{}
	cut := startProcessWith(t, "cut", database, proxy.URL(), counter, nil, func(o *Outbox) {
		o.clock, o.holdClock = timers, holdClock
	}, envoybustest.WithWindowClock(holdClock))
	waitFor(t, "the first process taking the publisher hold", cut.outbox.Publishing)
	stagePublisherHold(t, database, cut.outbox.instance)
	var waits func() int64
	working := startProcessWith(t, "working", storetest.SecondProcess(t, database), url, counter, nil, func(o *Outbox) {
		o.clock = clocktest.New(time.Time{})
		waits = standbyWaits(t, o)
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
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	proxy := testnats.StartProxy(t, url)
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	counter := &sendCounter{}
	fake := clocktest.New(time.Time{})
	ack := clocktest.New(time.Time{})
	probes := &probeClock{Clock: fake, fake: fake}
	silent := startProcessWith(t, "silent", database, proxy.URL(), counter, nil, probes.setOutboxWithHoldClock(t),
		envoybustest.WithWindowClock(probes), envoybustest.WithPublishAcknowledgementClock(ack))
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
	scanProbes := fake.Now().Add(probeTimeout)
	fake.AwaitArmedAt(t, "the scan's probe beside its batch", scanProbes)
	fake.Advance(probeTimeout / 2)
	crossDeadline(ack, ackEnd, func() { requireStillHeld("the acknowledgement wait") })
	probeEnd := fake.Now().Add(probeTimeout)
	fake.AwaitArmedAt(t, "the silent holder's probe after the batch sends go unanswered", probeEnd)
	fake.Set(scanProbes)
	waitFor(t, "the scan's probe waiting for its flush", func() bool { return probes.flushingSince(scanProbes) })
	crossDeadline(fake, probeEnd, func() { requireStillHeld("the probe") })
	waitFor(t, "the working process publishing the event", func() bool {
		return working.outbox.Publishing() && publishedAt(t, database, event.ID) != nil
	})
	requireNoTakeBackWhileSilent(t, recorder, silent, working, probes)
}

type heldHolderReads struct {
	reached chan struct{}
	ended   chan error
}

func (h heldHolderReads) Holder(ctx context.Context, _ string) (envoy.RoleHolder, error) {
	h.reached <- struct{}{}
	<-ctx.Done()
	h.ended <- ctx.Err()
	return envoy.RoleHolder{}, ctx.Err()
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAnOutboxWhoseNATSGoesSilentWhileABatchAsksForAHolderReleasesThePublisher(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	proxy := testnats.StartProxy(t, url)
	database := storetest.Open(t)
	fake := clocktest.New(time.Time{})
	probes := &probeClock{Clock: fake, fake: fake}
	holders := heldHolderReads{reached: make(chan struct{}, 1), ended: make(chan error, 1)}
	silent := startProcessWith(t, "silent", database, proxy.URL(), &sendCounter{}, func(_ *envoybustest.Client, deps *Deps) {
		deps.RoleHolders, deps.Sessions = holders, envoytest.New(t).Directory(fake, nil)
	}, probes.setOutboxWithHoldClock(t), envoybustest.WithWindowClock(probes))
	waitFor(t, "the process taking the publisher hold", silent.outbox.Publishing)

	routedEvent(t, database, silent.broker, "T-1", "planner", model.Actor{Kind: "user", ID: "alice"})
	testwait.Receive(t, "the batch asking who holds the role", holders.reached)
	proxy.Freeze()
	t.Cleanup(proxy.Restore)
	due := fake.Now().Add(probeTimeout)
	fake.AwaitArmedAt(t, "the scan's probe beside its batch", due)
	crossDeadline(fake, due, func() {
		if silent.outbox.hold.Load() == nil {
			t.Fatal("the process released the publisher hold before the scan's probe was due")
		}
	})
	waitFor(t, "the scan's probe waiting for its flush", func() bool { return probes.flushingSince(due) })
	fake.AwaitArmedAt(t, "the end of the scan's probe", due.Add(probeTimeout))
	fake.Set(due.Add(probeTimeout))
	if err := testwait.Receive(t, "the question for the holder ending with the scan", holders.ended); !errors.Is(err, context.Canceled) {
		t.Errorf("the question for the role's holder ended with %v, want the scan to cancel it", err)
	}
	waitFor(t, "the process releasing the publisher hold", func() bool { return silent.outbox.hold.Load() == nil })
	requireReleasedForNATSLost(t, recorder, silent)
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAnOutboxWhoseBatchGetsNoFirstAnswerGivesThePublisherToTheOther(t *testing.T) {
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	envoybustest.SetStreamAllowsBatches(t, conn, true)
	proxy := testnats.StartProxy(t, url)
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	seedSecondIssue(t, database, "T-2")
	counter := &sendCounter{}
	fake := clocktest.New(time.Time{})
	ack := clocktest.New(time.Time{})
	probes := &probeClock{Clock: fake, fake: fake}
	silent := startProcessWith(t, "silent", database, proxy.URL(), counter, nil, probes.setOutboxWithHoldClock(t),
		envoybustest.WithWindowClock(probes), envoybustest.WithPublishAcknowledgementClock(ack))
	waitFor(t, "the first process taking the publisher hold", silent.outbox.Publishing)
	working := startProcess(t, "working", storetest.SecondProcess(t, database), url, counter)

	openBatch := func(issue string) (written []model.Event, waitEnd time.Time) {
		t.Helper()
		held := proxy.Withhold(contracts.DispatchIssueSubject("TT", issue, "message.created"), "")
		t.Cleanup(held.Drop)
		written = make([]model.Event, 2)
		for i := range written {
			written[i] = model.Event{
				IssueKey: &issue, Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.MessageEventPayload{Message: model.Message{ID: fmt.Sprintf("%s-message-%d", issue, i), IssueKey: &issue, Body: "in a batch"}},
			}
		}
		written = appendEvents(t, working.store, working.broker, written...)
		testwait.Receive(t, "the first message of "+issue+"'s batch held", held.Held())
		waitEnd = ack.Now().Add(windowAckWait)
		ack.AwaitArmedAt(t, "the wait for the first answer of "+issue+"'s batch", waitEnd)
		return written, waitEnd
	}
	first, firstEnd := openBatch("T-1")
	ack.Advance(time.Second)
	second, _ := openBatch("T-2")
	proxy.Freeze()
	t.Cleanup(proxy.Restore)
	before := probes.waitsSince(fake.Now())
	ack.Set(firstEnd)
	waitFor(t, "the silent holder's probe after its first batch went unanswered", func() bool { return probes.waitsSince(fake.Now()) > before })
	probeEnd := fake.Now().Add(probeTimeout)
	fake.Set(probeEnd)
	waitFor(t, "the working process publishing the events of both batches", func() bool {
		for _, event := range append(slices.Clone(first), second...) {
			if publishedAt(t, database, event.ID) == nil {
				return false
			}
		}
		return working.outbox.Publishing()
	})
	requireReleasedForNATSLost(t, recorder, silent)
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
	waits := standbyWaits(t, outbox)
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
	// Change only the row. An UPDATE does not send the hold-release notification.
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

func TestOneCommitWakesTheOutboxOnceWhereTheProcessReadsTheLogForIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into duty_holds (name, holder, expires_at) values ($1, $2, now() + $3::interval)
	`, publisherHold, uuid.New(), stagedAhead); err != nil {
		t.Fatalf("give the publisher hold to another process, so that nothing takes the outbox's wakes: %v", err)
	}
	log, ranks := make(chan struct{}, 1), make(chan struct{}, 1)
	broker := events.NewBroker()
	outbox := New(Deps{
		Store: database, Publisher: &recordingPublisher{}, Broker: broker, Listen: database.Pool.Listener, Events: log,
		RunRankOrders: func(ctx context.Context, wake <-chan struct{}) {
			for {
				select {
				case <-ctx.Done():
					return
				case <-wake:
					ranks <- struct{}{}
				}
			}
		},
	})
	t.Cleanup(runOn(t, outbox))
	testwait.Receive(t, "the outbox's LISTEN", ranks)
	testwait.Receive(t, "the catch-up wake after it", outbox.wake)

	writeMessage(t, &process{store: database, broker: broker}, "one commit")
	for _, channel := range []string{events.EventsChannel, "dispatch_rank_orders"} {
		if _, err := database.Pool.Exec(ctx, `select pg_notify($1, '')`, channel); err != nil {
			t.Fatalf("notify %s: %v", channel, err)
		}
	}
	testwait.Receive(t, "a notification sent after the event's", ranks)
	select {
	case <-outbox.wake:
		t.Fatal("the commit's broadcast or a notification of the event log's channel woke the outbox, which the process's read of the log wakes too")
	default:
	}
	log <- struct{}{}
	testwait.Receive(t, "the outbox's one wake for the commit", outbox.wake)
}

// A standby waits for the hold to be released or to lapse, or for its NATS connection
// to change. With those wakes excluded, 100 commits must cause no take or expiry read.
func TestAStandbyDoesNotTryTheHoldForEveryEventTheHolderWrites(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	counter := &sendCounter{}
	holdClock := clocktest.New(time.Time{})
	holder := startProcessWith(t, "holder", database, url, counter, nil, func(o *Outbox) {
		o.holdClock = holdClock
	}, envoybustest.WithWindowClock(holdClock))
	waitFor(t, "the holder taking the publisher hold", holder.outbox.Publishing)
	stagePublisherHold(t, database, holder.outbox.instance)

	client, err := envoybustest.Connect([]string{url}, envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect the standby's NATS client: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	tracer := &storetest.StatementArgsRecorder{}
	log := make(chan struct{})
	standby := New(Deps{
		Store:     tracedStore(t, storetest.SecondProcess(t, database), tracer),
		Publisher: client,
		Broker:    events.NewBroker(),
		Listen:    database.Pool.Listener,
		Events:    log,
	})
	standby.clock = clocktest.New(time.Time{})
	waits := standbyWaits(t, standby)
	t.Cleanup(runOn(t, standby))
	waitFor(t, "the standby waiting with no LISTEN catch-up wake pending", func() bool { return waits() > 0 })
	takes, reads := len(tracer.Matching("insert into duty_holds")), len(tracer.Matching("from duty_holds where name"))
	var last model.Event
	for index := range 100 {
		last = writeMessage(t, holder, fmt.Sprintf("message %d", index))
		testwait.Returns(t, "the standby taking the commit's wake", func() { log <- struct{}{} })
	}
	waitForPublished(t, database, counter, last)
	if standby.Publishing() {
		t.Fatal("the standby publishes while the holder holds the publisher hold")
	}
	takes = len(tracer.Matching("insert into duty_holds")) - takes
	reads = len(tracer.Matching("from duty_holds where name")) - reads
	if takes != 0 || reads != 0 {
		t.Fatalf("the standby sent %d takes and %d lapse reads while the holder wrote 100 events, want zero of each", takes, reads)
	}
}

// fenceAfterFirstSend is a publisher hold whose deadline passes as the batch's first envelope is
// sent, as a process that froze mid-batch past its deadline finds when it resumes.
type fenceAfterFirstSend struct {
	unfenced
	recordingPublisher
	passed atomic.Bool
}

func (p *fenceAfterFirstSend) WindowUntil(deadline func() time.Time) envoybustest.Sender {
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
			Payload: model.MessageEventPayload{Message: model.Message{ID: fmt.Sprintf("message-%d", index), IssueKey: new("T-1"), Body: "fenced"}},
		})
	}
	publisher := &fenceAfterFirstSend{}
	holder := uuid.New()
	holdRow(t, database, holder)
	batch, err := scanBatch(context.Background(), Deps{Store: database, Publisher: publisher}, publisher, holder)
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
		select count(*) filter (where published_at is not null), count(*) filter (where attempt_count <> 0) from event_delivery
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

// reconnectedQuietly is a publisher whose client reads connected again without its connection
// change ever being reported, as a reconnect whose event waits in nats.go's callback queue behind
// a slow callback finds it: ConnectionChanged never closes, and nothing wakes the holder.
type reconnectedQuietly struct {
	recordingPublisher
	connected atomic.Bool
}

func (p *reconnectedQuietly) Connected() bool { return p.connected.Load() }

func (p *reconnectedQuietly) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

// confirmedAsRead is a publisher whose connection is confirmed just after the outbox's first read
// found it unconnected. No further change follows, so only a channel taken before that read closes.
type confirmedAsRead struct {
	recordingPublisher
	mu        sync.Mutex
	connected bool
	changed   chan struct{}
}

func (p *confirmedAsRead) Connected() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	was := p.connected
	if !was {
		p.connected = true
		close(p.changed)
		p.changed = make(chan struct{})
	}
	return was
}

func (p *confirmedAsRead) ConnectionChanged() <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.changed
}

func TestAStandbyWhoseConnectionIsConfirmedAsItReadsItTakesTheHold(t *testing.T) {
	t.Parallel()
	outbox := New(Deps{Store: storetest.Open(t), Publisher: &confirmedAsRead{changed: make(chan struct{})}})
	held := make(chan *duty.Hold, 1)
	go func() { held <- outbox.standby(t.Context()) }()
	hold := testwait.Receive(t, "the standby to take the hold of its confirmed connection", held)
	if hold == nil {
		t.Fatal("the standby ended with no hold")
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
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
	setBeforeServeWait(t, outbox, notify(waiting))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hold, _ := outbox.tryHold(ctx)
	if hold == nil {
		t.Fatal("the outbox did not take the publisher hold")
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })

	ended := make(chan holdEnd, 1)
	go func() { ended <- outbox.serve(ctx, hold, nil) }()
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
	// Wait for what the holder does at the grace deadline, without another clock move.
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

// connectsTooLate is a publisher whose first send has no connection for as long as it waits: until
// the deadline its window had as the wait began. As a window then does, it answers ErrUnavailable
// where a renewal has moved that deadline on, and ErrWindowDeadline where none has. The probe and
// each later send are answered, and the connection reports no change.
type connectsTooLate struct {
	recordingPublisher
	holdClock clock.Clock
	waited    atomic.Bool
	began     chan time.Time
	waitEnds  chan struct{}
}

func (p *connectsTooLate) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return connectsTooLateWindow{connectsTooLate: p, deadline: deadline}
}

type connectsTooLateWindow struct {
	*connectsTooLate
	deadline func() time.Time
}

func (w connectsTooLateWindow) PublishAsync(item contracts.Envelope) <-chan error {
	if !w.waited.CompareAndSwap(false, true) {
		return w.recordingPublisher.PublishAsync(item)
	}
	w.began <- w.deadline()
	answer := make(chan error, 1)
	go func() {
		<-w.waitEnds
		cause := envoybustest.ErrUnavailable
		if !w.holdClock.Now().Before(w.deadline()) {
			cause = envoybustest.ErrWindowDeadline
		}
		answer <- fmt.Errorf("%w: %w", envoybustest.ErrUnsent, cause)
	}()
	return answer
}

// TestAnEventWhoseSendFoundNoConnectionInTimeIsSentAgainWithoutAWake renews the hold while a send
// waits for its connection, up to the deadline that the send began to wait under. The connection
// answers the batch's probe and never changes, so nothing wakes the holder for the event the batch
// released: only a timer of the holder's own can send it.
func TestAnEventWhoseSendFoundNoConnectionInTimeIsSentAgainWithoutAWake(t *testing.T) {
	t.Parallel()
	epoch := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	timers, holdClock := clocktest.New(epoch), clocktest.New(epoch)
	database, move := databaseMoment(t, messageToSend(t), holdClock)
	publisher := &connectsTooLate{holdClock: holdClock, began: make(chan time.Time, 1), waitEnds: make(chan struct{})}
	endWait := sync.OnceFunc(func() { close(publisher.waitEnds) })
	defer endWait()
	outbox := New(Deps{Store: database, Publisher: publisher})
	outbox.clock, outbox.holdClock = timers, holdClock
	waiting := make(chan struct{}, 1)
	setBeforeServeWait(t, outbox, notify(waiting))
	hold := takeHold(t, outbox)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan holdEnd, 1)
	go func() { ended <- outbox.serve(ctx, hold, nil) }()

	oldDeadline := testwait.Receive(t, "the send to wait for its connection", publisher.began)
	for holdClock.Now().Before(oldDeadline) {
		advanceRenewal(t, holdClock, move, hold, func() {})
	}
	endWait()

	testwait.Receive(t, "the holder to wait after the scan that released the event", waiting)
	retryAt := epoch.Add(retry.BaseDelay)
	if armed := timers.Armed(); len(armed) != 1 || !armed[0].Equal(retryAt) {
		t.Fatalf("the holder waits with timers armed for %v and no wake due, want one for %s", armed, retryAt)
	}
	if left := unpublishedCount(t, database); left != 1 {
		t.Fatalf("%d events are unpublished before the retry, want the one released", left)
	}
	timers.Set(retryAt)
	waitFor(t, "the released event published at the retry", func() bool { return unpublishedCount(t, database) == 0 })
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
	tracer := &storetest.StatementArgsRecorder{}
	// Time reads are distinct but no renewal can fall due while the record runs.
	renewals := steppingClock{clocktest.New(time.Time{})}
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := envoybustest.Connect([]string{url}, envoybustest.WithWindowClock(renewals), envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect the outbox's NATS client: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	other := uuid.New()
	outbox := New(Deps{Store: tracedStore(t, database, tracer), Publisher: takenOverPublisher{client, sync.OnceFunc(func() { holdRow(t, database, other) })}})
	outbox.holdClock = renewals
	hold, _ := outbox.tryHold(ctx)
	if hold == nil {
		t.Fatal("the outbox did not take the publisher hold")
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	deadline := hold.Deadline()
	appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "recorded under another's hold"}},
	})

	began := renewals.Now()
	if end := outbox.publish(ctx, hold); end != holdLost {
		t.Fatalf("publish ended %s, want %s", end, holdLost)
	}
	returned := renewals.Now()
	if got := len(tracer.Matching("update duty_holds set expires_at")); got != 0 {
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
	// timeIn has already found that record, and it fails the row itself when a key it is asked
	// for is missing, so there is nothing left for a second !ok to catch.
	stoppedBy, _ := timeIn(t, recorder, "lost the publisher hold", "stopped_by")
	// On the stepping clock, began < stopped < stopped_by < returned, and stopped_by
	// is short of the hold's deadline. A wrong order cannot hide in equal timestamps.
	//
	// What no comparison here can catch is which side of o.hold.Store(nil) each clock was read
	// on. Moving the second read above the store, and leaving it after the first, keeps the two
	// in order and every bound below holding; the line is written after both reads and after the
	// store, so nothing it carries says where the store fell between them. No row holds that
	// placement: publish's doc comment records it, and the one reader that compares /healthz with
	// stopped_by, the two-process row, sees only turns that end at the hold's deadline, where
	// stopped_by is the deadline wherever the read sits.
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

// steppingClock makes successive time reads distinguishable without reaching a renewal.
type steppingClock struct{ *clocktest.Fake }

func (c steppingClock) Now() time.Time {
	c.Advance(time.Nanosecond)
	return c.Fake.Now()
}

// heldRelease is a pgx tracer that holds the hold's release statement until the test lets it go,
// so a row can read the log while the release is still running. Every other statement passes.
// A row defers let: without it a t.Fatalf in the middle would leave the statement blocked, and
// the pool's own close - a cleanup, which runs after every defer - would wait on it until the
// package's timeout instead of the row failing.
type heldRelease struct {
	started   chan struct{}
	goAhead   chan struct{}
	onceStart sync.Once
	onceGo    sync.Once
}

func newHeldRelease() *heldRelease {
	return &heldRelease{started: make(chan struct{}), goAhead: make(chan struct{})}
}

// let lets the release run, whether or not it has reached the tracer yet.
func (h *heldRelease) let() { h.onceGo.Do(func() { close(h.goAhead) }) }

func (h *heldRelease) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "delete from duty_holds") {
		h.onceStart.Do(func() { close(h.started) })
		<-h.goAhead
	}
	return ctx
}

func (h *heldRelease) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// timeIn is the key attribute, read as the RFC3339Nano string the code logs, of the first record
// the recorder kept whose message holds message, and false when no record says it yet, so a row
// can both wait for the line and read a moment it carries. It reads the records the code wrote
// rather than a rendering of them: slog's text handler truncates a record's own time to the
// millisecond and quotes what it writes, so a row that cut its output on "stopped=" and trimmed
// the quotes off asserted on a layer that is not the code under test.
//
// It takes the attribute's name because the lost and released lines carry two bounds on the
// moment the process stopped publishing, stopped and stopped_by, and a row that reads only the
// first leaves their order, their place inside the turn and their distance from the deadline
// unheld.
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

// loggedMessages are the messages of every record the recorder kept so far, for a row's failure
// to say what was logged instead of what it waited for.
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
	rested := make(chan struct{}, 1)
	setBeforeServeWait(t, outbox, notify(rested))
	ended := make(chan holdEnd, 1)
	go func() { ended <- outbox.publish(ctx, hold) }()
	testwait.Receive(t, "the turn's first scan at rest", rested)

	// The row goes, so the next renewal affects no row and the hold is lost there and then.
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

type changesAtTheRead struct {
	Publisher
	next    chan struct{}
	between func()
}

func (p *changesAtTheRead) ConnectionChanged() <-chan struct{} {
	p.between()
	return p.next
}

// TestAConnectionChangeWhileTheWatcherTakesItsNextChannelWakesTheHolder has the reply path confirmed
// between the watcher's take of a change and its next wait, once a scan spent the wake it had. The
// holder must still get a wake for it: the events that the scan's batches released have no retry of
// their own.
func TestAConnectionChangeWhileTheWatcherTakesItsNextChannelWakesTheHolder(t *testing.T) {
	t.Parallel()
	wake, taken := make(chan struct{}, 1), make(chan struct{})
	publisher := &changesAtTheRead{next: make(chan struct{}), between: func() {
		select {
		case <-wake:
		default:
		}
		close(taken)
	}}
	watcher := &Outbox{deps: Deps{Publisher: publisher}, wake: wake}
	changed := make(chan struct{})
	close(changed)
	ctx, stop := context.WithCancel(testwait.Context(t))
	var watching sync.WaitGroup
	watching.Go(func() { watcher.wakeOnConnectionChange(ctx, changed) })
	defer watching.Wait()
	defer stop()

	testwait.Receive(t, "the watcher to take its next channel", taken)
	testwait.Receive(t, "a wake for the change that came while the watcher took its next channel", wake)
}

// lateWatcher is a publisher that is never connected and changes once, when first closes. A
// goroutine that Outbox.Run starts gets no channel before that change, as one that the scheduler
// starts late.
type lateWatcher struct {
	Publisher
	first, next chan struct{}
}

func (*lateWatcher) Connected() bool { return false }

func (p *lateWatcher) ConnectionChanged() <-chan struct{} {
	if onRunsGoroutine() && !connectionReplaced(p.first) {
		return p.first
	}
	<-p.first
	return p.next
}

// onRunsGoroutine reports whether it is called on the goroutine that runs Outbox.Run, not on one
// that Run started, whose stack begins at a function literal of Run.
func onRunsGoroutine() bool {
	callers := make([]uintptr, 64)
	frames := runtime.CallersFrames(callers[:runtime.Callers(1, callers)])
	for {
		frame, more := frames.Next()
		if strings.HasSuffix(frame.Function, ".(*Outbox).Run") {
			return true
		}
		if !more {
			return false
		}
	}
}

// TestAConnectionChangeBeforeTheWatchersFirstWaitWakesTheOutbox changes the connection once Run has
// started and before the watcher's goroutine can ask for a channel. The change must still wake the
// outbox, so Run takes the watcher's first channel itself.
func TestAConnectionChangeBeforeTheWatchersFirstWaitWakesTheOutbox(t *testing.T) {
	t.Parallel()
	publisher := &lateWatcher{first: make(chan struct{}), next: make(chan struct{})}
	change := sync.OnceFunc(func() { close(publisher.first) })
	outbox := New(Deps{Store: storetest.Open(t), Publisher: publisher, Broker: events.NewBroker(), Listen: func(ctx context.Context) (*pgx.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}})
	waiting := make(chan struct{}, 1)
	setBeforeStandbyWait(t, outbox, notify(waiting))
	stop := runOn(t, outbox)
	defer stop()
	defer change()

	testwait.Receive(t, "the unconnected standby to wait", waiting)
	change()
	testwait.Receive(t, "a wake for the change that came before the watcher's first wait", outbox.wake)
}
