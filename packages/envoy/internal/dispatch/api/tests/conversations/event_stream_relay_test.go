//go:build testhooks

package conversations_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func secondProcessHandler(t *testing.T, database *store.Store) http.Handler {
	t.Helper()
	handler, _ := secondProcess(t, database)
	return handler
}

func secondProcess(t *testing.T, database *store.Store) (http.Handler, *core.EventStreamRelayForTest) {
	t.Helper()
	second := storetest.SecondProcess(t, database)
	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{Store: second, Events: broker, Origins: apitest.TestOrigins, Settle: 20 * time.Millisecond})
	apitest.ShutDownAtEnd(t, documentService)
	deps, err := api.NewDeps(api.DepsInput{
		Store:             second,
		Identity:          apitest.HeaderIdentity(second),
		AgentTokens:       apitest.SharedAgentTokens(t, "agent-token"),
		ServerURL:         "https://dispatch.example",
		Docs:              documentService,
		Events:            broker,
		HorizonStallAfter: horizontest.StallWarning,
		HorizonWarnEvery:  horizontest.StallWarning,
	})
	if err != nil {
		t.Fatalf("new API dependencies for the second process: %v", err)
	}
	mux := http.NewServeMux()
	served := api.RegisterForTest(mux, t.Context(), deps)
	testcleanup.Add(t, api.ServerWaitBackgroundFuncForTest(served))
	return mux, (*api.ServerEventRelayForTest(served))
}

// TestEventCommittedOnAnotherProcessReachesAnOpenEventFeed is what the live feed is for with two
// envoy-dispatch processes on one Postgres: a page whose socket landed on process B sees an event
// process A committed, on the subscription it already has. Nothing of A's reaches B but the row
// itself -- B's relay hears the commit on `listen dispatch_events` (migration 0107) and reads it
// back out of the log. The broker fan-out the feed used to read would have ended at A.
func TestEventCommittedOnAnotherProcessReachesAnOpenEventFeed(t *testing.T) {
	t.Parallel()
	first, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreatePlainIssue(t, first, "TEST")
	second := httptest.NewServer(secondProcessHandler(t, database))
	testcleanup.Add(t, second.Close)
	client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(second.URL, "http")+"/ws/live", apitest.WithBearer("agent-token")).ServedBy(database).Read()
	testserver.SubscribeEvents(t, client, "events", nil)

	apitest.RenameIssue(t, first, issue, "Renamed on the other process")
	committed := apitest.EventHead(t, database)

	for id := int64(0); id != committed; {
		id = testserver.NextEventID(t, client, "events")
		if id > committed {
			t.Fatalf("the feed on the second process sent id %d before the event %d committed on the first", id, committed)
		}
	}
}

func newCountedRelay(t *testing.T, deps core.Deps) (*core.EventStreamRelayForTest, chan struct{}, *relayClock) {
	t.Helper()
	lifetime, stop := context.WithCancel(t.Context())
	served := testserver.DirectServer(deps)
	relay := api.NewEventStreamRelayForTest(served, lifetime)
	*api.ServerEventRelayForTest(served) = relay
	join := testserver.JoinOf(served)
	fake := newRelayClock(t, relay)
	reads := make(chan struct{}, 1024)
	(*core.EventStreamRelayAroundPageForTest(relay)) = func() func() {
		return func() { reads <- struct{}{} }
	}
	testcleanup.Add(t, func() {
		stop()
		testwait.Returns(t, "the counted relay's generation goroutines (its listener and its run) to return once its lifetime ended", join)
	})
	return relay, reads, fake
}

type relayClock struct {
	*clocktest.Fake

	mu                    sync.Mutex
	statements, idle, own map[time.Time]int
	generation            uint64
}

func newRelayClock(t *testing.T, relay *core.EventStreamRelayForTest) *relayClock {
	t.Helper()
	database := api.ServerDepsForTest(api.EventStreamRelayServerForTest(relay)).Store.Pool.Config().ConnConfig.Database
	if slices.ContainsFunc(testserver.QuietServersOn(database), func(quiet *testserver.QuietServer) bool { return quiet.Relaying.Load() }) {
		t.Fatalf("an outbox runs beside a server on %s, the database this relay reads on a fake clock: its update of each event it publishes holds the relay's horizon back with no notification, so the relay waits for a fallback re-read that this clock never reaches; build the server without testServerOptions.relay (newRelayClock says why)", database)
	}
	c := &relayClock{
		Fake:       clocktest.New(time.Now()),
		statements: map[time.Time]int{},
		idle:       map[time.Time]int{},
		own:        map[time.Time]int{},
	}
	(*core.EventStreamRelayClockForTest(relay)) = c
	return c
}

