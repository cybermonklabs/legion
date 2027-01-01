//go:build testhooks

package events

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events/relaytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// HorizonStallWarning and WatchHorizon are horizontest's StallWarning and NewWatchInProcess, which
// horizon_watch_test.go sets.
var (
	HorizonStallWarning time.Duration
	WatchHorizon        func(t *testing.T, own *store.Store) fmt.Stringer
)

func openRelayLog(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	for range 2 {
		commitHorizonEvent(t.Context(), t, database)
	}
	return database
}

func newRelayDeps(t *testing.T, database *store.Store) RelayDeps {
	t.Helper()
	pool, err := database.Pool.Horizon()
	if err != nil {
		t.Fatalf("open the horizon's pool: %v", err)
	}
	horizon := NewHorizon(pool)
	horizon.PersistProven()
	horizon.SetStallWarning(HorizonStallWarning, HorizonStallWarning)
	return RelayDeps{
		Pool:    database.Pool,
		Horizon: func() *Horizon { return horizon },
		Marks:   &EventMarks{},
		ReadLog: func(ctx context.Context, after, through int64, limit int) (page, stored []model.Event, log string, err error) {
			page, log, err = readOnLog(ctx, database, `
				select e.id, e.type, e.created_at from events e
				where e.id > $1 and e.id <= $2
				order by e.id asc limit $3
			`, after, through, limit)
			return page, page, log, err
		},
		Encode:       func(event model.Event) ([]byte, error) { return json.Marshal(event) },
		PageLimit:    1000,
		Log:          slog.Default,
		ShuttingDown: errors.New("the relay has closed"),
	}
}

func readOnLog(ctx context.Context, database *store.Store, query string, args ...any) (found []model.Event, log string, err error) {
	rows, err := database.Pool.Query(ctx, OnLog(query), args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	for rows.Next() {
		var id *int64
		var kind *string
		var at *time.Time
		if err := rows.Scan(&id, &kind, &at, &log); err != nil {
			return nil, "", err
		}
		if id != nil {
			found = append(found, model.Event{ID: *id, Type: *kind, CreatedAt: *at})
		}
	}
	return found, log, rows.Err()
}

func eventHead(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var head int64
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&head); err != nil {
		t.Fatalf("read the log's head: %v", err)
	}
	return head
}

func appendOutOfOrder(t *testing.T, database *store.Store) (low, high int64, commitLow func()) {
	t.Helper()
	open, _ := openEventWriter(t.Context(), t, database)
	low = insertHorizonEvent(t.Context(), t, open)
	high = commitHorizonEvent(t.Context(), t, database)
	if high <= low {
		t.Fatalf("the committed id %d is not above the held id %d", high, low)
	}
	return low, high, func() {
		t.Helper()
		if err := open.Commit(t.Context()); err != nil {
			t.Fatalf("commit the held event %d: %v", low, err)
		}
	}
}

func relayPublished(relay *EventStreamRelay) int64 {
	relay.mu.Lock()
	defer relay.mu.Unlock()
	if relay.generation == nil {
		return 0
	}
	return relay.generation.cursor
}

type relayRead struct {
	safe int64
	gap  Gap
}

func drainRelayReads[T any](reads <-chan T) {
	for len(reads) > 0 {
		<-reads
	}
}

func reportRelayReads(relay *EventStreamRelay) <-chan relayRead {
	reads := make(chan relayRead, 1024)
	relay.hooks.afterRead = func(safe int64, gap Gap) {
		select {
		case reads <- relayRead{safe: safe, gap: gap}:
		default:
		}
	}
	return reads
}

func awaitRelayReadBelow(t *testing.T, relay *EventStreamRelay, reads <-chan relayRead, low int64, least Gap) {
	t.Helper()
	taken := 0
	var last relayRead
	testwait.Until(t, fmt.Sprintf("the relay's read of a commit above event %d, which is still open, to leave a gap of at least %d (events.Gap)", low, least), func() (string, bool) {
		for {
			select {
			case read := <-reads:
				taken++
				last = read
				if read.gap >= least && read.safe < low {
					return fmt.Sprintf("%+v", read), true
				}
			default:
				return fmt.Sprintf("%d reads taken, none with a gap of at least %d below %d, the last %+v; the relay published through event %d",
					taken, least, low, last, relayPublished(relay)), false
			}
		}
	})
	if published := relayPublished(relay); published >= low {
		t.Fatalf("the relay published through event %d while event %d was still open", published, low)
	}
}

