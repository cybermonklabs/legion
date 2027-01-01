//go:build testhooks

package conversations_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func hubSubs(hub *core.DeliveryHubForTest) int {
	core.DeliveryHubMuForTest(hub).Lock()
	defer core.DeliveryHubMuForTest(hub).Unlock()
	held := 0
	if core.DeliveryHubGenerationForTest(hub) == nil {
		return 0
	}
	for _, subs := range core.HubGenerationConnsForTest(core.DeliveryHubGenerationForTest(hub)) {
		held += len(subs)
	}
	return held
}

func sendMarker(t *testing.T, client *testserver.SocketClient) {
	t.Helper()
	client.Send(t, access.LiveUnsubscribe{Type: "unsubscribe"})
	client.Refusal(t, "", "INVALID_FRAME")
}

func TestASubscriptionPastTheCapIsRefused(t *testing.T) {
	t.Parallel()
	events := testserver.NewFakeLiveKind(0, 0)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{LiveKinds: map[string]core.LiveKindForTest{access.LiveEventsViewForTest: events.Kind(true)}}, nil)
	apitest.SeedLegionProjects(t, rig.Handler, "HUB")
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))

	const boards = 4
	var refused []string
	for n := range boards {
		sub := "d" + strconv.Itoa(n)
		refused = append(refused, sub)
		client.Send(t, testserver.DeliverySubscribe(sub, testserver.LegionView("HUB")))
	}
	running := map[string]*testserver.FakeLiveSubscription{}
	for n := range contracts.LiveSocketMaxSubscriptions - boards {
		client.Send(t, testserver.LiveSubscribe("e"+strconv.Itoa(n), testserver.EventsView(), ""))
		started := events.Next(t, "events subscription "+strconv.Itoa(n))
		running[started.Sub] = started
	}
	client.Refusals(t, "LEGION_NOT_CONFIGURED", refused...)

	client.Send(t, testserver.DeliverySubscribe("over-d", testserver.LegionView("HUB")))
	client.Refusal(t, "over-d", "TOO_MANY_SUBSCRIPTIONS")
	client.Send(t, testserver.LiveSubscribe("over-e", testserver.EventsView(), ""))
	client.Refusal(t, "over-e", "TOO_MANY_SUBSCRIPTIONS")
	sendMarker(t, client)
	events.None(t, "a subscribe past the cap")
	if held := hubSubs(api.ServerDeliveryHubForTest(rig.Served)); held != boards {
		t.Fatalf("the hub holds %d subscriptions, want the %d under the cap", held, boards)
	}

	client.Send(t, testserver.LiveSubscribe("e0", testserver.EventsView(), ""))
	events.Next(t, "e0's replacement")
	if err := running["e0"].Ended(t); !errors.Is(err, context.Canceled) && err != nil {
		t.Fatalf("the replaced e0 ended with %v", err)
	}

	client.Send(t, access.LiveUnsubscribe{Type: "unsubscribe", Sub: "e1"})
	running["e1"].Ended(t)
	client.Send(t, testserver.LiveSubscribe("over-e", testserver.EventsView(), ""))
	events.Next(t, "over-e, once e1 left")
	client.Send(t, testserver.DeliverySubscribe("over-d", testserver.LegionView("HUB")))
	client.Refusal(t, "over-d", "TOO_MANY_SUBSCRIPTIONS")
}