// WithTimeout is the fake's, at the moment d after the present the call reads, counted from before
// the deadline is armed until the context's cancel returns. A call from internal/pglisten is the
// listener's: a statement when d is its ping timeout (pglisten.DefaultPingTimeout, which the
// relay's listener runs), and its wait for a notification otherwise. A call from anywhere else is
// a wait of the relay's own, which the relay's code arms none of today: a context it came to arm
// is held as its sleeps are (requireCadenceRelayAtRest), and is never taken for the listener's.
// The caller is read from the stack (runtime.Caller), since the span alone cannot tell a wait of
// the relay's from the listener's wait for a notification, whose span is whatever its idle period
// has left.
func (c *relayClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	at := c.Now().Add(d)
	waits := c.own
	if _, file, _, ok := runtime.Caller(1); ok && strings.Contains(file, "/internal/pglisten/") {
		waits = c.idle
		if d == pglisten.DefaultPingTimeout {
			waits = c.statements
		}
	}
	release := c.Hold(waits, at)
	waitCtx, cancel := c.Fake.WithDeadline(ctx, at)
	var once sync.Once
	return waitCtx, func() {
		cancel()
		once.Do(release)
	}
}

// Sleep is the fake's, recorded as a wait of the relay's own from before its deadline is armed
// until it returns: on this clock only the relay's run sleeps, for its coalescing window or its
// read's retry.
func (c *relayClock) Sleep(ctx context.Context, d time.Duration) error {
	at := c.Now().Add(d)
	defer c.Hold(c.own, at)()
	waitCtx, cancel := c.Fake.WithDeadline(ctx, at)
	defer cancel()
	<-waitCtx.Done()
	return ctx.Err()
}

func (c *relayClock) Hold(waits map[time.Time]int, at time.Time) func() {
	c.mu.Lock()
	waits[at]++
	c.generation++
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if waits[at]--; waits[at] == 0 {
			delete(waits, at)
		}
		c.generation++
	}
}

func (c *relayClock) inFlight() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, count := range c.statements {
		n += count
	}
	return n
}

