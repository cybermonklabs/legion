package docs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/reearth/ygo/awareness"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/clock"
)

const (
	scheduleRoom                 = "schedule-doc"
	scheduleFirstClient   uint64 = 101
	scheduleRoomClient    uint64 = 1 << 32
	scheduleBrowserClient uint64 = 1 << 33
	scheduleCount                = 10_000
	twoPathScheduleCount         = 2_000
	scheduleCountEnv             = "DISPATCH_RELAY_SCHEDULES"
	scheduleDrainRounds          = 10_000
)

var relayScheduleRegressions = map[int][]uint64{1: {21, 3047, 14360, 23434}}

type relayClient struct {
	id    uint64
	home  int
	clock uint64
	at    int
}

type relayLane struct {
	inbox      []string
	delivering bool
}

type relayProcess struct {
	name     string
	aw       *awareness.Awareness
	relay    *awarenessRelay
	peers    []*relayProcess
	browser  *awareness.Awareness
	sched    *relaySchedule
	windows  awarenessWindows
	flushes  []func()
	lanes    []relayLane
	noReader bool
	gone     int
}

func (p *relayProcess) hears(payload string) {
	for lane := range p.lanes {
		p.lanes[lane].inbox = append(p.lanes[lane].inbox, payload)
	}
}

func (p *relayProcess) roomAwareness(room string) (*awareness.Awareness, bool) {
	if room != scheduleRoom {
		return nil, false
	}
	return p.aw, true
}

func (p *relayProcess) injectAwareness(_ context.Context, room string, update []byte) error {
	if room != scheduleRoom {
		return nil
	}
	if len(p.lanes) > 1 {
		p.sched.park("between a notification taken as new and its apply to the room")
	}
	return p.sched.applies(p, update, "the other process's relay")
}

func (p *relayProcess) publishAwareness(_, payload string) {
	for _, peer := range p.peers {
		peer.hears(payload)
	}
}

func (p *relayProcess) notifyPostgresAwareness(context.Context, string) error { return nil }

func (p *relayProcess) roomBusDown() bool { return false }

func (p *relayProcess) roomsWithReaders() []string { return []string{scheduleRoom} }

func (p *relayProcess) relayClock() clock.Clock { return clock.Real() }

func (p *relayProcess) relaySender() string { return p.name }

func (p *relayProcess) hasLocalConnection(room string) bool {
	return room == scheduleRoom && !p.noReader
}

func (p *relayProcess) tryLocalConnection(room string) (connected, free bool) {
	return p.hasLocalConnection(room), true
}

func (p *relayProcess) coalesceAwareness(flush func()) { p.flushes = append(p.flushes, flush) }

func (p *relayProcess) awarenessWindows() awarenessWindows { return p.windows }

func (p *relayProcess) log() *slog.Logger { return logTo(nil) }

func (p *relayProcess) countAwarenessChange(string, uint64, awarenessChange) {}

func (p *relayProcess) holds(client uint64) (awareness.ClientState, bool) {
	state, held := p.aw.GetStates()[client]
	return state, held
}

func (p *relayProcess) browses(client uint64) (awareness.ClientState, bool) {
	state, held := p.browser.GetStates()[client]
	return state, held
}

func (p *relayProcess) lists(client uint64) (uint64, bool) {
	p.relay.mu.Lock()
	defer p.relay.mu.Unlock()
	clock, listed := p.relay.roomIn(scheduleRoom).local[client]
	return clock, listed
}

type relayThread struct {
	what    string
	where   string
	resume  chan struct{}
	stopped chan struct{}
	done    bool
	onDone  func()
}

type relayOpKind int

const (
	opAnnounce relayOpKind = iota
	opDepart
	opEcho
	opClose
	opQuery
	opPurge
	opFlush
	opDeliver
)

type relayOp struct {
	kind   relayOpKind
	proc   int
	lane   int
	client int
	echoed int
	move   bool
	lost   bool
}

var relayOpDraw = [...]relayOpKind{
	opAnnounce, opAnnounce, opAnnounce, opAnnounce, opAnnounce, opAnnounce, opAnnounce, opAnnounce,
	opDepart, opDepart, opDepart, opDepart,
	opEcho, opEcho,
	opClose,
	opQuery, opQuery,
	opPurge, opPurge, opPurge,
	opFlush, opFlush, opFlush, opFlush, opFlush, opFlush,
	opDeliver, opDeliver, opDeliver, opDeliver, opDeliver, opDeliver, opDeliver, opDeliver,
}

