package docs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/reearth/ygo/awareness"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Awareness - readers' cursors and presence - crosses processes through the awareness relay
// (awareness_relay.go): each process sends its own rooms' awareness on documentAwarenessChannel and
// applies the others' to a room of its own that a reader of its own is in. The tests here run two
// services on one database, as production's two tasks are, each with its own document socket and
// its own room sync.
//
// Each process pair here runs on a clocktest fake that nothing moves (clocktest.Held). No send a
// test waits on times out, however loaded the machine: the relay arms the bound on each of its
// sends (roomSyncSendTimeout) on the service's clock (relayClock), and the pair's socket writes
// end at the test's give-up (process_pair_test.go). Each test's room sync runs its listener hub
// on a clocktest fake that nothing moves (runAwarenessOnClock), so the hub's idle wait and ping
// bound never end the connection a relayed marker crosses. Each pair's rooms keep an awareness
// client they hear nothing from for stagedAhead (Server.AwarenessExpiry), because ygo's expiry
// reads the wall clock and its end would drop a client a test still waits on. Nothing these tests
// check waits for a timer of the service's clock. The coalesce window (awarenessCoalesceWindow)
// is time.AfterFunc on the real clock.

// The awareness client ids the readers below announce, as a Yjs provider announces its
// document's client id.
const (
	aliceClient uint64 = 1001
	bobClient   uint64 = 2002
)

// runAwarenessOnClock runs service's room sync, as cmd/dispatch does, on a listener hub whose waits
// run on hubClock (runRoomSyncOnClock), and returns a channel that receives each awareness
// notification once the service's relay has handled it.
func runAwarenessOnClock(t *testing.T, service *Service, hubClock *clocktest.Fake) <-chan awarenessMessage {
	t.Helper()
	rs := newRoomSync(service)
	relay := rs.awareness
	handled := make(chan awarenessMessage, 256)
	rs.awareness = func(ctx context.Context, payload string) {
		relay(ctx, payload)
		var message awarenessMessage
		if err := json.Unmarshal([]byte(payload), &message); err != nil {
			t.Errorf("an awareness notification does not parse: %v: %s", err, payload)
			return
		}
		select {
		case handled <- message:
		default:
			t.Errorf("the test read no note of an awareness notification for %s", message.Room)
		}
	}
	runRoomSyncOnClock(t, rs, hubClock)
	return handled
}

// cursorOf is a reader's awareness state as the dashboard announces it.
func cursorOf(login string, at int) map[string]any {
	return map[string]any{"user": map[string]any{"name": login}, "cursor": map[string]any{"anchor": at, "head": at}}
}

// holdsAwareness is an AwaitAwareness condition: client's state is want, compared as JSON values.
func holdsAwareness(client uint64, want any) func(map[uint64]json.RawMessage) bool {
	encoded, _ := json.Marshal(want)
	var wanted any
	_ = json.Unmarshal(encoded, &wanted)
	return func(states map[uint64]json.RawMessage) bool {
		raw, present := states[client]
		if !present {
			return false
		}
		var got any
		return json.Unmarshal(raw, &got) == nil && reflect.DeepEqual(got, wanted)
	}
}

// lacksAwareness is an AwaitAwareness condition: client has no state.
func lacksAwareness(client uint64) func(map[uint64]json.RawMessage) bool {
	return func(states map[uint64]json.RawMessage) bool {
		_, present := states[client]
		return !present
	}
}

// keepRelayedClientsOnTaskB turns task B's awareness expiry off: Server.AwarenessExpiry 0 starts
// no expiry sweep, and ygo reads it as it makes each room, so this fails the test when task B
// already holds one. A room of task B then keeps a client relayed to it until a removal of it
// arrives, and a test whose reader on task B must lose alice's cursor calls it, so that the wait
// for that ends on her relayed removal and on nothing else. Task B's expiry would not take her
// from bob by itself: ygo hands a room's sockets an awareness change only from a peer's own frame
// and from an injected one (provider/websocket peer.go, cluster.go), and an expiry is neither.
// What it does is mark her removed at the clock she stands at once task B has heard nothing of
// her for awarenessExpiry (30 s), after which her relayed removal at that clock is no news to the
// room (the clock gate of awareness.ApplyUpdate) and never reaches bob: a relay slower than the
// expiry, as on a loaded machine, would fail a correct run at the shared wait's give-up.
func keepRelayedClientsOnTaskB(t *testing.T, pair processPair) {
	t.Helper()
	if rooms := pair.taskB.srv.Rooms(); len(rooms) > 0 {
		t.Fatalf("task B already holds rooms %v, which keep the awareness expiry they were made with", rooms)
	}
	pair.taskB.srv.AwarenessExpiry = 0
}

