//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func tapBusAwareness(t *testing.T, pair processPair) <-chan string {
	t.Helper()
	subject, err := envoybus.RoomSubject(pair.artifactID, string(roombus.KindAwareness))
	if err != nil {
		t.Fatalf("name the document's awareness subject: %v", err)
	}
	payloads := make(chan string, 256)
	tap, err := pair.roomsB.Subscribe(subject, envoybus.QueueBound{Messages: 256, Bytes: 4 << 20}, func(message envoybus.RoomMessage) {
		select {
		case payloads <- string(message.Data):
		default:
			t.Errorf("the test read no awareness message on %s", message.Subject)
		}
	}, func(message envoybus.RoomMessage) {
		t.Errorf("the tap dropped an awareness message on %s", message.Subject)
	})
	if err != nil {
		t.Fatalf("tap the document's awareness subject: %v", err)
	}
	testcleanup.Add(t, func() { _ = tap.Close() })
	awaitTap(t, pair)
	return payloads
}

func answersFor(service *Service, room string, client uint64) bool {
	relay := service.awarenessRelay
	relay.mu.Lock()
	defer relay.mu.Unlock()
	_, listed := relay.roomIn(room).local[client]
	return listed
}

func TestAPeerSeesOneCursorChangeOnce(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t)
	postgres, bus := tapPostgresAwareness(t, pair), tapBusAwareness(t, pair)
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")
	askInAnOutage(t, pair)

	setAwareness(t, alice, aliceClient, cursorOf("alice", 1))
	onPostgres := awaitRelayedState(t, postgres, pair.taskA, aliceClient, documentAwarenessChannel)
	onBus := awaitRelayedState(t, bus, pair.taskA, aliceClient, "the bus")
	if onPostgres != onBus {
		t.Fatalf("task A sent alice's cursor change as %s on Postgres and as %s on the bus, want one payload on both", onPostgres, onBus)
	}
	if _, mark := readAwarenessPayload(t, onBus); mark.Outage {
		t.Fatalf("task A, connected to the bus, sent %s with the outage mark", onBus)
	}

	const lastOnPostgres, lastOnBus uint64 = 7_001, 7_002
	if err := pair.taskA.notifyPostgresAwareness(testwait.Context(t), lastStateOnOnePath(t, pair, lastOnPostgres)); err != nil {
		t.Fatalf("send the last state on Postgres: %v", err)
	}
	pair.taskA.roomBus.PublishAwareness(pair.artifactID, []byte(lastStateOnOnePath(t, pair, lastOnBus)))
	last := map[string]any{"user": map[string]any{"name": "last"}}
	requireAwareness(t, bob, holdsAwareness(lastOnPostgres, last), "the state sent on Postgres after alice's change reaching bob")
	requireAwareness(t, bob, holdsAwareness(lastOnBus, last), "the state sent on the bus after alice's change reaching bob")

	seen := 0
	for len(bob.Awareness) > 0 {
		for _, entry := range <-bob.Awareness {
			if entry.Client == aliceClient {
				seen++
			}
		}
	}
	if seen != 1 {
		t.Fatalf("task B took alice's one cursor change from both paths and sent it to bob's browser %d times, want once", seen)
	}
}