func TestARepeatedSubReplacesAnotherKind(t *testing.T) {
	t.Parallel()
	events := testserver.NewFakeLiveKind(-1, 512)
	held := &testserver.HeldWrites{}
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held(),
		LiveKinds: map[string]core.LiveKindForTest{access.LiveEventsViewForTest: events.Kind(true)},
	}, held.Listen)
	recomputes := observeHubRecomputes(api.ServerDeliveryHubForTest(rig.Served))
	apitest.SeedLegionProjects(t, rig.Handler, "HUB")
	client := rig.OpenBuild(t, gws.DefaultDialer, "dev", apitest.AsUser("alice"))

	held.Hold(t)
	client.Send(t, testserver.LiveSubscribe("x", testserver.EventsView(), ""))
	first := events.Next(t, "x's events subscription")
	socket := rig.Sockets(t, 1)[0]
	held.WaitHeld(t, socket)

	client.Send(t, testserver.DeliverySubscribe("x", testserver.LegionView("HUB")))
	if err := first.Ended(t); !errors.Is(err, context.Canceled) {
		t.Fatalf("the replaced events subscription's SendWait answered %v, want its context's end", err)
	}
	recomputes.awaitQueued(t, "the hub answers x", socket, 1)
	if len((*core.LiveSocketStreamForTest(socket))) == 0 {
		t.Fatal("no frame of x's was left on the stream queue for the answer to overtake")
	}
	held.Release()
	client.Read()
	for {
		frame := testserver.DecodeSocketFrame(t, client.Take(t, "the hub's answer for x"))
		if refusal, ok := frame.(dispatchwire.LiveError); ok {
			if refusal.Sub != "x" || refusal.Code != "LEGION_NOT_CONFIGURED" {
				t.Fatalf("refusal = %+v, want LEGION_NOT_CONFIGURED for x", refusal)
			}
			break
		}
	}
	apitest.WaitUntil(t, "the writer takes x's last frames off the stream queue", func() bool { return len((*core.LiveSocketStreamForTest(socket))) == 0 })
	sendMarker(t, client)
	if held := hubSubs(api.ServerDeliveryHubForTest(rig.Served)); held != 1 {
		t.Fatalf("the hub holds %d subscriptions, want x's", held)
	}

	client.Send(t, testserver.LiveSubscribe("x", testserver.EventsView(), ""))
	second := events.Next(t, "x's second events subscription")
	client.Event(t, "x")
	if held := hubSubs(api.ServerDeliveryHubForTest(rig.Served)); held != 0 {
		t.Fatalf("the hub holds %d subscriptions once an events subscription took x's place, want none", held)
	}

	client.Send(t, testserver.LiveSubscribe("x", testserver.EventsView(), ""))
	events.Next(t, "x's third events subscription")
	if err := second.Ended(t); !errors.Is(err, context.Canceled) {
		t.Fatalf("the replaced events subscription's SendWait answered %v, want its context's end", err)
	}
	if stops := second.Stops.Load(); stops != 1 {
		t.Fatalf("the replaced events subscription was stopped %d times, want once", stops)
	}
}

