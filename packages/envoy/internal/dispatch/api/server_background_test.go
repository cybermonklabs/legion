package api

import (
	"net/http"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// The background wait holds for the work a request left running past its client (detached): a
// broadcast's remaining deliveries, a keyed write's handler. Production shutdown calls it before
// it closes the database pool, so a wait that skipped them would close the pool under a worker
// still writing.
//
// A server with no Store dials nothing and reads nothing (register): all it runs is the mention
// sender's claim refresh and the worker the row detaches, each on a goroutine it starts itself. So
// the row runs in a testing/synctest bubble, and the absence is proven on the bubble's clock.
func TestTheBackgroundWaitHoldsForWorkARequestLeftRunning(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served := register(http.NewServeMux(), t.Context(), Deps{})
		started, release := make(chan struct{}), make(chan struct{})
		served.detached.Go(func() {
			close(started)
			<-release
		})
		testwait.Receive(t, "the detached worker to start", started)

		waited := make(chan struct{})
		go func() {
			defer close(waited)
			served.waitBackground()
		}()
		testwait.Idle(t, contracts.IdempotencyRunLimit+keyedBookkeeping, "a keyed handler's run past its client is detached work that "+
			"IdempotencyRunLimit ends, and the release of its key after that limit runs up to keyedBookkeeping more "+
			"(keyedWrites, releaseRequestKey): a background wait that gave up at a bound of its own inside that span "+
			"would return under a run still inside its limits, and shutdown would close the pool under it")
		select {
		case <-waited:
			t.Fatal("the background wait returned while a detached worker was still running")
		default:
		}
		close(release)
		synctest.Wait()
		select {
		case <-waited:
		default:
			t.Fatal("the background wait had not returned once the detached worker ended and every other goroutine of the bubble was blocked")
		}
	})
}

// The background wait holds for every live socket's handler, and so every subscription it ran,
// until the socket ends: production shutdown waits for it before it closes the database pool,
// which a subscription still reading would otherwise lose under it.
func TestTheBackgroundWaitHoldsForAnOpenLiveSocket(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	client := rig.dialBuild(t, "dev", asUser("alice"))
	rig.sockets(t, 1)

	waited := backgroundWaitBlockedIn(t, rig.served, "api.(*liveSocketSet).wait", "a live socket's handler was still running")
	_ = client.conn.Close()
	testwait.Receive(t, "the background wait's return once the live socket closed", waited)
}

// The background wait holds for the event stream relay while an events subscription reads it, and
// returns once that subscription leaves: the relay's generation stops with its last subscriber,
// so nothing of it is left for the lifetime to end.
func TestTheBackgroundWaitHoldsForTheEventStreamRelay(t *testing.T) {
	t.Parallel()
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	ctx, err := poolguard.ForConcurrentRead(poolguard.WithTransactionTracking(t.Context()))
	if err != nil {
		t.Fatalf("mark the subscription's context for the pool: %v", err)
	}
	stream := newGatedStream()
	close(stream.gate)
	running := served.startEventsSubscription(ctx, stream, "feed", nil)
	testcleanup.Add(t, func() {
		testwait.Returns(t, "the events subscription's goroutine to return once stopped", running.stop)
	})
	horizontest.PollInProcess(t, "the subscription subscribes to the relay", database, func() bool {
		return relaySubscribers(served.eventRelay) == 1
	})
	requireBackgroundWaitHoldsUntilTheSubscriberLeaves(t, served, "the event stream relay", "api.(*eventStreamRelay).wait", func() {
		testwait.Returns(t, "the events subscription's goroutine to return once stopped", running.stop)
		waitUntil(t, "the stopped subscription leaves the relay", func() bool {
			return relaySubscribers(served.eventRelay) == 0
		})

	})
}

