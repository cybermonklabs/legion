//go:build testhooks

package docs

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/google/uuid"
)

type overflowSubscription struct {
	*envoybus.RoomSubscription
	bound envoybus.QueueBound
}

type overflowReceive struct {
	roombus.Transport
	kind          roombus.Kind
	filler        string
	opened        chan overflowSubscription
	entered       chan struct{}
	dropped       chan envoybus.RoomMessage
	handlerWait   chan struct{}
	dropWait      chan struct{}
	releaseHandle func()
	releaseDrop   func()
}

func newOverflowReceive(rooms *envoybus.Rooms, kind roombus.Kind) *overflowReceive {
	handlerWait, dropWait := make(chan struct{}), make(chan struct{})
	return &overflowReceive{
		Transport: roombus.Over(rooms), kind: kind,
		filler: envoybus.RoomSubjectPrefix + uuid.NewString() + "." + string(kind),
		opened: make(chan overflowSubscription, 1), entered: make(chan struct{}, 1),
		dropped: make(chan envoybus.RoomMessage, 4), handlerWait: handlerWait, dropWait: dropWait,
		releaseHandle: sync.OnceFunc(func() { close(handlerWait) }),
		releaseDrop:   sync.OnceFunc(func() { close(dropWait) }),
	}
}

func (o *overflowReceive) Subscribe(pattern string, bound envoybus.QueueBound, handler, dropped func(envoybus.RoomMessage)) (roombus.Subscription, error) {
	if !strings.HasSuffix(pattern, "."+string(o.kind)) {
		return o.Transport.Subscribe(pattern, bound, handler, dropped)
	}
	var first sync.Once
	sub, err := o.Transport.Subscribe(pattern, bound, func(message envoybus.RoomMessage) {
		if message.Subject == o.filler {
			first.Do(func() {
				o.entered <- struct{}{}
				<-o.handlerWait
			})
		}
		handler(message)
	}, func(message envoybus.RoomMessage) {
		o.dropped <- message
		<-o.dropWait
		dropped(message)
	})
	if err != nil {
		return nil, err
	}
	o.opened <- overflowSubscription{RoomSubscription: sub.(*envoybus.RoomSubscription), bound: bound}
	return sub, nil
}

func (o *overflowReceive) release() {
	o.releaseDrop()
	o.releaseHandle()
}

func overflowReads(statements []string) (rereads, catchUps int) {
	for _, statement := range statements {
		switch statement {
		case currentRoomsStatement:
			rereads++
		case catchUpStatement, guardedCatchUpStatement:
			catchUps++
		}
	}
	return rereads, catchUps
}

func overflowDropCount(t *testing.T, registry *metrics.Registry, kind roombus.Kind) float64 {
	t.Helper()
	const counter = "envoy_dispatch_room_bus_drops_total"
	return sampleOf(t, registry, counter, counter, `{kind="`+string(kind)+`"}`)
}

func newOverflowPair(t *testing.T, kind roombus.Kind, readOff bool) (processPair, *overflowReceive, *clocktest.Fake, *metrics.Registry, func()) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	_, url := testnats.Start(t)
	roomsA, roomsB := newBusRooms(t, url, "process-a"), newBusRooms(t, url, "process-b")
	held := newOverflowReceive(roomsB, kind)
	fake, registry := clocktest.New(time.Now()), metrics.New()
	trace := &storetest.StatementRecorder{}
	databaseB := storetest.TracedStore(t, storetest.SecondProcess(t, database), trace)
	taskA := newBusServiceOnClock(t, database, roomsA, nil)
	deps := testServiceDeps(databaseB)
	deps.Rooms, deps.Clock, deps.Metrics = held, fake, registry
	deps.TestHooks = true
	deps.Settle, deps.RoomIdleTimeout = time.Hour, heldRoomIdleTimeout
	taskB := newSeamService(t, deps)
	other := roombus.KindSignal
	if kind == roombus.KindSignal {
		other = roombus.KindRelay
	}
	setRoomFaults(t, taskB, roombus.FaultSettings{RereadOff: readOff, DropReceived: []roombus.Kind{other}})
	waitForAnswers(t, taskA, taskB)
	pair := processPair{
		database: database, artifactID: artifactID,
		taskA: taskA, serverA: newTestServer(t, taskA),
		taskB: taskB, serverB: newTestServer(t, taskB),
		roomsA: roomsA, roomsB: roomsB, traceB: trace,
	}
	seedServiceText(t, taskA, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, taskA, artifactID)
	runRoomSync(t, newRoomSync(taskA))
	stop := runRoomSync(t, newRoomSync(taskB))
	testcleanup.Add(t, held.release)
	ctx := testwait.Context(t)
	testwait.Eventually(t, "the receiving process to answer on its real bus", func() bool {
		return taskA.roomBus.Probe(ctx, taskB.ProcessID()) == nil
	})
	return pair, held, fake, registry, stop
}