func TestAReplacedLegionViewsAnswerGoesOutBeforeItsReplacementsFrames(t *testing.T) {
	t.Parallel()
	const rounds = 40
	events := testserver.NewFakeLiveKind(1, 0)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		LiveKinds:           map[string]core.LiveKindForTest{access.LiveEventsViewForTest: events.Kind(true)},
		LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held(),
	}, nil)
	recomputes := observeHubRecomputes(api.ServerDeliveryHubForTest(rig.Served))
	writer := newIdleWriterHold(t)
	(*api.ServerLiveWriterBeforePickForTest(rig.Served)) = writer.beforePick
	writer.holdNext()
	apitest.SeedLegionProjects(t, rig.Handler, "HUB")
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	socket := rig.Sockets(t, 1)[0]
	writer.WaitHeld(t)

	client.Send(t, testserver.DeliverySubscribe("kept", testserver.LegionView("HUB")))
	recomputes.awaitQueued(t, "the hub answers kept", socket, 1)
	writer.holdNext()
	writer.Release()
	writer.WaitHeld(t)
	client.Refusal(t, "kept", "LEGION_NOT_CONFIGURED")

	for round := range rounds {
		sub := "x" + strconv.Itoa(round)
		client.Send(t, testserver.DeliverySubscribe(sub, testserver.LegionView("HUB")))
		recomputes.awaitQueued(t, "the hub answers "+sub, socket, 1)
		client.Send(t, testserver.LiveSubscribe(sub, testserver.EventsView(), ""))
		running := events.Next(t, sub+"'s events subscription")
		testwait.Receive(t, sub+"'s first event on the stream", running.FirstQueued)
		if streamed := len((*core.LiveSocketStreamForTest(socket))); streamed != 1 {
			t.Fatalf("round %d: the stream holds %d frames once %s's events subscription queued its first event, want that event alone", round, streamed, sub)
		}
		if queued := len(core.LiveSocketQueueForTest(socket)); queued != 1 {
			t.Fatalf("round %d: the hub's queue holds %d frames when the writer picks, want its answer to %s", round, queued, sub)
		}

		writer.holdNext()
		writer.Release()
		writer.WaitHeld(t)
		first := client.Next(t, "the first frame for "+sub)
		if event, ok := first.(core.LiveEventFrame); ok {
			t.Fatalf("round %d: the first event of the events subscription that took %s (%+v) went out before the hub's answer to the Legion view it replaced", round, sub, event)
		}
		if refusal, ok := first.(dispatchwire.LiveError); !ok || refusal.Sub != sub || refusal.Code != "LEGION_NOT_CONFIGURED" {
			t.Fatalf("round %d: the first frame for %s = %+v, want LEGION_NOT_CONFIGURED", round, sub, first)
		}
		client.Event(t, sub)
		client.Send(t, access.LiveUnsubscribe{Type: "unsubscribe", Sub: sub})
		running.Ended(t)
	}
	if took := writer.streamFirst.Load(); took == 0 {
		t.Fatalf("in none of %d rounds did the writer's pick take the replacement's event ahead of the hub's answer", rounds)
	} else {
		t.Logf("the writer's pick took the replacement's event ahead of the hub's answer in %d of %d rounds", took, rounds)
	}
}

type idleWriterHold struct {
	armed       atomic.Bool
	held        chan struct{}
	resume      chan struct{}
	done        chan struct{}
	streamFirst atomic.Int32
}

func newIdleWriterHold(t *testing.T) *idleWriterHold {
	writer := &idleWriterHold{held: make(chan struct{}), resume: make(chan struct{}), done: make(chan struct{})}
	testcleanup.Add(t, func() { close(writer.done) })
	return writer
}

func (writer *idleWriterHold) beforePick(socket *core.LiveSocketForTest, takesStream bool) {
	if !takesStream && len((*core.LiveSocketStreamForTest(socket))) == 0 && len(core.LiveSocketQueueForTest(socket)) > 0 {
		writer.streamFirst.Add(1)
	}
	if !takesStream || len((*core.LiveSocketStreamForTest(socket))) > 0 || !writer.armed.CompareAndSwap(true, false) {
		return
	}
	select {
	case writer.held <- struct{}{}:
	case <-writer.done:
		return
	}
	select {
	case <-writer.resume:
	case <-writer.done:
	}
}

func (writer *idleWriterHold) holdNext() { writer.armed.Store(true) }

func (writer *idleWriterHold) WaitHeld(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the writer held at a look that found nothing waiting", writer.held)
}

func (writer *idleWriterHold) Release() { writer.resume <- struct{}{} }

type hubRecomputes struct {
	mu    sync.Mutex
	ended chan struct{}
}

func observeHubRecomputes(hub *core.DeliveryHubForTest) *hubRecomputes {
	recomputes := &hubRecomputes{ended: make(chan struct{})}
	(*core.DeliveryHubObserveForTest(hub)) = func(note core.DeliveryHubNoteForTest) {
		if core.DeliveryHubNoteWhatForTest(&note) != "recompute end" {
			return
		}
		recomputes.mu.Lock()
		defer recomputes.mu.Unlock()
		close(recomputes.ended)
		recomputes.ended = make(chan struct{})
	}
	return recomputes
}

