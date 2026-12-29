package docs

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newListenerHub(service *Service) *pglisten.Hub {
	return &pglisten.Hub{
		Owner: "dispatch test",
		Dial: func(ctx context.Context) (*pgx.Conn, error) {
			return service.store.Pool.Dedicated(ctx, store.ListenerApplicationPrefix+service.ProcessID())
		},
	}
}

func startRoomSync(t *testing.T, hub *pglisten.Hub, rs *roomSync) (listening <-chan struct{}, stop func()) {
	t.Helper()
	hub.Clock = clocktest.TimeoutsAtGiveUp(t, clock.Real())
	connected := make(chan struct{}, 4)
	rs.listening = func() {
		select {
		case connected <- struct{}{}:
		default:
		}
	}
	run := rs.register(hub)
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Add(2)
	go func() {
		defer running.Done()
		hub.Run(ctx)
	}()
	go func() {
		defer running.Done()
		run(ctx)
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			testwait.Returns(t, "the room sync and its listener hub to return once their context ended", running.Wait)
		})
	}
	testcleanup.Add(t, stop)
	return connected, stop
}

func runRoomSync(t *testing.T, rs *roomSync) (stop func()) {
	t.Helper()
	listening, stop := startRoomSync(t, newListenerHub(rs.service), rs)
	testwait.Receive(t, "the room sync's listener hub to listen", listening)
	awaitSignals(t, rs.service)
	return stop
}

func awaitSignals(t *testing.T, service *Service) {
	t.Helper()
	if !service.roomBus.Connected() {
		signalWireOf(service.store).AwaitReceiver(t, service.processID)
	}
}

func hearRoomNotifications(t *testing.T, database *store.Store) (requireSilence func(what string)) {
	t.Helper()
	const fence = "test_room_notification_fence"
	ctx := testwait.Context(t)
	listener, err := database.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("connect a listener for the rooms' channels: %v", err)
	}
	testcleanup.Add(t, func() { _ = listener.Close(context.Background()) })
	for _, channel := range []string{
		"dispatch_doc_head", "dispatch_doc_changed", "dispatch_doc_removed", "dispatch_doc_query", "dispatch_doc_answer",
		"dispatch_doc_awareness", "dispatch_issue_open_changed", fence,
	} {
		if _, err := listener.Exec(ctx, "listen "+channel); err != nil {
			t.Fatalf("listen on %s: %v", channel, err)
		}
	}
	return func(what string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `select pg_notify($1, '')`, fence); err != nil {
			t.Fatalf("send the notification that ends the listener's reading: %v", err)
		}
		for {
			heard, err := listener.WaitForNotification(ctx)
			if err != nil {
				t.Fatalf("read the rooms' channels after %s: %v", what, err)
			}
			if heard.Channel == fence {
				return
			}
			t.Errorf("with the bus up, %s sent %q on %s, want no notification", what, heard.Payload, heard.Channel)
		}
	}
}

func TestNoRoomNotificationIsSentWhileTheBusIsUp(t *testing.T) {
	t.Parallel()
	for _, change := range lostChanges {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			rig := &lostSignalRig{processPair: newBusProcessPair(t)}
			requireSilence := hearRoomNotifications(t, rig.database)
			watched := rig.watchRoom(t, change)
			rig.apply(t, change)
			testwait.Until(t, "the bus to bring task A to the stored state", watched.reached)
			rig.requireStoredState(t, change, watched)
			requireSilence("the " + change.name)
		})
	}
	t.Run("awareness and an owner query", func(t *testing.T) {
		t.Parallel()
		pair := newBusProcessPair(t)
		requireSilence := hearRoomNotifications(t, pair.database)
		alice := pair.openReader(t, pair.serverA, "alice")
		bob := pair.openReader(t, pair.serverB, "bob")
		for at := range 2 {
			setAwareness(t, alice, aliceClient, cursorOf("alice", at))
			requireAwareness(t, bob, holdsAwareness(aliceClient, cursorOf("alice", at)), "alice's cursor on task A reaching bob on task B")
		}
		answers, err := pair.taskB.askRoomOwner(testwait.Context(t), queryStanding(t, pair), roombus.QueryHolds)
		if err != nil || len(answers) != 1 || !answers[0].Holds {
			t.Fatalf("task A answered task B's query with %+v, %v, want that it holds a room", answers, err)
		}
		requireSilence("a cursor and a query")
	})
	t.Run("close and reopen by SQL alone", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		pair, _ := newCutProcessPair(t, fake)
		requireSilence := hearRoomNotifications(t, pair.database)
		alice := pair.openReader(t, pair.serverA, "alice")
		for _, turn := range []struct {
			closed bool
			grants string
		}{{true, "readonly"}, {false, "read-write"}} {
			waitForCatchUpsIdle(t, pair.taskA, pair.artifactID)
			awaitRereadIdle(t, pair.taskA)
			committed := fake.Now()
			storeIssueClosed(t, pair.database, "DOC-1", turn.closed)
			passBoundUntil(t, fake, committed, "alice's idle room to end her socket", socketReading(alice))
			alice = connectWithScope(t, pair.serverA.URL, pair.artifactID, "alice", turn.grants, storedMarkdown(t, pair.database, pair.artifactID))
		}
		requireSilence("a close and a reopen by SQL alone")
	})
}
