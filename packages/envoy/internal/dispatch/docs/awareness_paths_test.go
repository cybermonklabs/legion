package docs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/awareness"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type earlierAwarenessMessage struct {
	Sender string `json:"s"`
	Room   string `json:"r"`
	Data   string `json:"d,omitempty"`
	Query  bool   `json:"q,omitempty"`
}

type outageMark struct {
	Outage bool `json:"o"`
}

func readAwarenessPayload(t *testing.T, payload string) (earlierAwarenessMessage, outageMark) {
	t.Helper()
	var message earlierAwarenessMessage
	if err := json.Unmarshal([]byte(payload), &message); err != nil {
		t.Fatalf("the build before this one cannot read the awareness payload %s: %v", payload, err)
	}
	var mark outageMark
	if err := json.Unmarshal([]byte(payload), &mark); err != nil {
		t.Fatalf("read the outage mark of the awareness payload %s: %v", payload, err)
	}
	return message, mark
}

func TestAwarenessSentWhileTheBusIsDownIsMarkedAsOutageTraffic(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	heard := make(chan string, 64)
	listenerB := newRoomSync(pair.taskB)
	relay := listenerB.awareness
	listenerB.awareness = func(ctx context.Context, payload string) {
		relay(ctx, payload)
		heard <- payload
	}
	runRoomSync(t, listenerB)
	bob := pair.openReader(t, pair.serverB, "bob")
	alice := pair.openReader(t, pair.serverA, "alice")
	setAwareness(t, alice, aliceClient, cursorOf("alice", 1))

	queried, stated := false, false
	for !queried || !stated {
		payload := testwait.Receive(t, fmt.Sprintf("task B to hear task A's query (heard: %t) and its state (heard: %t)", queried, stated), heard)
		message, mark := readAwarenessPayload(t, payload)
		if message.Room != pair.artifactID {
			t.Fatalf("the build before this one reads the room %q of the awareness payload %s, want %q", message.Room, payload, pair.artifactID)
		}
		if !mark.Outage {
			t.Fatalf("a process with no connection to the bus sent %s with no outage mark", payload)
		}
		if message.Sender != pair.taskA.processID {
			continue
		}
		switch {
		case message.Query:
			queried = true
		case message.Data != "":
			stated = true
		default:
			t.Fatalf("the build before this one reads neither a query nor a state in the awareness payload %s", payload)
		}
	}
	requireAwareness(t, bob, holdsAwareness(aliceClient, cursorOf("alice", 1)), "alice's cursor, sent as outage traffic by task A, reaching bob on task B")
}

func tapPostgresAwareness(t *testing.T, pair processPair) <-chan string {
	t.Helper()
	listener, err := pair.database.Pool.Listener(testwait.Context(t))
	if err != nil {
		t.Fatalf("connect a listener for the awareness channel: %v", err)
	}
	if _, err := listener.Exec(testwait.Context(t), "listen "+documentAwarenessChannel); err != nil {
		t.Fatalf("listen on the awareness channel: %v", err)
	}
	payloads := make(chan string, 256)
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			notification, err := listener.WaitForNotification(ctx)
			if err != nil {
				return
			}
			select {
			case payloads <- notification.Payload:
			case <-ctx.Done():
				return
			}
		}
	}()
	testcleanup.Add(t, func() {
		stop()
		<-stopped
		_ = listener.Close(context.Background())
	})
	return payloads
}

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

func awaitRelayedState(t *testing.T, payloads <-chan string, sender *Service, client uint64, path string) string {
	t.Helper()
	for {
		payload := testwait.Receive(t, fmt.Sprintf("a state of client %d on %s", client, path), payloads)
		if message, _ := readAwarenessPayload(t, payload); message.Sender != sender.processID || message.Query {
			continue
		}
		if _, clients := relayedOf(t, payload); slices.Contains(clients, client) {
			return payload
		}
	}
}

func lastStateOnOnePath(t *testing.T, pair processPair, client uint64) string {
	t.Helper()
	payload, err := json.Marshal(awarenessMessage{
		Sender: pair.taskA.processID,
		Room:   pair.artifactID,
		Data:   base64.StdEncoding.EncodeToString(awarenessStates(client, 1, 1, `{"user":{"name":"last"}}`)),
		Order:  1,
	})
	if err != nil {
		t.Fatalf("encode the last state of client %d: %v", client, err)
	}
	return string(payload)
}

func askInAnOutage(t *testing.T, pair processPair) {
	t.Helper()
	query := fmt.Sprintf(`{"s":"a-process-with-no-bus","r":%q,"q":true,"o":true}`, pair.artifactID)
	if err := pair.taskA.notifyPostgresAwareness(testwait.Context(t), query); err != nil {
		t.Fatalf("ask for the document's awareness as a process with no bus: %v", err)
	}
	for name, task := range map[string]*Service{"task A": pair.taskA, "task B": pair.taskB} {
		testwait.Eventually(t, name+" to answer the outage on Postgres", func() bool {
			return task.awarenessRelay.answersOutage(pair.artifactID)
		})
	}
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

func requireAwarenessQueries(t *testing.T, payloads <-chan string, pair processPair, outage bool, when string) {
	t.Helper()
	asked := make(map[string]bool, 2)
	for !asked[pair.taskA.processID] || !asked[pair.taskB.processID] {
		payload := testwait.Receive(t, fmt.Sprintf("both processes to ask for the open room's awareness %s, with the outage mark %t (task A asked: %t, task B: %t)",
			when, outage, asked[pair.taskA.processID], asked[pair.taskB.processID]), payloads)
		message, mark := readAwarenessPayload(t, payload)
		if message.Room != pair.artifactID {
			t.Fatalf("a process sent %s, though the only room with a reader is %s", payload, pair.artifactID)
		}
		if message.Query && mark.Outage == outage {
			asked[message.Sender] = true
		}
	}
}

func newCutProcessPair(t *testing.T, serviceClock clock.Clock) (pair processPair, busOfA *testnats.Proxy) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	busServer, url := testnats.Start(t)
	busOfA = testnats.StartProxy(t, url)
	roomsA, roomsB := newBusRooms(t, busOfA.URL(), "process-a"), newBusRooms(t, url, "process-b")
	taskA := newBusServiceOnClock(t, database, roomsA, serviceClock)
	taskB := newBusServiceOnClock(t, storetest.SecondProcess(t, database), roomsB, serviceClock)
	pair = processPair{
		database: database, artifactID: artifactID,
		taskA: taskA, serverA: newTestServer(t, taskA),
		taskB: taskB, serverB: newTestServer(t, taskB),
		roomsA: roomsA, roomsB: roomsB, busServer: busServer,
	}
	seedServiceText(t, taskA, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, taskA, artifactID)
	pair.runRoomSync(t)
	awaitRoomBuses(t, pair)
	return pair, busOfA
}