func (recomputes *hubRecomputes) awaitQueued(t *testing.T, what string, socket *core.LiveSocketForTest, n int) {
	t.Helper()
	testwait.UntilChanged(t, what, func() (int, bool, <-chan struct{}) {
		recomputes.mu.Lock()
		ended := recomputes.ended
		recomputes.mu.Unlock()
		queued := len(core.LiveSocketQueueForTest(socket))
		return queued, queued == n, ended
	})
}

func TestAResumeOfTheWrongShapeIsAnInvalidFrame(t *testing.T) {
	t.Parallel()
	events := testserver.NewFakeLiveKind(0, 0)
	agent := testserver.NewFakeLiveKind(0, 0)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{LiveKinds: map[string]core.LiveKindForTest{
		access.LiveEventsViewForTest: events.Kind(true),
		access.LiveAgentViewForTest:  agent.Kind(false),
	}}, nil)
	apitest.SeedLegionProjects(t, rig.Handler, "HUB")
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	const session = "6f1c5b1e-8a3c-4b7e-9a51-0d2f3c4b5a69"
	legionResume := `{"seq":"0","revs":{"items":{},"maps":{},"counts":{},"fields":{}}}`
	eventsResume := `{"since":"7"}`
	board := core.LiveView{DeliveryLiveView: testserver.LegionView("HUB")}

	for _, test := range []struct {
		name  string
		frame access.LiveSubscribe
	}{
		{"an events resume on a Legion view", testserver.LiveSubscribe("a", board, eventsResume)},
		{"a Legion resume on an events view", testserver.LiveSubscribe("b", testserver.EventsView(), legionResume)},
		{"an events resume on an agent view", testserver.LiveSubscribe("c", testserver.AgentView(session), eventsResume)},
		{"a Legion resume on an agent view", testserver.LiveSubscribe("d", testserver.AgentView(session), legionResume)},
		{"a resume that is not an object", testserver.LiveSubscribe("e", testserver.EventsView(), `"7"`)},
	} {
		client.Send(t, test.frame)
		client.Refusal(t, test.frame.Sub, "INVALID_FRAME")
	}
	sendMarker(t, client)
	events.None(t, "an events view with a resume of another shape")
	agent.None(t, "an agent view with a resume")
	if held := hubSubs(api.ServerDeliveryHubForTest(rig.Served)); held != 0 {
		t.Fatalf("the hub holds %d subscriptions after a Legion view with an events resume", held)
	}

	client.Send(t, testserver.LiveSubscribe("f", testserver.EventsView(), eventsResume))
	if started := events.Next(t, "an events view with its resume"); started.Resume == nil || started.Resume.Since != "7" {
		t.Fatalf("the events subscription started with resume %+v, want since 7", started.Resume)
	}
	client.Send(t, testserver.LiveSubscribe("g", testserver.AgentView(session), ""))
	if started := agent.Next(t, "an agent view"); started.Resume != nil || started.View.SessionID == nil || *started.View.SessionID != session {
		t.Fatalf("the agent subscription started with resume %+v and view %+v", started.Resume, started.View)
	}
	client.SendText(t, []byte(`{"type":"subscribe","sub":"h","view":{"kind":"agent","session_id":"`+session+`"},"resume":null}`))
	agent.Next(t, "an agent view with a null resume")
	client.Send(t, testserver.LiveSubscribe("i", board, legionResume))
	client.Refusal(t, "i", "LEGION_NOT_CONFIGURED")
}