type relaySchedule struct {
	seed     uint64
	rand     *rand.Rand
	procs    []*relayProcess
	lossless bool
	clients  []*relayClient
	ops      []relayOp
	threads  []*relayThread
	running  *relayThread
	started  int
	steps    []string
	failures []string
}

func (s *relaySchedule) addProcesses(count, paths int) {
	for i := range count {
		process := &relayProcess{
			name:    string(rune('A' + i)),
			aw:      awareness.New(scheduleRoomClient + uint64(i)),
			browser: awareness.New(scheduleBrowserClient + uint64(i)),
			sched:   s,
			lanes:   make([]relayLane, paths),
		}
		process.windows = awarenessWindows{
			beforeWatch: func(_ string, aw *awareness.Awareness) {
				aw.OnUpdate(func(awareness.UpdateEvent) {
					s.park("between a change of the room and the relay hearing of it")
				})
			},
			beforeSnapshot: func(string, *awareness.Awareness, []awarenessEntry) {
				s.park("between what a change read of the relay's lists and its read of the room")
			},
			beforeRecord: func(string, *awareness.Awareness, []awarenessEntry) {
				s.park("between what a change touched and the record of it")
			},
			beforeAnswerRecord: func(string, *awareness.Awareness, []awarenessEntry) {
				s.park("between the read an answer stands on and the record of it")
			},
			beforeResolve: func(string, map[uint64]awarenessEntry) {
				s.park("between a flush taking its batch and the read that resolves it")
			},
			beforeRaise: func(string, map[uint64]awarenessEntry) {
				s.park("between a flush's read of the room and the raise of the list to it")
			},
		}
		process.browser.OnChange(func(event awareness.ChangeEvent) { process.gone += len(event.Removed) })
		process.relay = newAwarenessRelay(process)
		s.procs = append(s.procs, process)
	}
	for i, process := range s.procs {
		process.peers = slices.Concat(s.procs[:i], s.procs[i+1:])
		process.relay.watchRoomAwareness(scheduleRoom, process.aw)
	}
}

func newRelaySchedule(seed uint64, paths int) *relaySchedule {
	s := &relaySchedule{seed: seed, rand: rand.New(rand.NewPCG(seed, 0x9e3779b97f4a7c15))}
	s.addProcesses(2, paths)
	for i := range 2 + s.rand.IntN(3) {
		home := i
		if i > 1 {
			home = s.rand.IntN(2)
		}
		s.clients = append(s.clients, &relayClient{id: scheduleFirstClient + uint64(i), home: home})
	}
	for range 10 + s.rand.IntN(31) {
		op := relayOp{kind: relayOpDraw[s.rand.IntN(len(relayOpDraw))], move: s.rand.IntN(2) == 0}
		switch op.kind {
		case opAnnounce, opDepart:
			op.client = s.rand.IntN(len(s.clients))
			op.proc = s.clients[op.client].home
		case opEcho:
			op.client = s.rand.IntN(len(s.clients))
			op.proc = s.clients[op.client].home
			op.echoed = s.echoed(op.client)
			if op.echoed == op.client {
				op.kind = opAnnounce
			}
		default:
			op.proc = s.rand.IntN(2)
			if op.kind == opDeliver && paths > 1 {
				op.lane = s.rand.IntN(paths)
				op.lost = s.loses(op.lane)
			}
		}
		s.ops = append(s.ops, op)
	}
	return s
}

func (s *relaySchedule) echoed(client int) int {
	others := make([]int, 0, len(s.clients))
	for other, reader := range s.clients {
		if other != client && reader.home == s.clients[client].home {
			others = append(others, other)
		}
	}
	if len(others) == 0 {
		return client
	}
	return others[s.rand.IntN(len(others))]
}

func (s *relaySchedule) loses(lane int) bool {
	return lane == 1 && !s.lossless && s.rand.IntN(4) == 0
}

func (p *relayProcess) appliesOtherPath(payload string) bool {
	var message awarenessMessage
	if err := json.Unmarshal([]byte(payload), &message); err != nil || message.Query {
		return false
	}
	p.relay.mu.Lock()
	defer p.relay.mu.Unlock()
	return p.relay.roomIn(scheduleRoom).turn.users > 0
}