func awaitRoomBuses(t *testing.T, pair processPair) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Eventually(t, "each process's room bus to answer the other", func() bool {
		return pair.taskA.roomBus.Probe(ctx, pair.taskB.ProcessID()) == nil && pair.taskB.roomBus.Probe(ctx, pair.taskA.ProcessID()) == nil
	})
}

func sentOnPostgresBefore(t *testing.T, pair processPair, payloads <-chan string, last uint64) (sent []string) {
	t.Helper()
	if err := pair.taskA.notifyPostgresAwareness(testwait.Context(t), lastStateOnOnePath(t, pair, last)); err != nil {
		t.Fatalf("send the last state on Postgres: %v", err)
	}
	for {
		payload := testwait.Receive(t, fmt.Sprintf("the last state, of client %d, on Postgres", last), payloads)
		if message, _ := readAwarenessPayload(t, payload); !message.Query {
			if _, clients := relayedOf(t, payload); slices.Contains(clients, last) {
				return sent
			}
		}
		sent = append(sent, payload)
	}
}

func TestAConnectedProcessAnswersAnOutageOnPostgres(t *testing.T) {
	t.Parallel()
	var later atomic.Int64
	pair, busOfA := newCutProcessPair(t, clocktest.WithNow(clock.Real(), func() time.Time {
		return time.Now().Add(time.Duration(later.Load()))
	}))
	postgres := tapPostgresAwareness(t, pair)
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")
	at := 0
	aliceMoves := func(when string) {
		t.Helper()
		at++
		setAwareness(t, alice, aliceClient, cursorOf("alice", at))
		requireAwareness(t, bob, holdsAwareness(aliceClient, cursorOf("alice", at)), "alice's cursor on task A reaching bob on task B "+when)
	}
	bobMoves := func(when string) {
		t.Helper()
		at++
		setAwareness(t, bob, bobClient, cursorOf("bob", at))
		requireAwareness(t, alice, holdsAwareness(bobClient, cursorOf("bob", at)), "bob's cursor on task B reaching alice on task A "+when)
	}
	requireBusAlone := func(last uint64, when string) {
		t.Helper()
		for range 2 {
			aliceMoves(when)
			bobMoves(when)
		}
		if sent := sentOnPostgresBefore(t, pair, postgres, last); len(sent) != 0 {
			t.Fatalf("%s, the processes sent %q on Postgres, want nothing there", when, sent)
		}
	}
	requireBusAlone(7_001, "with both buses up")

	busOfA.Cut()
	testwait.Eventually(t, "task A to lose its connection to the bus", func() bool { return !pair.taskA.roomBus.Connected() })
	aliceMoves("with task A's bus down")
	bobMoves("with task A's bus down")
	fromA := awaitRelayedState(t, postgres, pair.taskA, aliceClient, documentAwarenessChannel)
	if _, mark := readAwarenessPayload(t, fromA); !mark.Outage {
		t.Fatalf("task A, whose bus is down, sent %s with no outage mark", fromA)
	}
	fromB := awaitRelayedState(t, postgres, pair.taskB, bobClient, documentAwarenessChannel)
	if _, mark := readAwarenessPayload(t, fromB); mark.Outage {
		t.Fatalf("task B, whose bus is up, answered with %s, which has the outage mark", fromB)
	}
	later.Add(int64(15 * time.Second))
	aliceMoves("at her browser's renewal, 15 s into the outage")
	later.Add(int64(15 * time.Second))
	bobMoves("30 s into the outage, 15 s after its last mark")

	busOfA.Restore()
	awaitRoomBuses(t, pair)
	testwait.Eventually(t, "task A to end the queries of its bus connection's changes", func() bool {
		return pair.taskA.awarenessRelay.busChanges.Load() == 0
	})
	const heard uint64 = 7_002
	sentOnPostgresBefore(t, pair, postgres, heard)
	requireAwareness(t, bob, holdsAwareness(heard, map[string]any{"user": map[string]any{"name": "last"}}), "the state sent after task A's last mark reaching bob")
	later.Add(int64(30 * time.Second))
	aliceMoves("once task A's bus is back")
	bobMoves("once task A's bus is back")
	sentOnPostgresBefore(t, pair, postgres, 7_003)
	requireBusAlone(7_004, "30 s after task A's bus came back")
}

type pathRelayHost struct {
	hearingRelayHost
	down  bool
	paths []string
}

func (h *pathRelayHost) roomBusDown() bool { return h.down }

func (h *pathRelayHost) publishAwareness(string, string) { h.paths = append(h.paths, "bus") }

func (h *pathRelayHost) notifyPostgresAwareness(context.Context, string) error {
	h.paths = append(h.paths, "postgres")
	return nil
}

type switchedTransport struct {
	roombus.Transport
	mu       sync.Mutex
	up       bool
	changed  chan struct{}
	watching chan struct{}
}

func (s *switchedTransport) Connected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.up
}

func (s *switchedTransport) ConnectionChanged() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.watching != nil {
		close(s.watching)
		s.watching = nil
	}
	return s.changed
}

func (s *switchedTransport) setConnected(up bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.changed)
	s.up, s.changed = up, make(chan struct{})
}

type outageRelayHost struct {
	hearingRelayHost
	*switchedTransport
	readers atomic.Bool
	sent    chan string
	peer    *roomSync
}

const outageRoom = "00000000-0000-0000-0000-000000000008"

func (h *outageRelayHost) roomBusDown() bool { return !h.Connected() }

func (h *outageRelayHost) roomsWithReaders() []string {
	if h.readers.Load() {
		return []string{outageRoom}
	}
	return nil
}

func (h *outageRelayHost) hasLocalConnection(room string) bool {
	return room == outageRoom && h.readers.Load()
}

func (h *outageRelayHost) relaySender() string { return "cut-off-process" }

func (h *outageRelayHost) publishAwareness(_, payload string) { h.sent <- payload }

func (h *outageRelayHost) notifyPostgresAwareness(ctx context.Context, payload string) error {
	h.peer.awareness(ctx, payload)
	h.sent <- payload
	return nil
}

