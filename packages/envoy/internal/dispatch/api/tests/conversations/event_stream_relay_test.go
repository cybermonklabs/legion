//go:build testhooks

package conversations_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events/relaytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/horizontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func secondProcessHandler(t *testing.T, database *store.Store) http.Handler {
	t.Helper()
	handler, _ := secondProcess(t, database)
	return handler
}

func secondProcess(t *testing.T, database *store.Store) (http.Handler, *events.EventStreamRelay) {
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

func newRelayClock(t *testing.T, relay *events.EventStreamRelay, on *store.Store) *relaytest.Clock {
	t.Helper()
	database := on.Pool.Config().ConnConfig.Database
	if slices.ContainsFunc(testserver.QuietServersOn(database), func(quiet *testserver.QuietServer) bool { return quiet.Relaying.Load() }) {
		t.Fatalf("an outbox runs beside a server on %s, the database this relay reads on a fake clock: its update of each event it publishes holds the relay's horizon back with no notification, so the relay waits for a fallback re-read that this clock never reaches; build the server without testServerOptions.relay (newRelayClock says why)", database)
	}
	c := relaytest.NewClock()
	relay.ClockForTest(c)
	return c
}

func relayStartsRead(relay *events.EventStreamRelay) int { return relay.StateForTest().StartsRead }

func TestTheServersHorizonTakesNoSharedConnectionWhileAnEventWriteIsOpen(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.HoldEventWrite(t, database)
	served := testserver.DirectServer(core.Deps{Store: database})
	before := apitest.Acquires(database)
	if _, err := served.Horizon().Safe(t.Context()); err != nil {
		t.Fatalf("observe the horizon while an event write is open: %v", err)
	}
	if got := apitest.Acquires(database); got != before {
		t.Fatalf("the server's horizon took %d shared-pool connections while an event write was open, want none", got-before)
	}
}

func TestTheEventStreamRelayUsesTheServersLogger(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Logger: logger})
	testserver.SubscribeRelay(t, (*api.ServerEventRelayForTest(served)))
	testwait.Until(t, "the event stream relay's lag line on the server's logger", func() (string, bool) {
		output := logged.String()
		return output, strings.Contains(output, events.RelayLagMeasurement)
	})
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

	subscription, err := relay.Subscribe(t.Context(), access.LiveEventsBufferForTest)
	if err == nil {
		subscription.Cancel()
		t.Fatal("a subscribe after the server stopped admission was served; want it refused SHUTTING_DOWN")
	}
	var refusal *apicode.Refused
	if !errors.As(err, &refusal) || refusal.Code != apicode.ShuttingDown {
		t.Fatalf("a subscribe after the server stopped admission answered %v; want SHUTTING_DOWN", err)
	}
	if state := relay.StateForTest(); state.Running || state.Starting || state.StartsRead != 0 {
		t.Fatal("the refused subscribe began a generation of the relay; want none started")
	}
	if dialed := len(dials.Dialed()); dialed != 0 {
		t.Fatalf("the relay dialed %d listener connections for a refused subscribe, want none", dialed)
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

// TestEventLogResetClearsTheRelaysHorizon: a reset log hands out ids from 1 again, far below the
// horizon the relay read the old log through (this test truncates the log with `restart identity`;
// e2e/reset.ts deletes its rows and restarts its ids between browser scenarios). The horizon is
// forgotten at its first observation of the new log. The relay takes its new cursor under one proven
// afresh, ends every subscription open across the reset as it always has, and serves the new log to
// the subscriptions made after it.
//
// The refill here commits out of id order on process A -- id a still open, id b > a committed --
// and the page's socket is on process B. Were it not forgotten, B's horizon would stand at the old
// log's head, above every new id, so its relay would take the new log's b for its cursor at once
// while a is open, and a subscription made after that reset would never be sent a when it commits,
// only the event after it. With the horizon forgotten, the relay's new cursor waits for a to end. A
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
		case access.LiveEnded:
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
// again events.EventRelayRetry later, and that wait runs on the relay's clock, not on the server's.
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
	lifetime, stop := context.WithCancel(t.Context())
	relay := api.NewEventStreamRelayForTest(testserver.DirectServer(deps), lifetime)
	polls := newRelayClock(t, relay, database)
	testcleanup.Add(t, func() {
		stop()
		testwait.Returns(t, "the relay's generation goroutines (its listener and its run) to return once its lifetime ended", relay.Wait)
	})
	var begun atomic.Int32
	ended := make(chan struct{}, 16)
	relay.AroundReadForTest(func() func() {
		begun.Add(1)
		return func() { ended <- struct{}{} }
	})
	testserver.SubscribeRelay(t, relay)

	window := polls.Now().Add(relay.WindowForTest())
	polls.AwaitNoStatement(t, "the coalescing window of the read the relay's LISTEN woke")
	polls.AwaitArmedAt(t, "the coalescing window of the read the relay's LISTEN woke", window)
	refused.Refusing.Store(true)
	polls.Set(window)
	retry := window.Add(events.EventRelayRetry)
	polls.AwaitArmedAt(t, "the relay's retry of the read its pool refused", retry)
	refused.Refusing.Store(false)
	if reads, done := begun.Load(), len(ended); reads != 1 || done != 0 {
		t.Fatalf("with its retry armed the relay has begun %d reads and ended %d, want the one read that failed, still waiting for its retry", reads, done)
	}
	if armed := held.Armed(); len(armed) != 0 {
		t.Fatalf("the relay's server's own clock has %v armed, want nothing: the relay's retry runs on the relay's clock", armed)
	}

	polls.MoveTo(t, "the relay's retry of the read its pool refused", retry)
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
	if !errors.Is(got.err, access.ErrEventHeadUnproven) || got.head != 0 {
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

func TestACommitOfThreePagesTakesThreeReadAheadStatements(t *testing.T) {
	t.Parallel()
	const count = 2*core.MaxEventReplay + 501
	database := storetest.Open(t)
	sent := &storetest.SentStatements{}
	lifetime, stop := context.WithCancel(t.Context())
	relay := api.NewEventStreamRelayForTest(testserver.DirectServer(core.Deps{Store: storetest.SentStore(t, database, sent)}), lifetime)
	registry := metrics.New()
	relay.Count(registry)
	fake := newRelayClock(t, relay, database)
	reads := reportRelayReads(relay)
	begin, orderedEnd := make(chan struct{}), make(chan int, 1)
	relay.AroundReadForTest(func() func() {
		select {
		case <-begin:
		case <-lifetime.Done():
		}
		return func() { orderedEnd <- sent.StatementCount() }
	})
	testcleanup.Add(t, func() {
		stop()
		testwait.Returns(t, "the relay's goroutines to return once its lifetime ended", relay.Wait)
	})
	feed, err := relay.SubscribeCommitted(t.Context(), 4096)
	if err != nil {
		t.Fatalf("subscribe to the relay's committed events: %v", err)
	}
	testcleanup.Add(t, feed.Cancel)
	counters := []string{"envoy_dispatch_list_read_ahead_turns_total", "envoy_dispatch_list_read_ahead_statements_total"}
	read := func(name string) int64 {
		t.Helper()
		for line := range strings.SplitSeq(string(registry.Text(name)), "\n") {
			if value, found := strings.CutPrefix(line, name+" "); found {
				total, err := strconv.ParseInt(value, 10, 64)
				if err != nil {
					t.Fatalf("read %s from %q: %v", name, line, err)
				}
				return total
			}
		}
		return 0
	}
	requireAhead := func(turn string, rows ...int) {
		t.Helper()
		before := map[string]int64{}
		for _, name := range counters {
			before[name] = read(name)
		}
		untilOn(t, fake, "the ordered feed to begin "+turn, func() bool {
			select {
			case begin <- struct{}{}:
				return true
			default:
				return false
			}
		})
		from := testwait.Receive(t, "the end of the ordered read of "+turn, orderedEnd)
		testwait.Receive(t, "the end of "+turn, reads)
		untilOn(t, fake, "the end of the read ahead of "+turn, func() bool { return !relay.StateForTest().ReadingAhead })
		var got []int
		for _, statement := range sent.StatementsSince(from) {
			if statement.SQL != storetest.PoolPing && !statement.ConnectHook() {
				got = append(got, statement.Rows)
			}
		}
		if !slices.Equal(got, rows) {
			t.Errorf("the read ahead of %s sent PostgreSQL statements that answered %v rows, want %v", turn, got, rows)
		}
		for _, name := range counters {
			if rose := read(name) - before[name]; rose != int64(len(rows)) {
				t.Errorf("%s rose by %d in %s, want %d", name, rose, turn, len(rows))
			}
		}
	}
	const identityAlone = 1
	requireAhead("the catch-up after the relay's LISTEN", identityAlone)

	apitest.HoldEventWrite(t, database)
	low := apitest.EventHead(t, database) + 1
	apitest.SeedExec(t, database, "one commit of three pages of events", `
		insert into events (seq, type, actor, payload, notify)
		select 0, 'seeded', '{"kind":"user","id":"alice"}', '{}', false from generate_series(1, $1::int)
	`, count)
	requireAhead("the commit's turn", core.MaxEventReplay, core.MaxEventReplay, 501)
	requireAhead("the turn that looks at the open write's gap again")
	apitest.SeedExec(t, database, "a notification with no event", `select pg_notify($1, '')`, events.EventsChannel)
	requireAhead("a notification's turn with no new event", identityAlone)
	if blind := sent.Blind(); len(blind) > 0 {
		t.Errorf("the relay's connections were not read whole: %q", blind)
	}

	received := map[int64]int{}
	for len(feed.Events) > 0 {
		event, open := <-feed.Events
		if !open {
			t.Fatal("the feed of committed events closed")
		}
		received[event.ID]++
	}
	for id, times := range received {
		if times != 1 || id <= low {
			t.Errorf("event %d came %d times, want once and above the open write's %d", id, times, low)
		}
	}
	if len(received) != count {
		t.Errorf("%d events came, want the commit's %d", len(received), count)
	}
}