func (s *relaySchedule) play() {
	for len(s.ops) > 0 || len(s.threads) > 0 {
		pick := s.rand.IntN(len(s.threads) + min(len(s.ops), 1))
		if pick == len(s.threads) {
			op := s.ops[0]
			s.ops = s.ops[1:]
			s.begin(op)
			continue
		}
		s.resume(s.threads[pick], "")
	}
	s.drain()
	s.check()
}

func (s *relaySchedule) drain() {
	for round := 0; ; round++ {
		proc, lane, undelivered := s.withNotification()
		flusher, unsent := s.withFlush()
		if round > scheduleDrainRounds {
			s.fail(fmt.Sprintf("the schedule never came to rest: %d threads, %d flushes and %d notifications after %d rounds of draining",
				len(s.threads), unsent, undelivered, round))
			return
		}
		switch {
		case len(s.threads) > 0:
			s.resume(s.threads[0], "drain: ")
		case unsent > 0:
			s.begin(relayOp{kind: opFlush, proc: flusher})
		case undelivered > 0:
			s.begin(relayOp{kind: opDeliver, proc: proc, lane: lane, lost: s.loses(lane)})
		default:
			return
		}
	}
}

func (s *relaySchedule) withFlush() (proc, unsent int) {
	for i, process := range s.procs {
		if len(process.flushes) > 0 && unsent == 0 {
			proc = i
		}
		unsent += len(process.flushes)
	}
	return proc, unsent
}

func (s *relaySchedule) withNotification() (proc, lane, undelivered int) {
	for i, process := range s.procs {
		for j := range process.lanes {
			waiting := len(process.lanes[j].inbox)
			if waiting > 0 && undelivered == 0 {
				proc, lane = i, j
			}
			undelivered += waiting
		}
	}
	return proc, lane, undelivered
}

func (s *relaySchedule) begin(op relayOp) {
	process := s.procs[op.proc]
	switch op.kind {
	case opAnnounce:
		client := s.clients[op.client]
		client.clock++
		if op.move {
			client.at++
		}
		state := fmt.Sprintf(`{"cursor":%d}`, client.at)
		update := awarenessStates(client.id, 1, client.clock, state)
		s.start(fmt.Sprintf("%s: client %d announces %s at clock %d", process.name, client.id, state, client.clock), nil, func() {
			s.applied(process, update, "a reader's frame")
		})
	case opDepart:
		client := s.clients[op.client]
		update := awarenessStates(client.id, 1, client.clock, "null")
		s.start(fmt.Sprintf("%s: client %d's socket closes, removing it at clock %d", process.name, client.id, client.clock), nil, func() {
			s.applied(process, update, "a reader's socket closing")
		})
	case opEcho:
		client, echoed := s.clients[op.client], s.clients[op.echoed]
		client.clock++
		if op.move {
			client.at++
		}
		state := fmt.Sprintf(`{"cursor":%d}`, client.at)
		update := encodeAwarenessEntries([][]byte{
			relayStateEntry(client.id, client.clock, state),
			awarenessRemoval(echoed.id, echoed.clock),
		})
		s.start(fmt.Sprintf("%s: client %d's socket announces %s at clock %d and takes client %d away at clock %d",
			process.name, client.id, state, client.clock, echoed.id, echoed.clock), nil, func() {
			s.applied(process, update, "a reader's frame carrying another reader's client")
		})
	case opClose:
		s.start(fmt.Sprintf("%s: the room closes, removing its local clients", process.name), nil, func() {
			removal := process.relay.localRemoval(scheduleRoom, process.aw)
			if removal == nil {
				return
			}
			s.park("between a closing room's read of its local clients and the removal of them")
			s.applied(process, removal, "a closing room")
		})
	case opQuery:
		payload, err := json.Marshal(awarenessMessage{Sender: process.name, Room: scheduleRoom, Query: true})
		if err != nil {
			s.fail(fmt.Sprintf("encode %s's query: %v", process.name, err))
			return
		}
		for _, peer := range process.peers {
			peer.hears(string(payload))
		}
		s.note(fmt.Sprintf("%s: asks the other processes for their local clients' states", process.name))
	case opPurge:
		s.start(fmt.Sprintf("%s: the room's tombstones are freed", process.name), nil, func() {
			reclaimAwarenessSlots(nil, scheduleRoom, process.aw)
		})
	case opFlush:
		if len(process.flushes) == 0 {
			s.note(fmt.Sprintf("%s: a coalescing window ends with no batch pending", process.name))
			return
		}
		flush := process.flushes[0]
		process.flushes = process.flushes[1:]
		s.start(fmt.Sprintf("%s: the coalescing window ends and its batch is sent", process.name), nil, flush)
	case opDeliver:
		lane := &process.lanes[op.lane]
		if lane.delivering {
			s.note(fmt.Sprintf("%s: its awareness lane %d is still handling the notification before this one", process.name, op.lane))
			return
		}
		if len(lane.inbox) == 0 {
			s.note(fmt.Sprintf("%s: nothing has arrived on its awareness lane %d", process.name, op.lane))
			return
		}
		payload := lane.inbox[0]
		if op.lost {
			lane.inbox = lane.inbox[1:]
			s.note(fmt.Sprintf("%s: lane %d loses %s", process.name, op.lane, describeNotification(payload)))
			return
		}
		if process.appliesOtherPath(payload) {
			s.note(fmt.Sprintf("%s: its awareness lane %d waits until the other lane has applied its notification", process.name, op.lane))
			return
		}
		lane.inbox = lane.inbox[1:]
		lane.delivering = true
		s.start(fmt.Sprintf("%s: handles, on lane %d, %s", process.name, op.lane, describeNotification(payload)), func() { lane.delivering = false }, func() {
			process.relay.received(context.Background(), payload)
		})
	}
}