func TestOnlyPostgresAwarenessMarksStartOutageResponses(t *testing.T) {
	t.Parallel()
	for _, query := range []bool{false, true} {
		t.Run(fmt.Sprintf("query: %t", query), func(t *testing.T) {
			t.Parallel()
			now := clocktest.New(time.Unix(1_800_000_000, 0))
			host := &pathRelayHost{hearingRelayHost: hearingRelayHost{
				closingRelayHost: closingRelayHost{flushes: make(chan func(), 1)}, clock: now,
			}}
			relay := newAwarenessRelay(host)
			service := &Service{awarenessRelay: relay}
			payload, err := json.Marshal(awarenessMessage{
				Sender: "another-process", Room: outageRoom, Outage: true, Query: query, Order: 1,
				Data: base64.StdEncoding.EncodeToString(encodeAwarenessEntries([][]byte{awarenessRemoval(bobClient, 1)})),
			})
			if err != nil {
				t.Fatal(err)
			}
			var changes uint64
			require := func(want []string, when string) {
				t.Helper()
				host.paths = nil
				changes++
				relay.record(outageRoom, nil, awarenessRemovalOf(t, aliceClient, changes))
				testwait.Receive(t, "the room's awareness batch", host.flushes)()
				if !slices.Equal(host.paths, want) {
					t.Fatalf("%s, the relay sent awareness on %q, want %q", when, host.paths, want)
				}
			}

			service.AwarenessHeard(context.Background(), outageRoom, payload)
			require([]string{"bus"}, "after a marked bus message")
			postgres := newRoomSync(service).awareness
			postgres(context.Background(), string(payload))
			require([]string{"bus", "postgres"}, "after the same marked message arrived on Postgres")
			now.Advance(25*time.Second - time.Nanosecond)
			service.AwarenessHeard(context.Background(), outageRoom, payload)
			now.Advance(time.Nanosecond)
			require([]string{"bus"}, "25 s after the Postgres mark, with a marked bus message since")
		})
	}
}

func TestAnOutageIsAnsweredFor25SecondsAfterItsLastMark(t *testing.T) {
	t.Parallel()
	const room, other = "00000000-0000-0000-0000-000000000008", "00000000-0000-0000-0000-000000000009"
	now := clocktest.New(time.Unix(1_800_000_000, 0))
	host := &pathRelayHost{hearingRelayHost: hearingRelayHost{closingRelayHost: closingRelayHost{flushes: make(chan func(), 1)}, clock: now}}
	relay := newAwarenessRelay(host)
	postgres := newRoomSync(&Service{awarenessRelay: relay}).awareness
	hear := func(mark string) {
		postgres(context.Background(), `{"s":"another-process","r":"`+room+`","q":true`+mark+`}`)
	}
	var changes uint64
	require := func(room string, want []string, when string) {
		t.Helper()
		host.paths = nil
		changes++
		relay.record(room, nil, awarenessRemovalOf(t, aliceClient, changes))
		testwait.Receive(t, "the window that a change armed for its room's batch", host.flushes)()
		if !slices.Equal(host.paths, want) {
			t.Fatalf("%s, the relay sent a change on %q, want %q", when, host.paths, want)
		}
	}
	both := []string{"bus", "postgres"}

	require(room, []string{"bus"}, "before an outage")
	hear(`,"o":true`)
	require(room, both, "after another process's mark")
	require(other, []string{"bus"}, "in a room that no mark named")
	require(room, both, "after the marked room sent a batch")
	host.down = true
	require(room, []string{"postgres"}, "with its own bus down")
	host.down = false

	now.Advance(15 * time.Second)
	hear(`,"o":true`)
	now.Advance(25*time.Second - time.Nanosecond)
	require(room, both, "just before 25 s after the last mark")
	hear("")
	now.Advance(time.Nanosecond)
	require(room, []string{"bus"}, "25 s after the last mark, with an unmarked query since")
}

func TestAnOutageMarkIsRenewedEvery15SecondsOfTheOutage(t *testing.T) {
	t.Parallel()
	for _, startsDown := range []bool{false, true} {
		t.Run(fmt.Sprintf("the bus is down at the start: %t", startsDown), func(t *testing.T) {
			t.Parallel()
			now := clocktest.New(time.Unix(1_800_000_000, 0))
			peer := newAwarenessRelay(&hearingRelayHost{clock: now})
			host := &outageRelayHost{
				hearingRelayHost:  hearingRelayHost{clock: now},
				switchedTransport: &switchedTransport{Transport: roombus.None(), up: !startsDown, changed: make(chan struct{}), watching: make(chan struct{})},
				sent:              make(chan string, 16),
				peer:              newRoomSync(&Service{awarenessRelay: peer}),
			}
			host.readers.Store(true)
			relay := newAwarenessRelay(host)
			if err := relay.Start(context.Background(), nil); err != nil {
				t.Fatalf("start the awareness relay: %v", err)
			}
			watcher := newRoomSync(&Service{
				clock: now, roomBus: roombus.New(host.switchedTransport, "cut-off-process", roombus.Options{}), awarenessRelay: relay,
			})
			ctx, stop := context.WithCancel(context.Background())
			stopped := make(chan struct{})
			watching := host.watching
			go func() {
				defer close(stopped)
				watcher.watchRoomBus(ctx)
			}()
			testcleanup.Add(t, func() {
				stop()
				<-stopped
				_ = relay.Close()
			})
			testwait.Receive(t, "the watcher to read the bus's connection state", watching)
			requireQuery := func(outage bool, when string) {
				t.Helper()
				payload := testwait.Receive(t, "the process's query "+when, host.sent)
				if message, mark := readAwarenessPayload(t, payload); !message.Query || message.Room != outageRoom || mark.Outage != outage {
					t.Fatalf("%s, the process sent %s, want a query for the room with the outage mark %t", when, payload, outage)
				}
				if outage && !peer.answersOutage(outageRoom) {
					t.Fatalf("%s, the connected peer stopped answering the renewed outage", when)
				}
			}
			requireNone := func(when string) {
				t.Helper()
				testwait.Eventually(t, "the process to end its queries "+when, func() bool { return relay.busChanges.Load() == 0 })
				if len(host.sent) != 0 {
					t.Fatalf("%s, the process sent %s, want nothing", when, <-host.sent)
				}
			}
			renew := func() {
				t.Helper()
				due := now.Now().Add(15 * time.Second)
				now.AwaitArmedAt(t, "the outage's next renewal", due)
				now.Advance(15 * time.Second)
				now.AwaitArmedAt(t, "the outage's following renewal", due.Add(15*time.Second))
			}

			if !startsDown {
				if armed := now.Armed(); len(armed) != 0 {
					t.Fatalf("with its bus up, the process armed timers at %v", armed)
				}
				host.setConnected(false)
				requireQuery(true, "as its bus went down")
			}
			for range 4 {
				renew()
				requireQuery(true, "at a renewal")
				requireNone("after a renewal's query")
			}
			host.readers.Store(false)
			for range 2 {
				renew()
				requireNone("at a renewal with no reader")
			}
			if peer.answersOutage(outageRoom) {
				t.Fatal("the connected peer still answers 30 s after the last reader left")
			}
			host.readers.Store(true)
			renew()
			requireQuery(true, "at a renewal once a reader is back")

			host.setConnected(true)
			requireQuery(false, "as its bus came back")
			testwait.Eventually(t, "the renewals to end with the outage", func() bool { return len(now.Armed()) == 0 })
			now.Advance(time.Minute)
			requireNone("a minute after its bus came back")
			if peer.answersOutage(outageRoom) {
				t.Fatal("the connected peer still answers a minute after the bus recovered")
			}

			host.setConnected(false)
			requireQuery(true, "at the next outage")
			requireNone("after the next outage's query")
			now.AwaitArmedAt(t, "the next outage's first renewal", now.Now().Add(15*time.Second))
			stop()
			testwait.Receive(t, "the watch of the bus to end", stopped)
			if armed := now.Armed(); len(armed) != 0 {
				t.Fatalf("the ended watch left timers armed at %v", armed)
			}
		})
	}
}