func newCountedRelay(t *testing.T, deps RelayDeps) (*EventStreamRelay, chan struct{}, *relaytest.Clock) {
	t.Helper()
	lifetime, stop := context.WithCancel(t.Context())
	relay := NewEventStreamRelay(deps, lifetime)
	fake := relaytest.NewClock()
	relay.clock = fake
	reads := make(chan struct{}, 1024)
	relay.hooks.aroundPage = func() func() {
		return func() { reads <- struct{}{} }
	}
	testcleanup.Add(t, func() {
		stop()
		testwait.Returns(t, "the counted relay's generation goroutines (its listener and its run) to return once its lifetime ended", relay.Wait)
	})
	return relay, reads, fake
}

func subscribeRelay(t *testing.T, relay *EventStreamRelay) (<-chan RelayedEvent, func(), int64) {
	t.Helper()
	subscription, err := relay.Subscribe(context.Background(), 64)
	if err != nil {
		t.Fatalf("subscribe to the relay: %v", err)
	}
	testcleanup.Add(t, subscription.Cancel)
	return subscription.Events, subscription.Cancel, subscription.Head
}

type relayReceipt struct {
	event RelayedEvent
	open  bool
}

func receiveRelayedOn(t *testing.T, fake *relaytest.Clock, database *store.Store, subscription <-chan RelayedEvent) RelayedEvent {
	t.Helper()
	var receipt relayReceipt
	untilOn(t, fake, database, "the relay's next event", func() bool {
		select {
		case event, open := <-subscription:
			receipt = relayReceipt{event: event, open: open}
			return true
		default:
			return false
		}
	})
	if !receipt.open {
		t.Fatal("the relay's subscription ended")
	}
	return receipt.event
}

func receiveRelayedThroughOn(t *testing.T, fake *relaytest.Clock, database *store.Store, subscription <-chan RelayedEvent, after, last int64) {
	t.Helper()
	for previous := after; previous != last; {
		id := receiveRelayedOn(t, fake, database, subscription).Event.ID
		if id <= previous {
			t.Fatalf("the relay published %d after %d; it publishes each event once, in id order", id, previous)
		}
		previous = id
	}
}

func quietRelayReads(t *testing.T, fake *relaytest.Clock, relay *EventStreamRelay, database *store.Store, reads <-chan struct{}) {
	t.Helper()
	head := eventHead(t, database)
	untilOn(t, fake, database, fmt.Sprintf("the relay to have published through event %d, the log's head", head), func() bool {
		return relayPublished(relay) >= head
	})
	drainRelayReads(reads)
}

// relayReading is what a wait on the relay prints as it gives up. Printing it reads the database's
// oldest event writer.
type relayReading struct {
	armed   []time.Time
	horizon fmt.Stringer
}

func (r relayReading) String() string {
	return fmt.Sprintf("the deadlines still armed on the relay's clock: %v; %v", r.armed, r.horizon)
}

func untilOn(t *testing.T, fake *relaytest.Clock, database *store.Store, what string, holds func() bool) relayReading {
	t.Helper()
	horizon := WatchHorizon(t, database)
	return testwait.Until(t, what, func() (relayReading, bool) {
		held := holds()
		if !held {
			fake.StepOwn()
		}
		return relayReading{armed: fake.Armed(), horizon: horizon}, held
	})
}

// A wait on the relay can be held by an event write of the test's database that nothing ends, so
// what it prints as it gives up names that write's database and backend and how long it has stood.
func TestAWaitOnTheRelayNamesTheEventWriteThatHoldsTheHorizon(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	writer, _ := openEventWriter(t.Context(), t, database)
	insertHorizonEvent(t.Context(), t, writer)
	reading := untilOn(t, relaytest.NewClock(), database, "nothing", func() bool { return true }).String()
	for _, want := range []string{
		"a client of the test's own database " + database.Pool.Config().ConnConfig.Database + " (",
		fmt.Sprintf(", pid %d) whose transaction had stood for ", store.BackendPID(writer)),
	} {
		if !strings.Contains(reading, want) {
			t.Errorf("the wait's reading is %q, want %q in it", reading, want)
		}
	}
}