func relayStateEntry(client, clock uint64, state string) []byte {
	return encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarUint(client)
		encoder.WriteVarUint(clock)
		encoder.WriteVarString(state)
	})
}

func (s *relaySchedule) start(what string, onDone func(), body func()) {
	s.started++
	what = fmt.Sprintf("#%d %s", s.started, what)
	thread := &relayThread{
		what:    what,
		resume:  make(chan struct{}),
		stopped: make(chan struct{}),
		onDone:  onDone,
	}
	s.threads = append(s.threads, thread)
	go func() {
		defer func() {
			if panicked := recover(); panicked != nil {
				s.fail(fmt.Sprintf("%s panicked: %v", what, panicked))
			}
			thread.done = true
			thread.stopped <- struct{}{}
		}()
		<-thread.resume
		body()
	}()
	s.step(thread, what)
}

func (s *relaySchedule) resume(thread *relayThread, prefix string) {
	s.step(thread, fmt.Sprintf("%sresume %s, parked %s", prefix, thread.what, thread.where))
}

func (s *relaySchedule) step(thread *relayThread, note string) {
	s.note(note)
	s.running = thread
	thread.resume <- struct{}{}
	<-thread.stopped
	s.running = nil
	if !thread.done {
		return
	}
	s.threads = slices.DeleteFunc(s.threads, func(other *relayThread) bool { return other == thread })
	if thread.onDone != nil {
		thread.onDone()
	}
}

func (s *relaySchedule) park(where string) {
	thread := s.running
	thread.where = where
	thread.stopped <- struct{}{}
	<-thread.resume
}

func (s *relaySchedule) applied(process *relayProcess, update []byte, what string) {
	if err := s.applies(process, update, what); err != nil {
		s.fail(fmt.Sprintf("%s: apply %s: %v", process.name, what, err))
	}
}

func (s *relaySchedule) applies(process *relayProcess, update []byte, what string) error {
	s.takesAway(process, update, what)
	err := process.aw.ApplyUpdate(update, what)
	if browsed := process.browser.ApplyUpdate(update, what); browsed != nil {
		s.fail(fmt.Sprintf("%s: apply %s to the browser connected to its room: %v", process.name, what, browsed))
	}
	return err
}

func (s *relaySchedule) takesAway(process *relayProcess, update []byte, what string) {
	entries, err := decodeAwarenessEntries(update)
	if err != nil {
		s.fail(fmt.Sprintf("%s: read the %s being applied: %v", process.name, what, err))
		return
	}
	for _, entry := range entries {
		if !entry.removed {
			continue
		}
		reader := s.reader(entry.client)
		if reader == nil {
			continue
		}
		home := s.procs[reader.home]
		if home == process {
			continue
		}
		if here, live := home.holds(entry.client); live && here.Clock <= entry.clock {
			s.fail(fmt.Sprintf("step %d: %s applies %s, taking client %d away at clock %d, though %s holds it at clock %d (b)",
				len(s.steps), process.name, what, entry.client, entry.clock, home.name, here.Clock))
		}
	}
}