func TestACursorThatLeftStaysGoneUntilItsBrowserReturns(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t)
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")

	if err := pair.taskA.SetRoomFaults(roombus.FaultSettings{Hold: []roombus.Kind{roombus.KindAwareness}}); err != nil {
		t.Fatalf("hold task A's awareness back from the bus: %v", err)
	}
	askInAnOutage(t, pair)
	setAwareness(t, alice, aliceClient, cursorOf("alice", 1))
	requireAwareness(t, bob, holdsAwareness(aliceClient, cursorOf("alice", 1)), "alice's cursor reaching bob on Postgres")
	alice.Close()
	requireAwareness(t, bob, func(states map[uint64]json.RawMessage) bool {
		_, present := states[aliceClient]
		return !present
	}, "alice's leaving reaching bob on Postgres")
	if held := pair.taskA.RoomFaultState().Held; held < 2 {
		t.Fatalf("the bus holds %d of task A's awareness messages back, want alice's cursor and her leaving at least", held)
	}

	if err := pair.taskA.SetRoomFaults(roombus.FaultSettings{}); err != nil {
		t.Fatalf("let task A's awareness out on the bus: %v", err)
	}
	const lastOnBus uint64 = 7_002
	pair.taskA.roomBus.PublishAwareness(pair.artifactID, []byte(lastStateOnOnePath(t, pair, lastOnBus)))
	requireAwareness(t, bob, holdsAwareness(lastOnBus, map[string]any{"user": map[string]any{"name": "last"}}),
		"the state sent on the bus after the late copies reaching bob")
	shown := 0
	for len(bob.Awareness) > 0 {
		for _, entry := range <-bob.Awareness {
			if entry.Client == aliceClient && !entry.Removed() {
				shown++
			}
		}
	}
	if shown != 1 {
		t.Fatalf("bob's browser was shown alice's one cursor change %d times, want once: its copy on the bus came after she left", shown)
	}

	returned := pair.openReader(t, pair.serverA, "alice")
	setAwareness(t, returned, aliceClient, cursorOf("alice", 2))
	for sent := false; !sent; {
		for _, entry := range testwait.Receive(t, "alice's state reaching bob at the clock she left at", bob.Awareness) {
			sent = sent || entry.Client == aliceClient && entry.Clock == 1 && !entry.Removed()
		}
	}
	setAwareness(t, returned, aliceClient, cursorOf("alice", 3))
	requireAwareness(t, bob, holdsAwareness(aliceClient, cursorOf("alice", 3)), "alice's next cursor, at a higher clock, reaching bob")
}

func TestABrowserThatReconnectsToAnotherProcessNeverLeavesTheOthersView(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t)
	bob := pair.openReader(t, pair.serverA, "bob")
	carol := pair.openReader(t, pair.serverB, "carol")
	readers := map[string]*docstest.Peer{"bob on task A": bob, "carol on task B": carol}

	former := openPage(t, pair.serverA, pair.artifactID, "alice", aliceClient, 1, cursorOf("alice", 1))
	for name, reader := range readers {
		requireAwareness(t, reader, holdsAwareness(aliceClient, cursorOf("alice", 1)), "alice's cursor reaching "+name)
	}
	current := openPage(t, pair.serverB, pair.artifactID, "alice", aliceClient, 1, cursorOf("alice", 1))
	testwait.Eventually(t, "task B to answer for alice's browser, and task A no more", func() bool {
		return answersFor(pair.taskB, pair.artifactID, aliceClient) && !answersFor(pair.taskA, pair.artifactID, aliceClient)
	})
	if err := former.Close(); err != nil {
		t.Fatalf("end alice's former socket: %v", err)
	}
	testwait.Until(t, "task A to be left with bob's socket alone", func() (int, bool) {
		state := pair.taskA.lockExistingState(pair.artifactID)
		if state == nil {
			return 0, false
		}
		defer pair.taskA.unlockState(pair.artifactID, state)
		return len(state.connected), len(state.connected) == 1
	})
	sendPageState(t, current, pair.artifactID, aliceClient, 2, cursorOf("alice", 2))
	for name, reader := range readers {
		requireAwareness(t, reader, holdsAwareness(aliceClient, cursorOf("alice", 2)), "alice's next cursor, from task B, reaching "+name)
		var shown []uint64
		for len(reader.Awareness) > 0 {
			for _, entry := range <-reader.Awareness {
				if entry.Client != aliceClient {
					continue
				}
				if entry.Removed() {
					t.Fatalf("%s was shown alice leaving at clock %d, though her browser is on task B", name, entry.Clock)
				}
				shown = append(shown, entry.Clock)
			}
		}
		if want := []uint64{1, 2}; !slices.Equal(shown, want) {
			t.Fatalf("%s was shown alice's cursor at clocks %v, want each of %v once", name, shown, want)
		}
	}

	if err := current.Close(); err != nil {
		t.Fatalf("end alice's socket on task B: %v", err)
	}
	for name, reader := range readers {
		requireAwareness(t, reader, lacksAwareness(aliceClient), "alice's leaving reaching "+name)
	}
}