// roomHoldsClient reports whether service's resident room of artifactID holds a state of client.
func roomHoldsClient(service *Service, artifactID string, client uint64) bool {
	aw, resident := service.srv.GetAwareness(artifactID)
	if !resident {
		return false
	}
	_, held := aw.GetStates()[client]
	return held
}

// setAwareness announces client's state through reader, failing the test when it cannot.
func setAwareness(t *testing.T, reader *docstest.Peer, client uint64, state any) {
	t.Helper()
	if err := reader.SetAwareness(client, state); err != nil {
		t.Fatalf("announce client %d's awareness: %v", client, err)
	}
}

// requireAwareness waits for reader to see states that hold, failing with what as the cause.
func requireAwareness(t *testing.T, reader *docstest.Peer, holds func(map[uint64]json.RawMessage) bool, what string) {
	t.Helper()
	if err := reader.AwaitAwareness(t, holds); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// A reader's cursor set on one process reaches a reader of the same document on the other, each
// way, and so does its next move.
func TestAwarenessSetOnOneProcessReachesAReaderOnTheOther(t *testing.T) {
	t.Parallel()
	pair := newProcessPairExpiringOnClock(t, nil, clocktest.Held(), stagedAhead)
	runAwarenessOnClock(t, pair.taskA, clocktest.Held())
	runAwarenessOnClock(t, pair.taskB, clocktest.Held())
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")

	setAwareness(t, alice, aliceClient, cursorOf("alice", 1))
	requireAwareness(t, bob, holdsAwareness(aliceClient, cursorOf("alice", 1)), "alice's cursor on task A reaching bob on task B")
	setAwareness(t, bob, bobClient, cursorOf("bob", 2))
	requireAwareness(t, alice, holdsAwareness(bobClient, cursorOf("bob", 2)), "bob's cursor on task B reaching alice on task A")
	setAwareness(t, alice, aliceClient, cursorOf("alice", 3))
	requireAwareness(t, bob, holdsAwareness(aliceClient, cursorOf("alice", 3)), "alice's cursor moving on task A reaching bob on task B")
}

// Every reader who moves at the same moment on one process reaches the readers on the other, not
// only the last of them: ygo's outbound lane keeps one awareness blob per room, latest only
// (internal/relaylane/lane.go), and each blob holds only the clients the change it came from
// touched, so a relay that sent what that lane handed it would drop the cursors it superseded
// until each client's next heartbeat - 15 s in a browser, and never for the readers here, which
// send none. The one other path a cursor of theirs has to bob is task A's answer to the query
// task B sends as bob's open loads its room (RoomActivated, answer), which carries every client
// task A's room holds: answered after the readers moved, it would bring all five at once and
// hide a cursor the relay dropped, so they move only once task A has answered it. A cursor the
// relay dropped then never reaches bob, and the wait for all five ends on their arrival and on
// nothing else.
func TestEveryReaderMovingAtOnceOnOneProcessReachesAReaderOnTheOther(t *testing.T) {
	t.Parallel()
	pair := newProcessPairExpiringOnClock(t, nil, clocktest.Held(), stagedAhead)
	handledA := runAwarenessOnClock(t, pair.taskA, clocktest.Held())
	runAwarenessOnClock(t, pair.taskB, clocktest.Held())
	const movers = 5
	readers := make([]*docstest.Peer, movers)
	for reader := range readers {
		readers[reader] = pair.openReader(t, pair.serverA, fmt.Sprintf("reader%d", reader))
	}
	bob := pair.openReader(t, pair.serverB, "bob")
	// Task A's relay answers a query as it handles it (received), before the note this reads.
	for {
		message := testwait.Receive(t, "task A to answer the query task B sent as bob's open loaded its room", handledA)
		if message.Room == pair.artifactID && message.Query && message.Sender == pair.taskB.relaySender() {
			break
		}
	}

	// Each reader announces its own client in the same instant, as a room of readers typing does.
	start := make(chan struct{})
	var moved sync.WaitGroup
	for reader, peer := range readers {
		moved.Add(1)
		go func() {
			defer moved.Done()
			<-start
			if err := peer.SetAwareness(movingClient(reader), cursorOf(fmt.Sprintf("reader%d", reader), reader)); err != nil {
				t.Errorf("announce reader %d's cursor: %v", reader, err)
			}
		}()
	}
	close(start)
	testwait.Returns(t, "the readers' announcements to be written", moved.Wait)

	held := func(states map[uint64]json.RawMessage) bool {
		for reader := range readers {
			if !holdsAwareness(movingClient(reader), cursorOf(fmt.Sprintf("reader%d", reader), reader))(states) {
				return false
			}
		}
		return true
	}
	requireAwareness(t, bob, held, fmt.Sprintf("the cursors %d readers on task A set at once reaching bob on task B", movers))
}

// movingClient is the awareness client of the reader'th reader in the test above, as a provider
// announces its tab's own.
func movingClient(reader int) uint64 { return 3_000 + uint64(reader) }

// A reader who opens the document second, on the other process, sees the first reader's cursor
// at once: the room that loads for it asks the other processes for their readers' states, and
// they answer. The test's readers send no heartbeat, so nothing else would bring it.
func TestAReaderOpeningSecondOnTheOtherProcessSeesTheFirstReadersAwareness(t *testing.T) {
	t.Parallel()
	pair := newProcessPairExpiringOnClock(t, nil, clocktest.Held(), stagedAhead)
	runAwarenessOnClock(t, pair.taskA, clocktest.Held())
	runAwarenessOnClock(t, pair.taskB, clocktest.Held())
	alice := pair.openReader(t, pair.serverA, "alice")
	setAwareness(t, alice, aliceClient, cursorOf("alice", 1))
	testwait.Until(t, "task A's room to hold alice's cursor", func() (bool, bool) {
		held := roomHoldsClient(pair.taskA, pair.artifactID, aliceClient)
		return held, held
	})

	bob := pair.openReader(t, pair.serverB, "bob")
	requireAwareness(t, bob, holdsAwareness(aliceClient, cursorOf("alice", 1)),
		"bob, opening second on task B, seeing the cursor alice set on task A")
}

// A reader who joins a room already resident on its process, and that loaded with no reader in
// it, asks for the other processes' readers' states as it joins: the load asked nobody.
func TestAReaderJoiningAResidentRoomOnTheOtherProcessSeesTheFirstReadersAwareness(t *testing.T) {
	t.Parallel()
	pair := newProcessPairExpiringOnClock(t, nil, clocktest.Held(), stagedAhead)
	runAwarenessOnClock(t, pair.taskA, clocktest.Held())
	handledB := runAwarenessOnClock(t, pair.taskB, clocktest.Held())
	alice := pair.openReader(t, pair.serverA, "alice")
	setAwareness(t, alice, aliceClient, cursorOf("alice", 1))
	waitForAwarenessState(t, handledB, pair.artifactID, "alice's state reaching task B")
	if err := pair.taskB.warmLiveDocument(testwait.Context(t), pair.artifactID); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
	if roomHoldsClient(pair.taskB, pair.artifactID, aliceClient) {
		t.Fatal("task B's room, loaded with no reader, already holds alice's cursor, so nothing here is tested")
	}

	bob := pair.openReader(t, pair.serverB, "bob")
	requireAwareness(t, bob, holdsAwareness(aliceClient, cursorOf("alice", 1)),
		"bob, joining task B's resident room, seeing the cursor alice set on task A")
}

// A reader leaving on one process leaves on the other: ygo's removal of the departing peer's
// states is relayed like any other change.
func TestADisconnectOnOneProcessRemovesTheClientsAwarenessOnTheOther(t *testing.T) {
	t.Parallel()
	pair := newProcessPairExpiringOnClock(t, nil, clocktest.Held(), stagedAhead)
	keepRelayedClientsOnTaskB(t, pair)
	runAwarenessOnClock(t, pair.taskA, clocktest.Held())
	runAwarenessOnClock(t, pair.taskB, clocktest.Held())
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")
	setAwareness(t, alice, aliceClient, cursorOf("alice", 1))
	requireAwareness(t, bob, holdsAwareness(aliceClient, cursorOf("alice", 1)), "alice's cursor on task A reaching bob on task B")

	testwait.Returns(t, "alice's reader to stop once her socket is closed", alice.Close)
	requireAwareness(t, bob, lacksAwareness(aliceClient), "alice leaving task A removing her from bob's reader on task B")
}

// A room this process closes itself - here a forced close, as a replaced history, a closed issue
// or a failed room's eviction makes - removes its readers' states on the other processes too,
// though the close disconnects them and tears the room's relay down together.
func TestARoomThisProcessClosesRemovesItsReadersAwarenessOnTheOther(t *testing.T) {
	t.Parallel()
	pair := newProcessPairExpiringOnClock(t, nil, clocktest.Held(), stagedAhead)
	keepRelayedClientsOnTaskB(t, pair)
	runAwarenessOnClock(t, pair.taskA, clocktest.Held())
	runAwarenessOnClock(t, pair.taskB, clocktest.Held())
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")
	setAwareness(t, alice, aliceClient, cursorOf("alice", 1))
	requireAwareness(t, bob, holdsAwareness(aliceClient, cursorOf("alice", 1)), "alice's cursor on task A reaching bob on task B")

	var closed error
	testwait.Returns(t, "task A's close of alice's room to return", func() { closed = pair.taskA.srv.CloseRoom(pair.artifactID, true) })
	if closed != nil {
		t.Fatalf("close task A's room: %v", closed)
	}
	testwait.Receive(t, "alice's socket to end with the close of her room", alice.Ended)
	requireAwareness(t, bob, lacksAwareness(aliceClient), "task A closing alice's room removing her from bob's reader on task B")
}

// waitForAwarenessState waits for handled to note an awareness state update (not a query) for
// artifactID, which the relay has handled by then.
func waitForAwarenessState(t *testing.T, handled <-chan awarenessMessage, artifactID, what string) {
	t.Helper()
	for {
		message := testwait.Receive(t, fmt.Sprintf("%s: an awareness state for %s handled", what, artifactID), handled)
		if message.Room == artifactID && !message.Query {
			return
		}
	}
}

// Another process's awareness is applied only to a room this process holds with a reader of its
// own in it: it does not load the document on a process no reader of it is on, and it does not
// reach - nor restamp the idle clock of - a room resident here with nobody reading it.
func TestRelayedAwarenessNeitherLoadsNorKeepsARoomWithNoReaderOfItsOwn(t *testing.T) {
	t.Parallel()
	pair := newProcessPairExpiringOnClock(t, nil, clocktest.Held(), stagedAhead)
	runAwarenessOnClock(t, pair.taskA, clocktest.Held())
	handledB := runAwarenessOnClock(t, pair.taskB, clocktest.Held())
	alice := pair.openReader(t, pair.serverA, "alice")

	setAwareness(t, alice, aliceClient, cursorOf("alice", 1))
	waitForAwarenessState(t, handledB, pair.artifactID, "alice's state reaching task B, which holds no room")
	if slices.Contains(pair.taskB.srv.Rooms(), pair.artifactID) {
		t.Fatal("alice's awareness loaded a room on task B, where nobody reads the document")
	}

	if err := pair.taskB.warmLiveDocument(testwait.Context(t), pair.artifactID); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
	setAwareness(t, alice, aliceClient, cursorOf("alice", 2))
	waitForAwarenessState(t, handledB, pair.artifactID, "alice's next state reaching task B, which holds a room with no reader")
	if roomHoldsClient(pair.taskB, pair.artifactID, aliceClient) {
		t.Fatal("alice's awareness reached task B's room, which no reader of task B is in: relayed heartbeats would keep it resident")
	}
}

// A client whose state is too large for one notification is dropped and counted rather than sent,
// on every batch that carries it, and what the room relays after it still crosses. The count is
// not always one: nothing takes an oversized client off the list this process answers queries
// from, and a query is answered with the state of every local client (the query note at the top
// of awareness_relay.go, answer), so the query task B sends as bob's open activates the room
// there offers alice's state to the size check again. How many batches carry it is what
// scheduling decides; the invariant is that every one of them was dropped, so none of them
// reached task B.
func TestAnAwarenessStateTooLargeToRelayIsDroppedAndCounted(t *testing.T) {
	t.Parallel()
	pair := newProcessPairExpiringOnClock(t, nil, clocktest.Held(), stagedAhead)
	// Each batch of the room that carries alice's client as a state rather than a removal offers
	// that state to the size check once (awarenessNotifications), so these offers are what the
	// drops counted below are owed against. The window is opened before either reader connects,
	// since task B queries task A as bob's open activates the room there and the answer's batch
	// carries alice's state like any other.
	var offered atomic.Uint64
	pair.taskA.beforeAwarenessResolve = func(room string, batch map[uint64]awarenessEntry) {
		if entry, carried := batch[aliceClient]; room == pair.artifactID && carried && !entry.removed {
			offered.Add(1)
		}
	}
	runAwarenessOnClock(t, pair.taskA, clocktest.Held())
	runAwarenessOnClock(t, pair.taskB, clocktest.Held())
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")

	oversized := map[string]any{"user": map[string]any{"name": strings.Repeat("a", roomSyncPayloadLimit)}}
	setAwareness(t, alice, aliceClient, oversized)
	testwait.Until(t, "task A's relay to count the oversized state", func() (uint64, bool) {
		dropped := pair.taskA.awarenessRelay.oversized.Load()
		return dropped, dropped >= 1
	})
	const otherClient = aliceClient + 1
	setAwareness(t, alice, otherClient, cursorOf("alice", 1))
	requireAwareness(t, bob, holdsAwareness(otherClient, cursorOf("alice", 1)), "the small state after the oversized one reaching bob on task B")
	if _, present := bob.AwarenessStates()[aliceClient]; present {
		t.Fatal("the oversized state reached bob on task B")
	}
	if offered.Load() == 0 {
		t.Fatal("no batch of task A's room carried the oversized state, so the drops below stand for nothing")
	}
	// The drop is counted after this window has run, so a flush already in flight leaves the two
	// counts apart until it reaches the size check: this waits for that flush rather than for a
	// time, and a state sent instead of dropped never closes the gap.
	testwait.Until(t, "task A's relay to count a drop for every batch that carried the oversized state", func() (string, bool) {
		dropped, carried := pair.taskA.awarenessRelay.oversized.Load(), offered.Load()
		return fmt.Sprintf("%d drops counted for %d batches that carried it", dropped, carried), dropped == carried
	})
}

// awarenessStates is one y-protocols awareness update announcing count clients from first, each at
// clock with state, as one peer's frame carries them: the state of a cursor, or "null" to take
// those clients away as the disconnect of the peer that sent them does. It is the one encoder the
// tests of this package announce awareness clients with.
func awarenessStates(first, count, clock uint64, state string) []byte {
	return encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarUint(count)
		for client := first; client < first+count; client++ {
			encoder.WriteVarUint(client)
			encoder.WriteVarUint(clock)
			encoder.WriteVarString(state)
		}
	})
}