func (s *relaySchedule) reader(client uint64) *relayClient {
	for _, reader := range s.clients {
		if reader.id == client {
			return reader
		}
	}
	return nil
}

func (s *relaySchedule) note(step string) { s.steps = append(s.steps, step) }

func (s *relaySchedule) fail(what string) { s.failures = append(s.failures, what) }

func (s *relaySchedule) check() {
	for _, client := range s.clients {
		home, away := s.procs[client.home], s.procs[1-client.home]
		here, live := home.holds(client.id)
		there, relayed := away.holds(client.id)
		s.settled(client, "room", there, relayed)
		shown, showing := away.browses(client.id)
		s.settled(client, "browser", shown, showing)
		if clock, listed := home.lists(client.id); listed != live {
			if listed {
				s.fail(fmt.Sprintf("%s relays client %d, at clock %d, though the client left its room (I3)",
					home.name, client.id, clock))
			} else {
				s.fail(fmt.Sprintf("%s relays client %d none, though the client is in its room at clock %d (I3)",
					home.name, client.id, here.Clock))
			}
		}
		if clock, listed := away.lists(client.id); listed {
			s.fail(fmt.Sprintf("%s relays client %d, at clock %d, though the client is a reader of %s's (I4)",
				away.name, client.id, clock, home.name))
		}
	}
	for _, process := range s.procs {
		process.relay.mu.Lock()
		counted := len(process.relay.roomIn(scheduleRoom).inbound)
		process.relay.mu.Unlock()
		if counted > 0 {
			s.fail(fmt.Sprintf("%s still counts an inbound apply of %d clients (I5)", process.name, counted))
		}
	}
}

func (s *relaySchedule) settled(client *relayClient, where string, there awareness.ClientState, relayed bool) {
	home, away := s.procs[client.home], s.procs[1-client.home]
	here, live := home.holds(client.id)
	switch {
	case !live && relayed:
		s.fail(fmt.Sprintf("client %d left %s's room and is still in %s's %s, at clock %d (I1)",
			client.id, home.name, away.name, where, there.Clock))
	case live && !relayed:
		s.fail(fmt.Sprintf("client %d is in %s's room at clock %d and in no %s of %s's (I2)",
			client.id, home.name, here.Clock, where, away.name))
	case live && relayed && !reflect.DeepEqual(here.State, there.State):
		s.fail(fmt.Sprintf("client %d is %v in %s's room and %v in %s's %s (I2)",
			client.id, here.State, home.name, there.State, away.name, where))
	case live && relayed && here.Clock != there.Clock:
		s.fail(fmt.Sprintf("client %d stands at clock %d in %s's room and %d in %s's %s (I2)",
			client.id, here.Clock, home.name, there.Clock, away.name, where))
	}
}

func (s *relaySchedule) report() string {
	var out strings.Builder
	fmt.Fprintf(&out, "seed %d:\n", s.seed)
	for _, failure := range s.failures {
		fmt.Fprintf(&out, "  %s\n", failure)
	}
	for _, client := range s.clients {
		fmt.Fprintf(&out, "  client %d reads on %s\n", client.id, s.procs[client.home].name)
	}
	for _, process := range s.procs {
		process.relay.mu.Lock()
		listed := fmt.Sprint(process.relay.roomIn(scheduleRoom).local)
		process.relay.mu.Unlock()
		fmt.Fprintf(&out, "  %s's room holds [%s]; its relay lists %s; the browser connected to it holds [%s]\n",
			process.name, relayHeld(process.aw), listed, relayHeld(process.browser))
	}
	for i, step := range s.steps {
		fmt.Fprintf(&out, "  %3d. %s\n", i+1, step)
	}
	return out.String()
}

func relayHeld(aw *awareness.Awareness) string {
	states := aw.GetStates()
	held := make([]string, 0, len(states))
	for _, client := range slices.Sorted(maps.Keys(states)) {
		held = append(held, fmt.Sprintf("%d at clock %d, %v", client, states[client].Clock, states[client].State))
	}
	return strings.Join(held, "; ")
}

