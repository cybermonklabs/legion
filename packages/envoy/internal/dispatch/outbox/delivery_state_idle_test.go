//go:build testhooks

package outbox

import (
	"context"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestStateOnlyTheOutboxDoesNotScanOrWriteDeliveryWhileIdle(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	settleIdleHistory(t, database)
	other := storetest.SecondProcess(t, database)
	_ = deliveryWriteRead(t, database)
	_ = deliveryWriteRead(t, other)
	trace := &deliveryWriteTracer{}
	database = storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = trace })
	holdClock := clocktest.New(time.Time{})
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := envoybustest.Connect([]string{url}, envoybustest.WithWindowClock(holdClock))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	log := make(chan struct{}, 1)
	outbox := New(Deps{Store: database, Publisher: client, Broker: events.NewBroker(), Listen: database.Pool.Listener, Events: log})
	timers, gauge := clocktest.New(time.Time{}), clocktest.New(time.Now())
	outbox.holdClock, outbox.clock, outbox.unsent.clock = holdClock, timers, gauge
	tick := gauge.Now().Add(oldestUnsentReadEvery)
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
	armedWaits := func() []armedWait {
		armedMu.Lock()
		defer armedMu.Unlock()
		return slices.Clone(armed)
	}
	atRest := restReading(t, outbox)
	t.Cleanup(runOn(t, outbox))
	waitFor(t, "the outbox taking the publisher hold", outbox.Publishing)
	stagePublisherHold(t, database, outbox.instance)
	atRest("the holder resting after the hold and LISTEN catch-up")
	gauge.AwaitArmedAt(t, "the gauge's tick after its first read", tick)
	idleFrom := outbox.claims.Load()
	before := deliveryWriteRead(t, database)
	requireNoTimer := func() {
		t.Helper()
		if armed := timers.Armed(); len(armed) != 0 {
			t.Fatalf("the idle outbox armed retry timers for %v, want none", armed)
		}
	}
	trace.during("idle", func() {
		const idle = 12 * time.Second
		for end := gauge.Now().Add(idle); !tick.After(end); tick = tick.Add(oldestUnsentReadEvery) {
			gauge.Set(tick)
			gauge.AwaitArmedAt(t, "the gauge's tick after its read", tick.Add(oldestUnsentReadEvery))
		}
		requireNoTimer()
		timers.Advance(idle)
	})
	after := deliveryWriteRead(t, database)
	if claims := outbox.claims.Load() - idleFrom; claims != 0 {
		t.Fatalf("an idle State-only outbox ran %d claim scans in 12 s, want 0", claims)
	}
	requireNoTimer()
	if writes := stateOnlyDeliveryChanges(before, after); writes != 0 {
		t.Fatalf("an idle State-only outbox wrote %d delivery rows in 12 s, want 0", writes)
	}
	counts := map[string]int{}
	gaugeReads := 0
	for _, statement := range trace.take() {
		counts[statement.SQL]++
		if statement.SQL == readOldestUnsentSQL {
			gaugeReads++
		}
		if strings.TrimSpace(statement.SQL) == strings.TrimSpace(readBatchSQL) {
			t.Fatal("the idle SQL inventory contains a claim scan")
		}
	}
	if gaugeReads < 2 {
		t.Fatalf("the idle inventory observed %d oldest-unsent reads in 12 s, want at least two at the unchanged five-second cadence", gaugeReads)
	}
	deliveryWriteLog(t, map[string]any{"kind": "idle", "claim_scans": outbox.claims.Load() - idleFrom,
		"delivery_writes": stateOnlyDeliveryChanges(before, after), "oldest_unsent_reads": gaugeReads,
		"queries": counts, "before": before, "after": after,
		"expiry_period_ns": keptExpiryReadEvery.Nanoseconds(), "intent_pass": "not wired by this fixture; production adoption remains periodic"})
	fresh, original := stateOnlyIdleAppend(t, other, 0)
	log <- struct{}{}
	waitFor(t, "the event another process committed claimed", func() bool { return outbox.claims.Load() != idleFrom })
	waitFor(t, "the other process's event published", func() bool { return stateOnlyPublishedAt(t, database, fresh.ID) != nil })
	atRest("the outbox resting after the other process's event")
	active := deliveryWriteRead(t, database)
	if writes := stateOnlyDeliveryChanges(after, active); writes <= 0 {
		t.Fatalf("the positive commit and settlement changed %d delivery rows, want above zero to establish the idle counter", writes)
	}
	deliveryWriteAssertEvents(t, database, original, []model.Event{fresh})
	armedBefore := len(armedWaits())
	waitsSince := func() []armedWait { return armedWaits()[armedBefore:] }
	backedOff, backedOriginal := stateOnlyIdleAppend(t, other, stagedAhead)
	log <- struct{}{}
	waitFor(t, "the retry timer armed for the inserted back-off", func() bool { return len(waitsSince()) > 0 })
	atRest("the holder resting with its retry armed")
	since := waitsSince()
	if len(since) != 1 || since[0].wait <= 0 || since[0].wait > stagedAhead {
		t.Fatalf("the outbox armed %v, want one positive wait no longer than %s", since, stagedAhead)
	}
	var left int64
	if err := database.Pool.QueryRow(t.Context(), `select (extract(epoch from next_attempt_at - now()) * 1000000)::bigint
		from event_delivery_state where id = $1`, backedOff.ID).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if remaining := time.Duration(left) * time.Microsecond; since[0].wait < remaining {
		t.Fatalf("the retry %s precedes the database back-off %s", since[0].wait, remaining)
	}
	deadline := timers.Now().Add(since[0].wait)
	timers.AwaitArmedAt(t, "the timer covering the back-off", deadline)
	var due time.Time
	crossDeadline(timers, deadline, func() {
		var published *time.Time
		var ahead bool
		if err := database.Pool.QueryRow(t.Context(), `select published_at, now() < next_attempt_at
			from event_delivery_state where id = $1`, backedOff.ID).Scan(&published, &ahead); err != nil {
			t.Fatal(err)
		}
		if published != nil || !ahead {
			t.Fatalf("before the retry timer: published=%v ahead=%t", published, ahead)
		}
		if err := other.Pool.QueryRow(t.Context(), `update event_delivery_state set next_attempt_at = now()
			where id = $1 returning next_attempt_at`, backedOff.ID).Scan(&due); err != nil {
			t.Fatal(err)
		}
		if claims := outbox.claims.Load() - since[0].claims; claims != 0 {
			t.Fatalf("the outbox ran %d claim scans before the retry timer fired", claims)
		}
	})
	var published *time.Time
	waitFor(t, "the back-off published by its retry timer", func() bool {
		published = stateOnlyPublishedAt(t, database, backedOff.ID)
		return published != nil
	})
	atRest("the holder resting after the timed retry")
	if got := len(waitsSince()); got != 1 {
		t.Fatalf("the outbox armed %d waits between insert and publish, want 1", got)
	}
	if published.Before(due) {
		t.Fatalf("publication %s preceded the database due time %s", published, due)
	}
	deliveryWriteAssertEvents(t, database, backedOriginal, []model.Event{backedOff})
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