func TestAnAwarenessRelayWithoutAConnectionWatchArmsNoRenewal(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		now := clocktest.New(time.Unix(1_800_000_000, 0))
		relay := newAwarenessRelay(&hearingRelayHost{clock: now})
		if err := relay.Start(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
		defer relay.Close()
		watcher := newRoomSync(&Service{
			clock: now, roomBus: roombus.New(roombus.None(), "no-bus-process", roombus.Options{}), awarenessRelay: relay,
		})
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			watcher.watchRoomBus(ctx)
		}()
		synctest.Wait()
		if armed := now.Armed(); len(armed) != 0 {
			t.Fatalf("with no connection watch, the relay armed timers at %v", armed)
		}
		stop()
		<-stopped
	})
}

type turnRelayHost struct {
	closingRelayHost
	sending atomic.Int32
}

func (h *turnRelayHost) roomBusDown() bool { return true }

func (h *turnRelayHost) notifyPostgresAwareness(context.Context, string) error {
	h.sending.Add(1)
	defer h.sending.Add(-1)
	<-h.sendOn
	return nil
}

func TestAnOutagesAwarenessTakesOnePoolConnectionAtATime(t *testing.T) {
	t.Parallel()
	rooms := []string{
		"00000000-0000-0000-0000-00000000000a", "00000000-0000-0000-0000-00000000000b", "00000000-0000-0000-0000-00000000000c",
	}
	change := awarenessRemovalOf(t, aliceClient, 1)
	testwait.Bubble(t, func(t testing.TB) {
		host := &turnRelayHost{closingRelayHost: closingRelayHost{flushes: make(chan func(), 1), sendOn: make(chan struct{})}}
		defer close(host.sendOn)
		relay := newAwarenessRelay(host)
		for _, room := range rooms {
			relay.record(room, nil, change)
			flush := <-host.flushes
			go flush()
		}
		for sent := range rooms {
			synctest.Wait()
			if sending := host.sending.Load(); sending != 1 {
				t.Fatalf("after %d of %d rooms' sends, %d are on Postgres at once, want one", sent, len(rooms), sending)
			}
			host.sendOn <- struct{}{}
		}
	})
}

func TestAProcessHearsABrowserThatOnlyAnotherProcessHolds(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	runAwareness(t, pair.taskA)
	handledB := runAwareness(t, pair.taskB)
	alice := pair.openReader(t, pair.serverA, "alice")
	if pair.taskB.awarenessRelay.hearsRemote(pair.artifactID) {
		t.Fatal("task B hears a browser before one announced itself")
	}

	setAwareness(t, alice, aliceClient, cursorOf("alice", 1))
	waitForAwarenessState(t, handledB, pair.artifactID, "alice's state reaching task B, which holds no room")
	if !pair.taskB.awarenessRelay.hearsRemote(pair.artifactID) {
		t.Fatal("task B does not hear alice's browser, whose cursor task A sent it")
	}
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

const carolClient uint64 = 3003

func openTypingRoom(t *testing.T, pair processPair) (room string, alice *gws.Conn, observer *docstest.Peer) {
	t.Helper()
	room = createIssueDocument(t, pair.database, 2, "# Typing")
	seedServiceText(t, pair.taskB, room, "A paragraph.\n")
	alice = openPage(t, pair.serverB, room, "alice", aliceClient, 1, cursorOf("alice", 1))
	observer = connectWriter(t, pair.serverB.URL, room, "observer")
	requireAwareness(t, observer, holdsAwareness(aliceClient, cursorOf("alice", 1)), "alice's first cursor reaching another reader")
	return room, alice, observer
}

func requireTypingGoesOn(t *testing.T, pair processPair, room string, alice *gws.Conn, observer *docstest.Peer) {
	t.Helper()
	sendPageState(t, alice, room, aliceClient, 2, cursorOf("alice", 2))
	const typed = "Typed while another document loads."
	sendUpdate(t, alice, room, typedParagraph(t, typed))
	requireAwareness(t, observer, holdsAwareness(aliceClient, cursorOf("alice", 2)),
		"alice's cursor reaching another reader while the other document's load is held")
	testwait.Until(t, "alice's typing to reach another reader while the other document's load is held", func() (string, bool) {
		text := peerMarkdown(observer)
		return text, strings.Contains(text, typed)
	})
	testwait.Until(t, "alice's typing to be stored while the other document's load is held", func() (string, bool) {
		text := storedMarkdown(t, pair.database, room)
		return text, strings.Contains(text, typed)
	})
	if err := alice.Close(); err != nil {
		t.Fatalf("end alice's socket: %v", err)
	}
	requireAwareness(t, observer, lacksAwareness(aliceClient), "alice's leaving reaching another reader while the other document's load is held")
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
		return pair.taskB.awarenessRelay.hearsRemote(pair.artifactID)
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

type reloadingRelayHost struct {
	*Service
	room            string
	armed           atomic.Bool
	reached, resume chan struct{}
}

func (h *reloadingRelayHost) injectAwareness(ctx context.Context, room string, update []byte) error {
	if room == h.room && h.armed.CompareAndSwap(true, false) {
		close(h.reached)
		<-h.resume
	}
	return h.Service.injectAwareness(ctx, room, update)
}

func TestARoomReloadedUnderARelayedCursorDoesNotStopAnEditorInAnotherDocument(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	host := &reloadingRelayHost{Service: pair.taskB, room: pair.artifactID, reached: make(chan struct{}), resume: make(chan struct{})}
	pair.taskB.awarenessRelay.host = host
	runAwareness(t, pair.taskA)
	runAwareness(t, pair.taskB)
	resume := sync.OnceFunc(func() { close(host.resume) })
	testcleanup.Add(t, resume)
	typingRoom, alice, observer := openTypingRoom(t, pair)
	bob := pair.openReader(t, pair.serverB, "bob")
	carol := pair.openReader(t, pair.serverA, "carol")
	host.armed.Store(true)
	setAwareness(t, carol, carolClient, cursorOf("carol", 1))
	testwait.Receive(t, "task B to find bob's room resident and start on carol's cursor", host.reached)
	if err := pair.taskB.srv.CloseRoom(pair.artifactID, true); err != nil {
		t.Fatalf("close bob's room under carol's cursor: %v", err)
	}
	requireEnds(t, bob, "task B closing bob's room")
	release, loaded := holdRoomLoad(t, pair.taskB, pair.artifactID)
	resume()

	requireTypingGoesOn(t, pair, typingRoom, alice, observer)
	release()
	if err := testwait.Receive(t, "the reloaded room to finish loading", loaded); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the reloaded room to take carol's cursor", func() bool {
		return roomHoldsClient(pair.taskB, pair.artifactID, carolClient)
	})
}

