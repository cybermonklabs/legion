//go:build testhooks

package routes_test

import (
	"net/http"
	"testing"
	"testing/synctest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/horizontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func TestTheBackgroundWaitHoldsForWorkARequestLeftRunning(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served := api.RegisterForTest(http.NewServeMux(), t.Context(), core.Deps{})
		started, release := make(chan struct{}), make(chan struct{})
		api.ServerDetachedForTest(served).Go(func() {
			close(started)
			<-release
		})
		testwait.Receive(t, "the detached worker to start", started)

		waited := make(chan struct{})
		go func() {
			defer close(waited)
			api.ServerWaitBackgroundForTest(served)
		}()
		testwait.Idle(t, contracts.IdempotencyRunLimit+core.KeyedBookkeepingForTest, "a keyed handler's run past its client is detached work that "+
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
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	rig.Sockets(t, 1)

	waited := backgroundWaitBlockedIn(t, rig.Served, "core.(*LiveSocketSet).Wait", "a live socket's handler was still running")
	_ = client.Conn.Close()
	testwait.Receive(t, "the background wait's return once the live socket closed", waited)
}

// If this test fails because it is brittle, delete it.
func TestTheBackgroundWaitHoldsForTheEventStreamRelay(t *testing.T) {
	t.Parallel()
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	ctx, err := poolguard.ForConcurrentRead(poolguard.WithTransactionTracking(t.Context()))
	if err != nil {
		t.Fatalf("mark the subscription's context for the pool: %v", err)
	}
	stream := testserver.NewGatedStream()
	close(stream.Gate)
	running := api.ServerStartEventsSubscriptionForTest(served, ctx, stream, "feed", nil)
	testcleanup.Add(t, func() {
		testwait.Returns(t, "the events subscription's goroutine to return once stopped", running.Stop)
	})
	horizontest.PollInProcess(t, "the subscription subscribes to the relay", database, func() bool {
		return testserver.RelaySubscribers((*api.ServerEventRelayForTest(served))) == 1
	})
	requireBackgroundWaitHoldsUntilTheSubscriberLeaves(t, served, "the event stream relay", "events.(*EventStreamRelay).Wait", func() {
		testwait.Returns(t, "the events subscription's goroutine to return once stopped", running.Stop)
		apitest.WaitUntil(t, "the stopped subscription leaves the relay", func() bool {
			return testserver.RelaySubscribers((*api.ServerEventRelayForTest(served))) == 0
		})

	})
}

// If this test fails because it is brittle, delete it.
func TestTheBackgroundWaitHoldsForTheDeliveryHub(t *testing.T) {
	t.Parallel()
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.SeedHubSettings(t, database)
	conn := testserver.NewFakeLiveConn()
	if !api.ServerDeliveryHubForTest(served).Subscribe(conn, testserver.SubscribeFrame("p", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, ""))) {
		t.Fatal("the hub refused the view")
	}
	testwait.Receive(t, "the hub's answer to the view", conn.Frames)
	requireBackgroundWaitHoldsUntilTheSubscriberLeaves(t, served, "the delivery hub", "core.(*DeliveryHub).Wait", func() {
		api.ServerDeliveryHubForTest(served).Close(conn)
	})
}

func requireBackgroundWaitHoldsUntilTheSubscriberLeaves(t *testing.T, served *api.ServerForTest, what, in string, leave func()) {
	t.Helper()
	waited := backgroundWaitBlockedIn(t, served, in, what+" still ran for an open subscription")
	leave()
	testwait.Receive(t, "the background wait's return once "+what+"'s last subscriber left", waited)
}

func backgroundWaitBlockedIn(t *testing.T, served *api.ServerForTest, in, still string) <-chan struct{} {
	t.Helper()
	return apitest.WaitParkedIn(t, "the background wait", api.ServerWaitBackgroundFuncForTest(served), in, still)
}

func TestRegisterRefusesANilLifetime(t *testing.T) {
	t.Parallel()
	defer func() {
		if refusal := recover(); refusal == nil {
			t.Fatal("api.Register with no lifetime did not panic, want a refusal")
		}
	}()
	//nolint:staticcheck // the nil lifetime is what this test passes.
	api.Register(http.NewServeMux(), nil, core.Deps{})
	t.Fatal("api.Register with no lifetime returned, want a panic")
}
