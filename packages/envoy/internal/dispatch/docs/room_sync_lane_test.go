//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // it reads the whole process's heap.
func TestAFloodAtAStoppedRoomSyncLaneStaysWithinItsLimit(t *testing.T) {
	const (
		flood        = 20_000
		payloadBytes = 7_000
		heapGrowth   = 64 << 20
	)
	padding := strings.Repeat("0", payloadBytes)
	service, _ := newTestServiceInstance(t, storetest.Open(t))
	heapInUse := func() uint64 {
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return stats.HeapInuse
	}
	rs := newRoomSync(service)
	const limit = 1_024
	for name, handled := range map[string]func(ctx context.Context, payload string){
		"catch-ups": func(ctx context.Context, room string) { service.catchUps.catchUp(ctx, room) },
		"awareness": rs.awareness,
	} {
		t.Run(name, func(t *testing.T) {
			lane := newRoomSyncLane(roomSyncHandler{})
			before := heapInUse()
			for sent := range flood {
				payload := strconv.Itoa(sent) + padding
				lane.push(func(ctx context.Context) { handled(ctx, payload) })
			}
			after := heapInUse()
			waiting := len(lane.queue)
			runtime.KeepAlive(lane)
			if waiting != limit {
				t.Errorf("the lane keeps %d of %d payloads waiting, want %d", waiting, flood, limit)
			}
			if after >= before+heapGrowth {
				t.Errorf("the flood took the heap from %d bytes in use to %d, want less than %d more", before, after, heapGrowth)
			}
		})
	}
}

func newRereadPair(t *testing.T) processPair {
	t.Helper()
	pair := seededProcessPair(t, "First.\n\nSecond.\n", nil, clocktest.New(time.Now()), true)
	settleCurrentGeneration(t, pair.taskA, pair.artifactID)
	if err := pair.taskA.warmLiveDocument(testwait.Context(t), pair.artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	return pair
}

func (pair processPair) requireTaskABehind(t *testing.T) {
	t.Helper()
	if !roomBehind(t, pair.taskA, pair.artifactID) {
		t.Fatal("task A's room stands at the stored head already, so nothing here is tested")
	}
}

func (pair processPair) awaitTaskAAtHead(t *testing.T, what string) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		behind := roomBehind(t, pair.taskA, pair.artifactID)
		return fmt.Sprintf("task A's room is behind the stored head: %t", behind), !behind
	})
}

func TestAHeadThatAFullLaneDroppedIsRereadOnceTheLaneHasDrained(t *testing.T) {
	t.Parallel()
	pair := newRereadPair(t)
	setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
	runRoomSync(t, newRoomSync(pair.taskA))
	catchUps := pair.taskA.catchUps
	catchUps.mu.Lock()
	lane := catchUps.lane
	catchUps.mu.Unlock()
	holding, held := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	testcleanup.Add(t, release)
	lane.push(func(context.Context) {
		close(holding)
		<-held
	})
	testwait.Receive(t, "the catch-up lane to run the work that holds it", holding)
	for range 1_024 {
		lane.push(func(context.Context) {})
	}
	if lane.push(func(context.Context) {}) {
		t.Fatal("the held lane took work past 1,024 waiting entries")
	}

	pair.leaveTaskABehind(t, 2, model.Actor{Kind: "user", ID: "bob"}, "Bob writes while task A's lane is full.\n")
	signalWireOf(pair.database).Fence(t, pair.taskB.roomBus)
	pair.requireTaskABehind(t)
	setRoomFaults(t, pair.taskA, roombus.FaultSettings{})
	release()
	pair.awaitTaskAAtHead(t, "task A's room to reach the head whose catch-up its full lane dropped")
}

func TestAnAwarenessPayloadPastItsLaneIsDroppedAndCounted(t *testing.T) {
	t.Parallel()
	const sent, limit = 1_500, 1_024
	database, registry := storetest.Open(t), metrics.New()
	service := newMeteredService(t, database, registry)
	rs := newRoomSync(service)
	entered, released := make(chan struct{}, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	var handled atomic.Int64
	rs.awareness = func(context.Context, string) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-released
		handled.Add(1)
	}
	runRoomSync(t, rs)
	testcleanup.Add(t, release)
	send := func(count int) {
		t.Helper()
		if _, err := database.Pool.Exec(testwait.Context(t),
			`select pg_notify($1, n::text) from generate_series(1, $2::int) n`, documentAwarenessChannel, count); err != nil {
			t.Fatalf("notify %s %d times: %v", documentAwarenessChannel, count, err)
		}
	}
	send(1)
	testwait.Receive(t, "the first payload to stop the lane's consumer", entered)
	send(sent)

	drops := func() map[string]int64 {
		byChannel := make(map[string]int64)
		for _, sample := range service.metered.syncDrops.Samples() {
			byChannel[sample.Labels[0][1]] = sample.Value
		}
		return byChannel
	}
	want := map[string]int64{documentAwarenessChannel: sent - limit}
	testwait.Until(t, "each payload past the lane's limit to be dropped and counted", func() (map[string]int64, bool) {
		dropped := drops()
		return dropped, dropped[documentAwarenessChannel] >= want[documentAwarenessChannel]
	})
	release()
	testwait.Until(t, "the released consumer to handle the first payload and what the lane kept", func() (int64, bool) {
		return handled.Load(), handled.Load() >= 1+limit
	})
	if dropped := drops(); !maps.Equal(dropped, want) {
		t.Errorf("the lanes dropped %v, want %v", dropped, want)
	}
	if count := handled.Load(); count != 1+limit {
		t.Errorf("the consumer handled %d payloads, want the first and the %d the lane kept", count, limit)
	}
}

