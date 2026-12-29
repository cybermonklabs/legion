package docs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/awareness"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	aliceClient uint64 = 1001
	bobClient   uint64 = 2002
)

func runAwareness(t *testing.T, service *Service) <-chan awarenessMessage {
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
	runRoomSync(t, rs)
	return handled
}

func cursorOf(login string, at int) map[string]any {
	return map[string]any{"user": map[string]any{"name": login}, "cursor": map[string]any{"anchor": at, "head": at}}
}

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

func lacksAwareness(client uint64) func(map[uint64]json.RawMessage) bool {
	return func(states map[uint64]json.RawMessage) bool {
		_, present := states[client]
		return !present
	}
}

func roomHoldsClient(service *Service, artifactID string, client uint64) bool {
	aw, resident := service.srv.GetAwareness(artifactID)
	if !resident {
		return false
	}
	_, held := aw.GetStates()[client]
	return held
}

func setAwareness(t *testing.T, reader *docstest.Peer, client uint64, state any) {
	t.Helper()
	if err := reader.SetAwareness(client, state); err != nil {
		t.Fatalf("announce client %d's awareness: %v", client, err)
	}
}

func requireAwareness(t *testing.T, reader *docstest.Peer, holds func(map[uint64]json.RawMessage) bool, what string) {
	t.Helper()
	started := time.Now()
	if err := reader.WaitForAwareness(roomWait(t), holds); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	t.Logf("%s: %v", what, time.Since(started).Round(time.Millisecond))
}

func TestAwarenessSetOnOneProcessReachesAReaderOnTheOther(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	runAwareness(t, pair.taskA)
	runAwareness(t, pair.taskB)
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")

	setAwareness(t, alice, aliceClient, cursorOf("alice", 1))
	requireAwareness(t, bob, holdsAwareness(aliceClient, cursorOf("alice", 1)), "alice's cursor on task A reaching bob on task B")
	setAwareness(t, bob, bobClient, cursorOf("bob", 2))
	requireAwareness(t, alice, holdsAwareness(bobClient, cursorOf("bob", 2)), "bob's cursor on task B reaching alice on task A")
	setAwareness(t, alice, aliceClient, cursorOf("alice", 3))
	requireAwareness(t, bob, holdsAwareness(aliceClient, cursorOf("alice", 3)), "alice's cursor moving on task A reaching bob on task B")
}

//nolint:paralleltest // it holds five readers' cursors to reaching a reader on the other process within one second, which parallel tests can delay.
func TestEveryReaderMovingAtOnceOnOneProcessReachesAReaderOnTheOther(t *testing.T) {
	pair := newProcessPair(t)
	runAwareness(t, pair.taskA)
	runAwareness(t, pair.taskB)
	const movers = 5
	readers := make([]*docstest.Peer, movers)
	for reader := range readers {
		readers[reader] = pair.openReader(t, pair.serverA, fmt.Sprintf("reader%d", reader))
	}
	bob := pair.openReader(t, pair.serverB, "bob")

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
	moved.Wait()

	held := func(states map[uint64]json.RawMessage) bool {
		for reader := range readers {
			if !holdsAwareness(movingClient(reader), cursorOf(fmt.Sprintf("reader%d", reader), reader))(states) {
				return false
			}
		}
		return true
	}
	if err := bob.WaitForAwareness(time.Second, held); err != nil {
		t.Fatalf("the cursors %d readers on task A set at once did not all reach bob on task B within a second: %v", movers, err)
	}
}

func movingClient(reader int) uint64 { return 3_000 + uint64(reader) }

func TestAReaderOpeningSecondOnTheOtherProcessSeesTheFirstReadersAwareness(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	runAwareness(t, pair.taskA)
	runAwareness(t, pair.taskB)
	alice := pair.openReader(t, pair.serverA, "alice")
	setAwareness(t, alice, aliceClient, cursorOf("alice", 1))
	waitFor(t, roomWait(t), "task A's room to hold alice's cursor", func() bool {
		return roomHoldsClient(pair.taskA, pair.artifactID, aliceClient)
	})

	bob := pair.openReader(t, pair.serverB, "bob")
	requireAwareness(t, bob, holdsAwareness(aliceClient, cursorOf("alice", 1)),
		"bob, opening second on task B, seeing the cursor alice set on task A")
}

