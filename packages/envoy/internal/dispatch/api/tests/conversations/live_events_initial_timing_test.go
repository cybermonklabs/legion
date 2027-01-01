//go:build testhooks

package conversations_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/live"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	apiMoveAccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/horizontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type heldFirstPage struct {
	client  *testserver.SocketClient
	before  model.Event
	start   live.LiveEventsStart
	release func(after model.Event)
}

func TestAFirstPageTimesOnlyTheEventCommittedSinceItsSubscription(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		hold func(t *testing.T, rig *timedSocketRig, gate *storetest.StatementGate) heldFirstPage
	}{
		{"resumed while its viewer was read", holdFirstPageForItsViewer},
		{"with no since on a relay still on a replaced log", holdFirstPageForTheNewLog},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			gate := storetest.NewStatementGate()
			rig := &timedSocketRig{clock: clocktest.New(time.Now().UTC().Truncate(time.Microsecond)), registry: metrics.New()}
			rig.LiveSocketRig = testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
				Clock: rig.clock, LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held(), Tracer: gate,
			}, nil)
			rig.delivery = events.NewLiveDelivery(rig.registry, rig.clock)
			api.ServerDepsForTest(rig.Served).Events.TimeDeliveries(rig.delivery)
			rig.key = testserver.CreatePlainIssue(t, rig.Handler, "LIVE")

			page := test.hold(t, rig, gate)
			rig.clock.Advance(time.Second)
			after := rig.write(t)
			rig.clock.Advance(7 * time.Second)
			page.release(after)
			if start := testserver.EventsStart(t, page.client, "feed"); start != page.start {
				t.Fatalf("events_start = %+v, want %+v", start, page.start)
			}
			rig.receive(t, page.client, page.before.ID)
			rig.receive(t, page.client, after.ID)

			untimed := func(reason events.UntimedReason) int {
				return rig.sample(t, events.LiveDeliveryUntimedMetric+`{path="socket",reason="`+string(reason)+`"}`)
			}
			testwait.Until(t, "each frame observed or counted as untimed", func() (int, bool) {
				got := rig.within(t, "+Inf") + untimed(events.UntimedReplay) + untimed(events.UntimedBeforeCommit)
				return got, got == 2
			})
			observed, seconds, replays := rig.within(t, "+Inf"), rig.sample(t, events.LiveDeliveryMetric+`_sum{path="socket"}`), untimed(events.UntimedReplay)
			if observed != 1 || seconds != 7 || replays != 1 {
				t.Errorf("%d frames of %d s in all are observed and %d are untimed replays, want the later event's one of 7 s and the earlier event's one",
					observed, seconds, replays)
			}
		})
	}
}

func holdFirstPageForItsViewer(t *testing.T, rig *timedSocketRig, gate *storetest.StatementGate) heldFirstPage {
	t.Helper()
	relay := (*api.ServerEventRelayForTest(rig.Served))
	testserver.SubscribeRelay(t, relay)
	since := apitest.EventHead(t, rig.Database)
	before := rig.write(t)
	rig.clock.Advance(time.Second)

	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	reading, resume := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(resume) })
	testcleanup.Add(t, letGo)
	api.ServerSocketAccessForTest(rig.Served).Invalidate()
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return query.SQL == access.VisibleProjectsSQL
	}, func(ctx context.Context, _ *pgx.Conn) {
		close(reading)
		select {
		case <-resume:
		case <-ctx.Done():
		}
	})
	testserver.SendEventsSubscribe(t, client, "feed", &since)
	testwait.Receive(t, "the subscription to read its viewer", reading)
	return heldFirstPage{client: client, before: before, start: apiMoveAccess.LiveEventsStartForTest("feed", since, true), release: func(after model.Event) {
		t.Helper()
		horizontest.PollInProcess(t, "the relay to publish the event committed since the page subscribed", rig.Database, func() bool {
			return testserver.RelayPublished(relay) >= after.ID
		})
		letGo()
	}}
}

func holdFirstPageForTheNewLog(t *testing.T, rig *timedSocketRig, _ *storetest.StatementGate) heldFirstPage {
	t.Helper()
	relay := (*api.ServerEventRelayForTest(rig.Served))
	reads := holdRelayReads(t, relay)
	testserver.SubscribeRelay(t, relay)
	reads.Hold(t)
	if _, err := rig.Database.Pool.Exec(t.Context(), `truncate events restart identity cascade`); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}
	unbroken := rig.write(t)
	if _, err := rig.Database.Pool.Exec(t.Context(), `select nextval('events_id_seq')`); err != nil {
		t.Fatalf("draw an event id: %v", err)
	}
	before := rig.write(t)
	rig.clock.Advance(time.Second)

	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	testserver.SendEventsSubscribe(t, client, "feed", nil)
	testwait.Until(t, "the subscription to join the relay still on the replaced log", func() (int, bool) {
		subscribers := testserver.RelaySubscribers(relay)
		return subscribers, subscribers == 2
	})
	return heldFirstPage{client: client, before: before, start: apiMoveAccess.LiveEventsStartForTest("feed", unbroken.ID, false), release: func(model.Event) {
		reads.Release()
	}}
}