func TestARoomClosedUnderARelayedCursorIsNotLoadedAgain(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	host := &reloadingRelayHost{Service: pair.taskB, room: pair.artifactID, reached: make(chan struct{}), resume: make(chan struct{})}
	pair.taskB.awarenessRelay.host = host
	var loads atomic.Int32
	load := pair.taskB.srv.OnLoadDocument
	pair.taskB.srv.OnLoadDocument = func(ctx context.Context, room string, doc *crdt.Doc) error {
		if room == pair.artifactID {
			loads.Add(1)
		}
		return load(ctx, room, doc)
	}
	runAwareness(t, pair.taskA)
	handled := runAwareness(t, pair.taskB)
	resume := sync.OnceFunc(func() { close(host.resume) })
	testcleanup.Add(t, resume)
	otherRoom, _, observer := openTypingRoom(t, pair)
	dave := connectWriter(t, pair.serverA.URL, otherRoom, "dave")
	bob := pair.openReader(t, pair.serverB, "bob")
	carol := pair.openReader(t, pair.serverA, "carol")
	before := loads.Load()
	host.armed.Store(true)
	setAwareness(t, carol, carolClient, cursorOf("carol", 1))
	testwait.Receive(t, "task B to find bob's room resident and start on carol's cursor", host.reached)
	if err := pair.taskB.srv.CloseRoom(pair.artifactID, true); err != nil {
		t.Fatalf("close bob's room under carol's cursor: %v", err)
	}
	requireEnds(t, bob, "task B closing bob's room")
	setAwareness(t, dave, bobClient, cursorOf("dave", 1))
	resume()
	waitForAwarenessState(t, handled, pair.artifactID, "task B to be done with carol's cursor")
	if after := loads.Load(); after != before {
		t.Fatalf("carol's cursor loaded the room that closed under it %d times, want none", after-before)
	}
	if slices.Contains(pair.taskB.srv.Rooms(), pair.artifactID) {
		t.Fatal("carol's cursor left task B a room of the document whose room closed")
	}
	requireAwareness(t, observer, holdsAwareness(bobClient, cursorOf("dave", 1)),
		"dave's cursor in another document, sent behind carol's, reaching a reader on task B")

	returned := pair.openReader(t, pair.serverB, "bob")
	requireAwareness(t, returned, holdsAwareness(carolClient, cursorOf("carol", 1)),
		"a reader reopening the room receiving carol's cursor from the awareness query")
}

type lockedRoomRelayHost struct {
	oneRoomRelayHost
	asked, unlock chan struct{}
}

func (h *lockedRoomRelayHost) hasLocalConnection(string) bool {
	h.asked <- struct{}{}
	<-h.unlock
	return true
}

func TestARoomWhoseStateIsLockedStillTakesItsPagesCursor(t *testing.T) {
	t.Parallel()
	const live = `{"user":{"name":"someone"}}`
	host := &lockedRoomRelayHost{
		oneRoomRelayHost: oneRoomRelayHost{closingRelayHost: closingRelayHost{flushes: make(chan func(), 4)}, aw: awareness.New(0)},
		asked:            make(chan struct{}, 1),
		unlock:           make(chan struct{}),
	}
	unlock := sync.OnceFunc(func() { close(host.unlock) })
	testcleanup.Add(t, unlock)
	relay := newAwarenessRelay(host)
	relayed := numberedAwareness(t, "another-process", limitRoom, 1, true, relayStateEntry(bobClient, 1, live))
	applied := make(chan struct{})
	go func() {
		defer close(applied)
		relay.received(context.Background(), relayed)
	}()
	testwait.Receive(t, "the relay to wait for the locked room", host.asked)
	page := &pageAwareness{relay: relay, room: limitRoom, shares: true, client: aliceClient, known: true}
	testwait.Returns(t, "the page's cursor to be taken while the room stays locked", func() {
		page.announce(awarenessEntry{client: aliceClient, clock: 1, raw: relayStateEntry(aliceClient, 1, live)})
	})
	if _, held := host.aw.GetStates()[aliceClient]; !held {
		t.Fatal("the cursor the page announced while its room was locked was not applied")
	}
	unlock()
	testwait.Receive(t, "the relay to go on once the room is unlocked", applied)
	if _, held := host.aw.GetStates()[bobClient]; !held {
		t.Fatal("the relayed cursor that waited for the room was not applied once it was unlocked")
	}
}

func openPage(t *testing.T, server *httptest.Server, artifactID, login string, client, clock uint64, state any) *gws.Conn {
	t.Helper()
	version := strconv.Itoa(pmdoc.SchemaVersion())
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + artifactID + "?schema_version=" + version
	socket, response, err := documentDialer(t).Dial(url, http.Header{"X-Dispatch-User": []string{login}})
	if err != nil {
		t.Fatalf("connect %s's page to document %s: response=%#v err=%v", login, artifactID, response, err)
	}
	testcleanup.Add(t, func() { _ = socket.Close() })
	token := encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarUint(0)
		encoder.WriteVarString(version)
	})
	sendPageMessage(t, socket, documentMessage(artifactID, 2, token))
	sendPageMessage(t, socket, documentMessage(artifactID, 0, ygsync.EncodeSyncStep1(crdt.New())))
	sendPageState(t, socket, artifactID, client, clock, state)
	return socket
}

func sendPageState(t *testing.T, socket *gws.Conn, artifactID string, client, clock uint64, state any) {
	t.Helper()
	encoded, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("encode the state of client %d: %v", client, err)
	}
	sendPageMessage(t, socket, awarenessMessageOf(artifactID, awarenessStates(client, 1, clock, string(encoded))))
}

func sendPageMessage(t *testing.T, socket *gws.Conn, message []byte) {
	t.Helper()
	if err := socket.WriteMessage(gws.BinaryMessage, message); err != nil {
		t.Fatalf("send a page's message: %v", err)
	}
}