func describeNotification(payload string) string {
	var message awarenessMessage
	if err := json.Unmarshal([]byte(payload), &message); err != nil {
		return fmt.Sprintf("a notification that does not parse: %v", err)
	}
	if message.Query {
		return fmt.Sprintf("%s's query", message.Sender)
	}
	update, err := relayNotificationUpdate(message)
	if err != nil {
		return fmt.Sprintf("a notification of %s's that does not decode: %v", message.Sender, err)
	}
	entries := make([]string, 0, len(update))
	for _, entry := range update {
		if entry.removed {
			entries = append(entries, fmt.Sprintf("%d removed at clock %d", entry.client, entry.clock))
			continue
		}
		entries = append(entries, fmt.Sprintf("%d at clock %d", entry.client, entry.clock))
	}
	return fmt.Sprintf("%s's notification of [%s]", message.Sender, strings.Join(entries, "; "))
}

func relayNotificationUpdate(message awarenessMessage) ([]awarenessEntry, error) {
	update, err := base64.StdEncoding.DecodeString(message.Data)
	if err != nil {
		return nil, err
	}
	return decodeAwarenessEntries(update)
}

func playRelaySchedule(seed uint64, paths int) string {
	schedule := newRelaySchedule(seed, paths)
	schedule.play()
	if len(schedule.failures) == 0 {
		return ""
	}
	return schedule.report()
}

func TestEveryInterleavingOfARoomsAwarenessSettlesOnBothProcesses(t *testing.T) {
	t.Parallel()
	playRelaySchedules(t, relaySchedules(t, scheduleCount), 1)
}

func TestEveryInterleavingOfARoomsAwarenessOnBothPathsSettlesOnBothProcesses(t *testing.T) {
	t.Parallel()
	playRelaySchedules(t, relaySchedules(t, twoPathScheduleCount), 2)
}

type relaySocket struct {
	process *relayProcess
	page    *pageAwareness
	brought bool
}

type relayMove struct {
	name   string
	to     int
	loaded bool
}

var relayMoves = []relayMove{
	{name: "to a process where nobody read", to: 2},
	{name: "to a process whose readers saw it already", to: 2, loaded: true},
	{name: "to another socket of the same process", to: 0, loaded: true},
}

func newRelayMove(move relayMove) (s *relaySchedule, former, current *relaySocket) {
	s = &relaySchedule{lossless: true}
	s.addProcesses(3, 2)
	s.clients = []*relayClient{{id: scheduleFirstClient}}
	s.procs[2].noReader = !move.loaded
	former = s.opens(0, 1)
	s.procs[2].noReader = false
	return s, former, s.opens(move.to, 1)
}

func (s *relaySchedule) opens(proc int, clock uint64) *relaySocket {
	reader, process := s.clients[0], s.procs[proc]
	reader.home = proc
	socket := &relaySocket{process: process, page: &pageAwareness{
		relay: process.relay, room: scheduleRoom, shares: true, client: reader.id, known: true,
	}}
	s.sends(socket, clock, `{"cursor":0}`)
	return socket
}

func (s *relaySchedule) sends(socket *relaySocket, clock uint64, state string) {
	process, client := socket.process, s.clients[0].id
	update := awarenessStates(client, 1, clock, state)
	s.start(fmt.Sprintf("%s: client %d's page is %s at clock %d", process.name, client, state, clock), nil, func() {
		entries, err := decodeAwarenessEntries(update)
		if err != nil {
			s.fail(fmt.Sprintf("read the state of client %d: %v", client, err))
			return
		}
		socket.page.announce(entries[0])
		_, there := process.holds(client)
		s.applied(process, update, "a page's frame")
		if _, holds := process.holds(client); holds && !there {
			socket.brought = true
		}
	})
	s.drain()
}

func (s *relaySchedule) ends(socket *relaySocket) {
	process, client := socket.process, s.clients[0].id
	s.start(fmt.Sprintf("%s: notices that a socket of client %d's page ended", process.name, client), nil, func() {
		if held, live := process.holds(client); live && socket.brought {
			s.applied(process, awarenessStates(client, 1, held.Clock, "null"), "ygo's end of a page's socket")
		}
		socket.page.leave()
	})
	s.drain()
}

