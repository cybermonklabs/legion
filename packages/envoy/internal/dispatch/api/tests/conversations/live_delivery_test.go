//go:build testhooks

package conversations_test

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/horizontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type timedSocketRig struct {
	*testserver.LiveSocketRig
	clock    *clocktest.Fake
	registry *metrics.Registry
	delivery *events.LiveDelivery
	key      string
}

func newTimedSocketRig(t *testing.T) *timedSocketRig {
	t.Helper()
	clock := clocktest.Held()
	rig := &timedSocketRig{clock: clock, registry: metrics.New()}
	rig.LiveSocketRig = testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		Clock: clock, LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held(),
	}, nil)
	rig.delivery = events.NewLiveDelivery(rig.registry, clock)
	api.ServerDepsForTest(rig.Served).Events.TimeDeliveries(rig.delivery)
	rig.key = testserver.CreatePlainIssue(t, rig.Handler, "LIVE")
	return rig
}

func (rig *timedSocketRig) committed(t *testing.T, ids ...int64) {
	t.Helper()
	rows, err := rig.Database.Pool.Query(t.Context(), `select id, created_at from events where id = any($1)`, ids)
	if err != nil {
		t.Fatalf("read the events' created_at: %v", err)
	}
	var id int64
	var created time.Time
	if _, err := pgx.ForEachRow(rows, []any{&id, &created}, func() error {
		rig.delivery.Heard(fmt.Sprintf("[[%d,%d,%d]]", rig.clock.Now().UnixMicro(), id, created.UnixMicro()))
		return nil
	}); err != nil {
		t.Fatalf("read the events' created_at: %v", err)
	}
}

func (rig *timedSocketRig) write(t *testing.T) model.Event {
	t.Helper()
	ctx, broker := context.Background(), api.ServerDepsForTest(rig.Served).Events
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	event, err := broker.Append(ctx, tx, model.Event{
		IssueKey: new(rig.key), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new(rig.key), Body: "Timed."}},
	})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	rig.committed(t, event.ID)
	broker.Publish(event)
	return event
}

func (rig *timedSocketRig) sample(t *testing.T, name string) int {
	t.Helper()
	text := string(rig.registry.Text(events.LiveDeliveryMetric, events.LiveDeliveryUntimedMetric))
	for line := range strings.SplitSeq(text, "\n") {
		if value, found := strings.CutPrefix(line, name+" "); found {
			count, err := strconv.Atoi(value)
			if err != nil {
				t.Fatalf("the sample %q: %v", line, err)
			}
			return count
		}
	}
	return 0
}

func (rig *timedSocketRig) within(t *testing.T, le string) int {
	t.Helper()
	return rig.sample(t, events.LiveDeliveryMetric+`_bucket{path="socket",le="`+le+`"}`)
}

func (rig *timedSocketRig) awaitObserved(t *testing.T, what string, want int) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) { got := rig.within(t, "+Inf"); return got, got >= want })
}

func (rig *timedSocketRig) receive(t *testing.T, client *testserver.SocketClient, want int64) {
	t.Helper()
	if frame := testserver.EventFeedEvent(t, client, "feed"); frame.ID != strconv.FormatInt(want, 10) {
		t.Fatalf("the feed sent event %s, want %d", frame.ID, want)
	}
}

type heldReads struct {
	holding         atomic.Bool
	running         atomic.Int32
	began, released chan struct{}
}

func (rig *timedSocketRig) holdableReads() *heldReads {
	r := &heldReads{began: make(chan struct{}, 1), released: make(chan struct{})}
	(*api.ServerEventRelayForTest(rig.Served)).AroundReadForTest(func() func() {
		r.running.Add(1)
		if !r.holding.Load() {
			return func() { r.running.Add(-1) }
		}
		r.running.Add(-1)
		select {
		case r.began <- struct{}{}:
		default:
		}
		<-r.released
		return nil
	})
	return r
}

func (r *heldReads) hold(t *testing.T) {
	t.Helper()
	r.holding.Store(true)
	testwait.Until(t, "the end of each read that the relay began before the hold", func() (int32, bool) {
		running := r.running.Load()
		return running, running == 0
	})
}

func (r *heldReads) release() {
	r.holding.Store(false)
	close(r.released)
}

func TestALiveFrameIsTimedFromItsEventsCommit(t *testing.T) {
	t.Parallel()
	rig := newTimedSocketRig(t)
	reads := rig.holdableReads()
	open := func(since *int64) *testserver.SocketClient {
		client := rig.OpenBuild(t, gws.DefaultDialer, "dev", apitest.AsUser("alice")).Read()
		testserver.SubscribeEvents(t, client, "feed", since)
		return client
	}

	first := open(nil)
	reads.hold(t)
	slow := rig.write(t)
	testwait.Receive(t, "the relay to begin its read of the slow event", reads.began)
	rig.clock.Advance(7 * time.Second)
	reads.release()
	rig.receive(t, first, slow.ID)
	rig.awaitObserved(t, "the slow frame's observation", 1)
	if all, finite, under := rig.within(t, "+Inf"), rig.within(t, "60"), rig.within(t, "5"); all != 1 || finite != 1 || under != 0 {
		t.Fatalf("the frame held for 7 s: %d observations, %d within 60 s and %d within 5 s, want one above 5 s", all, finite, under)
	}

	second := open(new(slow.ID - 1))
	rig.receive(t, second, slow.ID)
	fast := rig.write(t)
	rig.receive(t, first, fast.ID)
	rig.receive(t, second, fast.ID)
	testwait.Until(t, "the fast frame's observation on each socket", func() (int, bool) { got := rig.within(t, "5"); return got, got >= 2 })
	if all := rig.within(t, "+Inf"); all != 3 {
		t.Errorf("%d observations, want 3: the slow frame, and the fast one on each socket, but not the replayed one", all)
	}
	if got := rig.sample(t, events.LiveDeliveryUntimedMetric+`{path="socket",reason="replay"}`); got != 1 {
		t.Errorf("%d frames are counted as untimed replays, want 1", got)
	}
}

