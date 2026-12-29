package docs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func (h *outageRelayHost) tryLocalConnection(room string) (connected, free bool) {
	return room == outageRoom && h.readers.Load(), true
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

func (h *closingRelayHost) tryLocalConnection(string) (connected, free bool) { return false, true }

func (p *relayProcess) tryLocalConnection(room string) (connected, free bool) {
	return p.hasLocalConnection(room), true
}

type heldStatesRelayHost struct {
	*Service
	sent chan string
}

func (h *heldStatesRelayHost) notifyPostgresAwareness(_ context.Context, payload string) error {
	h.sent <- payload
	return nil
}

func newHeldStatesRelay(t *testing.T) (*heldStatesRelayHost, *clocktest.Fake) {
	t.Helper()
	const process = "cut-off-process"
	now := clocktest.New(time.Unix(1_800_000_000, 0))
	host := &heldStatesRelayHost{
		Service: &Service{
			processID: process, clock: now, srv: newRoomServer(websocket.NewServer()),
			roomBus: roombus.New(roombus.Unreachable(), process, roombus.Options{}),
		},
		sent: make(chan string, 16),
	}
	host.awarenessRelay = newAwarenessRelay(host)
	testcleanup.Add(t, func() { _ = host.awarenessRelay.Close() })
	return host, now
}

func holdRoomState(service *Service, room string, read bool) (release func()) {
	state := service.lockState(room)
	if read {
		state.connected[1] = model.Actor{Kind: "user", ID: "alice"}
	}
	return sync.OnceFunc(func() { service.unlockState(room, state) })
}

func TestARoomWhoseStateIsHeldDelaysNoOtherRoomsOutageMark(t *testing.T) {
	t.Parallel()
	const held, unread, free = "00000000-0000-0000-0000-00000000000a", "00000000-0000-0000-0000-00000000000b", "00000000-0000-0000-0000-00000000000c"
	host, now := newHeldStatesRelay(t)
	holdRoomState(host.Service, free, true)()
	releaseHeld := holdRoomState(host.Service, held, true)
	testcleanup.Add(t, releaseHeld)
	releaseUnread := holdRoomState(host.Service, unread, false)
	testcleanup.Add(t, releaseUnread)
	requireMark := func(room, when string) {
		t.Helper()
		payload := testwait.Receive(t, "the outage mark of room "+room+" "+when, host.sent)
		if message, mark := readAwarenessPayload(t, payload); !message.Query || message.Room != room || !mark.Outage {
			t.Fatalf("%s, the process sent %s, want a query for room %s with the outage mark", when, payload, room)
		}
	}
	requireWaiting := func(when string) {
		t.Helper()
		now.AwaitArmedAt(t, "the next try of the held rooms "+when, now.Now().Add(awarenessBusyRoomRetry))
		if len(host.sent) != 0 {
			t.Fatalf("%s, the process sent %s, want nothing while the other rooms' states are held", when, <-host.sent)
		}
	}

	host.roomBusConnectionChanged()
	requireMark(free, "while two other rooms' states are held")
	requireWaiting("after the outage's first mark")

	host.roomBusConnectionChanged()
	now.Advance(awarenessBusyRoomRetry)
	requireMark(free, "at its renewal, with the two states still held")
	requireWaiting("after the renewal")

	releaseHeld()
	releaseUnread()
	now.Advance(awarenessBusyRoomRetry)
	requireMark(held, "once its state is free")
	testwait.Eventually(t, "the process to end its queries once every state is free", func() bool {
		return host.awarenessRelay.busChanges.Load() == 0
	})
	if len(host.sent) != 0 {
		t.Fatalf("once every state is free, the process also sent %s, want no query for the room with no reader", <-host.sent)
	}
	if armed := now.Armed(); len(armed) != 0 {
		t.Fatalf("with no room left to ask for, the process left timers armed at %v", armed)
	}
}

func TestTheAwarenessRelayClosesWhileItWaitsForARoomsState(t *testing.T) {
	t.Parallel()
	const held = "00000000-0000-0000-0000-00000000000a"
	host, now := newHeldStatesRelay(t)
	testcleanup.Add(t, holdRoomState(host.Service, held, true))
	host.roomBusConnectionChanged()
	now.AwaitArmedAt(t, "the next try of the held room", now.Now().Add(awarenessBusyRoomRetry))
	testwait.Returns(t, "the relay to close while the room's state is held", func() { _ = host.awarenessRelay.Close() })
	if len(host.sent) != 0 {
		t.Fatalf("the closed relay sent %s for the room whose state is held", <-host.sent)
	}
	if armed := now.Armed(); len(armed) != 0 {
		t.Fatalf("the closed relay left timers armed at %v", armed)
	}
}
