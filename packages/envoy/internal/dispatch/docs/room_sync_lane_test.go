//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	for _, handler := range newRoomSync(service).handlers() {
		limit := 1_024
		names := make([]string, 0, len(handler.channels))
		for _, channel := range handler.channels {
			names = append(names, channel.name)
			if channel.name == documentQueryChannel {
				limit = 256
			}
		}
		t.Run(strings.Join(names, " and "), func(t *testing.T) {
			lane := newRoomSyncLane(handler)
			before := heapInUse()
			for sent := range flood {
				notified := handler.channels[sent%len(handler.channels)].notified
				payload := strconv.Itoa(sent) + padding
				lane.push(func(ctx context.Context) { notified(ctx, payload) })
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

func runFencedRoomSync(t *testing.T, service *Service) (passFence func(from *Service), stop func()) {
	t.Helper()
	const fence = "fence"
	passed := make(chan struct{}, 1)
	rs := newRoomSync(service)
	rs.awareness = func(_ context.Context, payload string) {
		if payload == fence {
			passed <- struct{}{}
		}
	}
	stop = runRoomSync(t, rs)
	return func(from *Service) {
		t.Helper()
		if err := from.roomSyncSender.Notify(testwait.Context(t), documentAwarenessChannel, fence); err != nil {
			t.Fatalf("notify room sync after what came before: %v", err)
		}
		testwait.Receive(t, "room sync to hear the notification behind the ones before it", passed)
	}, stop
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
	passFence, _ := runFencedRoomSync(t, pair.taskA)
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
	passFence(pair.taskB)
	pair.requireTaskABehind(t)
	setRoomFaults(t, pair.taskA, roombus.FaultSettings{})
	release()
	pair.awaitTaskAAtHead(t, "task A's room to reach the head whose notification its full lane dropped")
}

func TestAHeadHeardOnPostgresAloneQueuesItsOwnersCompaction(t *testing.T) {
	t.Parallel()
	pair := newRereadPair(t)
	setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
	unopened := createDocument(t, pair.database, "# Unopened")
	seedServiceText(t, pair.taskB, unopened, "Task A owns this and has no room of it.\n")
	waitForLandedAppends(t, pair.taskB, unopened)
	takeQueryOwner(t, pair.taskA, unopened)
	runRoomSync(t, newRoomSync(pair.taskA))
	if queueHolds(pair.taskA, unopened) {
		t.Fatal("task A queued the compaction before it heard the head, so nothing here is tested")
	}

	head, err := json.Marshal(documentHead{R: unopened, V: 2, P: pair.taskB.processID})
	if err != nil {
		t.Fatalf("encode task B's head: %v", err)
	}
	if err := pair.taskB.roomSyncSender.Notify(testwait.Context(t), documentHeadChannel, string(head)); err != nil {
		t.Fatalf("notify task A of task B's head: %v", err)
	}
	testwait.Eventually(t, "task A to queue the compaction of the document it owns", func() bool {
		return queueHolds(pair.taskA, unopened)
	})
}

func TestAPayloadPastALaneThatNoRereadRepairsIsDroppedAndCounted(t *testing.T) {
	t.Parallel()
	const everyChannel = 6
	query := `{"id":"%s","s":"another process","room":"` + uuid.NewString() + `","kind":"holds"}`
	for _, row := range []struct {
		name, channel, payload string
		sent, limit            int
		hold                   func(rs *roomSync, held func())
	}{
		{
			name: "awareness", channel: documentAwarenessChannel, payload: "%s", sent: 1_500, limit: 1_024,
			hold: func(rs *roomSync, held func()) {
				sender := rs.service.roomSyncSender
				rs.awareness = func(ctx context.Context, _ string) {
					held()
					if err := sender.Notify(ctx, documentAnswerChannel, "{}"); err != nil {
						rs.service.log().Error("test: note a handled awareness payload", "error", err)
					}
				}
			},
		},
		{
			name: "a query", channel: documentQueryChannel, payload: query, sent: 500, limit: 256,
			hold: func(rs *roomSync, held func()) {
				dial := rs.service.roomSyncSender.dial
				rs.service.roomSyncSender.dial = func(ctx context.Context) (*pgx.Conn, error) {
					held()
					return dial(ctx)
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, registry := storetest.Open(t), metrics.New()
			service := newMeteredService(t, database, registry)
			service.roomQueries.wait = time.Hour
			rs := newRoomSync(service)
			entered, released := make(chan struct{}, 1), make(chan struct{})
			release := sync.OnceFunc(func() { close(released) })
			row.hold(rs, func() {
				select {
				case entered <- struct{}{}:
				default:
				}
				<-released
			})
			runRoomSync(t, rs)
			testcleanup.Add(t, release)
			send := func(count int) {
				t.Helper()
				if _, err := database.Pool.Exec(testwait.Context(t),
					`select pg_notify($1, format($2, n)) from generate_series(1, $3::int) n`, row.channel, row.payload, count); err != nil {
					t.Fatalf("notify %s %d times: %v", row.channel, count, err)
				}
			}
			send(1)
			testwait.Receive(t, "the first payload to stop the lane's consumer", entered)
			send(row.sent)

			drops := func() (byChannel map[string]int64, total int64) {
				byChannel = make(map[string]int64, everyChannel)
				for _, sample := range service.metered.syncDrops.Samples() {
					byChannel[sample.Labels[0][1]] = sample.Value
					total += sample.Value
				}
				return byChannel, total
			}
			dropped := int64(row.sent - row.limit)
			testwait.Until(t, "each payload past the lane's limit to be dropped and counted", func() (map[string]int64, bool) {
				byChannel, total := drops()
				return byChannel, total >= dropped
			})
			release()
			testwait.Until(t, "the released consumer to handle what the lane kept", func() (int64, bool) {
				handled := roomSyncSends(t, registry)[documentAnswerChannel]
				return handled, handled >= int64(1+row.limit)
			})
			byChannel, total := drops()
			if len(byChannel) != everyChannel || total != dropped || byChannel[row.channel] != dropped {
				t.Errorf("the lanes dropped %v, want %d on %s and none on the %d other channels", byChannel, dropped, row.channel, everyChannel-1)
			}
			if handled := roomSyncSends(t, registry)[documentAnswerChannel]; handled != int64(1+row.limit) {
				t.Errorf("the consumer handled %d payloads, want the first and the %d the lane kept", handled, row.limit)
			}
		})
	}
}

type recordedBus struct {
	roombus.Transport
	refusal   error
	refused   chan struct{}
	published chan string
	open      atomic.Int32

	mu    sync.Mutex
	kinds []string
}

func newRecordedBus() *recordedBus {
	return &recordedBus{Transport: roombus.None(), refused: make(chan struct{}, 1), published: make(chan string, 16)}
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
	if b.refusal != nil {
		b.refused <- struct{}{}
		return nil, b.refusal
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

func TestARoomBusThatIsConnectedAgainIsReread(t *testing.T) {
	t.Parallel()
	busServer, url := testnats.Start(t)
	rooms := newBusRooms(t, url, "process-a")
	pair := newRereadPair(t)
	dropped := []string{documentHeadChannel, documentChangedChannel}
	faults, err := roombus.NewFaults(roombus.FaultSettings{DropLegacy: dropped, RereadOff: true})
	if err != nil {
		t.Fatalf("switch off task A's head notifications and its reread: %v", err)
	}
	pair.taskA.roomBus = roombus.New(roombus.Over(rooms), pair.taskA.processID, roombus.Options{})
	pair.taskA.roomFaults = faults
	passFence, _ := runFencedRoomSync(t, pair.taskA)
	other := roombus.New(roombus.Over(rooms), "another process", roombus.Options{})
	testwait.Eventually(t, "task A to receive on its room bus", func() bool {
		return other.Probe(testwait.Context(t), pair.taskA.processID) == nil
	})
	busServer.Stop(t)
	testwait.Eventually(t, "task A to lose its room bus", func() bool { return !rooms.Connected() })

	pair.leaveTaskABehind(t, 2, model.Actor{Kind: "user", ID: "bob"}, "Bob writes while task A has no room bus.\n")
	passFence(pair.taskB)
	awaitCatchUpLane(t, pair.taskA)
	pair.requireTaskABehind(t)
	if err := faults.Set(roombus.FaultSettings{DropLegacy: dropped}); err != nil {
		t.Fatalf("switch task A's reread on: %v", err)
	}
	busServer.Start(t)
	pair.awaitTaskAAtHead(t, "task A's room to reach the stored head once its room bus is connected again")
}

func TestRoomSyncReceivesOnTheRoomBusOnceAndLeavesItSendingWhenItEnds(t *testing.T) {
	t.Parallel()
	service, _ := newTestServiceInstance(t, storetest.Open(t))
	bus := newRecordedBus()
	bus.carry(service)
	stop := runRoomSync(t, newRoomSync(service))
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

func TestRoomSyncHearsPostgresWhenTheRoomBusRefusesIt(t *testing.T) {
	t.Parallel()
	service, _ := newTestServiceInstanceTo(t, storetest.Open(t), slog.New(slog.DiscardHandler))
	bus := newRecordedBus()
	bus.refusal = errors.New("test: the bus takes no subscription")
	bus.carry(service)
	passFence, stop := runFencedRoomSync(t, service)
	testwait.Receive(t, "the room bus to refuse room sync's subscription", bus.refused)
	passFence(service)
	stop()
}