// floodState is the state each client of a flood announces below.
const floodState = `{"user":{"name":"flood"}}`

// relayedClients is how many of room's clients service's relay is sending to the other processes.
func relayedClients(service *Service, room string) int {
	relay := service.awarenessRelay
	relay.mu.Lock()
	defer relay.mu.Unlock()
	return len(relay.local[room])
}

// One frame inventing far more awareness clients than any room has readers costs the room, and
// the other processes, the bound and no more: the room takes the bound's clients of the frame
// and refuses the rest (maxAwarenessClientsPerRoom), and the relay sends those in the few
// notifications they fill, not one per client. What keeps such a frame from reaching a room at
// all is the bound each socket is held to before ygo applies it (awareness_limit.go); this one
// is applied to the room's awareness directly, as ygo's own expiry and removal paths do. No reader
// holds task A's room, so task A's rooms stay resident for the test's run (holdRoomsResident),
// held before the pair loads any: a room ygo's idle sweep retired on a slow run would hold none of
// the frame's clients.
func TestAnAwarenessFrameOverTheClientBoundRelaysNoMoreThanTheBound(t *testing.T) {
	t.Parallel()
	pair := newSeededProcessPairOnClock(t, "First.\n\nSecond.\n", nil, clocktest.Held())
	pair.taskA.srv.AwarenessExpiry, pair.taskB.srv.AwarenessExpiry = stagedAhead, stagedAhead
	handledB := runAwarenessOnClock(t, pair.taskB, clocktest.Held())
	if err := pair.taskA.warmLiveDocument(testwait.Context(t), pair.artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	aw, resident := pair.taskA.srv.GetAwareness(pair.artifactID)
	if !resident {
		t.Fatal("task A's room is not resident, so it has no awareness to flood")
	}

	const flood = 8 * maxAwarenessClientsPerRoom
	if err := aw.ApplyUpdate(awarenessStates(1, flood, 1, floodState), "a peer of task A"); err != nil {
		t.Fatalf("apply a frame of %d awareness clients: %v", flood, err)
	}
	testwait.Until(t, "task A's relay to be sending the bound's clients of the frame", func() (int, bool) {
		sending := relayedClients(pair.taskA, pair.artifactID)
		return sending, sending == maxAwarenessClientsPerRoom
	})
	tracked, err := pair.taskA.heldAwarenessClients(pair.artifactID)
	if err != nil {
		t.Fatalf("read the awareness task A's room holds: %v", err)
	}
	if tracked != maxAwarenessClientsPerRoom {
		t.Fatalf("task A's room tracks %d of the frame's %d clients, want the bound's %d", tracked, flood, maxAwarenessClientsPerRoom)
	}

	sends, relayed := 0, 0
	for relayed < maxAwarenessClientsPerRoom {
		message := testwait.Receive(t, fmt.Sprintf("task B to hear the bound's %d awareness clients, of which it has heard %d in %d notifications",
			maxAwarenessClientsPerRoom, relayed, sends), handledB)
		if message.Room != pair.artifactID || message.Query {
			continue
		}
		sends++
		entries, err := relayNotificationUpdate(message)
		if err != nil {
			t.Fatalf("read a relayed awareness update: %v", err)
		}
		relayed += len(entries)
	}
	if relayed > maxAwarenessClientsPerRoom || sends > maxAwarenessClientsPerRoom {
		t.Fatalf("a frame of %d clients relayed %d of them in %d notifications, past the %d-client bound",
			flood, relayed, sends, maxAwarenessClientsPerRoom)
	}
	t.Logf("a frame of %d awareness clients relayed %d of them in %d notifications", flood, relayed, sends)
}

// The clients of a flood that leaves give their entries back as they go: a room's bound counts
// the clients it holds now, not every client id it has ever heard of, so a cursor announced just
// after a frame of thousands has gone is taken by the room and relayed at once rather than
// refused until the frame's clients have expired and been purged.
func TestAwarenessClientsThatLeaveFreeTheRoomsBoundAtOnce(t *testing.T) {
	t.Parallel()
	pair := newProcessPairExpiringOnClock(t, nil, clocktest.Held(), stagedAhead)
	runAwarenessOnClock(t, pair.taskA, clocktest.Held())
	runAwarenessOnClock(t, pair.taskB, clocktest.Held())
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")
	aw, resident := pair.taskA.srv.GetAwareness(pair.artifactID)
	if !resident {
		t.Fatal("task A's room is not resident, so it has no awareness to flood")
	}

	const flood = 8 * maxAwarenessClientsPerRoom
	if err := aw.ApplyUpdate(awarenessStates(1, flood, 1, floodState), "a peer of task A"); err != nil {
		t.Fatalf("apply a frame of %d awareness clients: %v", flood, err)
	}
	testwait.Until(t, "task A's relay to be sending the bound's clients of the frame", func() (int, bool) {
		sending := relayedClients(pair.taskA, pair.artifactID)
		return sending, sending == maxAwarenessClientsPerRoom
	})
	if err := aw.ApplyUpdate(awarenessStates(1, flood, 1, "null"), "a peer of task A"); err != nil {
		t.Fatalf("take the frame's %d awareness clients away: %v", flood, err)
	}
	testwait.Until(t, "task A's relay to be sending none of the frame's clients once they have left", func() (int, bool) {
		sending := relayedClients(pair.taskA, pair.artifactID)
		return sending, sending == 0
	})

	// A client id of the joining reader's own: the frame claims 1 through flood, and a client the
	// frame has left a tombstone of stands at a clock of its own.
	const joined = flood + aliceClient
	setAwareness(t, alice, joined, cursorOf("alice", 1))
	requireAwareness(t, bob, holdsAwareness(joined, cursorOf("alice", 1)),
		fmt.Sprintf("alice's cursor, announced on task A just after a frame of %d clients had come and gone, reaching bob on task B", flood))
}

// A batch too large for one notification is split across several, each within the limit and
// holding whole clients, and a client too large for any is dropped and counted.
func TestAnAwarenessBatchIsSplitAcrossNotificationsWithinTheLimit(t *testing.T) {
	t.Parallel()
	relay := newAwarenessRelay(&Service{processID: "00000000-0000-0000-0000-000000000001"})
	room := "00000000-0000-0000-0000-000000000002"
	batch := make(map[uint64]awarenessEntry)
	for client := uint64(1); client <= 5; client++ {
		state := `{"name":"` + strings.Repeat("x", 2_500) + `"}`
		entries, err := decodeAwarenessEntries(awarenessStates(client, 1, client, state))
		if err != nil {
			t.Fatal(err)
		}
		batch[client] = entries[0]
	}
	huge, err := decodeAwarenessEntries(awarenessStates(99, 1, 1, `{"name":"`+strings.Repeat("y", roomSyncPayloadLimit)+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	batch[99] = huge[0]

	payloads := relay.awarenessNotifications(room, batch)
	if len(payloads) < 2 {
		t.Fatalf("five clients of about 2.5 kB each went out in %d notifications, want them split", len(payloads))
	}
	var sent []uint64
	for _, payload := range payloads {
		if len(payload) > roomSyncPayloadLimit {
			t.Errorf("a notification of %d bytes passes the %d-byte limit", len(payload), roomSyncPayloadLimit)
		}
		var message awarenessMessage
		if err := json.Unmarshal([]byte(payload), &message); err != nil {
			t.Fatal(err)
		}
		if message.Room != room || message.Sender != relay.host.relaySender() {
			t.Fatalf("a notification names room %q and sender %q", message.Room, message.Sender)
		}
		update, err := base64.StdEncoding.DecodeString(message.Data)
		if err != nil {
			t.Fatal(err)
		}
		entries, err := decodeAwarenessEntries(update)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			sent = append(sent, entry.client)
		}
	}
	if want := []uint64{1, 2, 3, 4, 5}; !slices.Equal(sent, want) {
		t.Fatalf("the notifications carry clients %v, want %v, each once", sent, want)
	}
	if dropped := relay.oversized.Load(); dropped != 1 {
		t.Fatalf("the relay counted %d oversized states, want 1", dropped)
	}
}

// Every document socket's upgrade names the process serving it.
func TestTheDocumentWebsocketUpgradeNamesItsProcess(t *testing.T) {
	t.Parallel()
	pair := newProcessPairExpiringOnClock(t, nil, clocktest.Held(), stagedAhead)
	reader := pair.openReader(t, pair.serverA, "alice")
	if pair.taskA.hostname == "" {
		t.Fatal("the service read no host name")
	}
	if served := reader.UpgradeHeader.Get(ProcessHeader); served != pair.taskA.hostname {
		t.Fatalf("the upgrade names %q as its process, want %q; header %v", served, pair.taskA.hostname, reader.UpgradeHeader)
	}
}

// A relay's Close sends every batch pending when it began before it returns, and a record made
// after it began changes no batch and arms no window, so nothing of it is ever sent: Close stops
// the relay's sends under the relay's lock before it takes the pending rooms
// (awarenessRelay.sends), and record reads that stop under the same lock. The relay runs on a host
// of the test's own, which holds each send until the test lets it go and keeps each window a
// record arms until the test runs it, as the coalescing window's end would. So while Close is
// held in the send of one room's batch, the other room's batch is still pending, and the record
// made then would join it were the stop not read; and Close is seen waiting for the windows the
// pending batches armed.
func TestAnAwarenessRelayAfterItsCloseSendsNothingNewAndFlushesWhatWasPending(t *testing.T) {
	t.Parallel()
	const lateClient uint64 = 3003
	host := &closingRelayHost{flushes: make(chan func(), 4), sent: make(chan string), sendOn: make(chan struct{})}
	relay := newAwarenessRelay(host)
	pendingAtClose := map[string]uint64{
		"00000000-0000-0000-0000-000000000003": aliceClient,
		"00000000-0000-0000-0000-000000000004": bobClient,
	}
	var windows []func()
	for room, client := range pendingAtClose {
		relay.record(room, nil, awarenessRemovalOf(t, client, 3))
		windows = append(windows, testwait.Receive(t, "the window a removal armed for its room's batch", host.flushes))
	}

	closed := make(chan error, 1)
	go func() { closed <- relay.Close() }()
	for sends := range len(pendingAtClose) {
		room, clients := relayedOf(t, testwait.Receive(t, "Close to send a batch pending when it began", host.sent))
		if want, pending := pendingAtClose[room]; !pending || !slices.Equal(clients, []uint64{want}) {
			t.Fatalf("Close sent clients %v of room %s, want the one batch pending for it when Close began", clients, room)
		}
		delete(pendingAtClose, room)
		if sends == 0 {
			// Close is held in this send, so the other room's batch is still pending, and this
			// room's has been taken: a record into each comes after the close began.
			for other := range pendingAtClose {
				relay.record(other, nil, awarenessRemovalOf(t, lateClient, 5))
			}
			relay.record(room, nil, awarenessRemovalOf(t, lateClient, 5))
			if armed := len(host.flushes); armed != 0 {
				t.Fatalf("a record after the close began armed %d windows, want none", armed)
			}
		}
		host.sendOn <- struct{}{}
	}
	// Close waits now for the windows the pending batches armed, which only this test runs.
	select {
	case err := <-closed:
		t.Fatalf("Close returned (%v) while the windows the pending batches armed had not run", err)
	default:
	}
	// A window that found anything to send would wait in its send for good, which fails the wait.
	testwait.Returns(t, "the windows the pending batches armed to run and send nothing", func() {
		for _, window := range windows {
			window()
		}
	})
	if err := testwait.Receive(t, "Close to return once the windows the pending batches armed ran", closed); err != nil {
		t.Fatalf("close the relay: %v", err)
	}
	testwait.Returns(t, "a second Close to return at once", func() { _ = relay.Close() })
}

// awarenessRemovalOf is the entry of client's removal at clock at, as the relay's own observer
// records a reader leaving.
func awarenessRemovalOf(t *testing.T, client, at uint64) []awarenessEntry {
	t.Helper()
	entries, err := decodeAwarenessEntries(awarenessStates(client, 1, at, "null"))
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// relayedOf is the room one notification of the relay's names and the clients it carries, in its
// order.
func relayedOf(t *testing.T, payload string) (room string, clients []uint64) {
	t.Helper()
	var message awarenessMessage
	if err := json.Unmarshal([]byte(payload), &message); err != nil {
		t.Fatal(err)
	}
	entries, err := relayNotificationUpdate(message)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		clients = append(clients, entry.client)
	}
	return message.Room, clients
}

// closingRelayHost is the awarenessHost of a relay a test closes: it holds no room, so the relay
// reads nothing of one; it keeps each window record arms (coalesceAwareness) for the test to run;
// and it hands the test each notification the relay sends, holding the send until the test lets
// it go (sendOn).
type closingRelayHost struct {
	flushes chan func()
	sent    chan string
	sendOn  chan struct{}
}

func (h *closingRelayHost) roomAwareness(string) (*awareness.Awareness, bool) { return nil, false }

func (h *closingRelayHost) injectAwareness(context.Context, string, []byte) error { return nil }

func (h *closingRelayHost) notifyAwareness(_ context.Context, payload string) error {
	h.sent <- payload
	<-h.sendOn
	return nil
}

// relayClock is the real clock. A send waits for the test, not for the bound armed on it, which
// ends no send here.
func (h *closingRelayHost) relayClock() clock.Clock { return clock.Real() }

func (h *closingRelayHost) relaySender() string { return "closing-relay" }

func (h *closingRelayHost) hasLocalConnection(string) bool { return false }

func (h *closingRelayHost) holdsRoomForReaders(string) bool { return false }

func (h *closingRelayHost) coalesceAwareness(flush func()) { h.flushes <- flush }

func (h *closingRelayHost) awarenessWindows() awarenessWindows { return awarenessWindows{} }

func (h *closingRelayHost) log() *slog.Logger { return logTo(nil) }

func (h *closingRelayHost) countAwarenessChange(string, uint64, awarenessChange) {}