func TestAReaderJoiningAResidentRoomOnTheOtherProcessSeesTheFirstReadersAwareness(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	runAwareness(t, pair.taskA)
	handledB := runAwareness(t, pair.taskB)
	alice := pair.openReader(t, pair.serverA, "alice")
	setAwareness(t, alice, aliceClient, cursorOf("alice", 1))
	waitForAwarenessState(t, handledB, pair.artifactID, "alice's state reaching task B")
	if err := pair.taskB.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
	if roomHoldsClient(pair.taskB, pair.artifactID, aliceClient) {
		t.Fatal("task B's room, loaded with no reader, already holds alice's cursor, so nothing here is tested")
	}

	bob := pair.openReader(t, pair.serverB, "bob")
	requireAwareness(t, bob, holdsAwareness(aliceClient, cursorOf("alice", 1)),
		"bob, joining task B's resident room, seeing the cursor alice set on task A")
}

func TestADisconnectOnOneProcessRemovesTheClientsAwarenessOnTheOther(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	runAwareness(t, pair.taskA)
	runAwareness(t, pair.taskB)
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")
	setAwareness(t, alice, aliceClient, cursorOf("alice", 1))
	requireAwareness(t, bob, holdsAwareness(aliceClient, cursorOf("alice", 1)), "alice's cursor on task A reaching bob on task B")

	alice.Close()
	requireAwareness(t, bob, lacksAwareness(aliceClient), "alice leaving task A removing her from bob's reader on task B")

	bob.Close()
	testwait.Until(t, "task B to let bob's socket go", func() (int, bool) {
		count := connectedBrowsers(pair.taskB, pair.artifactID)
		return count, count == 0
	})
	carol := pair.openReader(t, pair.serverA, "carol")
	ended := make(chan struct{})
	serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(ended)
		pair.taskB.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, serverB.Close)
	page := openPage(t, serverB, pair.artifactID, "bob", bobClient, 1, cursorOf("bob", 1))
	requireAwareness(t, carol, holdsAwareness(bobClient, cursorOf("bob", 1)), "bob's cursor on task B reaching carol on task A")
	pair.gateB.hold()
	sendUpdate(t, page, pair.artifactID, typedParagraph(t, "Typed before leaving."))
	testwait.Eventually(t, "the store to hold what bob typed", func() bool { return pair.gateB.waiting.Load() == 1 })
	if err := page.Close(); err != nil {
		t.Fatalf("end bob's socket: %v", err)
	}
	requireAwareness(t, carol, lacksAwareness(bobClient),
		"bob leaving task B removing him from carol's reader on task A while the store still holds what he typed")
	select {
	case <-ended:
		t.Fatal("bob's socket ended before the store took what he typed, so nothing here is tested")
	default:
	}
	pair.gateB.release()
	testwait.Receive(t, "bob's socket to end once the store took what he typed", ended)
}

func TestARoomThisProcessClosesRemovesItsReadersAwarenessOnTheOther(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	runAwareness(t, pair.taskA)
	runAwareness(t, pair.taskB)
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")
	setAwareness(t, alice, aliceClient, cursorOf("alice", 1))
	requireAwareness(t, bob, holdsAwareness(aliceClient, cursorOf("alice", 1)), "alice's cursor on task A reaching bob on task B")

	if err := pair.taskA.srv.CloseRoom(pair.artifactID, true); err != nil {
		t.Fatalf("close task A's room: %v", err)
	}
	requireEnds(t, alice, "task A closing alice's room")
	requireAwareness(t, bob, lacksAwareness(aliceClient), "task A closing alice's room removing her from bob's reader on task B")
}

func waitForAwarenessState(t *testing.T, handled <-chan awarenessMessage, artifactID, what string) {
	t.Helper()
	deadline := time.After(roomWait(t))
	for {
		select {
		case message := <-handled:
			if message.Room == artifactID && !message.Query {
				return
			}
		case <-deadline:
			t.Fatalf("%s: no awareness state for %s handled within %v", what, artifactID, roomWait(t))
		}
	}
}