// If this test fails because it is brittle, delete it.
func TestASubscriptionKnowsWhichScopesItsCallerHolds(t *testing.T) {
	t.Parallel()
	events := testserver.NewFakeLiveKind(0, 0)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{LiveKinds: map[string]core.LiveKindForTest{access.LiveEventsViewForTest: events.Kind(true)}}, nil)
	for name, test := range map[string]struct {
		build       string
		header      http.Header
		holdsPerson bool
	}{
		"a person signed in":      {"dev", apitest.AsUser("alice"), true},
		"the deployment's bearer": {"", apitest.WithBearer("agent-token"), false},
	} {
		client := rig.DialBuild(t, test.build, test.header)
		client.Send(t, testserver.LiveSubscribe("e", testserver.EventsView(), ""))
		if started := events.Next(t, name+"'s events subscription"); started.HoldsPerson != test.holdsPerson {
			t.Errorf("%s: the subscription's stream says Holds(person) = %t, want %t", name, started.HoldsPerson, test.holdsPerson)
		}
	}
}

func TestASlowStreamWaitsAndNeverClosesTheSocket(t *testing.T) {
	t.Parallel()
	const frames = 400
	events := testserver.NewFakeLiveKind(frames, 512)
	held := &testserver.HeldWrites{}
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held(),
		LiveKinds: map[string]core.LiveKindForTest{access.LiveEventsViewForTest: events.Kind(true)},
	}, held.Listen)
	client := rig.OpenBuild(t, gws.DefaultDialer, "dev", apitest.AsUser("alice"))
	held.Hold(t)
	client.Send(t, testserver.LiveSubscribe("slow", testserver.EventsView(), ""))
	running := events.Next(t, "the slow events subscription")
	goroutine := testwait.Receive(t, "the slow subscription's goroutine id", running.Goroutine)
	socket := rig.Sockets(t, 1)[0]
	held.WaitHeld(t, socket)

	holds := 1 + int64(cap((*core.LiveSocketStreamForTest(socket))))
	apitest.AwaitParked(t, "the slow subscription's goroutine", goroutine, "select", "core.(*LiveSubscriptionStream).SendWait", func() string {
		select {
		case <-running.Done:
			return fmt.Sprintf("the slow subscription's goroutine returned, SendWait answering %v, where it was to wait for room", running.Err)
		default:
		}
		if sent := running.Sent.Load(); sent > holds {
			return fmt.Sprintf("the subscription queued %d frames while the page read nothing, past the %d the held writer and the stream queue hold: it never waited", sent, holds)
		}
		return ""
	})
	if sent := running.Sent.Load(); sent > holds {
		t.Fatalf("the subscription queued %d frames while the page read nothing, past the %d the held writer and the stream queue hold: it never waited", sent, holds)
	} else if sent < holds {
		t.Fatalf("the subscription waited for room having queued %d frames, short of the %d the held writer and the stream queue hold", sent, holds)
	}
	if core.LiveSocketOverflowedForTest(socket) {
		t.Fatal("a full stream queue overflowed the socket")
	}

	client.Read()
	held.Release()
	for n := 1; n <= frames; n++ {
		if event := client.Event(t, "slow"); event.ID != strconv.Itoa(n) {
			t.Fatalf("event %s arrived where %d was due", event.ID, n)
		}
	}
	if !client.Open() {
		t.Fatalf("the socket ended: %v", client.Err)
	}
	if sent := running.Sent.Load(); sent != frames {
		t.Fatalf("the subscription sent %d frames, want %d", sent, frames)
	}
}