func (c *relayClock) stepOwn() {
	if c.inFlight() > 0 {
		return
	}
	now := c.Now()
	c.mu.Lock()
	var next time.Time
	for at := range c.own {
		if at.After(now) && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	c.mu.Unlock()
	if next.IsZero() || !slices.ContainsFunc(c.Armed(), next.Equal) {
		return
	}
	c.Set(next)
}

func (c *relayClock) awaitNoStatement(t *testing.T, what string) {
	t.Helper()
	testwait.Until(t, "no statement of the relay's listener in flight before the relay's clock moves to "+what, func() (int, bool) {
		n := c.inFlight()
		return n, n == 0
	})
}

func (c *relayClock) moveTo(t *testing.T, what string, at time.Time) {
	t.Helper()
	c.awaitNoStatement(t, what)
	c.AwaitArmedAt(t, what, at)
	c.Set(at)
}

func (c *relayClock) awaitOneTimer(t *testing.T, what string) time.Time {
	t.Helper()
	return testwait.Until(t, what+" (the one timer armed beside the listener's contexts and the relay's sleeps, none of the listener's statements in flight; the deadlines armed)", func() ([]time.Time, bool) {
		c.mu.Lock()
		generation := c.generation
		c.mu.Unlock()
		if c.inFlight() > 0 {
			return c.Armed(), false
		}
		armed := c.Armed()
		c.mu.Lock()
		held := map[time.Time]int{}
		for _, waits := range []map[time.Time]int{c.statements, c.idle, c.own} {
			for at, n := range waits {
				held[at] += n
			}
		}
		moved := c.generation != generation
		c.mu.Unlock()
		if moved {
			return armed, false
		}
		timers := slices.DeleteFunc(slices.Clone(armed), func(at time.Time) bool {
			if held[at] > 0 {
				held[at]--
				return true
			}
			return false
		})
		if len(timers) != 1 {
			return armed, false
		}
		return timers, true
	})[0]
}

type relayReceipt struct {
	event core.RelayedEventForTest
	open  bool
}

func receiveRelayedOn(t *testing.T, fake *relayClock, database *store.Store, subscription <-chan core.RelayedEventForTest) core.RelayedEventForTest {
	t.Helper()
	var receipt relayReceipt
	horizontest.PollInProcess(t, "the relay's next event", database, func() bool {
		select {
		case event, open := <-subscription:
			receipt = relayReceipt{event: event, open: open}
			return true
		default:
		}
		fake.stepOwn()
		return false
	})
	if !receipt.open {
		t.Fatal("the relay's subscription ended")
	}
	return receipt.event
}

func receiveRelayedThroughOn(t *testing.T, fake *relayClock, database *store.Store, subscription <-chan core.RelayedEventForTest, after, last int64) {
	t.Helper()
	for previous := after; previous != last; {
		id := receiveRelayedOn(t, fake, database, subscription).Event.ID
		if id <= previous {
			t.Fatalf("the relay published %d after %d; it publishes each event once, in id order", id, previous)
		}
		previous = id
	}
}

func quietRelayReads(t *testing.T, fake *relayClock, relay *core.EventStreamRelayForTest, database *store.Store, reads <-chan struct{}) {
	t.Helper()
	head := apitest.EventHead(t, database)
	horizontest.PollInProcess(t, fmt.Sprintf("the relay to have published through event %d, the log's head", head), database, func() bool {
		if testserver.RelayPublished(relay) >= head {
			return true
		}
		fake.stepOwn()
		return false
	})
	drainRelayReads(reads)
}

func untilOn(t *testing.T, fake *relayClock, what string, holds func() bool) {
	t.Helper()
	testwait.Until(t, what+" (the deadlines still armed on the relay's clock)", func() ([]time.Time, bool) {
		if holds() {
			return nil, true
		}
		fake.stepOwn()
		return fake.Armed(), false
	})
}

func relayBackends(t *testing.T, database *store.Store, dials *apitest.ListenerDials) []int32 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select pid from pg_stat_activity where pid = any($1) order by pid`, dials.Pids())
	if err != nil {
		t.Fatalf("read the backends of the relay's listener connections: %v", err)
	}
	connected, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		t.Fatalf("read the backends of the relay's listener connections: %v", err)
	}
	return connected
}

func waitRelayStopped(t *testing.T, database *store.Store, relay *core.EventStreamRelayForTest, dials *apitest.ListenerDials, when string) {
	t.Helper()
	testwait.Returns(t, "every goroutine of the relay to return "+when, core.EventStreamRelayRunningForTest(relay).Wait)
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

func relayStartsRead(relay *core.EventStreamRelayForTest) int {
	core.EventStreamRelayMuForTest(relay).Lock()
	defer core.EventStreamRelayMuForTest(relay).Unlock()
	return core.EventStreamRelayStartsReadForTest(relay)
}

// TestEventStreamRelayReadsNothingWithoutASubscriber: a process nobody streams from holds no
// LISTEN connection for the event log and reads none of it, before its first stream and after its
// last one closes. A relay that kept running after its last subscriber left would read the log
// after every commit until the process exited.
func TestEventStreamRelayReadsNothingWithoutASubscriber(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreatePlainIssue(t, handler, "TEST")
	relay, reads, fake := newCountedRelay(t, deps)
	dials := testserver.RecordRelayDials(relay, deps)
	commit := func() {
		t.Helper()
		for range 3 {
			apitest.SeedEvents(t, database, issue, 1, 0)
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

	subscription, cancel, head := testserver.SubscribeRelay(t, relay)
	apitest.WaitListening(t, database, "the relay's listener holding a LISTEN", dials)
	last := apitest.SeedEvents(t, database, issue, 1, 0)
	receiveRelayedThroughOn(t, fake, database, subscription, head, last)
	cancel()
	waitRelayStopped(t, database, relay, dials, "after its last subscriber left")
	drainRelayReads(reads)

	idle("after its last subscriber left")
}

// A relay whose server stopped admission refuses every later subscribe with SHUTTING_DOWN, though
// the server's lifetime has not ended, and starts no generation for it: shutdown waits for the
// relay's goroutines before the pool closes (server.waitBackground), and a generation started once
// that wait has returned would read the event log while the pool closes.
func TestASubscribeAfterTheRelayClosedIsRefusedShuttingDown(t *testing.T) {
	t.Parallel()
	_, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	served := testserver.DirectServer(deps)
	relay := api.NewEventStreamRelayForTest(served, t.Context())
	*api.ServerEventRelayForTest(served) = relay
	dials := testserver.RecordRelayDials(relay, deps)
	testwait.Returns(t, "the server's stop and join, with no generation running", testserver.JoinOf(served))

	subscription, err := core.EventStreamRelaySubscribeForTest(relay, t.Context(), api.LiveEventsBufferForTest)
	if err == nil {
		core.RelaySubscriptionCancelForTest(&subscription)()
		t.Fatal("a subscribe after the server stopped admission was served; want it refused SHUTTING_DOWN")
	}
	var refusal *apicode.Refused
	if !errors.As(err, &refusal) || refusal.Code != apicode.ShuttingDown {
		t.Fatalf("a subscribe after the server stopped admission answered %v; want SHUTTING_DOWN", err)
	}
	core.EventStreamRelayMuForTest(relay).Lock()
	started := core.EventStreamRelayGenerationForTest(relay) != nil || core.EventStreamRelayStartingForTest(relay) != nil || core.EventStreamRelayStartsReadForTest(relay) != 0
	core.EventStreamRelayMuForTest(relay).Unlock()
	if started {
		t.Fatal("the refused subscribe began a generation of the relay; want none started")
	}
	if dialed := len(dials.Dialed()); dialed != 0 {
		t.Fatalf("the relay dialed %d listener connections for a refused subscribe, want none", dialed)
	}
}

// TestEventStreamRelayReadsEachCommitOnceForEverySubscriber: one commit costs the process one read
// of the event log, however many streams are open. Every subscriber receives the committed event.
func TestEventStreamRelayReadsEachCommitOnceForEverySubscriber(t *testing.T) {
	t.Parallel()
	const subscribers = 3
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreatePlainIssue(t, handler, "TEST")
	relay, reads, fake := newCountedRelay(t, deps)
	dials := testserver.RecordRelayDials(relay, deps)
	subscriptions := make([]<-chan core.RelayedEventForTest, subscribers)
	for index := range subscriptions {
		subscriptions[index], _, _ = testserver.SubscribeRelay(t, relay)
	}
	apitest.WaitListening(t, database, "the relay's listener holding a LISTEN", dials)
	quietRelayReads(t, fake, relay, database, reads)

	committed := apitest.SeedEvents(t, database, issue, 1, 0)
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
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreatePlainIssue(t, handler, "TEST")
	relay, _, fake := newCountedRelay(t, deps)
	for range 20 {
		_, cancelFirst, _ := testserver.SubscribeRelay(t, relay)
		cancelled := make(chan struct{})
		go func() {
			defer close(cancelled)
			cancelFirst()
		}()
		subscription, cancelSecond, head := testserver.SubscribeRelay(t, relay)
		testwait.Receive(t, "the first subscription's cancel to return", cancelled)
		committed := apitest.SeedEvents(t, database, issue, 1, 0)
		receiveRelayedThroughOn(t, fake, database, subscription, head, committed)
		cancelSecond()
	}
}

// TestOutOfOrderCommitsOnAnotherProcessReachAnOpenSubscriptionInIDOrder: process A commits two
// events out of id order -- tx A appends on issue X (id a) and stays open while tx B appends on
// issue Y (id b > a) and commits -- and the page's socket is on process B. B's relay hears B's
// commit and must not publish b while a is open: a relay that read `id > cursor` and moved its
// cursor to b would never publish a, and the page would miss it for good. B's relay reads only up
// to its own process's horizon, which A's open transaction holds below a however far the two
// processes are apart, so the subscription on B is sent nothing past a while A is open, and a and
// then b once A commits.
func TestOutOfOrderCommitsOnAnotherProcessReachAnOpenSubscriptionInIDOrder(t *testing.T) {
	t.Parallel()
	first, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreatePlainIssue(t, first, "TEST")
	other := testserver.CreatePlainIssue(t, first, "OTHER")
	handler, relayB := secondProcess(t, database)
	held := reportRelayReads(relayB)
	second := httptest.NewServer(handler)
	testcleanup.Add(t, second.Close)
	client := testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(second.URL, "http")+"/ws/live", apitest.WithBearer("agent-token")).ServedBy(database).Read()
	testserver.SubscribeEvents(t, client, "events", nil)

	drainRelayReads(held)
	low, high, commitLow := apitest.AppendOutOfOrder(t, database, events.NewBroker(), issue, other)
	awaitRelayReadBelow(t, relayB, held, low, events.GapUnproven)
	expectNoEventAbove(t, client, "events", low-1, "on process B while process A's lower id is open")
	commitLow()
	expectEventsInOrder(t, client, "events", low, high)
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
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	deps.Store = storetest.SecondProcess(t, database)
	issue := testserver.CreatePlainIssue(t, handler, "TEST")
	other := testserver.CreatePlainIssue(t, handler, "OTHER")
	relay, reads, fake := newCountedRelay(t, deps)
	held := reportRelayReads(relay)
	dials := testserver.RecordRelayDials(relay, deps)
	subscription, _, opened := testserver.SubscribeRelay(t, relay)
	apitest.WaitListening(t, database, "the relay's listener holding a LISTEN", dials)
	fake.moveTo(t, "the relay's initial catch-up coalescing window", fake.Now().Add(core.EventStreamRelayWindowForTest(relay)))
	testwait.Receive(t, "the relay's initial catch-up read to finish", held)
	quietRelayReads(t, fake, relay, database, reads)

	drainRelayReads(held)
	low, high, commitLow := apitest.AppendOutOfOrder(t, database, deps.Events, issue, other)
	fake.moveTo(t, "the relay's coalescing window for the higher id's commit", fake.Now().Add(core.EventStreamRelayWindowForTest(relay)))
	awaitRelayReadBelow(t, relay, held, low, events.GapHeld)
	select {
	case event := <-subscription:
		t.Fatalf("the relay published event %d while the lower id %d was still open", event.Event.ID, low)
	default:
	}
	before := apitest.Acquires(deps.Store)
	first := cmp.Or((*core.EventStreamRelayGapFallbackForTest(relay)), core.EventRelayGapMinForTest)
	delays := []time.Duration{first, 2 * first, 4 * first}
	for n, delay := range delays {
		what := fmt.Sprintf("the relay's gap re-read %d of %d timer", n+1, len(delays))
		scheduled := fake.Now()
		armed := fake.awaitOneTimer(t, what)
		if want := scheduled.Add(delay); !armed.Equal(want) {
			t.Fatalf("the relay armed gap re-read %d of %d at %s, %s after the read that scheduled it, want %s, %s after it",
				n+1, len(delays), armed.Format(time.RFC3339Nano), armed.Sub(scheduled), want.Format(time.RFC3339Nano), delay)
		}
		fake.moveTo(t, what, armed)
		read := testwait.Receive(t, fmt.Sprintf("the relay's gap re-read %d of %d to report", n+1, len(delays)), held)
		if read.gap != events.GapHeld || read.safe >= low {
			t.Fatalf("gap re-read %d of %d reported %+v, want GapHeld with safe < %d", n+1, len(delays), read, low)
		}
	}
	if got := apitest.Acquires(deps.Store); got != before {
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
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreatePlainIssue(t, handler, "TEST")
	relay, _, fake := newCountedRelay(t, deps)
	var down atomic.Bool
	down.Store(true)
	var dials apitest.ListenerDials
	(*core.EventStreamRelayDialForTest(relay)) = dials.Wrap(func(ctx context.Context) (*pgx.Conn, error) {
		if down.Load() {
			return nil, errors.New("the listener has no connection")
		}
		return database.Pool.Listener(ctx)
	})
	subscription, _, opened := testserver.SubscribeRelay(t, relay)

	committed := apitest.SeedEvents(t, database, issue, 1, 0)
	backoff := fake.awaitOneTimer(t, "the backoff the relay's listener waits after its dial failed")
	if armed := fake.Armed(); len(armed) != 1 {
		t.Fatalf("the relay had %v armed on its clock before it ever listened, want its listener's redial backoff alone", armed)
	}
	down.Store(false)
	fake.moveTo(t, "the backoff the relay's listener waits after its dial failed", backoff)
	fake.AwaitArmedAt(t, "the catch-up the relay's redial wakes to wait its coalescing window", fake.Now().Add(core.EventStreamRelayWindowForTest(relay)))
	idle := backoff.Add(pglisten.DefaultListenIdle)
	fake.AwaitArmedAt(t, "the redialed listener's wait for a notification, one idle period after its LISTEN", idle)
	select {
	case event := <-subscription:
		t.Fatalf("the relay published event %d before its redial's catch-up read, while it had no listening connection", event.Event.ID)
	default:
	}
	fake.awaitNoStatement(t, "the redial's catch-up coalescing window")
	if armed, moved := fake.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		window := now.Add(core.EventStreamRelayWindowForTest(relay))
		return window, slices.EqualFunc(armed, []time.Time{window, idle}, time.Time.Equal)
	}); !moved {
		t.Fatalf("the relay had %v armed on its clock as its redial's catch-up waited its %s coalescing window, want that window and its listener's wait for a notification until %v alone: "+
			"a timer it armed while it had no connection reads the log by itself, a poll", armed, core.EventStreamRelayWindowForTest(relay), idle)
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
	again := fake.awaitOneTimer(t, "the backoff the relay's listener waits after its connection was terminated")
	fake.moveTo(t, "the backoff the relay's listener waits after its connection was terminated", again)
	testwait.Until(t, "the relay to redial after its connection was terminated", func() (int, bool) {
		n := len(dials.Dialed())
		return n, n > len(dialed)
	})
	next := apitest.SeedEvents(t, database, issue, 1, 0)
	receiveRelayedThroughOn(t, fake, database, subscription, committed, next)
}

// TestEventStreamRelayRecoversWhenTheEventLogIsReset: the browser suite empties the event log
// between its scenarios (e2e/reset.ts deletes its rows and restarts its ids; this test truncates it
// with `restart identity`, which does the same), so the new rows' ids restart at 1, below the
// cursor the relay has published through, and `id > cursor` matches nothing. A relay that only
// ever published forward would fall silent there for good: every live
// update of every later scenario would be lost, with no error anywhere. The relay reads the reset
// through events.EventCursorCheck and ends its generation with every subscription it holds -- the
// stream's answer to a reader it can no longer serve in order, which ends each open events
// subscription with an ended frame (behind) and sends its page through a resubscribe
// (TestTheEventFeedResumesAfterTheEventLogIsResetBeneathTheReader) -- and the next subscription
// starts a generation on the new log.
func TestEventStreamRelayRecoversWhenTheEventLogIsReset(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreatePlainIssue(t, handler, "TEST")
	relay, _, fake := newCountedRelay(t, deps)
	dials := testserver.RecordRelayDials(relay, deps)
	subscription, _, opened := testserver.SubscribeRelay(t, relay)

	committed := apitest.SeedEvents(t, database, issue, 1, 0)
	receiveRelayedThroughOn(t, fake, database, subscription, opened, committed)

	if _, err := database.Pool.Exec(t.Context(), `truncate events restart identity cascade`); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}
	refilled := apitest.SeedEvents(t, database, issue, 1, 0)
	if refilled >= committed {
		t.Fatalf("event %d committed after the reset is not below the pre-reset %d: the reset reused no id, so this test proves nothing", refilled, committed)
	}

	requireResetEndsTheSubscriptionAndTheNextReadsTheNewLog(t, fake, database, relay, dials, subscription, issue, refilled, "the reset")
}

func requireResetEndsTheSubscriptionAndTheNextReadsTheNewLog(t *testing.T, fake *relayClock, database *store.Store, relay *core.EventStreamRelayForTest, dials *apitest.ListenerDials, subscription <-chan core.RelayedEventForTest, issue string, refilled int64, what string) {
	t.Helper()
	var receipt relayReceipt
	untilOn(t, fake, "the end of the subscription open across "+what+", whose reader waits on a stream whose next frame can only lie", func() bool {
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

	reopened, _, head := testserver.SubscribeRelay(t, relay)
	if head != refilled {
		t.Fatalf("a subscription after %s has head %d, want the new log's %d", what, head, refilled)
	}
	next := apitest.SeedEvents(t, database, issue, 1, 0)
	receiveRelayedThroughOn(t, fake, database, reopened, head, next)
}

// TestARelayReadOvertakenByAResetPublishesNothingOfTheNewLog: a read's reset check and its page of
// the log are two statements, so a reset of the log can land between them. e2e/reset.ts resets it
// by deleting its rows and restarting its ids, and the next scenario's writes refill it; once they
// pass the old cursor, a page read after the reset holds them. The test makes that window in one
// step: its read is held at its page, after whatever check it made (a gap re-read makes none),
// while it truncates the log and refills it above the cursor in one commit, and then reads its
// page. A page of the new log's rows above the old cursor would be published as the events
// after the ones the subscription was sent, and would move the cursor onto a row of the new log,
// after which no reset check sees a reset and the subscription never ends. The subscription open
// across the reset ends with no frame of the new log, as it does for a reset the check itself sees
// (TestEventStreamRelayRecoversWhenTheEventLogIsReset).
func TestARelayReadOvertakenByAResetPublishesNothingOfTheNewLog(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreatePlainIssue(t, handler, "TEST")
	relay, _, fake := newCountedRelay(t, deps)
	var hold atomic.Bool
	held, release := make(chan struct{}), make(chan struct{})
	releaseHeld := sync.OnceFunc(func() { close(release) })
	(*core.EventStreamRelayAroundPageForTest(relay)) = func() func() {
		if hold.CompareAndSwap(true, false) {
			close(held)
			<-release
		}
		return nil
	}
	testcleanup.Add(t, releaseHeld)
	dials := testserver.RecordRelayDials(relay, deps)
	subscription, _, opened := testserver.SubscribeRelay(t, relay)
	committed := apitest.SeedEvents(t, database, issue, 1, 0)
	receiveRelayedThroughOn(t, fake, database, subscription, opened, committed)

	hold.Store(true)
	next := apitest.SeedEvents(t, database, issue, 1, 0)
	untilOn(t, fake, "a relay read held at its page", func() bool {
		select {
		case <-held:
			return true
		default:
			return false
		}
	})

	refill := next + 5
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the reset: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `truncate events restart identity cascade`); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}
	if _, err := tx.Exec(t.Context(), `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select $1, value, 'seeded', jsonb_build_object('kind', 'session', 'id', 'seed'), '{}'::jsonb, false, now() - interval '1 hour'
		from generate_series(1, $2::int) as value
	`, issue, refill); err != nil {
		t.Fatalf("refill the event log: %v", err)
	}
	if _, err := tx.Exec(t.Context(), `update issues set last_seq = $2::int where key = $1`, issue, refill); err != nil {
		t.Fatalf("move %s's sequence past the refill: %v", issue, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the reset: %v", err)
	}
	releaseHeld()

	requireResetEndsTheSubscriptionAndTheNextReadsTheNewLog(t, fake, database, relay, dials, subscription, issue, refill,
		fmt.Sprintf("the reset that overtook the relay's held read, after the events it published through %d", committed))
}

// TestEventLogResetClearsTheRelaysHorizon: a reset log hands out ids from 1 again, far below the
// horizon the relay read the old log through (this test truncates the log with `restart identity`;
// e2e/reset.ts deletes its rows and restarts its ids between browser scenarios). The relay forgets
// that horizon (Horizon.Reset) and takes its new
// cursor under one proven afresh, ends every subscription open across the reset as it always has,
// and serves the new log to the subscriptions made after it.
//
// The refill here commits out of id order on process A -- id a still open, id b > a committed --
// and the page's socket is on process B. Without Horizon.Reset, B's horizon stands at the old log's
// head, above every new id, so its relay takes the new log's b for its cursor at once while a is
// open, and a subscription made after that reset is never sent a when it commits, though it is sent
// the event after it. With the horizon forgotten, the relay's new cursor waits for a to end. A
// subscription made meanwhile finds the relay still on the old cursor, so it hands over only once
// the relay has reset, and is sent a, which committed after it subscribed, below that new cursor.
func TestEventLogResetClearsTheRelaysHorizon(t *testing.T) {
	t.Parallel()
	first, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreatePlainIssue(t, first, "TEST")
	other := testserver.CreatePlainIssue(t, first, "OTHER")
	handler, relay := secondProcess(t, database)
	second := httptest.NewServer(handler)
	testcleanup.Add(t, second.Close)
	dial := func() *testserver.SocketClient {
		t.Helper()
		return testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(second.URL, "http")+"/ws/live", apitest.WithBearer("agent-token")).ServedBy(database).Read()
	}

	across := dial()
	testserver.SubscribeEvents(t, across, "events", nil)
	apitest.RenameIssue(t, first, issue, "Renamed before the reset")
	head := apitest.EventHead(t, database)
	expectEventsInOrder(t, across, "events", head)

	if _, err := database.Pool.Exec(t.Context(), `truncate events restart identity cascade`); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}
	low, high, commitLow := apitest.AppendOutOfOrder(t, database, events.NewBroker(), issue, other)
	if high >= head {
		t.Fatalf("event %d committed after the reset is not below the pre-reset head %d: the reset reused no id, so this test proves nothing", high, head)
	}
	for ended := false; !ended; {
		switch frame := across.Next(t, "the end of the subscription open across the reset").(type) {
		case core.LiveEventFrame:
			if id := mustEventFrameID(t, frame); id <= head {
				t.Fatalf("the subscription open across the reset was sent event %d of the new log", id)
			}
		case api.LiveEnded:
			if frame.Sub != "events" || frame.Reason != "behind" {
				t.Fatalf("ended = %+v, want the events subscription's, behind", frame)
			}
			ended = true
		default:
			t.Fatalf("frame = %+v, want the events subscription's end", frame)
		}
	}
	reads := relayStartsRead(relay)
	waiting := dial()
	testserver.SendEventsSubscribe(t, waiting, "events", nil)
	testwait.Until(t, "the start of B's relay for the subscription made while a is open to read the log", func() (int, bool) {
		got := relayStartsRead(relay)
		return got, got > reads
	})
	commitLow()
	apitest.RenameIssue(t, first, issue, "Renamed after the reset")

	testserver.EventsStartID(t, waiting, "events")
	if id := mustEventFrameID(t, testserver.EventFeedEvent(t, waiting, "events")); id != low {
		t.Fatalf("the subscription made while %d was open was sent event %d first, want %d, which committed after it subscribed", low, id, low)
	}

	after := dial()
	testserver.SubscribeEvents(t, after, "events", nil)
	apitest.RenameIssue(t, first, issue, "Renamed for the subscription made after the reset")
	expectEventsInOrder(t, after, "events", apitest.EventHead(t, database))
}

func mustEventFrameID(t *testing.T, frame core.LiveEventFrame) int64 {
	t.Helper()
	var event apitest.FeedEvent
	if err := json.Unmarshal(frame.Event, &event); err != nil {
		t.Fatalf("decode the event of frame %+v: %v", frame, err)
	}
	return event.ID
}

// TestLiveAskEventFrameCarriesTheReadTimeFields: an ask payload cannot carry opened_event_id or
// referenced_by_count from the write that appended it, so both are attached at read time
// (attachAskEventFields). Sourcing the live feed through the same row read as the replay
// (readEventRows) and the same encoding (encodeLiveEvent) is what makes the frame a page receives
// live and the frame it receives when it resumes the same bytes; a hand-rolled live read would
// hand a page an ask without them, and only a resubscribe would repair it.
func TestLiveAskEventFrameCarriesTheReadTimeFields(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "TEST", "Ask fields", "A spec")
	since := apitest.EventHead(t, rig.Database)
	live := rig.Dial(t, apitest.WithBearer("agent-token"))
	testserver.SubscribeEvents(t, live, "events", new(since))

	created := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which path?",
		"actor":    apitest.SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", created.Code, created.Body.String())
	}
	liveFrame, _ := testserver.EventOfType(t, live, "events", "ask.opened")

	replay := rig.Dial(t, apitest.WithBearer("agent-token"))
	testserver.SubscribeEvents(t, replay, "events", new(since))
	replayedFrame, _ := testserver.EventOfType(t, replay, "events", "ask.opened")

	if liveFrame.ID != replayedFrame.ID || !bytes.Equal(liveFrame.Event, replayedFrame.Event) {
		t.Fatalf("live ask.opened frame\n\t%s %s\ndiffers from the replayed one\n\t%s %s", liveFrame.ID, liveFrame.Event, replayedFrame.ID, replayedFrame.Event)
	}
	var event struct {
		Payload map[string]json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(liveFrame.Event, &event); err != nil {
		t.Fatalf("decode the live ask.opened event %s: %v", liveFrame.Event, err)
	}
	for _, field := range []string{"opened_event_id", "referenced_by_count"} {
		value, ok := event.Payload[field]
		if !ok || string(value) == "null" {
			t.Fatalf("live ask.opened payload = %s, want a read-time %s", liveFrame.Event, field)
		}
	}
}

// A stored node.changed that does not decode reaches the page naming no node, live and replayed, and
// the event committed after it arrives too: an error for the first would hold back every later one.
func TestANodeChangedThatDoesNotDecodeHoldsBackNoLaterEvent(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	issue := testserver.CreatePlainIssue(t, rig.Handler, "TEST")
	since := apitest.EventHead(t, rig.Database)
	live := rig.Dial(t, apitest.WithBearer("agent-token"))
	testserver.SubscribeEvents(t, live, "events", new(since))
	if _, err := rig.Database.Pool.Exec(t.Context(), `
		with moved as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, last_seq, 'node.changed', '{"kind":"user","id":"alice"}', '{"nodes":[{"address":7,"text":"PRIVATE_NODE_WORDS"}],"by_person":true}', true
		from moved
	`, issue); err != nil {
		t.Fatalf("store a node.changed that does not decode: %v", err)
	}
	apitest.RenameIssue(t, rig.Handler, issue, "Renamed after it")

	replay := rig.Dial(t, apitest.WithBearer("agent-token"))
	testserver.SubscribeEvents(t, replay, "events", new(since))
	for name, client := range map[string]*testserver.SocketClient{"live": live, "replayed": replay} {
		frame, _ := testserver.EventOfType(t, client, "events", "node.changed")
		var event struct {
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(frame.Event, &event); err != nil {
			t.Fatalf("%s: decode the node.changed frame %s: %v", name, frame.Event, err)
		}
		if string(event.Payload) != `{"nodes":[]}` {
			t.Errorf("%s: the node.changed carries %s, want no node", name, event.Payload)
		}
		testserver.EventOfType(t, client, "events", "issue.updated")
	}
}

// TestARelayReadThatFailsIsReadAgainAfterItsRetryOnItsClock: a generation's read that fails is read
// again eventRelayRetry later, and that wait runs on the relay's clock (eventStreamRelay.clock).
// The relay reads through a pool of its own that refuses every connection while the test says
// (refusedAcquires), which it says only while the generation waits out the coalescing window of
// the read its LISTEN woke, so that read is the one that fails. The relay then arms its retry on
// the fake, begins no other read while the fake stands still, and reads again once the test moves
// the fake to the retry. The relay's server holds its own clock (Deps.Clock) still, with nothing
// armed on it, so no move of that clock is what ends the retry.
func TestARelayReadThatFailsIsReadAgainAfterItsRetryOnItsClock(t *testing.T) {
	t.Parallel()
	_, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	refused := apitest.NewRefusedAcquires(t, database)
	held := clocktest.Held()
	deps.Store, deps.Clock = refused.Store, held
	relay, _, polls := newCountedRelay(t, deps)
	var begun atomic.Int32
	ended := make(chan struct{}, 16)
	(*core.EventStreamRelayAroundReadForTest(relay)) = func() func() {
		begun.Add(1)
		return func() { ended <- struct{}{} }
	}
	testserver.SubscribeRelay(t, relay)

	window := polls.Now().Add(core.EventStreamRelayWindowForTest(relay))
	polls.awaitNoStatement(t, "the coalescing window of the read the relay's LISTEN woke")
	polls.AwaitArmedAt(t, "the coalescing window of the read the relay's LISTEN woke", window)
	refused.Refusing.Store(true)
	polls.Set(window)
	retry := window.Add(core.EventRelayRetryForTest)
	polls.AwaitArmedAt(t, "the relay's retry of the read its pool refused", retry)
	refused.Refusing.Store(false)
	if reads, done := begun.Load(), len(ended); reads != 1 || done != 0 {
		t.Fatalf("with its retry armed the relay has begun %d reads and ended %d, want the one read that failed, still waiting for its retry", reads, done)
	}
	if armed := held.Armed(); len(armed) != 0 {
		t.Fatalf("the relay's server's own clock has %v armed, want nothing: the relay's retry runs on the relay's clock", armed)
	}

	polls.moveTo(t, "the relay's retry of the read its pool refused", retry)
	testwait.Receive(t, "the end of the relay's read, read again once the fake reached its retry", ended)
	if reads := begun.Load(); reads != 1 {
		t.Fatalf("the relay began %d reads, want the one it read again after its retry", reads)
	}
}

// TestTheEventFeedHeadWaitsOnThePollClockAndGivesUpAtItsBound: a process that has proven no
// horizon, on a database whose event insert, open since before its every mark, keeps each mark
// from counting and no horizon is persisted, has no event_head to answer at once
// (eventFeedHead). It marks again after each wait of its backoff (eventFeedHeadBackoff), 10 ms
// doubling to 250 ms, on the server's poll clock (Deps.PollClock), a fake the test moves to each
// wait as it is armed, and answers ErrEventHeadUnproven once eventFeedHeadWait has passed on that
// clock: 10, 20, 40, 80 and 160 ms, then 250 ms seven times, the last of which ends past the two
// seconds. So a wrong base, cap or bound fails it. A context that ends during a wait answers its
// error.
func TestTheEventFeedHeadWaitsOnThePollClockAndGivesUpAtItsBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.HoldEventWrite(t, database)
	polls := clocktest.New(time.Now())
	served := testserver.DirectServer(core.Deps{Store: database, PollClock: polls})
	type answer struct {
		head int64
		err  error
	}
	head := func(ctx context.Context) <-chan answer {
		answered := make(chan answer, 1)
		go func() {
			head, err := api.ServerEventFeedHeadForTest(served, ctx)
			answered <- answer{head: head, err: err}
		}()
		return answered
	}

	const ms = time.Millisecond
	want := []time.Duration{10 * ms, 20 * ms, 40 * ms, 80 * ms, 160 * ms, 250 * ms, 250 * ms, 250 * ms, 250 * ms, 250 * ms, 250 * ms, 250 * ms}
	type headStep struct {
		armed    []time.Time
		answered *answer
	}
	answered := head(t.Context())
	var waits []time.Duration
	var got answer
	for {
		step := testwait.Until(t, "the event feed head's next wait on the fake, or its answer", func() (headStep, bool) {
			select {
			case got := <-answered:
				return headStep{answered: &got}, true
			default:
			}
			armed := polls.Armed()
			return headStep{armed: armed}, len(armed) > 0
		})
		if step.answered != nil {
			got = *step.answered
			break
		}
		if waits = append(waits, step.armed[0].Sub(polls.Now())); len(waits) > len(want) {
			t.Fatalf("the event feed head waited %v and armed another wait, want it to give up after %v", waits, want)
		}
		polls.Set(step.armed[0])
	}
	if !slices.Equal(waits, want) {
		t.Errorf("the event feed head waited %v before it gave up, want %v", waits, want)
	}
	if !errors.Is(got.err, api.ErrEventHeadUnproven) || got.head != 0 {
		t.Errorf("the event feed head answered %d and %v past its bound, want 0 and ErrEventHeadUnproven", got.head, got.err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	answered = head(ctx)
	polls.AwaitArmedAt(t, "the first wait of an event feed head whose context the test ends", polls.Now().Add(10*ms))
	cancel()
	if got := testwait.Receive(t, "the answer of the event feed head whose context ended", answered); !errors.Is(got.err, context.Canceled) || got.head != 0 {
		t.Errorf("the event feed head whose context ended during its wait answered %d and %v, want 0 and context.Canceled", got.head, got.err)
	}
}