func recordRelayDials(relay *EventStreamRelay, deps RelayDeps) *relaytest.ListenerDials {
	dials := &relaytest.ListenerDials{}
	relay.dial = dials.Wrap(deps.Pool.Listener)
	return dials
}

func relayBackends(t *testing.T, database *store.Store, dials *relaytest.ListenerDials) []int32 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select pid from pg_stat_activity where pid = any($1) order by pid`, dials.PIDs())
	if err != nil {
		t.Fatalf("read the backends of the relay's listener connections: %v", err)
	}
	connected, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		t.Fatalf("read the backends of the relay's listener connections: %v", err)
	}
	return connected
}

func waitRelayStopped(t *testing.T, database *store.Store, relay *EventStreamRelay, dials *relaytest.ListenerDials, when string) {
	t.Helper()
	testwait.Returns(t, "every goroutine of the relay to return "+when, relay.running.Wait)
	for _, conn := range dials.Dialed() {
		if !conn.IsClosed() {
			t.Fatalf("the relay's listener connection to backend %d is still open %s", conn.PgConn().PID(), when)
		}
	}
	testwait.Until(t, "every backend of the relay's listener connections to exit "+when+" (the backends still connected)", func() ([]int32, bool) {
		connected := relayBackends(t, database, dials)
		return connected, len(connected) == 0
	})
}

// TestEventStreamRelayReadsNothingWithoutASubscriber: a process nobody streams from holds no
// LISTEN connection for the event log and reads none of it, before its first stream and after its
// last one closes. A relay that kept running after its last subscriber left would read the log
// after every commit until the process exited.
func TestEventStreamRelayReadsNothingWithoutASubscriber(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	deps := newRelayDeps(t, database)
	relay, reads, fake := newCountedRelay(t, deps)
	dials := recordRelayDials(relay, deps)
	commit := func() {
		t.Helper()
		for range 3 {
			commitHorizonEvent(t.Context(), t, database)
		}
	}
	idle := func(when string) {
		t.Helper()
		dialed := len(dials.Dialed())
		commit()
		if count := len(reads); count != 0 {
			t.Fatalf("the relay read the event log %d times %s", count, when)
		}
		if got := len(dials.Dialed()); got != dialed {
			t.Fatalf("the relay dialed %d listener connections %s, want none", got-dialed, when)
		}
		if backends := relayBackends(t, database, dials); len(backends) != 0 {
			t.Fatalf("the relay's listener connections hold backends %v %s, want none", backends, when)
		}
	}

	if dialed := len(dials.Dialed()); dialed != 0 {
		t.Fatalf("the relay dialed %d listener connections before anyone subscribed, want none", dialed)
	}
	idle("before anyone subscribed")

	subscription, cancel, head := subscribeRelay(t, relay)
	relaytest.WaitListening(t, database.Pool, "the relay's listener holding a LISTEN", dials)
	last := commitHorizonEvent(t.Context(), t, database)
	receiveRelayedThroughOn(t, fake, database, subscription, head, last)
	cancel()
	waitRelayStopped(t, database, relay, dials, "after its last subscriber left")
	drainRelayReads(reads)

	idle("after its last subscriber left")
}

// TestEventStreamRelayReadsEachCommitOnceForEverySubscriber: one commit costs the process one read
// of the event log, however many streams are open. Every subscriber receives the committed event.
func TestEventStreamRelayReadsEachCommitOnceForEverySubscriber(t *testing.T) {
	t.Parallel()
	const subscribers = 3
	database := openRelayLog(t)
	deps := newRelayDeps(t, database)
	relay, reads, fake := newCountedRelay(t, deps)
	dials := recordRelayDials(relay, deps)
	subscriptions := make([]<-chan RelayedEvent, subscribers)
	for index := range subscriptions {
		subscriptions[index], _, _ = subscribeRelay(t, relay)
	}
	relaytest.WaitListening(t, database.Pool, "the relay's listener holding a LISTEN", dials)
	quietRelayReads(t, fake, relay, database, reads)

	committed := commitHorizonEvent(t.Context(), t, database)
	for index, subscription := range subscriptions {
		event := receiveRelayedOn(t, fake, database, subscription)
		if event.Event.ID != committed {
			t.Fatalf("subscriber %d received event %d, want the committed %d", index, event.Event.ID, committed)
		}
	}
	if count := len(reads); count != 1 {
		t.Fatalf("the relay read the event log %d times for one commit with %d subscribers, want once", count, subscribers)
	}
}

// TestEventStreamRelaySubscribeRacingTheLastCancelReceivesTheNextEvent: a subscription made while
// the last one is being cancelled either joins the running generation before it stops or starts a
// new one; either way it receives the next commit.
func TestEventStreamRelaySubscribeRacingTheLastCancelReceivesTheNextEvent(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	deps := newRelayDeps(t, database)
	relay, _, fake := newCountedRelay(t, deps)
	for range 20 {
		_, cancelFirst, _ := subscribeRelay(t, relay)
		cancelled := make(chan struct{})
		go func() {
			defer close(cancelled)
			cancelFirst()
		}()
		subscription, cancelSecond, head := subscribeRelay(t, relay)
		testwait.Receive(t, "the first subscription's cancel to return", cancelled)
		committed := commitHorizonEvent(t.Context(), t, database)
		receiveRelayedThroughOn(t, fake, database, subscription, head, committed)
		cancelSecond()
	}
}

// A gap held open above the safe horizon (an id still open below one that committed) has the relay
// re-read the event log every 10-250 ms until the gap closes, for as long as the transaction
// holding it stays open. That re-read asks only the horizon, on the horizon's own connections, and
// reads the shared pool once the horizon has moved past the generation's cursor, so a gap a long
// transaction holds open takes no connection a request needs. The reset check, a shared-pool
// query, runs on the reads a notification wakes. Each fallback re-read is armed for its delay: the
// first delay, then each one doubled, while the horizon stands still.
func TestARelayGapRereadTakesNoSharedConnectionWhileTheHorizonStandsStill(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	deps := newRelayDeps(t, storetest.SecondProcess(t, database))
	relay, reads, fake := newCountedRelay(t, deps)
	held := reportRelayReads(relay)
	dials := recordRelayDials(relay, deps)
	subscription, _, opened := subscribeRelay(t, relay)
	relaytest.WaitListening(t, database.Pool, "the relay's listener holding a LISTEN", dials)
	fake.MoveTo(t, "the relay's initial catch-up coalescing window", fake.Now().Add(relay.window()))
	testwait.Receive(t, "the relay's initial catch-up read to finish", held)
	quietRelayReads(t, fake, relay, database, reads)

	drainRelayReads(held)
	low, high, commitLow := appendOutOfOrder(t, database)
	fake.MoveTo(t, "the relay's coalescing window for the higher id's commit", fake.Now().Add(relay.window()))
	awaitRelayReadBelow(t, relay, held, low, GapHeld)
	select {
	case event := <-subscription:
		t.Fatalf("the relay published event %d while the lower id %d was still open", event.Event.ID, low)
	default:
	}
	before := deps.Pool.Stat().AcquireCount()
	first := cmp.Or(relay.gapFallback, eventRelayGapMin)
	delays := []time.Duration{first, 2 * first, 4 * first}
	for n, delay := range delays {
		what := fmt.Sprintf("the relay's gap re-read %d of %d timer", n+1, len(delays))
		scheduled := fake.Now()
		armed := fake.AwaitOneTimer(t, what)
		if want := scheduled.Add(delay); !armed.Equal(want) {
			t.Fatalf("the relay armed gap re-read %d of %d at %s, %s after the read that scheduled it, want %s, %s after it",
				n+1, len(delays), armed.Format(time.RFC3339Nano), armed.Sub(scheduled), want.Format(time.RFC3339Nano), delay)
		}
		fake.MoveTo(t, what, armed)
		read := testwait.Receive(t, fmt.Sprintf("the relay's gap re-read %d of %d to report", n+1, len(delays)), held)
		if read.gap != GapHeld || read.safe >= low {
			t.Fatalf("gap re-read %d of %d reported %+v, want GapHeld with safe < %d", n+1, len(delays), read, low)
		}
	}
	if got := deps.Pool.Stat().AcquireCount(); got != before {
		t.Fatalf("the relay's %d gap re-reads took %d shared-pool connections while %d stayed open, want none", len(delays), got-before, low)
	}
	if len(reads) != 0 {
		t.Fatalf("the relay read the event log %d times while the gap below %d stood open, want none", len(reads), high)
	}

	commitLow()
	receiveRelayedThroughOn(t, fake, database, subscription, opened, high)
}

// TestEventStreamRelayCatchesUpWhenItsListenerReconnects covers the window a redial leaves: a
// notification sent while the relay has no connection reaches nobody, and nothing sends it again.
// What covers it is the catch-up the listener's onConnected runs after every LISTEN, from the
// cursor the relay has published through rather than from the log's head -- a cursor reset there
// would silently swallow exactly the events the window dropped from every open page's feed.
func TestEventStreamRelayCatchesUpWhenItsListenerReconnects(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	deps := newRelayDeps(t, database)
	relay, _, fake := newCountedRelay(t, deps)
	var down atomic.Bool
	down.Store(true)
	var dials relaytest.ListenerDials
	relay.dial = dials.Wrap(func(ctx context.Context) (*pgx.Conn, error) {
		if down.Load() {
			return nil, errors.New("the listener has no connection")
		}
		return database.Pool.Listener(ctx)
	})
	subscription, _, opened := subscribeRelay(t, relay)

	committed := commitHorizonEvent(t.Context(), t, database)
	backoff := fake.AwaitOneTimer(t, "the backoff the relay's listener waits after its dial failed")
	if armed := fake.Armed(); len(armed) != 1 {
		t.Fatalf("the relay had %v armed on its clock before it ever listened, want its listener's redial backoff alone", armed)
	}
	down.Store(false)
	fake.MoveTo(t, "the backoff the relay's listener waits after its dial failed", backoff)
	fake.AwaitArmedAt(t, "the catch-up the relay's redial wakes to wait its coalescing window", fake.Now().Add(relay.window()))
	idle := backoff.Add(pglisten.DefaultListenIdle)
	fake.AwaitArmedAt(t, "the redialed listener's wait for a notification, one idle period after its LISTEN", idle)
	select {
	case event := <-subscription:
		t.Fatalf("the relay published event %d before its redial's catch-up read, while it had no listening connection", event.Event.ID)
	default:
	}
	fake.AwaitNoStatement(t, "the redial's catch-up coalescing window")
	if armed, moved := fake.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		window := now.Add(relay.window())
		return window, slices.EqualFunc(armed, []time.Time{window, idle}, time.Time.Equal)
	}); !moved {
		t.Fatalf("the relay had %v armed on its clock as its redial's catch-up waited its %s coalescing window, want that window and its listener's wait for a notification until %v alone: "+
			"a timer it armed while it had no connection reads the log by itself, a poll", armed, relay.window(), idle)
	}
	receiveRelayedThroughOn(t, fake, database, subscription, opened, committed)

	dialed := dials.Dialed()
	if len(dialed) == 0 {
		t.Fatal("the relay published with no listener connection dialed")
	}
	listening := dialed[len(dialed)-1].PgConn().PID()
	var terminated bool
	if err := database.Pool.QueryRow(context.Background(), `select pg_terminate_backend($1)`, int32(listening)).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate the relay's LISTEN backend, pid %d: terminated %t (%v), want true", listening, terminated, err)
	}
	again := fake.AwaitOneTimer(t, "the backoff the relay's listener waits after its connection was terminated")
	fake.MoveTo(t, "the backoff the relay's listener waits after its connection was terminated", again)
	testwait.Until(t, "the relay to redial after its connection was terminated", func() (int, bool) {
		n := len(dials.Dialed())
		return n, n > len(dialed)
	})
	next := commitHorizonEvent(t.Context(), t, database)
	receiveRelayedThroughOn(t, fake, database, subscription, committed, next)
}

// TestEventStreamRelayRecoversWhenTheEventLogIsReset: the browser suite empties the event log
// between its scenarios (e2e/reset.ts deletes its rows and restarts its ids; this test truncates it
// with `restart identity`, which does the same), so the new rows' ids restart at 1, below the
// cursor the relay has published through, and `id > cursor` matches nothing. A relay that only
// ever published forward would fall silent there for good: every live
// update of every later scenario would be lost, with no error anywhere. The relay reads the reset
// through EventCursorCheck and ends its generation with every subscription it holds -- the
// stream's answer to a reader it can no longer serve in order, which ends each open events
// subscription with an ended frame (behind) and sends its page through a resubscribe
// (TestTheEventFeedResumesAfterTheEventLogIsResetBeneathTheReader) -- and the next subscription
// starts a generation on the new log.
func TestEventStreamRelayRecoversWhenTheEventLogIsReset(t *testing.T) {
	t.Parallel()
	database := openRelayLog(t)
	deps := newRelayDeps(t, database)
	relay, _, fake := newCountedRelay(t, deps)
	dials := recordRelayDials(relay, deps)
	subscription, _, opened := subscribeRelay(t, relay)

	committed := commitHorizonEvent(t.Context(), t, database)
	receiveRelayedThroughOn(t, fake, database, subscription, opened, committed)

	if _, err := database.Pool.Exec(t.Context(), `truncate events restart identity cascade`); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}
	refilled := commitHorizonEvent(t.Context(), t, database)
	if refilled >= committed {
		t.Fatalf("event %d committed after the reset is not below the pre-reset %d: the reset reused no id, so this test proves nothing", refilled, committed)
	}

	requireResetEndsTheSubscriptionAndTheNextReadsTheNewLog(t, fake, database, relay, dials, subscription, refilled, "the reset")
}

func TestAnObservationBegunBeforeAResetTheRelayFoundIsNotRecorded(t *testing.T) {
	t.Parallel()
	const byCursor, byPage, byReadAhead = "by the check of its cursor", "by an ordered page", "by a read ahead"
	for _, found := range []string{byCursor, byPage, byReadAhead} {
		t.Run(found, func(t *testing.T) {
			t.Parallel()
			database := openRelayLog(t)
			gated := &gatedHorizonDB{Pool: database.Pool, observed: make(chan struct{}), release: make(chan struct{})}
			horizon := NewHorizon(gated)
			deps := newReadAheadDeps(t, database)
			deps.Horizon = func() *Horizon { return horizon }
			page, ahead := stopBeforePage(&deps), stopBeforeReadAhead(&deps)
			relay, fake, _ := newReadAheadRelay(t, deps)
			turn := stopBeforeTurn(t, relay)
			reads := reportRelayReads(relay)
			log := logCommitted(t, relay)
			awaitCatchUp(t, fake, database, relay, reads)

			switch found {
			case byPage:
				page.armed.Store(true)
				commitHorizonEvent(t.Context(), t, database)
				page.await(t, fake, database, "the ordered feed to stop before its page")
			case byReadAhead:
				ahead.holdTurn(t, fake, database, relay)
				turn.holdTurn(t, fake, database, relay)
			}
			gated.armed.Store(true)
			done := make(chan error, 1)
			go func() {
				_, err := horizon.Safe(t.Context())
				done <- err
			}()
			record := sync.OnceFunc(func() { close(gated.release) })
			testcleanup.Add(t, record)
			testwait.Receive(t, "an observation of the old log to read it", gated.observed)
			resetEventLog(t.Context(), t, database)
			commitHorizonEvent(t.Context(), t, database)
			page.letGo()
			ahead.letGo()
			log.awaitResetEnd(t, fake, database)
			turn.letGo()

			record()
			if err := testwait.Receive(t, "the held observation's caller to answer", done); err != nil {
				t.Fatalf("observe across the reset: %v", err)
			}
			identity, err := EventLogIdentity(t.Context(), database.Pool)
			if err != nil {
				t.Fatal(err)
			}
			if safe, of := horizon.ProvenLog(); of != identity {
				t.Errorf("the horizon proves event %d of the log %q after the relay found the reset, want one of the log %q", safe, of, identity)
			}
		})
	}
}

func requireResetEndsTheSubscriptionAndTheNextReadsTheNewLog(t *testing.T, fake *relaytest.Clock, database *store.Store, relay *EventStreamRelay, dials *relaytest.ListenerDials, subscription <-chan RelayedEvent, refilled int64, what string) {
	t.Helper()
	var receipt relayReceipt
	untilOn(t, fake, database, "the end of the subscription open across "+what+", whose reader waits on a stream whose next frame can only lie", func() bool {
		select {
		case event, open := <-subscription:
			receipt = relayReceipt{event: event, open: open}
			return true
		default:
			return false
		}
	})
	if receipt.open {
		t.Fatalf("the relay published event %d into a subscription open across %s", receipt.event.Event.ID, what)
	}
	waitRelayStopped(t, database, relay, dials, "after "+what+" ended its generation")

	reopened, _, head := subscribeRelay(t, relay)
	if head != refilled {
		t.Fatalf("a subscription after %s has head %d, want the new log's %d", what, head, refilled)
	}
	next := commitHorizonEvent(t.Context(), t, database)
	receiveRelayedThroughOn(t, fake, database, reopened, head, next)
}