func TestRelayedAwarenessNeitherLoadsNorKeepsARoomWithNoReaderOfItsOwn(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	runAwareness(t, pair.taskA)
	handledB := runAwareness(t, pair.taskB)
	alice := pair.openReader(t, pair.serverA, "alice")

	setAwareness(t, alice, aliceClient, cursorOf("alice", 1))
	waitForAwarenessState(t, handledB, pair.artifactID, "alice's state reaching task B, which holds no room")
	if slices.Contains(pair.taskB.srv.Rooms(), pair.artifactID) {
		t.Fatal("alice's awareness loaded a room on task B, where nobody reads the document")
	}

	if err := pair.taskB.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
	setAwareness(t, alice, aliceClient, cursorOf("alice", 2))
	waitForAwarenessState(t, handledB, pair.artifactID, "alice's next state reaching task B, which holds a room with no reader")
	if roomHoldsClient(pair.taskB, pair.artifactID, aliceClient) {
		t.Fatal("alice's awareness reached task B's room, which no reader of task B is in: relayed heartbeats would keep it resident")
	}
}

func TestAnAwarenessStateTooLargeToRelayIsDroppedAndCounted(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	var offered atomic.Uint64
	pair.taskA.beforeAwarenessResolve = func(room string, batch map[uint64]awarenessEntry) {
		if entry, carried := batch[aliceClient]; room == pair.artifactID && carried && !entry.removed {
			offered.Add(1)
		}
	}
	runAwareness(t, pair.taskA)
	runAwareness(t, pair.taskB)
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")

	oversized := map[string]any{"user": map[string]any{"name": strings.Repeat("a", roomSyncPayloadLimit)}}
	setAwareness(t, alice, aliceClient, oversized)
	waitFor(t, roomWait(t), "task A's relay to count the oversized state", func() bool {
		return pair.taskA.awarenessRelay.oversized.Load() >= 1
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
	waitFor(t, roomWait(t), "task A's relay to count a drop for every batch that carried the oversized state", func() bool {
		return pair.taskA.awarenessRelay.oversized.Load() == offered.Load()
	})
}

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

const floodState = `{"user":{"name":"flood"}}`

func relayedClients(service *Service, room string) int {
	relay := service.awarenessRelay
	relay.mu.Lock()
	defer relay.mu.Unlock()
	return len(relay.roomIn(room).local)
}

func TestPendingAwarenessAtTheRecordBoundKeepsKnownChanges(t *testing.T) {
	t.Parallel()
	host := &oneRoomRelayHost{closingRelayHost: closingRelayHost{flushes: make(chan func(), 4)}, aw: awareness.New(0)}
	relay := newAwarenessRelay(host)
	removed, err := decodeAwarenessEntries(awarenessStates(10_000, maxAwarenessRecordsPerRoom-2, 1, "null"))
	if err != nil {
		t.Fatal(err)
	}
	relay.record(limitRoom, host.aw, removed)
	announce := func(client, at uint64) {
		t.Helper()
		update := awarenessStates(client, 1, at, floodState)
		if err := host.aw.ApplyUpdate(update, nil); err != nil {
			t.Fatal(err)
		}
		entries, err := decodeAwarenessEntries(update)
		if err != nil {
			t.Fatal(err)
		}
		relay.record(limitRoom, host.aw, entries)
	}
	announce(aliceClient, 1)
	announce(bobClient, 1)
	room := relay.roomIn(limitRoom)
	if _, queued := room.pending[bobClient]; queued || relay.recordDrops.Load() != 1 {
		t.Fatalf("a new client at the pending record bound was queued: %t, drops %d; want refused and one drop",
			queued, relay.recordDrops.Load())
	}
	announce(aliceClient, 2)
	if at := room.local[aliceClient]; at != 2 {
		t.Fatalf("a known client's renewal at the pending record bound has clock %d, want 2", at)
	}
	relay.record(limitRoom, host.aw, awarenessRemovalOf(t, aliceClient, 2))
	if gone := room.pending[aliceClient]; !gone.removed || gone.clock != 2 {
		t.Fatalf("a known client's removal at the pending record bound was not queued: %+v", gone)
	}
	if _, listed := room.local[aliceClient]; listed {
		t.Fatal("a known client's removal at the pending record bound left it locally listed")
	}
}

func TestArrivalsAtTheAwarenessRecordBoundRefuseNewClientsAndKeepKnownChanges(t *testing.T) {
	t.Parallel()
	relay := newAwarenessRelay(&closingRelayHost{})
	room := relay.ensureRoom(limitRoom)
	page := &pageAwareness{relay: relay, room: limitRoom, client: aliceClient}
	first := awarenessEntry{client: aliceClient, clock: 1}
	if !relay.takes(page, first, true) {
		t.Fatal("the first client was refused before the arrival record bound")
	}
	for i := range maxAwarenessRecordsPerRoom - 1 {
		room.untold[uint64(10_000+i)] = struct{}{}
	}

	other := &pageAwareness{relay: relay, room: limitRoom, client: bobClient}
	if relay.takes(other, awarenessEntry{client: bobClient, clock: 1}, true) {
		t.Fatal("a new client was admitted at the arrival record bound")
	}
	if pending := len(room.untold); pending != maxAwarenessRecordsPerRoom {
		t.Fatalf("the room keeps %d pending arrivals, want the bound of %d", pending, maxAwarenessRecordsPerRoom)
	}
	if _, owned := room.owners[bobClient]; owned {
		t.Fatal("the refused client acquired the room's awareness ownership")
	}
	if dropped := relay.recordDrops.Load(); dropped != 1 {
		t.Fatalf("the new client refused at the arrival record bound counted %d drops, want one", dropped)
	}
	if !relay.takes(page, awarenessEntry{client: aliceClient, clock: 2}, true) {
		t.Fatal("a known pending arrival was refused at the arrival record bound")
	}
	if owner := room.owners[aliceClient]; owner.place.page != page || owner.clock != 2 {
		t.Fatalf("the known client's renewal was not recorded: %+v", owner)
	}
	if !relay.takes(page, awarenessEntry{client: aliceClient, clock: 2, removed: true}, false) {
		t.Fatal("a known client's removal was refused at the arrival record bound")
	}
	if _, owned := room.owners[aliceClient]; owned {
		t.Fatal("the known client's removal kept its awareness ownership")
	}
	if pending, dropped := len(room.untold), relay.recordDrops.Load(); pending != maxAwarenessRecordsPerRoom || dropped != 1 {
		t.Fatalf("known changes left %d pending arrivals and %d drops, want the bound of %d and one drop",
			pending, dropped, maxAwarenessRecordsPerRoom)
	}
}

func TestAwarenessClientsThatLeaveFreeTheRoomsBoundAtOnce(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	runAwareness(t, pair.taskA)
	runAwareness(t, pair.taskB)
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
	waitFor(t, roomWait(t), "task A's relay to be sending the bound's clients of the frame", func() bool {
		return relayedClients(pair.taskA, pair.artifactID) == maxAwarenessClientsPerRoom
	})
	if err := aw.ApplyUpdate(awarenessStates(1, flood, 1, "null"), "a peer of task A"); err != nil {
		t.Fatalf("take the frame's %d awareness clients away: %v", flood, err)
	}
	waitFor(t, roomWait(t), "task A's relay to be sending none of the frame's clients once they have left", func() bool {
		return relayedClients(pair.taskA, pair.artifactID) == 0
	})

	const joined = flood + aliceClient
	setAwareness(t, alice, joined, cursorOf("alice", 1))
	requireAwareness(t, bob, holdsAwareness(joined, cursorOf("alice", 1)),
		fmt.Sprintf("alice's cursor, announced on task A just after a frame of %d clients had come and gone, reaching bob on task B", flood))
}

func TestAnAwarenessBatchIsSplitAcrossNotificationsWithinTheLimit(t *testing.T) {
	t.Parallel()
	const sender = "00000000-0000-0000-0000-000000000001"
	relay := newAwarenessRelay(&Service{processID: sender, roomBus: roombus.New(roombus.Unreachable(), sender, roombus.Options{})})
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

type awarenessPublications struct {
	roombus.Transport
	published chan string
}

func (p awarenessPublications) Publish(_ string, body []byte) error {
	p.published <- string(body)
	return nil
}

func (p awarenessPublications) Connected() bool { return true }

type blockedPostgresAwarenessHost struct {
	*Service
	notified chan struct{}
	refuse   <-chan struct{}
}

func (h *blockedPostgresAwarenessHost) notifyPostgresAwareness(context.Context, string) error {
	h.notified <- struct{}{}
	<-h.refuse
	return errors.New("the database is away")
}

func TestAwarenessBatchReachesTheBusBeforePostgresAnswersItsFirstNotification(t *testing.T) {
	t.Parallel()
	const sender, room = "00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002"
	published, notified, refuse := make(chan string, 8), make(chan struct{}, 8), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(refuse) })
	testcleanup.Add(t, letGo)
	service := &Service{
		processID: sender,
		clock:     clock.Real(),
		roomBus:   roombus.New(awarenessPublications{Transport: roombus.None(), published: published}, sender, roombus.Options{}),
	}
	relay := newAwarenessRelay(&blockedPostgresAwarenessHost{Service: service, notified: notified, refuse: refuse})
	relay.hearOutage(room)
	batch := make(map[uint64]awarenessEntry)
	for _, client := range []uint64{1, 2, 3} {
		entries, err := decodeAwarenessEntries(awarenessStates(client, 1, 1, `{"name":"`+strings.Repeat("x", 5_000)+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		batch[client] = entries[0]
	}
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		relay.send(room, batch)
	}()
	testwait.Receive(t, "the first notification to wait for Postgres", notified)
	var clients []uint64
	for range 3 {
		_, carried := relayedOf(t, testwait.Receive(t, "each notification to reach the bus while Postgres holds the first", published))
		clients = append(clients, carried...)
	}
	if want := []uint64{1, 2, 3}; !slices.Equal(clients, want) {
		t.Fatalf("the bus carried clients %v, want %v, each once", clients, want)
	}
	letGo()
	testwait.Receive(t, "the batch to end at the notification Postgres refused", sent)
	service.roomBus.Flush(testwait.Context(t))
	if again, retried := len(published), len(notified); again != 0 || retried != 0 {
		t.Fatalf("after Postgres refused the first notification the bus carried %d more and Postgres was tried %d more times, want neither", again, retried)
	}
}

func TestTheRelayForgetsARoomItsOwnPagesLeft(t *testing.T) {
	t.Parallel()
	entryOf := func(at uint64, state string) awarenessEntry {
		t.Helper()
		entries, err := decodeAwarenessEntries(awarenessStates(aliceClient, 1, at, state))
		if err != nil {
			t.Fatal(err)
		}
		return entries[0]
	}
	const live = `{"user":{"name":"alice"}}`
	here, moved, gone, malformed := entryOf(1, live), entryOf(2, live), entryOf(2, "null"), entryOf(1, "{")
	for _, test := range []struct {
		name string
		acts func(page *pageAwareness, flush func())
		sent []string
	}{
		{
			name: "a page whose arrival was sent before it left",
			acts: func(page *pageAwareness, flush func()) {
				page.announce(here)
				flush()
				page.leave()
			},
			sent: []string{"came true, removed false", "came false, removed true"},
		},
		{
			name: "a page that left before its arrival was sent",
			acts: func(page *pageAwareness, _ func()) {
				page.announce(here)
				page.leave()
			},
			sent: []string{"came true, removed true"},
		},
		{
			name: "a page that announces again after it left",
			acts: func(page *pageAwareness, flush func()) {
				page.announce(here)
				flush()
				page.leave()
				page.announce(moved)
			},
			sent: []string{"came true, removed false", "came false, removed true"},
		},
		{
			name: "a page that leaves before its first announcement",
			acts: func(page *pageAwareness, _ func()) {
				page.leave()
				page.announce(here)
			},
		},
		{
			name: "a page that took its cursor away before its arrival was sent",
			acts: func(page *pageAwareness, flush func()) {
				page.announce(here)
				page.announce(gone)
				flush()
				page.leave()
			},
			sent: []string{"came true, removed true"},
		},
		{
			name: "a page whose only state the room refused",
			acts: func(page *pageAwareness, _ func()) {
				page.announce(malformed)
				page.leave()
			},
		},
		{
			name: "a page whose first state the room refused",
			acts: func(page *pageAwareness, flush func()) {
				page.announce(malformed)
				page.announce(moved)
				flush()
				page.leave()
			},
			sent: []string{"came true, removed false", "came false, removed true"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			sendOn := make(chan struct{})
			close(sendOn)
			host := &oneRoomRelayHost{
				closingRelayHost: closingRelayHost{flushes: make(chan func(), 4), sent: make(chan string, 4), sendOn: sendOn},
				aw:               awareness.New(0),
			}
			relay := newAwarenessRelay(host)
			relay.watchRoomAwareness(limitRoom, host.aw)
			flush := func() {
				for len(host.flushes) > 0 {
					(<-host.flushes)()
				}
			}
			test.acts(&pageAwareness{relay: relay, room: limitRoom, shares: true, client: aliceClient, known: true}, flush)
			flush()

			var sent []string
			for len(host.sent) > 0 {
				var message awarenessMessage
				if err := json.Unmarshal([]byte(<-host.sent), &message); err != nil {
					t.Fatal(err)
				}
				entries, err := relayNotificationUpdate(message)
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					sent = append(sent, fmt.Sprintf("came %t, removed %t", message.Came, entry.removed))
				}
			}
			if !slices.Equal(sent, test.sent) {
				t.Errorf("the other processes were sent %q, want %q", sent, test.sent)
			}
			relay.mu.Lock()
			kept := len(relay.rooms)
			relay.mu.Unlock()
			if kept != 0 {
				t.Errorf("after the only page left the relay keeps the state of %d rooms, want none", kept)
			}
		})
	}
}

type reloadedRoomHost struct {
	oneRoomRelayHost
	reloaded *awareness.Awareness
}

func (h *reloadedRoomHost) injectAwareness(ctx context.Context, room string, update []byte) error {
	h.aw = h.reloaded
	return h.oneRoomRelayHost.injectAwareness(ctx, room, update)
}

func TestAPageWhoseRoomReloadsAsItAnnouncesLeavesNoCursorInTheReloadedRoom(t *testing.T) {
	t.Parallel()
	host := &reloadedRoomHost{
		oneRoomRelayHost: oneRoomRelayHost{closingRelayHost: closingRelayHost{flushes: make(chan func(), 4)}, aw: awareness.New(0)},
		reloaded:         awareness.New(0),
	}
	page := &pageAwareness{relay: newAwarenessRelay(host), room: limitRoom, shares: true, client: aliceClient, known: true}
	page.announce(awarenessEntry{client: aliceClient, clock: 1, raw: relayStateEntry(aliceClient, 1, `{"user":{"name":"alice"}}`)})
	if _, held := host.reloaded.GetStates()[aliceClient]; !held {
		t.Fatal("the reloaded room did not take the page's cursor, so nothing here is tested")
	}
	page.leave()
	if states := host.reloaded.GetStates(); len(states) != 0 {
		t.Fatalf("after the page left the reloaded room still holds %v", states)
	}
}

func TestTheDocumentWebsocketUpgradeNamesItsProcess(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	reader := pair.openReader(t, pair.serverA, "alice")
	if pair.taskA.hostname == "" {
		t.Fatal("the service read no host name")
	}
	if served := reader.UpgradeHeader.Get(ProcessHeader); served != pair.taskA.hostname {
		t.Fatalf("the upgrade names %q as its process, want %q; header %v", served, pair.taskA.hostname, reader.UpgradeHeader)
	}
}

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
	select {
	case err := <-closed:
		t.Fatalf("Close returned (%v) while the windows the pending batches armed had not run", err)
	default:
	}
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

func awarenessRemovalOf(t *testing.T, client, at uint64) []awarenessEntry {
	t.Helper()
	entries, err := decodeAwarenessEntries(awarenessStates(client, 1, at, "null"))
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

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

type closingRelayHost struct {
	flushes chan func()
	sent    chan string
	sendOn  chan struct{}
}

func (h *closingRelayHost) roomAwareness(string) (*awareness.Awareness, bool) { return nil, false }

func (h *closingRelayHost) injectAwareness(context.Context, string, []byte) error { return nil }

func (h *closingRelayHost) publishAwareness(_, payload string) {
	h.sent <- payload
	<-h.sendOn
}

func (h *closingRelayHost) notifyPostgresAwareness(context.Context, string) error { return nil }

func (h *closingRelayHost) roomBusDown() bool { return false }

func (h *closingRelayHost) roomsWithReaders() []string { return nil }

func (h *closingRelayHost) relayClock() clock.Clock { return clock.Real() }

func (h *closingRelayHost) relaySender() string { return "closing-relay" }

func (h *closingRelayHost) hasLocalConnection(string) bool { return false }

func (h *closingRelayHost) tryLocalConnection(string) (connected, free bool) { return false, true }

func (h *closingRelayHost) coalesceAwareness(flush func()) { h.flushes <- flush }

func (h *closingRelayHost) awarenessWindows() awarenessWindows { return awarenessWindows{} }

func (h *closingRelayHost) log() *slog.Logger { return logTo(nil) }

func (h *closingRelayHost) countAwarenessChange(string, uint64, awarenessChange) {}