func (s *relaySchedule) requireClient(t *testing.T, when string, live bool, clock uint64) {
	t.Helper()
	reader := s.clients[0]
	for i, process := range s.procs {
		for where, aw := range map[string]*awareness.Awareness{"room": process.aw, "browser": process.browser} {
			state, held := aw.GetStates()[reader.id]
			if held != live || held && state.Clock != clock {
				s.fail(fmt.Sprintf("%s, %s's %s holds client %d: %t at clock %d, want %t at clock %d",
					when, process.name, where, reader.id, held, state.Clock, live, clock))
			}
		}
		if live && process.gone > 0 {
			s.fail(fmt.Sprintf("%s, %s's browser has been shown client %d leaving %d times", when, process.name, reader.id, process.gone))
		}
		if _, listed := process.lists(reader.id); listed != (live && i == reader.home) {
			s.fail(fmt.Sprintf("%s, %s answers for client %d: %t, though the client is on %s: %t",
				when, process.name, reader.id, listed, s.procs[reader.home].name, live))
		}
	}
	if len(s.failures) > 0 {
		t.Fatal(s.report())
	}
}

func TestABrowserThatMovedStaysWhenItsFormerSocketEndsLate(t *testing.T) {
	t.Parallel()
	for _, move := range relayMoves {
		t.Run(move.name, func(t *testing.T) {
			t.Parallel()
			s, former, current := newRelayMove(move)
			s.requireClient(t, "once the browser came back", true, 1)
			s.ends(former)
			s.requireClient(t, "once its former socket ended", true, 1)
			s.sends(current, 2, `{"cursor":1}`)
			s.requireClient(t, "once its cursor moved", true, 2)
			s.ends(current)
			s.requireClient(t, "once it left", false, 0)
		})
	}
}

func TestABrowserThatMovedAndLeftIsGoneBeforeItsFormerSocketEnds(t *testing.T) {
	t.Parallel()
	for _, move := range relayMoves {
		t.Run(move.name, func(t *testing.T) {
			t.Parallel()
			s, former, current := newRelayMove(move)
			s.ends(current)
			s.requireClient(t, "once the browser left", false, 0)
			s.ends(former)
			s.requireClient(t, "once its former socket ended", false, 0)
		})
	}
}

func TestABrowserThatMovedThereAndBackStaysWhenBothFormerSocketsEndLate(t *testing.T) {
	t.Parallel()
	s, first, second := newRelayMove(relayMove{to: 2, loaded: true})
	third := s.opens(0, 1)
	s.ends(second)
	s.requireClient(t, "once its socket on C ended", true, 1)
	s.ends(first)
	s.requireClient(t, "once its first socket on A ended", true, 1)
	s.ends(third)
	s.requireClient(t, "once it left", false, 0)
}

func playRelaySchedules(t *testing.T, count, paths int) {
	t.Helper()
	for _, seed := range relayScheduleRegressions[paths] {
		if report := playRelaySchedule(seed, paths); report != "" {
			t.Fatalf("a schedule that once broke an invariant breaks it again:\n%s", report)
		}
	}
	workers := min(runtime.GOMAXPROCS(0), count)
	var (
		group   sync.WaitGroup
		broke   = make([]uint64, workers)
		reports = make([]string, workers)
	)
	for worker := range workers {
		group.Go(func() {
			for seed := uint64(worker) + 1; seed <= uint64(count); seed += uint64(workers) {
				report := playRelaySchedule(seed, paths)
				if report == "" {
					continue
				}
				broke[worker], reports[worker] = seed, report
				return
			}
		})
	}
	group.Wait()
	lowest, report := uint64(0), ""
	for worker := range workers {
		if reports[worker] != "" && (lowest == 0 || broke[worker] < lowest) {
			lowest, report = broke[worker], reports[worker]
		}
	}
	if report != "" {
		t.Fatalf("a schedule breaks an invariant; add %d to relayScheduleRegressions[%d] once it is fixed:\n%s", lowest, paths, report)
	}
	t.Logf("%d schedules on %d workers with each notification on %d paths, and the %d seeds that once failed",
		count, workers, paths, len(relayScheduleRegressions[paths]))
}

func relaySchedules(t *testing.T, count int) int {
	t.Helper()
	raw := os.Getenv(scheduleCountEnv)
	if raw == "" {
		return count
	}
	asked, err := strconv.Atoi(raw)
	if err != nil || asked < 1 {
		t.Fatalf("%s is %q, want a count of one or more", scheduleCountEnv, raw)
	}
	return asked
}
