package docs

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

func newBusProcessPair(t *testing.T, prepare ...func(processPair)) processPair {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	busServer, url := testnats.Start(t)
	roomsA := newBusRooms(t, url, "process-a")
	roomsB := newBusRooms(t, url, "process-b")
	traceB := &storetest.StatementRecorder{}
	databaseB := storetest.TracedStore(t, storetest.SecondProcess(t, database), traceB)

	taskA := newBusServiceOnClock(t, database, roomsA, nil)
	gateB := newGatedAppends(databaseB, nil)
	deps := testServiceDeps(databaseB)
	deps.Persistence = gateB
	deps.Rooms, deps.TestHooks, deps.Settle = roombus.Over(roomsB), true, time.Hour
	taskB := newSeamService(t, deps)
	testcleanup.Add(t, gateB.release)
	taskA.roomQueries.wait, taskB.roomQueries.wait = roomWait(t), roomWait(t)

	notesA := watchCatchUps(t, taskA)
	notesB := watchCatchUps(t, taskB)
	releasedA := make(chan string, 256)
	taskA.persistence.pgVersioned().afterAppendRelease = func(room string) {
		select {
		case releasedA <- room:
		default:
			t.Errorf("the test read no append release note for %s", room)
		}
	}
	pair := processPair{
		database: database, artifactID: artifactID,
		taskA: taskA, serverA: newTestServer(t, taskA),
		taskB: taskB, serverB: newTestServer(t, taskB), gateB: gateB,
		roomsA: roomsA, roomsB: roomsB, traceB: traceB, busServer: busServer,
		catchUpsA: notesA, catchUpsB: notesB, appendReleasesA: releasedA,
	}
	seedServiceText(t, taskA, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, taskA, artifactID)
	for _, change := range prepare {
		change(pair)
	}
	pair.runRoomSync(t)
	ctx := testwait.Context(t)
	testwait.Eventually(t, "process A's room bus to answer process B", func() bool {
		return taskB.roomBus.Probe(ctx, taskA.ProcessID()) == nil
	})
	testwait.Eventually(t, "process B's room bus to answer process A", func() bool {
		return taskA.roomBus.Probe(ctx, taskB.ProcessID()) == nil
	})
	return pair
}

func newBusServiceOnClock(t *testing.T, database *store.Store, rooms *envoybus.Rooms, serviceClock clock.Clock) *Service {
	t.Helper()
	deps := testServiceDeps(database)
	deps.Rooms, deps.TestHooks = roombus.Over(rooms), true
	deps.Settle, deps.Clock = time.Hour, serviceClock
	return newSeamService(t, deps)
}

func newBusRooms(t *testing.T, url, name string) *envoybus.Rooms {
	t.Helper()
	rooms, err := envoybus.ConnectRooms(t.Name()+"/"+name, []string{url}, func(string) (string, bool) {
		return "", false
	}, natscred.Credential{}, testSigningKey.Derive("dispatch document rooms v1"))
	if err != nil {
		t.Fatalf("connect %s to the room bus: %v", name, err)
	}
	testcleanup.Add(t, func() {
		if err := rooms.Close(); err != nil {
			t.Errorf("close %s's room bus connection: %v", name, err)
		}
	})
	testwait.Eventually(t, name+"'s connection to the room bus", rooms.Connected)
	return rooms
}