func requireNoScanWhileIdle(t *testing.T, database *store.Store) {
	t.Helper()
	settleIdleHistory(t, database)
	_ = deliveryWriteRead(t, database)
	testwait.Bubble(t, func(t testing.TB) {
		process := storetest.SecondProcess(t, database)
		outbox := New(Deps{
			Store: process, Publisher: &replacedConnection{replaced: make(chan struct{})}, Broker: events.NewBroker(), Listen: dialSilentListen,
		})
		atRest := restReading(t, outbox)
		t.Cleanup(runOn(t, outbox))
		waitFor(t, "the outbox taking the publisher hold", outbox.Publishing)
		atRest("the outbox resting after the hold's first scan and the LISTEN connection's catch-up")
		idleFrom := outbox.claims.Load()
		before := deliveryWriteRead(t, process)
		testwait.Idle(t, 2*time.Minute, "every periodic timer of the outbox, its hold, its pool and its LISTEN connection; the connection of its client never changes")
		if claims := outbox.claims.Load() - idleFrom; claims != 0 {
			t.Fatalf("an idle outbox ran %d claims in two minutes, want 0", claims)
		}
		if writes := stateOnlyDeliveryChanges(before, deliveryWriteRead(t, process)); writes != 0 {
			t.Fatalf("an idle outbox wrote %d delivery rows in two minutes, want 0", writes)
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

func settleIdleHistory(t *testing.T, database *store.Store) {
	t.Helper()
	history := appendEvent(t, database, events.NewBroker(), model.Event{
		IssueKey: new("T-1"), Type: "issue.updated", Actor: model.Actor{Kind: "system", ID: "idle-fixture"},
		Payload: model.IssueEventPayload{},
	})
	historyBox := holding(t, Deps{Store: database})
	if held, _, err := recordBatch(t.Context(), historyBox.deps, []outcome{{id: history.ID, state: published}}, historyBox.instance, graphWrite{}); err != nil || !held {
		t.Fatalf("complete the idle counter's nonempty setup: held=%t %v", held, err)
	}
	lapseHold(t, database, historyBox.instance)
}

func stateOnlyDeliveryChanges(before, after deliveryWriteSnapshot) int64 {
	previous := map[string]deliveryWriteTable{}
	for _, table := range before.Tables {
		previous[table.Name] = table
	}
	var changed int64
	for _, table := range after.Tables {
		if strings.HasPrefix(table.Name, "event_delivery_") ||
			table.Name == "events" || table.Name == "event_recipients" || table.Name == "event_recipients_written" {
			changed += deliveryWriteChanges(table) - deliveryWriteChanges(previous[table.Name])
		}
	}
	return changed
}

func stateOnlyIdleAppend(t *testing.T, database *store.Store, wait time.Duration) (model.Event, map[int64][3]string) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	event, err := events.NewBroker().Append(t.Context(), tx, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "idle-commit", IssueKey: new("T-1"), Body: "another process committed"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if wait != 0 {
		if _, err := tx.Exec(t.Context(), `update event_delivery_state set next_attempt_at = now() + make_interval(secs => $2),
			attempt_count = 1 where id = $1`, event.ID, wait.Seconds()); err != nil {
			t.Fatal(err)
		}
	}
	var value [3]string
	if err := tx.QueryRow(t.Context(), `select xmin::text, ctid::text, to_jsonb(e)::text from events e where id = $1`, event.ID).Scan(&value[0], &value[1], &value[2]); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return event, map[int64][3]string{event.ID: value}
}
