//go:build testhooks

package conversations_test

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type commitTimesTo struct{ *events.LiveDelivery }

func (to commitTimesTo) Exec(_ context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	for _, payload := range args[0].([]string) {
		to.Heard(payload)
	}
	return pgconn.CommandTag{}, nil
}

func (rig *timedSocketRig) rename(t *testing.T) int64 {
	t.Helper()
	before := apitest.EventHead(t, rig.Database)
	apitest.RenameIssue(t, rig.Handler, rig.key, "Timed from its own commit")
	rig.delivery.SendLast(context.Background(), commitTimesTo{rig.delivery})
	after := apitest.EventHead(t, rig.Database)
	var written int
	if err := rig.Database.Pool.QueryRow(context.Background(), `select count(*) from events where id > $1`, before).Scan(&written); err != nil || written != 1 {
		t.Fatalf("the rename wrote %d events, %v, want one", written, err)
	}
	return after
}

func (rig *timedSocketRig) begin(t *testing.T, key string) (event model.Event, commit func()) {
	t.Helper()
	ctx, broker := context.Background(), api.ServerDepsForTest(rig.Served).Events
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(ctx) })
	event, err = broker.Append(ctx, tx, model.Event{
		IssueKey: new(key), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new(key), Body: "Timed."}},
	})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	return event, func() {
		t.Helper()
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
		broker.Publish(event)
		rig.delivery.SendLast(ctx, commitTimesTo{rig.delivery})
	}
}

func TestAPageTimesOnlyTheEventsCommittedSinceItSubscribed(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name                           string
		earlierIDLater                 bool
		wantObserved, wantWithin1500ms int
	}{
		{"an event committed before the second page", false, 1, 0},
		{"an earlier id committed after the second page", true, 3, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newTimedSocketRig(t)
			other := testserver.CreatePlainIssue(t, rig.Handler, "LATE")
			var holding atomic.Bool
			reading, release := make(chan struct{}, 1), make(chan struct{})
			(*core.EventStreamRelayAroundReadForTest(*api.ServerEventRelayForTest(rig.Served))) = func() func() {
				if holding.Load() {
					select {
					case reading <- struct{}{}:
					default:
					}
					<-release
				}
				return nil
			}
			open := func() *testserver.SocketClient {
				client := rig.OpenBuild(t, gws.DefaultDialer, "dev", apitest.AsUser("alice")).Read()
				testserver.SubscribeEvents(t, client, "feed", nil)
				return client
			}

			first := open()
			holding.Store(true)
			var want []int64
			commitLate := func() {}
			if test.earlierIDLater {
				var late model.Event
				late, commitLate = rig.begin(t, other)
				want = append(want, late.ID)
			}
			want = append(want, rig.rename(t))
			testwait.Receive(t, "the relay to begin its read of the event", reading)
			rig.clock.Advance(time.Second)
			second := open()
			rig.clock.Advance(time.Second)
			commitLate()
			rig.clock.Advance(time.Second)
			holding.Store(false)
			close(release)
			for _, client := range []*testserver.SocketClient{first, second} {
				for _, id := range want {
					rig.receive(t, client, id)
				}
			}

			replays := func() int {
				return rig.sample(t, events.LiveDeliveryUntimedMetric+`{path="socket",reason="replay"}`)
			}
			testwait.Until(t, "each frame observed or counted as untimed", func() (int, bool) {
				got := rig.within(t, "+Inf") + replays()
				return got, got == 2*len(want)
			})
			if all, fast, replayed := rig.within(t, "+Inf"), rig.within(t, "1.5"), replays(); all != test.wantObserved || fast != test.wantWithin1500ms || replayed != 1 {
				t.Errorf("%d frames are observed, %d of them within 1.5 s, and %d are untimed replays, want %d, %d and the second page's one",
					all, fast, replayed, test.wantObserved, test.wantWithin1500ms)
			}
		})
	}
}

func TestAFrameWrittenMoreThanAMinuteAfterItsCommitIsTimed(t *testing.T) {
	t.Parallel()
	rig := newTimedSocketRig(t)
	sends := clocktest.New(time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC))
	rig.registry = metrics.New()
	rig.delivery = events.NewLiveDelivery(rig.registry, clocktest.WithNow(sends, rig.clock.Now))
	api.ServerDepsForTest(rig.Served).Events.TimeDeliveries(rig.delivery)
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		rig.delivery.Run(ctx, commitTimesTo{rig.delivery})
	}()
	testcleanup.Add(t, func() {
		stop()
		<-stopped
	})
	dueAfter := func(earlier time.Time) time.Time {
		return testwait.Until(t, "the next send of commit times to be due", func() (time.Time, bool) {
			armed := sends.Armed()
			if len(armed) == 0 || !armed[0].After(earlier) {
				return time.Time{}, false
			}
			return armed[0], true
		})
	}
	sweep := func() {
		due := dueAfter(sends.Now())
		sends.Set(due)
		dueAfter(due)
	}
	var holding atomic.Bool
	reading, release := make(chan struct{}, 1), make(chan struct{})
	(*core.EventStreamRelayAroundReadForTest(*api.ServerEventRelayForTest(rig.Served))) = func() func() {
		if holding.Load() {
			select {
			case reading <- struct{}{}:
			default:
			}
			<-release
		}
		return nil
	}
	letGo := sync.OnceFunc(func() {
		holding.Store(false)
		close(release)
	})
	testcleanup.Add(t, letGo)
	open := func() *testserver.SocketClient {
		client := rig.OpenBuild(t, gws.DefaultDialer, "dev", apitest.AsUser("alice")).Read()
		testserver.SubscribeEvents(t, client, "feed", nil)
		return client
	}

	first := open()
	holding.Store(true)
	id := rig.rename(t)
	testwait.Receive(t, "the relay to begin its read of the event", reading)
	rig.clock.Advance(time.Second)
	second := open()
	rig.clock.Advance(time.Minute)
	sweep()
	letGo()
	for _, client := range []*testserver.SocketClient{first, second} {
		rig.receive(t, client, id)
		testserver.SubscribeEvents(t, client, "after", nil)
	}
	rig.clock.Advance(time.Minute + time.Second)
	sweep()

	text := string(rig.registry.Text(events.LiveDeliveryMetric, events.LiveDeliveryUnstampedMetric, events.LiveDeliveryUntimedMetric))
	read := func(name string) float64 {
		t.Helper()
		for line := range strings.SplitSeq(text, "\n") {
			if value, found := strings.CutPrefix(line, name+" "); found {
				got, err := strconv.ParseFloat(value, 64)
				if err != nil {
					t.Fatalf("the sample %q: %v", line, err)
				}
				return got
			}
		}
		return 0
	}
	count, sum := read(events.LiveDeliveryMetric+`_count{path="socket"}`), read(events.LiveDeliveryMetric+`_sum{path="socket"}`)
	unstamped, replays := read(events.LiveDeliveryUnstampedMetric+`{path="socket"}`), read(events.LiveDeliveryUntimedMetric+`{path="socket",reason="replay"}`)
	if count != 1 || sum < 61 || unstamped != 0 || replays != 1 {
		t.Errorf("%v frames of %v s in all are observed, %v without their commit time, and %v are untimed replays, want the first page's one of 61 s or more, none, and the second page's one",
			count, sum, unstamped, replays)
	}
}
