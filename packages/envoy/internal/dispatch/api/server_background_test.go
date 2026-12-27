package api

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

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

// If this test fails because it is brittle, delete it.
func TestTheBackgroundWaitHoldsForAnOpenLiveSocket(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	client := rig.dialBuild(t, "dev", asUser("alice"))
	rig.sockets(t, 1)

	waited := backgroundWaitBlockedIn(t, rig.served, "api.(*liveSocketSet).wait", "a live socket's handler was still running")
	_ = client.conn.Close()
	testwait.Receive(t, "the background wait's return once the live socket closed", waited)
}

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

func TestTheBackgroundWaitHoldsForAVisibilityRepairItsRequestLeft(t *testing.T) {
	t.Parallel()
	f := newPathFixture(t)
	floor := f.floorAboveTheClock(t, f.served, "PRIV")
	hold := lockstep.HoldOwner(t, f.database, &lockstep.Hold{Name: "PRIV's owner lock"}, store.ProjectOwner("PRIV"))

	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	answered := startResultRequest(f.handler, visibilityAnswerPathNamed(t, "access").request(t, f, "PRIV").WithContext(ctx))
	if early, ok, _ := storetest.AwaitOwnerLockWaiter(t, f.database, "the read's repair of PRIV", answered); ok {
		t.Fatalf("the read answered %d %.400s before its repair waited on PRIV's owner lock, which the test holds", early.Code, early.Body.String())
	}
	leave()
	testwait.Receive(t, "the read to end once its client left", answered)

	ids, waited := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(waited)
		ids <- goroutinetest.ID()
		f.served.waitBackground()
	}()
	id := testwait.Receive(t, "the background wait's goroutine to start", ids)
	awaitParked(t, "the background wait", id, "", "access.(*ServedRevisions).WaitRepairs", func() string {
		select {
		case <-waited:
			return "the background wait returned while PRIV's repair still waited on the owner lock the test holds"
		default:
			return ""
		}
	})

	hold.Release()
	testwait.Receive(t, "the background wait's return once PRIV's repair finished", waited)
	if raised := storetest.VisibilityStateOf(t, f.database, "PRIV").Revision; raised <= floor {
		t.Errorf("PRIV's revision is %d once the background wait returned, want above A's floor %d: the wait returned before the repair committed", raised, floor)
	}
}

func requireBackgroundWaitHoldsUntilTheSubscriberLeaves(t *testing.T, served *server, what, in string, leave func()) {
	t.Helper()
	waited := backgroundWaitBlockedIn(t, served, in, what+" still ran for an open subscription")
	leave()
	testwait.Receive(t, "the background wait's return once "+what+"'s last subscriber left", waited)
}

func backgroundWaitBlockedIn(t *testing.T, served *server, in, still string) <-chan struct{} {
	t.Helper()
	return waitParkedIn(t, "the background wait", served.waitBackground, in, still)
}

func TestRegisterRefusesANilLifetime(t *testing.T) {
	t.Parallel()
	defer func() {
		if refusal := recover(); refusal == nil {
			t.Fatal("api.Register with no lifetime did not panic, want a refusal")
		}
	}()
	//nolint:staticcheck // the nil lifetime is what this test passes.
	Register(http.NewServeMux(), nil, Deps{})
	t.Fatal("api.Register with no lifetime returned, want a panic")
}