func TestTheFramesOfASlowSocketAreTimedHoweverTheyReachIt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		behind func(t *testing.T, rig *timedSocketRig, socket *core.LiveSocketForTest) []int64
	}{
		{"queued under an access that a change ended", func(t *testing.T, rig *timedSocketRig, socket *core.LiveSocketForTest) []int64 {
			event := rig.write(t)
			testwait.Until(t, "the frame queued behind the held writer", func() (int, bool) {
				return len(*core.LiveSocketStreamForTest(socket)), len(*core.LiveSocketStreamForTest(socket)) == 1
			})
			api.ServerSocketAccessForTest(rig.Served).Invalidate()
			return []int64{event.ID}
		}},
		{"read from the event log after a relay drop", func(t *testing.T, rig *timedSocketRig, socket *core.LiveSocketForTest) []int64 {
			before := apitest.EventHead(t, rig.Database)
			head := apitest.SeedEvents(t, rig.Database, rig.key, cap(*core.LiveSocketStreamForTest(socket))+2*access.LiveEventsBufferForTest, 0)
			var ids []int64
			for id := before + 1; id <= head; id++ {
				ids = append(ids, id)
			}
			rig.committed(t, ids...)
			horizontest.PollInProcess(t, "the relay drops the subscription that fell behind", rig.Database, func() bool {
				return testserver.RelaySubscribers((*api.ServerEventRelayForTest(rig.Served))) == 0
			})
			return ids
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newTimedSocketRig(t)
			writer := newIdleWriterHold(t)
			(*api.ServerLiveWriterBeforePickForTest(rig.Served)) = writer.beforePick
			writer.holdNext()
			client := rig.OpenBuild(t, gws.DefaultDialer, "dev", apitest.AsUser("alice")).Read()
			socket := rig.Sockets(t, 1)[0]
			writer.WaitHeld(t)

			writer.holdNext()
			writer.Release()
			testserver.SubscribeEvents(t, client, "feed", nil)
			writer.WaitHeld(t)

			writer.holdNext()
			writer.Release()
			fast := rig.write(t)
			rig.receive(t, client, fast.ID)
			writer.WaitHeld(t)

			late := test.behind(t, rig, socket)
			rig.clock.Advance(7 * time.Second)
			writer.Release()
			for _, id := range late {
				rig.receive(t, client, id)
			}
			rig.awaitObserved(t, "an observation of each frame", len(late)+1)
			if all, slow := rig.within(t, "+Inf"), rig.within(t, "7.5")-rig.within(t, "5"); all != len(late)+1 || slow != len(late) {
				t.Errorf("%d observations, %d of them between 5 and 7.5 s, want %d and %d", all, slow, len(late)+1, len(late))
			}
			if got := rig.sample(t, events.LiveDeliveryUntimedMetric+`{path="socket",reason="replay"}`); got != 0 {
				t.Errorf("%d frames are counted as untimed, want none", got)
			}
		})
	}
}

func TestAnAcceptanceIsTimedBeforeItsPostCommitObserver(t *testing.T) {
	t.Parallel()
	for _, delay := range []time.Duration{0, 7 * time.Second} {
		t.Run(delay.String(), func(t *testing.T) {
			t.Parallel()
			live := true
			var sent []map[string]any
			listener := apitest.SessionListener(t, &live, &sent)
			testcleanup.Add(t, listener.Close)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				EnvoyURL: listener.URL, Relay: true, Metrics: metrics.New(), Tracer: testserver.CommitObservationTrace{},
			})
			response := apitest.PostAgentMessage(t, handler, "s1", map[string]any{"body": "Ready?", "delivery": "aside"}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("send the message: %d %s", response.Code, response.Body.String())
			}
			message := apitest.DecodeBody[model.Message](t, response)
			testserver.AwaitIntentsSettled(t, database, message.ID)
			committed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			fake := clocktest.New(committed)
			delivery := events.NewLiveDelivery(metrics.New(), fake)
			api.ServerDepsForTest(served).Events.TimeDeliveries(delivery)
			accept, observed := testserver.ObserveCommittedRequest(t, served, fake, delay, http.MethodPost, "/api/v1/messages/{id}/deliveries/{attempt}/accept")
			accepted := apitest.AcceptDelivery(t, accept, message.ID, 1, "s1")
			if accepted.Code != http.StatusOK {
				t.Fatalf("accept the message: %d %s", accepted.Code, accepted.Body.String())
			}
			testserver.RequireCommitBeforeObservation(t, database, delivery, observed, committed, "message.accepted")
			before := len(apitest.AcceptedEvents(t, database, message.ID))
			refused := apitest.AcceptDelivery(t, handler, message.ID, 1, "s1")
			if refused.Code != http.StatusConflict || len(apitest.AcceptedEvents(t, database, message.ID)) != before {
				t.Fatalf("repeat acceptance: %d %s; want a conflict with no new acceptance", refused.Code, refused.Body.String())
			}
		})
	}
}