func answersFor(service *Service, room string, client uint64) bool {
	relay := service.awarenessRelay
	relay.mu.Lock()
	defer relay.mu.Unlock()
	_, listed := relay.roomIn(room).local[client]
	return listed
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

type hearingRelayHost struct {
	closingRelayHost
	clock *clocktest.Fake
}

func (h *hearingRelayHost) relayClock() clock.Clock { return h.clock }

func numberedAwareness(t *testing.T, sender, room string, order uint64, came bool, entries ...[]byte) string {
	t.Helper()
	message := map[string]any{
		"s": sender, "r": room, "n": order, "d": base64.StdEncoding.EncodeToString(encodeAwarenessEntries(entries)),
	}
	if came {
		message["c"] = true
	}
	payload, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	return string(payload)
}

func TestAHeardBrowserIsForgottenAtItsRemovalOrItsExpiry(t *testing.T) {
	t.Parallel()
	const room, silent, marked = "00000000-0000-0000-0000-000000000005", "00000000-0000-0000-0000-000000000006", "00000000-0000-0000-0000-00000000000d"
	now := clocktest.New(time.Unix(1_800_000_000, 0))
	relay := newAwarenessRelay(&hearingRelayHost{clock: now})
	hear := func(room string, order uint64, entry []byte) {
		t.Helper()
		relay.received(context.Background(), numberedAwareness(t, "another-process", room, order, false, entry))
	}
	require := func(want bool, when string) {
		t.Helper()
		if got := relay.hearsRemote(room); got != want {
			t.Fatalf("%s, the relay hears another process's browser: %t, want %t", when, got, want)
		}
	}
	const live = `{"user":{"name":"alice"}}`
	hear(room, 1, relayStateEntry(0, 1, live))
	require(false, "after a remote state claims the room's own client")

	hear(room, 2, relayStateEntry(aliceClient, 5, live))
	hear(room, 1, awarenessRemoval(aliceClient, 5))
	require(true, "after a late removal that was sent before the state it heard")
	hear(room, 3, awarenessRemoval(aliceClient, 5))
	require(false, "after the browser's removal")
	hear(room, 2, relayStateEntry(aliceClient, 5, live))
	require(false, "after a late copy of the state that the removal ended")
	hear(room, 4, relayStateEntry(aliceClient, 5, live))
	require(true, "after the browser came back at the clock it left at")

	now.Advance(awarenessExpiry / 2)
	hear(room, 5, relayStateEntry(aliceClient, 6, live))
	now.Advance(awarenessExpiry - time.Nanosecond)
	require(true, "just before the expiry of the browser's last renewal")
	now.Advance(time.Nanosecond)
	require(false, "at the expiry of the browser's last renewal")
	hear(room, 99, relayStateEntry(0, 2, live))
	require(false, "after the browser expired and only the room's own client was announced")
	newRoomSync(&Service{awarenessRelay: relay}).awareness(context.Background(), `{"s":"another-process","r":"`+marked+`","q":true,"o":true}`)

	now.Advance(2 * time.Minute)
	hear(silent, 6, relayStateEntry(aliceClient, 1, live))
	relay.mu.Lock()
	kept := len(relay.rooms)
	relay.mu.Unlock()
	if kept != 1 {
		t.Fatalf("the relay keeps the state of %d rooms, want only the one heard since the other's replays and the outage's mark ended", kept)
	}
}

type readingRelayHost struct {
	hearingRelayHost
	aw      *awareness.Awareness
	applied []string
}

func (h *readingRelayHost) hasLocalConnection(string) bool { return true }

func (h *readingRelayHost) roomAwareness(string) (*awareness.Awareness, bool) {
	return h.aw, true
}

func (h *readingRelayHost) injectAwareness(_ context.Context, _ string, update []byte) error {
	entries, err := decodeAwarenessEntries(update)
	for _, entry := range entries {
		h.applied = append(h.applied, fmt.Sprintf("%d at %d, removed %t", entry.client, entry.clock, entry.removed))
	}
	if err != nil {
		return err
	}
	return h.aw.ApplyUpdate(update, "the relay")
}

type awarenessStep struct {
	what    string
	after   time.Duration
	sender  string
	order   uint64
	came    bool
	entries [][]byte
	want    []string
}

func requireApplied(t *testing.T, steps []awarenessStep) {
	t.Helper()
	const room = "00000000-0000-0000-0000-000000000007"
	now := clocktest.New(time.Unix(1_800_000_000, 0))
	host := &readingRelayHost{hearingRelayHost: hearingRelayHost{clock: now}, aw: awareness.New(0)}
	relay := newAwarenessRelay(host)
	for _, step := range steps {
		now.Advance(step.after)
		host.applied = nil
		relay.received(context.Background(), numberedAwareness(t, step.sender, room, step.order, step.came, step.entries...))
		if !slices.Equal(host.applied, step.want) {
			t.Fatalf("%s: the room was given %q, want %q", step.what, host.applied, step.want)
		}
	}
}

func TestAnAwarenessMessageHeardAgainChangesNothing(t *testing.T) {
	t.Parallel()
	const live = `{"user":{"name":"someone"}}`
	requireApplied(t, []awarenessStep{
		{"a state", 0, "a", 1, true, [][]byte{relayStateEntry(1001, 5, live)}, []string{"1001 at 5, removed false"}},
		{"its copy on the other path", 0, "a", 1, true, [][]byte{relayStateEntry(1001, 5, live)}, nil},
		{"the removal", 0, "a", 2, false, [][]byte{awarenessRemoval(1001, 5)}, []string{"1001 at 5, removed true"}},
		{"a late copy of the state", 0, "a", 1, true, [][]byte{relayStateEntry(1001, 5, live)}, nil},
		{"a replay of the state as late as the bus opens one", 2 * time.Minute, "a", 1, true, [][]byte{relayStateEntry(1001, 5, live)}, nil},
		{"a return at the clock the browser left at", 0, "a", 3, true, [][]byte{relayStateEntry(1001, 5, live)}, []string{"1001 at 5, removed false"}},
		{"a move at a higher clock", 0, "a", 5, false, [][]byte{relayStateEntry(1001, 6, live)}, []string{"1001 at 6, removed false"}},
		{
			"a message sent before that move, with a browser not heard of yet", 0, "a", 4, false,
			[][]byte{relayStateEntry(1001, 5, live), relayStateEntry(2002, 1, live)},
			[]string{"2002 at 1, removed false"},
		},
		{"the first message of another process", 0, "b", 1, false, [][]byte{relayStateEntry(1001, 7, live)}, []string{"1001 at 7, removed false"}},
		{"an unnumbered state from another process", 0, "c", 0, false, [][]byte{relayStateEntry(1001, 8, live)}, nil},
		{"another unnumbered state from that process", 0, "c", 0, false, [][]byte{relayStateEntry(1001, 9, live)}, nil},
		{"an unnumbered state from a known process", 0, "b", 0, false, [][]byte{relayStateEntry(1001, 8, live)}, nil},
	})
}

func TestALateRemovalIsAppliedUnlessTheBrowserCameToAnotherProcess(t *testing.T) {
	t.Parallel()
	const live = `{"user":{"name":"someone"}}`
	requireApplied(t, []awarenessStep{
		{"a browser that came to the first process", 0, "a", 1, true, [][]byte{relayStateEntry(1001, 5, live)}, []string{"1001 at 5, removed false"}},
		{"the browser coming to the second, at the same clock", 0, "b", 1, true, [][]byte{relayStateEntry(1001, 5, live)}, []string{"1001 at 5, removed false"}},
		{"the first answering a query with what it still holds", 0, "a", 2, false, [][]byte{relayStateEntry(1001, 5, live)}, []string{"1001 at 5, removed false"}},
		{"a third, not heard before, answering with what it still holds", 0, "c", 1, false, [][]byte{relayStateEntry(1001, 5, live)}, []string{"1001 at 5, removed false"}},
		{"the third noticing late", 0, "c", 2, false, [][]byte{awarenessRemoval(1001, 5)}, nil},
		{"the first noticing late", 0, "a", 3, false, [][]byte{awarenessRemoval(1001, 5)}, nil},
		{"the browser leaving the second", 0, "b", 2, false, [][]byte{awarenessRemoval(1001, 5)}, []string{"1001 at 5, removed true"}},
		{"the browser coming to the second again", 0, "b", 3, true, [][]byte{relayStateEntry(1001, 5, live)}, []string{"1001 at 5, removed false"}},
		{"the browser on the first, at a higher clock", 0, "a", 4, false, [][]byte{relayStateEntry(1001, 6, live)}, []string{"1001 at 6, removed false"}},
		{"the second noticing late", 0, "b", 4, false, [][]byte{awarenessRemoval(1001, 5)}, nil},
		{"a removal at a clock past the one the browser stands at", 0, "b", 5, false, [][]byte{awarenessRemoval(1001, 7)}, []string{"1001 at 7, removed true"}},
		{"the browser coming to the first once more", 0, "a", 5, true, [][]byte{relayStateEntry(1001, 8, live)}, []string{"1001 at 8, removed false"}},
		{"the browser gone from the second before that told of its coming", 0, "b", 6, true, [][]byte{awarenessRemoval(1001, 8)}, []string{"1001 at 8, removed true"}},
		{"the first answering with what it still holds", 0, "a", 6, false, [][]byte{relayStateEntry(1001, 8, live)}, []string{"1001 at 8, removed false"}},
		{"a removal once the first has been silent for the expiry", awarenessExpiry, "b", 7, false, [][]byte{awarenessRemoval(1001, 8)}, []string{"1001 at 8, removed true"}},
	})
}

func TestRelayedAwarenessCannotClaimTheRoomsOwnClient(t *testing.T) {
	t.Parallel()
	const room = "00000000-0000-0000-0000-000000000007"
	const live = `{"user":{"name":"someone"}}`
	host := &readingRelayHost{
		hearingRelayHost: hearingRelayHost{clock: clocktest.New(time.Unix(1_800_000_000, 0))},
		aw:               awareness.New(0),
	}
	relay := newAwarenessRelay(host)
	hear := func(order uint64, entries ...[]byte) {
		t.Helper()
		relay.received(context.Background(), numberedAwareness(t, "another-process", room, order, true, entries...))
		if _, held := host.aw.GetStates()[0]; held {
			t.Fatal("relayed awareness installed the room's own client")
		}
	}
	hear(1, relayStateEntry(0, 1, live))
	if relay.hearsRemote(room) {
		t.Fatal("the room's own client counts as a remotely heard browser")
	}
	hear(2, relayStateEntry(0, 2, live), relayStateEntry(aliceClient, 1, live))
	if _, held := host.aw.GetStates()[aliceClient]; !held || !relay.hearsRemote(room) {
		t.Fatal("a valid browser beside the refused room client was not applied and heard")
	}
	hear(3, awarenessRemoval(0, 2), awarenessRemoval(aliceClient, 1))
	if states := host.aw.GetStates(); len(states) != 0 || relay.hearsRemote(room) {
		t.Fatalf("after removal the room holds %v and hears a browser: %t", states, relay.hearsRemote(room))
	}
	hear(4, relayStateEntry(0, 3, live), relayStateEntry(aliceClient, 2, live))
	host.aw.RemoveExpired(0)
	if states := host.aw.GetStates(); len(states) != 0 {
		t.Fatalf("after expiry the room still holds %v", states)
	}
	host.clock.Advance(awarenessExpiry)
	if relay.hearsRemote(room) {
		t.Fatal("the expired browser is still heard")
	}
}

func TestAwarenessAtTheRecordBoundKeepsKnownChangesAndReplaySafety(t *testing.T) {
	t.Parallel()
	const room = "00000000-0000-0000-0000-000000000007"
	now := clocktest.New(time.Unix(1_800_000_000, 0))
	host := &readingRelayHost{hearingRelayHost: hearingRelayHost{clock: now}, aw: awareness.New(0)}
	relay := newAwarenessRelay(host)
	hear := func(order uint64, entries ...[]byte) {
		t.Helper()
		host.applied = nil
		relay.received(context.Background(), numberedAwareness(t, "another-process", room, order, true, entries...))
	}
	hear(1, relayStateEntry(aliceClient, 1, floodState))
	hear(2, awarenessRemoval(aliceClient, 1))
	removed := make([][]byte, maxAwarenessRecordsPerRoom-1)
	for i := range removed {
		removed[i] = awarenessRemoval(uint64(10_000+i), 1)
	}
	hear(3, removed...)
	if relay.hearsRemote(room) {
		t.Fatal("removed clients count as a browser still heard on another process")
	}
	hear(6, relayStateEntry(bobClient, 1, floodState))
	if len(host.applied) != 0 || relay.recordDrops.Load() != 1 {
		t.Fatalf("a new client at the record bound applied %d entries and counted %d drops, want no application and one drop",
			len(host.applied), relay.recordDrops.Load())
	}
	hear(4, relayStateEntry(aliceClient, 2, floodState))
	if state, held := host.aw.GetStates()[aliceClient]; !held || state.Clock != 2 {
		t.Fatalf("a known client at the record bound was not renewed: held %t at clock %d", held, state.Clock)
	}
	hear(5, awarenessRemoval(aliceClient, 2))
	if _, held := host.aw.GetStates()[aliceClient]; held {
		t.Fatal("a known client at the record bound was not removed")
	}
	hear(4, relayStateEntry(aliceClient, 2, floodState))
	if len(host.applied) != 0 {
		t.Fatal("a replay at the record bound reapplied a client whose later removal was already heard")
	}
	if kept := len(relay.roomIn(room).states); kept != maxAwarenessRecordsPerRoom {
		t.Fatalf("the room keeps %d replay records, want the admitted bound's %d", kept, maxAwarenessRecordsPerRoom)
	}
	now.Advance(awarenessOrderKept + time.Nanosecond)
	hear(7, relayStateEntry(bobClient, 2, floodState))
	if state, held := host.aw.GetStates()[bobClient]; !held || state.Clock != 2 {
		t.Fatalf("a new client after the replay records expired was not admitted: held %t at clock %d", held, state.Clock)
	}
	if kept := len(relay.roomIn(room).states); kept != 1 {
		t.Fatalf("the room keeps %d replay records after expiry, want the new client's one", kept)
	}
}

func TestARoomAtTheAwarenessRecordBoundStillHearsADroppedBrowser(t *testing.T) {
	t.Parallel()
	const room, other = "00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000008"
	now := clocktest.New(time.Unix(1_800_000_000, 0))
	relay := newAwarenessRelay(&hearingRelayHost{clock: now})
	removed := make([][]byte, maxAwarenessRecordsPerRoom)
	for i := range removed {
		removed[i] = awarenessRemoval(uint64(10_000+i), 1)
	}
	relay.received(context.Background(), numberedAwareness(t, "another-process", room, 1, false, removed...))
	now.Advance(awarenessOrderKept - awarenessExpiry)
	relay.received(context.Background(), numberedAwareness(t, "another-process", other, 2, false, awarenessRemoval(bobClient, 1)))
	now.Advance(awarenessExpiry / 2)
	refused := numberedAwareness(t, "another-process", room, 2, false, relayStateEntry(aliceClient, 1, floodState))
	relay.received(context.Background(), refused)
	if !relay.hearsRemote(room) || relay.recordDrops.Load() != 1 {
		t.Fatalf("a live client refused at the record bound is heard: %t, drops %d; want heard and one drop",
			relay.hearsRemote(room), relay.recordDrops.Load())
	}
	now.Advance(awarenessExpiry/2 + time.Nanosecond)
	relay.received(context.Background(), numberedAwareness(t, "another-process", other, 3, false, awarenessRemoval(bobClient, 2)))
	if !relay.hearsRemote(room) {
		t.Fatal("sweeping the old replay records forgot the live browser refused less than an expiry ago")
	}
	relay.received(context.Background(), refused)
	now.Advance(awarenessExpiry/2 - time.Nanosecond)
	if relay.hearsRemote(room) {
		t.Fatal("the refused browser is still heard after an expiry without a renewal")
	}
	now.Advance(awarenessOrderKept - awarenessExpiry + time.Nanosecond)
	relay.received(context.Background(), numberedAwareness(t, "another-process", other, 4, false, awarenessRemoval(bobClient, 3)))
	if _, kept := relay.rooms[room]; kept {
		t.Fatal("the room still has coordination records after its replay records and refused browser expired")
	}
}

func TestARefusedBrowserStaysGoneWhenItsFirstMessageIsReplayedAfterSpaceFrees(t *testing.T) {
	t.Parallel()
	const room = "00000000-0000-0000-0000-000000000007"
	now := clocktest.New(time.Unix(1_800_000_000, 0))
	host := &readingRelayHost{hearingRelayHost: hearingRelayHost{clock: now}, aw: awareness.New(0)}
	relay := newAwarenessRelay(host)
	hear := func(sender string, order uint64, entries ...[]byte) {
		t.Helper()
		host.applied = nil
		relay.received(context.Background(), numberedAwareness(t, sender, room, order, true, entries...))
	}
	removed := make([][]byte, maxAwarenessRecordsPerRoom)
	for i := range removed {
		removed[i] = awarenessRemoval(uint64(10_000+i), 1)
	}
	hear("another-process", 1, removed...)
	now.Advance(awarenessOrderKept - awarenessExpiry/2)
	first := [][]byte{awarenessRemoval(bobClient, 1), relayStateEntry(aliceClient, 1, floodState)}
	hear("another-process", 2, first...)
	if !relay.hearsRemote(room) || len(host.applied) != 0 || relay.recordDrops.Load() != 2 {
		t.Fatalf("the refused message is heard: %t, applied %v, drops %d; want heard, no application and two drops",
			relay.hearsRemote(room), host.applied, relay.recordDrops.Load())
	}
	hear("another-process", 0, first...)
	if len(host.applied) != 0 || relay.recordDrops.Load() != 2 {
		t.Fatalf("an unnumbered replay at the full bound applied %v and counted %d drops, want no application and two drops",
			host.applied, relay.recordDrops.Load())
	}
	now.Advance(time.Second)
	hear("another-process", 3, awarenessRemoval(aliceClient, 1))
	now.Advance(awarenessExpiry/2 - 2*time.Second)
	hear("another-process", 4, removed...)
	now.Advance(awarenessOrderKept - awarenessExpiry/2 - 3*time.Second)
	hear("another-process", 5, relayStateEntry(aliceClient, 2, floodState))
	if !relay.hearsRemote(room) || len(host.applied) != 0 || relay.recordDrops.Load() != 4 {
		t.Fatalf("the later fresh refusal is heard: %t, applied %v, drops %d; want heard, no application and four drops",
			relay.hearsRemote(room), host.applied, relay.recordDrops.Load())
	}
	now.Advance(time.Second)
	hear("another-process", 6, awarenessRemoval(aliceClient, 2))
	now.Advance(awarenessExpiry + time.Second)
	hear("another-process", 2, first...)
	if states := host.aw.GetStates(); len(states) != 0 || len(host.applied) != 0 || relay.hearsRemote(room) {
		t.Fatalf("replaying a refused browser after space frees left states %v, applied %v, heard %t; want none",
			states, host.applied, relay.hearsRemote(room))
	}
	if dropped := relay.recordDrops.Load(); dropped != 5 {
		t.Fatalf("the fresh refused arrivals and removals counted %d drops, want five; replay adds none", dropped)
	}
	hear("another-process", 7, relayStateEntry(aliceClient, 3, floodState))
	if state, held := host.aw.GetStates()[aliceClient]; !held || state.Clock != 3 || !relay.hearsRemote(room) {
		t.Fatalf("the next fresh message after space frees is held: %t at clock %d, heard %t; want held at clock 3 and heard",
			held, state.Clock, relay.hearsRemote(room))
	}
	hear("a-different-process", 2, relayStateEntry(bobClient, 1, floodState))
	if state, held := host.aw.GetStates()[bobClient]; !held || state.Clock != 1 {
		t.Fatalf("another sender's lower order is held: %t at clock %d, want held at clock 1", held, state.Clock)
	}
}