type recordedBus struct {
	roombus.Transport
	refusals  atomic.Int32
	refused   chan struct{}
	published chan string
	open      atomic.Int32

	mu    sync.Mutex
	kinds []string
}

func newRecordedBus() *recordedBus {
	return &recordedBus{Transport: roombus.None(), refused: make(chan struct{}, 16), published: make(chan string, 16)}
}

func (b *recordedBus) subscribed() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Sorted(slices.Values(b.kinds))
}

type countedSubscription struct {
	roombus.Subscription
	open *atomic.Int32
}

func (s countedSubscription) Close() error {
	s.open.Add(-1)
	return s.Subscription.Close()
}

func (b *recordedBus) Subscribe(pattern string, bound envoybus.QueueBound, handler, dropped func(envoybus.RoomMessage)) (roombus.Subscription, error) {
	if b.refusals.Add(-1) >= 0 {
		b.refused <- struct{}{}
		return nil, errors.New("test: the bus takes no subscription")
	}
	sub, err := b.Transport.Subscribe(pattern, bound, handler, dropped)
	if err != nil {
		return nil, err
	}
	b.open.Add(1)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.kinds = append(b.kinds, pattern[strings.LastIndexByte(pattern, '.')+1:])
	return countedSubscription{Subscription: sub, open: &b.open}, nil
}

func (b *recordedBus) Publish(subject string, _ []byte) error {
	b.published <- subject
	return nil
}

func (b *recordedBus) carry(service *Service) {
	service.roomBus = roombus.New(b, service.processID, roombus.Options{Logger: slog.New(slog.DiscardHandler)})
}

func TestRoomSyncReceivesOnTheRoomBusOnceAndLeavesItSendingWhenItEnds(t *testing.T) {
	t.Parallel()
	service, _ := newTestServiceInstance(t, storetest.Open(t))
	bus := newRecordedBus()
	bus.carry(service)
	_, stop := startRoomSync(t, newListenerHub(service), newRoomSync(service))
	want := []string{"awareness", "owner", "query", "relay", "signal"}
	testwait.Until(t, "room sync to subscribe to each kind of room message", func() ([]string, bool) {
		kinds := bus.subscribed()
		return kinds, len(kinds) >= len(want)
	})

	stop()
	if kinds := bus.subscribed(); !slices.Equal(kinds, want) {
		t.Errorf("room sync subscribed to %q, want each of %q once", kinds, want)
	}
	if open := bus.open.Load(); open != 0 {
		t.Errorf("room sync ended with %d subscriptions open, want none", open)
	}
	service.roomBus.PublishSignal(roombus.Signal{Room: uuid.NewString(), Change: roombus.ChangeHead})
	testwait.Receive(t, "a signal published after room sync ended to be sent", bus.published)
}

func TestRoomSyncTriesARoomBusThatRefusedItAgain(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	service, _ := newTestServiceInstanceOnClock(t, storetest.Open(t), slog.New(slog.DiscardHandler), fake)
	const refusals = 3
	bus := newRecordedBus()
	bus.refusals.Store(refusals)
	bus.carry(service)
	startRoomSync(t, newListenerHub(service), newRoomSync(service))
	for try := 1; try <= refusals; try++ {
		testwait.Receive(t, fmt.Sprintf("the room bus to refuse try %d", try), bus.refused)
		next := fake.Now().Add(roomBusRetry.Ceiling(try))
		fake.AwaitArmedAt(t, fmt.Sprintf("the try after refusal %d", try), next)
		fake.Set(next)
	}
	want := []string{"awareness", "owner", "query", "relay", "signal"}
	testwait.Until(t, "room sync to subscribe to each kind of room message once the bus takes it", func() ([]string, bool) {
		kinds := bus.subscribed()
		return kinds, slices.Equal(kinds, want)
	})
}

func TestRoomSyncHearsPostgresWhenTheRoomBusRefusesIt(t *testing.T) {
	t.Parallel()
	service, _ := newTestServiceInstanceTo(t, storetest.Open(t), slog.New(slog.DiscardHandler))
	bus := newRecordedBus()
	bus.refusals.Store(1)
	bus.carry(service)
	rs, heard := newRoomSync(service), make(chan string, 1)
	rs.awareness = func(_ context.Context, payload string) { heard <- payload }
	listening, _ := startRoomSync(t, newListenerHub(service), rs)
	testwait.Receive(t, "the room sync's listener hub to listen", listening)
	testwait.Receive(t, "the room bus to refuse room sync's subscription", bus.refused)
	if err := service.notifyPostgresAwareness(testwait.Context(t), "sent on PostgreSQL"); err != nil {
		t.Fatalf("send awareness on PostgreSQL: %v", err)
	}
	if got := testwait.Receive(t, "room sync to hear PostgreSQL with the bus refused", heard); got != "sent on PostgreSQL" {
		t.Fatalf("room sync heard %q, want what was sent", got)
	}
}