func TestSendWaitReturnsWhenItsSubscriptionStops(t *testing.T) {
	t.Parallel()
	t.Run("the page unsubscribes", func(t *testing.T) {
		events := testserver.NewFakeLiveKind(-1, 512)
		held := &testserver.HeldWrites{}
		rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
			LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held(),
			LiveKinds: map[string]core.LiveKindForTest{access.LiveEventsViewForTest: events.Kind(true)},
		}, held.Listen)
		client := rig.OpenBuild(t, gws.DefaultDialer, "dev", apitest.AsUser("alice"))
		held.Hold(t)
		client.Send(t, testserver.LiveSubscribe("x", testserver.EventsView(), ""))
		running := events.Next(t, "x's events subscription")
		socket := rig.Sockets(t, 1)[0]
		held.WaitHeld(t, socket)

		client.Send(t, access.LiveUnsubscribe{Type: "unsubscribe", Sub: "x"})
		if err := running.Ended(t); !errors.Is(err, context.Canceled) {
			t.Fatalf("SendWait answered %v once x was unsubscribed, want its context's end", err)
		}
	})

	t.Run("its context ends", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			stream := core.NewLiveSubscriptionStreamForTest(core.LiveSubscriptionStreamFieldsForTest{Socket: core.NewLiveSocketForTest2(core.LiveSocketFieldsForTest{Stream: make(chan core.LiveStreamFrameForTest, 1), Closed: make(chan struct{})})})
			requireSendWaitWaits(t, stream, context.Background())
			ctx, cancel := context.WithCancel(context.Background())
			returned := sendWaitInBackground(stream, ctx)
			requireNoReturn(t, returned)
			cancel()
			if err := awaitReturn(t, returned); !errors.Is(err, context.Canceled) {
				t.Fatalf("SendWait answered %v once its context ended, want context.Canceled", err)
			}
		})
	})

	t.Run("the socket ends", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			socket := access.NewLiveSocketForTest(context.Background(), nil, nil, nil)
			(*core.LiveSocketStreamForTest(socket)) = make(chan core.LiveStreamFrameForTest, 1)
			stream := core.NewLiveSubscriptionStreamForTest(core.LiveSubscriptionStreamFieldsForTest{Socket: socket})
			ctx, cancel := context.WithCancel(core.LiveSocketCtxForTest(socket))
			defer cancel()
			requireSendWaitWaits(t, stream, ctx)
			returned := sendWaitInBackground(stream, ctx)
			requireNoReturn(t, returned)
			core.LiveSocketEndedForTest(socket)
			if err := awaitReturn(t, returned); !errors.Is(err, core.ErrLiveSocketClosedForTest) {
				t.Fatalf("SendWait answered %v once the socket ended, want errLiveSocketClosed", err)
			}
			if ctx.Err() == nil {
				t.Fatal("the socket ended and the subscription's context did not")
			}
			if err := stream.SendWait(ctx, "after the end"); !errors.Is(err, core.ErrLiveSocketClosedForTest) {
				t.Fatalf("SendWait after the socket ended answered %v, want errLiveSocketClosed", err)
			}
		})
	})
}

func requireSendWaitWaits(t testing.TB, stream *core.LiveSubscriptionStreamForTest, ctx context.Context) {
	t.Helper()
	if err := stream.SendWait(ctx, "fills the queue"); err != nil {
		t.Fatalf("SendWait with room answered %v", err)
	}
}

func sendWaitInBackground(stream *core.LiveSubscriptionStreamForTest, ctx context.Context) <-chan error {
	returned := make(chan error, 1)
	go func() { returned <- stream.SendWait(ctx, "waits for room") }()
	return returned
}

const sendWaitIdleWhy = "SendWait arms no timer of its own, and the socket's timer that ends a full stream queue is the " +
	"writer's write deadline, liveSocketWriteWait: a page that reads nothing holds the queue full until a write gives up " +
	"there and the socket ends. A SendWait that gave up at a timer of its own up to that wait would end a slow page's " +
	"subscription while its socket lives, and twice that wait outlasts such a timer"

func requireNoReturn(t testing.TB, returned <-chan error) {
	t.Helper()
	testwait.Idle(t, 2*core.LiveSocketWriteWaitForTest, sendWaitIdleWhy)
	select {
	case err := <-returned:
		t.Fatalf("SendWait returned %v with no room in the queue", err)
	default:
	}
}

func awaitReturn(t testing.TB, returned <-chan error) error {
	t.Helper()
	synctest.Wait()
	select {
	case err := <-returned:
		return err
	default:
		t.Fatal("SendWait had not returned once every other goroutine of the bubble was blocked")
		return nil
	}
}