func roomOverflowRecovery(t *testing.T, kind roombus.Kind, readOff bool) {
	t.Helper()
	pair, held, fake, registry, stop := newOverflowPair(t, kind, readOff)
	sub := testwait.Receive(t, "the production subscription and its unchanged bound", held.opened)
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")
	awaitRelayRoom(t, pair.taskB, pair.artifactID)
	awaitRereadIdle(t, pair.taskB)
	afterRelaySends(t, pair)
	room, before := pair.taskB.srv.GetDoc(pair.artifactID), peerMarkdown(bob)
	frozen := fake.Now()
	fake.AwaitArmedAt(t, "the unfired periodic room reread", frozen.Add(roomRereadInterval))
	body, err := json.Marshal(map[string]any{"s": pair.taskB.ProcessID(), "c": roombus.ChangeHead, "g": 0, "h": 0})
	if err != nil {
		t.Fatalf("encode the harmless filler: %v", err)
	}
	publish := func() {
		t.Helper()
		if err := pair.roomsA.Publish(held.filler, body); err != nil {
			t.Fatalf("publish a filler to the real receiving subscription: %v", err)
		}
	}
	publish()
	testwait.Receive(t, "the first filler to hold the actual subscription's handler", held.entered)
	for range sub.bound.Messages {
		publish()
	}
	testwait.Eventually(t, "the actual receiving queue to reach its production message bound", func() bool {
		return sub.Retained().QueueMessages == sub.bound.Messages
	})
	if got := sub.Dropped(); got != (envoybus.RoomDrops{}) {
		t.Fatalf("filling the queue lost messages before the committed change: %+v", got)
	}
	read := len(pair.traceB.Statements())
	const line = "The overflowed line."
	editAsBrowser(t, pair.taskA, pair.artifactID, alice, "First.\n\nSecond.\n\n"+line+"\n")
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	message := testwait.Receive(t, "the committed message to overflow the actual receiving queue", held.dropped)
	wantSubject, err := envoybus.RoomSubject(pair.artifactID, string(kind))
	if err != nil {
		t.Fatal(err)
	}
	if message.Subject != wantSubject {
		t.Fatalf("overflow dropped %q, want the committed document message on %q", message.Subject, wantSubject)
	}
	loss := sub.Dropped()
	if loss != (envoybus.RoomDrops{Queue: 1}) {
		t.Fatalf("the actual subscription recorded %+v, want one queue overflow and no lower-level loss", loss)
	}
	if stored := storedMarkdown(t, pair.database, pair.artifactID); !strings.Contains(stored, line) {
		t.Fatalf("the committed store reads %q, want it to hold %q", stored, line)
	}
	awaitCatchUpLane(t, pair.taskB)
	if !roomBehind(t, pair.taskB, pair.artifactID) || peerMarkdown(bob) != before {
		t.Fatal("the room recovered before the counted overflow could reach its production callback")
	}
	if rereads, catchUps := overflowReads(pair.traceB.Statements()[read:]); rereads != 0 || catchUps != 0 {
		t.Fatalf("the receiving process made %d rereads and %d catch-up reads before the overflow callback, want none", rereads, catchUps)
	}
	if !fake.Now().Equal(frozen) {
		t.Fatal("the receiving process's clock moved before releasing the overflow callback")
	}
	held.releaseDrop()
	control := kind == roombus.KindSignal && readOff
	if control {
		testwait.Eventually(t, "the real bus to count the signal overflow", func() bool {
			return overflowDropCount(t, registry, kind) == 1
		})
		awaitRereadIdle(t, pair.taskB)
		awaitCatchUpLane(t, pair.taskB)
		if !roomBehind(t, pair.taskB, pair.artifactID) || peerMarkdown(bob) != before {
			t.Fatal("the signal overflow repaired the room with its read and the periodic reread switched off")
		}
	} else {
		awaitStoredText(t, pair, bob, "after only the production overflow callback was released")
		testwait.Eventually(t, "the resident room's cursor to reach the stored head", func() bool {
			return !roomBehind(t, pair.taskB, pair.artifactID)
		})
	}
	rereads, catchUps := overflowReads(pair.traceB.Statements()[read:])
	if wantReread := kind == roombus.KindSignal && !readOff; (rereads > 0) != wantReread || (catchUps > 0) == control {
		t.Fatalf("after the overflow the receiving process made %d rereads and %d catch-up reads, want a reread: %t, a catch-up: %t",
			rereads, catchUps, wantReread, !control)
	}
	if pair.taskB.srv.GetDoc(pair.artifactID) != room {
		t.Fatal("the receiving room was replaced instead of recovering in place")
	}
	if !fake.Now().Equal(frozen) {
		t.Fatal("the clock moved between overflow and recovery, so a periodic reread could explain the result")
	}
	if got := sub.Retained().QueueMessages; got != sub.bound.Messages {
		t.Fatalf("the blocked subscription drained to %d messages before recovery was checked", got)
	}
	held.releaseHandle()
	stop()
	if got := overflowDropCount(t, registry, kind); got != 1 {
		t.Fatalf("the production room-bus metric counted %g dropped %s messages, want the subscription's one queue overflow", got, kind)
	}
}

func TestARelayOverflowReadsTheStore(t *testing.T) {
	t.Parallel()
	roomOverflowRecovery(t, roombus.KindRelay, true)
}

func TestASignalOverflowReadsTheStore(t *testing.T) {
	t.Parallel()
	t.Run("recovery", func(t *testing.T) {
		t.Parallel()
		roomOverflowRecovery(t, roombus.KindSignal, false)
	})
	t.Run("read off", func(t *testing.T) {
		t.Parallel()
		roomOverflowRecovery(t, roombus.KindSignal, true)
	})
}