// The background wait holds for the delivery hub while a view reads it, and returns once that
// view closes: the hub's generation stops with its last view.
func TestTheBackgroundWaitHoldsForTheDeliveryHub(t *testing.T) {
	t.Parallel()
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	seedHubSettings(t, database)
	conn := newFakeLiveConn()
	if !served.deliveryHub.Subscribe(conn, subscribeFrame("p", presetView(deliveryLiveTimeline, 7, ""))) {
		t.Fatal("the hub refused the view")
	}
	testwait.Receive(t, "the hub's answer to the view", conn.frames)
	requireBackgroundWaitHoldsUntilTheSubscriberLeaves(t, served, "the delivery hub", "api.(*deliveryHub).wait", func() {
		served.deliveryHub.Close(conn)
	})
}

// requireBackgroundWaitHoldsUntilTheSubscriberLeaves requires served's background wait to hold
// while what (the relay or the hub) still runs for an open subscription, which it reads as the
// wait's goroutine parked inside in, the wait for what's goroutines (backgroundWaitBlockedIn), and
// to return once leave has taken that subscription away, without the server's lifetime ending. The
// wait for that return has one bound, the test binary's deadline (testwait.Receive).
func requireBackgroundWaitHoldsUntilTheSubscriberLeaves(t *testing.T, served *server, what, in string, leave func()) {
	t.Helper()
	waited := backgroundWaitBlockedIn(t, served, in, what+" still ran for an open subscription")
	leave()
	testwait.Receive(t, "the background wait's return once "+what+"'s last subscriber left", waited)
}

// backgroundWaitBlockedIn starts served's background wait on a goroutine of its own and answers the
// channel its return closes, once that goroutine is parked in duty.(*Work).Wait (workWaitState)
// inside in: the wait waitBackground makes for the part of the server that still runs,
// (*liveSocketSet).wait for the live sockets' handlers, (*deliveryHub).wait and
// (*eventStreamRelay).wait for the hub's and the relay's goroutines. Parked there, the background
// wait returns only once that counter's count falls to zero, which only the end of every goroutine
// it counts brings, so the goroutine's state is the proof that the wait holds, read rather than
// waited out over a span (waitParkedIn, by the waiting goroutine's own id, so another test's
// background wait is never taken for this one). A background wait that does not wait there returns
// without parking, and the row fails at once, saying what still ran (still).
func backgroundWaitBlockedIn(t *testing.T, served *server, in, still string) <-chan struct{} {
	t.Helper()
	return waitParkedIn(t, "the background wait", served.waitBackground, in, still)
}

// A server with no lifetime is refused where it is built, not left running the hub, the relay and
// every live socket on a context that never ends: each would outlive the process's shutdown, or
// the test that built it, and the background wait would never return once a subscription had
// started the relay.
func TestRegisterRefusesANilLifetime(t *testing.T) {
	t.Parallel()
	defer func() {
		refusal, ok := recover().(string)
		if !ok || !strings.Contains(refusal, "the lifetime parameter is required") {
			t.Fatalf("api.Register with no lifetime panicked with %v, want the refusal naming the parameter", refusal)
		}
	}()
	//nolint:staticcheck // the nil lifetime is what this test passes.
	Register(http.NewServeMux(), nil, Deps{})
	t.Fatal("api.Register with no lifetime returned, want a panic")
}

// A server given a store and no listener pool is refused where it is built: a listener pool it
// declared itself would dial connections that no count of the process's includes (cmd/dispatch's
// listenerConnections).
func TestRegisterRefusesAStoreWithNoListenerPool(t *testing.T) {
	t.Parallel()
	defer func() {
		refusal, ok := recover().(string)
		if !ok || !strings.Contains(refusal, "Deps.Listen is required with a Store") {
			t.Fatalf("api.Register with a store and no listener pool panicked with %v, want the refusal naming Deps.Listen", refusal)
		}
	}()
	Register(http.NewServeMux(), t.Context(), Deps{Store: &store.Store{}})
	t.Fatal("api.Register with a store and no listener pool returned, want a panic")
}