func TestAProcessHearsABrowserThatOnlyAnotherProcessHolds(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t)
	alice := pair.openReader(t, pair.serverA, "alice")
	if pair.taskB.awarenessRelay.hearsRemote(pair.artifactID) {
		t.Fatal("task B hears a browser before one announced itself")
	}

	setAwareness(t, alice, aliceClient, cursorOf("alice", 1))
	testwait.Eventually(t, "task B, which holds no room, to hear alice's browser", func() bool {
		return pair.taskB.awarenessRelay.hearsRemote(pair.artifactID)
	})
	if slices.Contains(pair.taskB.srv.Rooms(), pair.artifactID) {
		t.Fatal("hearing alice's browser loaded a room on task B, where nobody reads the document")
	}
	if pair.taskA.awarenessRelay.hearsRemote(pair.artifactID) {
		t.Fatal("task A counts its own browser as one of another process")
	}

	alice.Close()
	testwait.Until(t, "task B to stop hearing alice's browser once she left task A", func() (bool, bool) {
		hears := pair.taskB.awarenessRelay.hearsRemote(pair.artifactID)
		return hears, !hears
	})
}

func TestEachChangeOfTheBusConnectionAsksForTheOpenRoomsAwareness(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t)
	unread := createIssueDocument(t, pair.database, 2, "# No reader")
	if err := pair.taskA.warmLiveDocument(context.Background(), unread); err != nil {
		t.Fatalf("load task A's room of a document with no reader: %v", err)
	}
	postgres := tapPostgresAwareness(t, pair)
	pair.openReader(t, pair.serverA, "alice")
	pair.openReader(t, pair.serverB, "bob")

	pair.busServer.Stop(t)
	requireAwarenessQueries(t, postgres, pair, true, "once their bus connections ended")
	askInAnOutage(t, pair)
	pair.busServer.Start(t)
	requireAwarenessQueries(t, postgres, pair, false, "once their bus connections were back")
}

func TestARoomLoadDoesNotStopAnEditorInAnotherDocument(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	runAwareness(t, pair.taskA)
	runAwareness(t, pair.taskB)
	typingRoom, alice, observer := openTypingRoom(t, pair)
	carol := pair.openReader(t, pair.serverA, "carol")
	release, loaded := holdRoomLoad(t, pair.taskB, pair.artifactID)
	joined := dialWhileLoading(t, pair.taskB, pair.serverB.URL, pair.artifactID, "0")
	testwait.Until(t, "bob's admitted socket to wait for the held room", func() (int, bool) {
		count := connectedBrowsers(pair.taskB, pair.artifactID)
		return count, count == 1
	})
	setAwareness(t, carol, carolClient, cursorOf("carol", 1))
	testwait.Eventually(t, "task B to hear carol while its room load remains held", func() bool {
		relay := pair.taskB.awarenessRelay
		relay.mu.Lock()
		defer relay.mu.Unlock()
		_, heard := relay.roomIn(pair.artifactID).states[heardClient{sender: pair.taskA.ProcessID(), client: carolClient}]
		return heard
	})

	requireTypingGoesOn(t, pair, typingRoom, alice, observer)
	release()
	if err := testwait.Receive(t, "the held room to finish loading", loaded); err != nil {
		t.Fatal(err)
	}
	bob := testwait.Receive(t, "bob's socket to join the loaded room", joined)
	if bob.err != nil {
		t.Fatalf("join the loaded room: %v", bob.err)
	}
	testcleanup.Add(t, bob.peer.Close)
	requireAwareness(t, bob.peer, holdsAwareness(carolClient, cursorOf("carol", 1)),
		"bob seeing carol after the room's load asks for current awareness")
}
