package docs

import (
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roomowner"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestADisconnectedOwnerRefusesARebuildWhileARemotePageIsOpen(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	room := createDocument(t, database, "before\n")
	_, url := testnats.Start(t)
	bus := testnats.StartProxy(t, url)
	roomsA := newBusRooms(t, bus.URL(), "process-a")
	roomsB := newBusRooms(t, url, "process-b")
	taskA := newBusServiceOnClock(t, database, roomsA, nil)
	taskB := newBusServiceOnClock(t, storetest.SecondProcess(t, database), roomsB, nil)
	pair := processPair{database: database, artifactID: room, taskA: taskA, taskB: taskB,
		serverB: newTestServer(t, taskB)}
	ctx := testwait.Context(t)
	seedServiceText(t, taskA, room, "before\n")
	if err := taskA.Evict(ctx, room); err != nil {
		t.Fatalf("close task A's room: %v", err)
	}
	bus.Cut()
	testwait.Eventually(t, "task A to lose its bus connection", func() bool {
		return !taskA.roomBus.Connected()
	})
	pair.openReader(t, pair.serverB, "bob")
	if taskA.srv.GetDoc(room) != nil || taskA.awarenessRelay.hearsRemote(room) {
		t.Fatal("task A already sees a room or browser, so its outage guard is not needed")
	}
	takeQueryOwner(t, taskA, room)
	standing, err := roomowner.Read(ctx, database.Pool, room)
	if err != nil {
		t.Fatal(err)
	}
	history := historyCountOf(t, taskA, room)
	versions := savedVersionsOf(t, taskA, room)

	_, err = attemptRebuild(taskA, room, capRebuildUpload, func() {})

	if !errors.Is(err, ErrDocumentLive) {
		t.Fatalf("upload rebuild by a disconnected owner: %v, want ErrDocumentLive", err)
	}
	rebuildRefused(t, taskA, room, "a disconnected owner", err, roomOwnerCutOff, uploadAfterAnswer, history)
	corruptStoredHistory(t, database, room)
	history = historyCountOf(t, taskA, room)
	_, _, err = rebuildDocument(t, taskA, room, nil)

	requireLiveRebuildRefusal(t, err, savedVersion(t, database, room), roomOwnerCutOff, askAfterTwoMinutes)
	if after := historyCountOf(t, taskA, room); after != history {
		t.Fatalf("the refused rebuild changed the history from %+v to %+v", history, after)
	}
	if after := savedVersionsOf(t, taskA, room); !maps.Equal(after, versions) {
		t.Fatalf("the refused rebuild changed the saved versions from %v to %v", versions, after)
	}
	if after, err := roomowner.Read(ctx, database.Pool, room); err != nil || after != standing {
		t.Fatalf("the refused rebuild changed the ownership from %+v to %+v: %v", standing, after, err)
	}
}

func TestAnOutageMarkRefusesARebuildOfItsOwnDocumentAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	room := createDocument(t, database, "before\n")
	_, url := testnats.Start(t)
	service := newBusServiceOnClock(t, database, newBusRooms(t, url, "process-a"), nil)
	seedServiceText(t, service, room, "before\n")
	if err := service.Evict(testwait.Context(t), room); err != nil {
		t.Fatal(err)
	}
	mark := func(marked string) {
		newRoomSync(service).awareness(t.Context(), `{"s":"another-process","r":"`+marked+`","q":true,"o":true}`)
	}

	mark("00000000-0000-0000-0000-000000000009")
	if _, err := attemptRebuild(service, room, capRebuildUpload, func() {}); err != nil {
		t.Fatalf("rebuild a document after another document's outage mark: %v", err)
	}
	history := historyCountOf(t, service, room)

	mark(room)
	_, err := attemptRebuild(service, room, capRebuildUpload, func() {})

	rebuildRefused(t, service, room, "a document that a cut-off process has open", err, roomOpenElsewhere, closeThenUpload, history)
}

func TestAStandaloneRebuildWithoutABusReplacesAnUnownedDocument(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		rooms roombus.Transport
	}{
		{"unreachable", roombus.Unreachable()},
		{"default nil", nil},
		{"disabled", roombus.None()},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			deps := testServiceDeps(database)
			deps.Rooms, deps.Settle = test.rooms, time.Hour
			service := newSeamService(t, deps)
			room := createDocument(t, database, "before\n")
			ctx := testwait.Context(t)
			seedServiceText(t, service, room, "before\n")
			if err := service.Evict(ctx, room); err != nil {
				t.Fatal(err)
			}
			if err := service.roomOwners.Release(ctx, database.Pool, room); err != nil {
				t.Fatal(err)
			}
			standing, err := roomowner.Read(ctx, database.Pool, room)
			if err != nil || standing.Owner != "" {
				t.Fatalf("before the command's rebuild ownership is %+v: %v", standing, err)
			}
			history := historyCountOf(t, service, room)

			if _, err := attemptRebuild(service, room, capRebuildUpload, func() {}); err != nil {
				t.Fatalf("upload rebuild without a bus and without an owner: %v", err)
			}
			if after := historyCountOf(t, service, room); after.rows != 1 || after.head != history.head+1 {
				t.Fatalf("the upload left history %+v, want one row at head %d", after, history.head+1)
			}
			if err := service.roomOwners.Release(ctx, database.Pool, room); err != nil {
				t.Fatal(err)
			}
			corruptStoredHistory(t, database, room)
			history = historyCountOf(t, service, room)
			if _, _, err := rebuildDocument(t, service, room, nil); err != nil {
				t.Fatalf("manual rebuild without a bus and without an owner: %v", err)
			}
			if after := historyCountOf(t, service, room); after.rows != 1 || after.head != history.head+1 {
				t.Fatalf("the rebuild left history %+v, want one row at head %d", after, history.head+1)
			}
			if text, err := service.Text(ctx, room); err != nil || text != "before\n" {
				t.Fatalf("read the rebuilt document: %q, %v", text, err)
			}
		})
	}
}

func TestAServerWithoutABusRebuildsADocumentItOwns(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		rooms   roombus.Transport
		refused bool
	}{
		{"no bus in the deployment", roombus.None(), false},
		{"the deployment's bus out of reach", roombus.Unreachable(), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			deps := testServiceDeps(database)
			deps.Rooms, deps.Settle = test.rooms, time.Hour
			service := newSeamService(t, deps)
			room := createDocument(t, database, "before\n")
			ctx := testwait.Context(t)
			seedServiceText(t, service, room, "before\n")
			if err := service.Evict(ctx, room); err != nil {
				t.Fatal(err)
			}
			takeQueryOwner(t, service, room)
			history := historyCountOf(t, service, room)

			_, err := attemptRebuild(service, room, capRebuildUpload, func() {})

			if test.refused {
				if !errors.Is(err, ErrDocumentLive) {
					t.Fatalf("rebuild by an owner that cannot reach the bus: %v, want ErrDocumentLive", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("rebuild by the only process of a deployment without a bus: %v", err)
			}
			if after := historyCountOf(t, service, room); after.rows != 1 || after.head != history.head+1 {
				t.Fatalf("the rebuild left history %+v, want one row at head %d", after, history.head+1)
			}
		})
	}
}

func TestAStandaloneRebuildWithoutABusRefusesALiveOwner(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		rooms roombus.Transport
	}{
		{"unreachable", roombus.Unreachable()},
		{"default nil", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			deps := testServiceDeps(database)
			deps.Rooms, deps.Settle = test.rooms, time.Hour
			command := newSeamService(t, deps)
			room := createDocument(t, database, "before\n")
			ctx := testwait.Context(t)
			seedServiceText(t, command, room, "before\n")
			if err := command.Evict(ctx, room); err != nil {
				t.Fatal(err)
			}
			if err := command.roomOwners.Release(ctx, database.Pool, room); err != nil {
				t.Fatal(err)
			}
			_, url := testnats.Start(t)
			rooms := newBusRooms(t, url, "live-owner")
			owner := newBusServiceOnClock(t, storetest.SecondProcess(t, database), rooms, nil)
			takeQueryOwner(t, owner, room)
			if err := owner.warmLiveDocument(ctx, room); err != nil {
				t.Fatal(err)
			}
			runRoomSync(t, newRoomSync(owner))
			observer := roombus.New(roombus.Over(newBusRooms(t, url, "observer")), command.processID, roombus.Options{})
			testwait.Eventually(t, "the document's owner to answer on its bus", func() bool {
				return observer.Probe(ctx, owner.processID) == nil
			})
			standing, err := roomowner.Read(ctx, database.Pool, room)
			if err != nil || standing.Owner != owner.processID {
				t.Fatalf("the live owner's standing is %+v: %v", standing, err)
			}
			history := historyCountOf(t, command, room)
			versions := savedVersionsOf(t, command, room)

			_, err = attemptRebuild(command, room, capRebuildUpload, func() {})

			if !errors.Is(err, ErrDocumentLive) {
				t.Fatalf("upload rebuild without a connection to the live owner: %v, want ErrDocumentLive", err)
			}
			rebuildRefused(t, command, room, "a live foreign owner", err, roomOwnerUnanswered, uploadAfterAnswer, history)
			corruptStoredHistory(t, database, room)
			history = historyCountOf(t, command, room)
			_, _, err = rebuildDocument(t, command, room, nil)

			requireLiveRebuildRefusal(t, err, savedVersion(t, database, room), roomOwnerUnanswered, askAfterTwoMinutes)
			if after := historyCountOf(t, command, room); after != history {
				t.Fatalf("the refused rebuild changed the history from %+v to %+v", history, after)
			}
			if after := savedVersionsOf(t, command, room); !maps.Equal(after, versions) {
				t.Fatalf("the refused rebuild changed the saved versions from %v to %v", versions, after)
			}
			if after, err := roomowner.Read(ctx, database.Pool, room); err != nil || after != standing {
				t.Fatalf("the refused rebuild changed the owner or fence from %+v to %+v: %v", standing, after, err)
			}
		})
	}
}
