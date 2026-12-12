package docs

// One test drives the awareness relay of two processes through randomized interleavings of what
// a room's readers do: a reader's frame, a reader leaving, a reader back in the room at a later
// clock, an answer to another process's query, a purge of the room's tombstones, the coalescing
// window ending, and the other process's notification arriving. The races the relay settles were
// each found one at a time and have a test of their own (awareness_relay_race_test.go); this one
// looks for the ones nobody has thought of yet, and the seeds it has already found are run first,
// every run (relayScheduleRegressions).
//
// It drives the relay itself - touched, record, flush, resolve, awarenessNotifications, answer,
// received, localRemoval, reclaimAwarenessSlots - over two ygo awareness instances, one room to a
// process, with what one process sends handed to the other's received. Each room has a browser
// reading it: an awareness of its own, applied every update the room applies and purged of
// nothing, as y-protocols leaves a tab connected to that room (relayProcess.browser). Nothing
// else of the service is here: a schedule is its own awarenessHost, so it needs neither a
// database nor a ygo server. Its one timer is the roomSyncSendTimeout bound each send arms on
// relayProcess's real clock (relayClock), which the send's return cancels at once.
//
// Every schedule is one goroutine at a time. An operation runs on a goroutine of its own and
// parks in the windows real goroutines interleave in (awarenessWindows); the scheduler hands one
// thread the baton and waits for it to park or finish before it picks the next, so a seed replays
// the same schedule. What a schedule is not is a model of the relay: the invariants it checks
// are about the two rooms and the browsers reading them, not about what the relay did to them.
// One of them is checked as each update lands rather than once the schedule has come to rest,
// because the room it lands in heals itself of it and the browser reading that room does not
// (takesAway).
//
// What a schedule holds still, because what it would break is a decision of the design rather
// than a fault of the relay's:
//
//   - both rooms stay resident, with a reader of their own process connected, for every schedule.
//     A room that retires keeps nothing of the other process's readers, and one no reader of this
//     process is in is applied nothing (received).
//   - a client's own clock only ever goes up, as a y-protocols client's counter does, and each
//     client belongs to one process's socket, which sends one frame at a time.
//   - only a room's own readers are removed. An expiry takes away the clients another process
//     relayed too, and the relay sends that removal back to the process those readers are on,
//     which is how a reader of a process that stopped relaying is dropped everywhere
//     (awarenessExpiry); the reader's own next announcement, 15 s later, brings it back.
//   - no relay is closed: Close refuses every send after it, so a schedule that closed one would
//     be checking what a process does after its last word.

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

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// scheduleRoom is the document both processes hold a room of.
	scheduleRoom = "schedule-doc"
	// scheduleFirstClient is the first awareness client id a schedule's readers announce. The
	// awareness of each room is its own client (scheduleRoomClient), far from these, since ygo
	// refuses a removal of the client an awareness was built for (awareness/awareness.go:692-704).
	scheduleFirstClient uint64 = 101
	// scheduleRoomClient is the client id the room's own awareness stands under on process A; B's
	// is the next one.
	scheduleRoomClient uint64 = 1 << 32
	// scheduleBrowserClient is the client id the browser standing in for the readers connected
	// to process A's room stands under; B's is the next one. A browser's awareness is a client
	// of its own, as a room's is, and no schedule removes it.
	scheduleBrowserClient uint64 = 1 << 33
	// scheduleCount is the default 10,000 schedules the test spreads over runtime.GOMAXPROCS
	// workers. Under the race detector they take 8 to 22 s in a CI race-docs leg, depending on
	// the leg's load. The count is what the test checks, so it is not lowered to fit a time
	// budget. A local run can raise it through scheduleCountEnv.
	scheduleCount = 10_000
	// scheduleCountEnv raises that count: DISPATCH_RELAY_SCHEDULES=1000000 go test ...
	scheduleCountEnv = "DISPATCH_RELAY_SCHEDULES"
	// scheduleDrainRounds is how many rounds a schedule's drain takes before the test calls it
	// stuck. A drain finishes in as many rounds as it has threads, flushes and notifications
	// left, which is a handful; this is far above any of them and catches a relay that answers
	// its own sends.
	scheduleDrainRounds = 10_000
)

// relayScheduleRegressions are the seeds whose schedules once broke an invariant below, each
// with the fault it found. Every one of them runs first, on every run, whatever count the
// randomized seeds are run at: what a fix is worth is that the schedule which found the fault
// passes. A seed is kept because it fails with its fix removed, and which schedule a seed
// names is the generator's to decide: a change to the generator moves every seed, so after one,
// re-derive these by taking each fix out in turn and running the schedules again. A fix that
// grows is the same: a schedule the wider fix now passes without the part this seed stood for
// is re-derived the same way, by taking that part out and keeping the lowest seed it breaks.
//
//   - 21: a reader left, was back in the room at a higher clock and left again within one
//     window. The second departure reached the relay after the first removal had taken the
//     client off the list and a purge had freed its tombstone, so it stood at a clock of 0
//     (touched), and recorded last it was written over the removal already in the batch at the
//     clock the list had held. The other process, holding that reader at a clock of its own,
//     dropped the clock-0 removal and kept its cursor. The batch keeps each entry's clock now,
//     and a removal recorded over a later entry of the same client stands aside (record).
//   - 3047: a reader left and was back in the room at a higher clock, its return's record still
//     to run, while a flush of its room was in flight. The flush read the reader live and sent
//     that state, and raised the removal waiting in the next batch - the one the departure had
//     left behind, below the state - to the clock the reader was live at. The other process
//     took the state, then the removal at that very clock, then the state again from the
//     return's own record: its room recovered, since it frees a departed client's entry after
//     every apply (reclaimAwarenessSlots) and took the repeat as a client it had forgotten, but
//     the browsers reading that room held the null and dropped the repeat at the clock they
//     stood at, and the cursor of a reader who was in the room was gone from them. A flush
//     raises no removal of a client the room holds live: it drops that removal and puts the
//     client back on its list at the clock sent (resolve).
//   - 14360: two flushes of one room under way together sent a reader's removal ahead of the
//     state an earlier batch's read had taken of it, both at the clock the reader's last frame
//     stood at, and the other process, which frees a room's tombstones after every apply
//     (reclaimAwarenessSlots), took that state for a reader who had left. A room's batches are
//     taken and sent one flush at a time now, so the state goes first and the removal at its
//     clock takes it away (takeBatch, flush).
//   - 23434: a reader's socket closed while a flush of its room was in flight - the removal
//     recorded into the next batch, after that flush had taken its own - and the room's
//     tombstone of it was freed before the relay read it, so the removal stood at the clock the
//     list had held (touched), below the state the flush had read of that reader a moment
//     earlier and sent. The other process took the state and dropped the removal, and kept the
//     cursor of a reader who had left. A flush raises the removal a client taken off the list
//     in that window left behind, where the room holds nothing of that client, to the clock of
//     the state it sends (resolve). It stands where seed 3569 stood, which was the raise's own
//     seed until the raise learnt to drop the removal of a client the room holds live (3047):
//     3569's reader was in the room again as its flush read the room, so the drop settles that
//     schedule now and the raise had to be re-derived.
var relayScheduleRegressions = []uint64{21, 3047, 14360, 23434}

// relayClient is one reader's awareness client: the process whose room it is a client of, the
// clock its own frames stand at - its own counter, which never goes back, as a y-protocols
// client's does - and where its cursor is.
type relayClient struct {
	id    uint64
	home  int
	clock uint64
	at    int
}

// relayProcess is one of the two processes a schedule runs on, and the relay's host there
// (awarenessHost): its room's awareness, the browser reading that room, the relay watching it,
// the flushes its records armed, and the notifications the other process sent it. Its one
// awareness lane handles those in the order they arrived, one at a time, as room sync's lane
// does (roomSyncHandler).
type relayProcess struct {
	name  string
	aw    *awareness.Awareness
	relay *awarenessRelay
	peer  *relayProcess
	// browser stands in for the readers connected to this process's room, as y-protocols
	// leaves them holding what the room has told them: an awareness of its own, which is
	// applied every update the room applies - the frames of the room's own readers and the
	// other process's relayed ones alike (applies) - and which frees no tombstone of its own,
	// where the room frees them after every change it makes (reclaimAwarenessSlots). So a
	// removal the room takes and then forgets, which leaves the room free to take the state
	// behind it again, stands here at the clock it came at and drops that state: what the
	// rooms settle on is not what their readers see (check).
	browser *awareness.Awareness
	// sched is the schedule this process runs in, which every update applied to its room is
	// checked by (applies).
	sched   *relaySchedule
	windows awarenessWindows
	// flushes are the coalescing windows record armed and no operation has ended yet, oldest
	// first. The relay arms one per room and arms none while a batch is pending, so this holds
	// one at a time.
	flushes []func()
	// inbox is what the other process sent and this one has not handled yet, oldest first.
	inbox []string
	// delivering is whether a notification is being handled now: the lane takes the next one
	// only once the one before it has returned.
	delivering bool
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
	return p.sched.applies(p, update, "the other process's relay")
}

func (p *relayProcess) notifyAwareness(_ context.Context, payload string) error {
	p.peer.inbox = append(p.peer.inbox, payload)
	return nil
}

// relayClock is the real clock: a schedule's sends hand their payload to the other process's
// inbox and return at once, so the bound on them never ends one.
func (p *relayProcess) relayClock() clock.Clock { return clock.Real() }

func (p *relayProcess) relaySender() string { return p.name }

func (p *relayProcess) hasLocalConnection(room string) bool { return room == scheduleRoom }

func (p *relayProcess) holdsRoomForReaders(room string) bool { return room == scheduleRoom }

func (p *relayProcess) coalesceAwareness(flush func()) { p.flushes = append(p.flushes, flush) }

func (p *relayProcess) awarenessWindows() awarenessWindows { return p.windows }

// log is the default logger at each line, as a service given no logger writes (logTo).
func (p *relayProcess) log() *slog.Logger { return logTo(nil) }

// countAwarenessChange counts nothing: a schedule runs no test hooks.
func (p *relayProcess) countAwarenessChange(string, uint64, awarenessChange) {}

// holds is what p's room holds of client now, and whether it holds a state of it at all.
func (p *relayProcess) holds(client uint64) (awareness.ClientState, bool) {
	state, held := p.aw.GetStates()[client]
	return state, held
}

// browses is what the browser standing in for the readers of p's room holds of client now, and
// whether it holds a state of it at all (browser).
func (p *relayProcess) browses(client uint64) (awareness.ClientState, bool) {
	state, held := p.browser.GetStates()[client]
	return state, held
}

// lists is the clock p's relay holds client at among the clients it relays (local), and whether
// it lists the client at all.
func (p *relayProcess) lists(client uint64) (uint64, bool) {
	p.relay.mu.Lock()
	defer p.relay.mu.Unlock()
	clock, listed := p.relay.local[scheduleRoom][client]
	return clock, listed
}

// relayThread is one operation's goroutine. One thread of a schedule runs at a time: the
// scheduler hands this one the baton (relaySchedule.step) and waits for it to park (park) or
// finish.
type relayThread struct {
	action  int
	where   string
	resume  chan struct{}
	stopped chan struct{}
	done    bool
	// onDone runs on the scheduler's side once the thread has finished.
	onDone func()
}

// relayOpKind is what one operation of a schedule does.
type relayOpKind int

const (
	// opAnnounce is a reader's own frame: its cursor where it has moved to, or its presence
	// again at a later clock, which is the heartbeat a browser sends every 15 s. A client that
	// left the room is back in it by the same path, at the clock after the one it stood at, as a
	// y-protocols client's own counter gives.
	opAnnounce relayOpKind = iota
	// opDepart is the removal a reader's socket closing applies to the room, at the clock the
	// client stands at (awarenessRemoval). ygo's own expiry removes a client the same way.
	opDepart
	// opEcho is one socket's frame carrying another reader's client as well as its own: its own
	// announced at its next clock, the other's taken away at the clock it stands at, which is
	// what a disconnecting tab's frame does to the clients it echoed. ygo fires one event for
	// the two, so the relay decides a state and a removal together (touched).
	opEcho
	// opClose is what a close of the room applies: every local client of the room removed at
	// once, read from the relay's own list (Service.removeLocalAwareness, localRemoval).
	opClose
	// opQuery is a query the process sends the other, which the other answers with its local
	// clients' states (answer).
	opQuery
	// opPurge frees the room's tombstones (reclaimAwarenessSlots), which every inbound apply and
	// every removal of the room's own does.
	opPurge
	// opFlush is a coalescing window ending: the batch is taken, resolved against the room and
	// sent (flush).
	opFlush
	// opDeliver is one notification the other process sent, handled on the awareness lane
	// (received).
	opDeliver
)

// These describe operations that had nothing to do; they are not generator draws.
const (
	opEmptyFlush relayOpKind = opDeliver + 1 + iota
	opBusyLane
	opEmptyLane
)

// relayOp is one operation of a schedule: what it does, on which process, and - where the kind
// names one - to which client.
type relayOp struct {
	kind   relayOpKind
	proc   int
	client int
	// echoed is the client an opEcho's frame takes away, which reads on the same process as
	// client.
	echoed int
	// move is whether an announcement carries a cursor that has moved, rather than the same
	// cursor at a later clock.
	move bool
}

// relayAction saves what a step described at the time it ran, not pointers to mutable clients
// or inboxes. text is the frame's cursor state or the original notification payload.
type relayAction struct {
	kind              relayOpKind
	number            int // zero if the operation did not start a thread
	process, peer     string
	client, clock     uint64
	echoed, echoClock uint64
	text              string
}

func (a relayAction) String() string {
	var what string
	switch a.kind {
	case opAnnounce:
		what = fmt.Sprintf("%s: client %d announces %s at clock %d", a.process, a.client, a.text, a.clock)
	case opDepart:
		what = fmt.Sprintf("%s: client %d's socket closes, removing it at clock %d", a.process, a.client, a.clock)
	case opEcho:
		what = fmt.Sprintf("%s: client %d's socket announces %s at clock %d and takes client %d away at clock %d",
			a.process, a.client, a.text, a.clock, a.echoed, a.echoClock)
	case opClose:
		what = fmt.Sprintf("%s: the room closes, removing its local clients", a.process)
	case opQuery:
		what = fmt.Sprintf("%s: asks %s for its local clients' states", a.process, a.peer)
	case opPurge:
		what = fmt.Sprintf("%s: the room's tombstones are freed", a.process)
	case opFlush:
		what = fmt.Sprintf("%s: the coalescing window ends and its batch is sent", a.process)
	case opEmptyFlush:
		what = fmt.Sprintf("%s: a coalescing window ends with no batch pending", a.process)
	case opDeliver:
		what = fmt.Sprintf("%s: handles %s", a.process, describeNotification(a.text))
	case opBusyLane:
		what = fmt.Sprintf("%s: its awareness lane is still handling the notification before this one", a.process)
	case opEmptyLane:
		what = fmt.Sprintf("%s: nothing has arrived on its awareness lane", a.process)
	}
	if a.number != 0 {
		return fmt.Sprintf("#%d %s", a.number, what)
	}
	return what
}

// A resume refers to its original action and saves the window it was parked in.
type relayStep struct {
	action int
	where  string // empty for steps that are not resumes
	drain  bool
}

// relayOpDraw is the bag each of a schedule's operations is drawn from. A reader's own frames are
// the commonest, as they are in a room; flushes and deliveries are next, since every other
// operation's work reaches the other process through them.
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

// relaySchedule is one seed's run: the two processes, the readers of their rooms, the operations
// left to start, and the threads of the ones under way.
type relaySchedule struct {
	seed    uint64
	rand    *rand.Rand
	procs   [2]*relayProcess
	clients []*relayClient
	ops     []relayOp
	threads []*relayThread
	running *relayThread
	// started counts the threads the schedule has started, which numbers each in its steps: a
	// room's flushes, say, all read alike without one.
	started int
	actions []relayAction
	steps   []relayStep
	// failures are what the schedule broke, which is nothing in a passing run.
	failures []string
	deadline <-chan struct{} // testwait.Context(t).Done(), shared by every schedule
	// A timed-out thread may still be inside the relay. Report only what the scheduler
	// had already seen, plus the give-up, without reading any live relay state.
	stuckFailures []string
}

// newRelaySchedule builds the schedule seed names: two to four readers over two processes, and
// ten to forty operations.
func newRelaySchedule(deadline <-chan struct{}, seed uint64) *relaySchedule {
	s := &relaySchedule{
		seed: seed, rand: rand.New(rand.NewPCG(seed, 0x9e3779b97f4a7c15)),
		deadline: deadline,
	}
	for i := range s.procs {
		process := &relayProcess{
			name:    string(rune('A' + i)),
			aw:      awareness.New(scheduleRoomClient + uint64(i)),
			browser: awareness.New(scheduleBrowserClient + uint64(i)),
			sched:   s,
		}
		process.windows = awarenessWindows{
			beforeWatch: func(_ string, aw *awareness.Awareness) {
				// An observer of the schedule's own, ahead of the relay's, which ygo fires
				// first: the window between a change of the room and the relay hearing of it,
				// where a purge, a reader's return and another path's removal each land.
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
		process.relay = newAwarenessRelay(process)
		s.procs[i] = process
	}
	s.procs[0].peer, s.procs[1].peer = s.procs[1], s.procs[0]
	for _, process := range s.procs {
		// What RoomActivated does for a room that is resident. The query it also sends runs on a
		// goroutine of its own, which a strictly stepped schedule cannot hold; a schedule sends
		// its queries as operations of its own (opQuery), which is the same payload on the same
		// channel.
		process.relay.watchRoomAwareness(scheduleRoom, process.aw)
	}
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
				// The process has this one reader, so the frame carries its own client alone.
				op.kind = opAnnounce
			}
		default:
			op.proc = s.rand.IntN(2)
		}
		s.ops = append(s.ops, op)
	}
	return s
}

// echoed is another reader of the same process as client, for a frame of that reader's socket to
// carry away (opEcho), or client itself where the process has no other reader.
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

// play runs the schedule: at each step it either starts the next operation or carries one that is
// parked a step further, picked at random, until every operation has run and no thread is left.
// It then drains and checks what the two rooms hold.
func (s *relaySchedule) play() {
	for s.stuckFailures == nil && (len(s.ops) > 0 || len(s.threads) > 0) {
		pick := s.rand.IntN(len(s.threads) + min(len(s.ops), 1))
		if pick == len(s.threads) {
			op := s.ops[0]
			s.ops = s.ops[1:]
			s.begin(op)
			continue
		}
		s.resume(s.threads[pick], false)
	}
	s.drain()
	if s.stuckFailures == nil {
		s.check()
	}
}

// drain finishes what the schedule left in flight: every thread still parked, every coalescing
// window still armed, and every notification still waiting on a lane - and what each of those
// starts in turn, until the two processes owe each other nothing.
func (s *relaySchedule) drain() {
	for round := 0; s.stuckFailures == nil; round++ {
		if round > scheduleDrainRounds {
			s.fail(fmt.Sprintf("the schedule never came to rest: %d threads, %d flushes and %d notifications after %d rounds of draining",
				len(s.threads), len(s.procs[0].flushes)+len(s.procs[1].flushes), len(s.procs[0].inbox)+len(s.procs[1].inbox), round))
			return
		}
		switch {
		case len(s.threads) > 0:
			s.resume(s.threads[0], true)
		case len(s.procs[0].flushes) > 0 || len(s.procs[1].flushes) > 0:
			s.begin(relayOp{kind: opFlush, proc: s.withFlush()})
		case len(s.procs[0].inbox) > 0 || len(s.procs[1].inbox) > 0:
			s.begin(relayOp{kind: opDeliver, proc: s.withNotification()})
		default:
			return
		}
	}
}

// withFlush is the process a drain flushes next: the one with a window still armed, process A
// first where both have one.
func (s *relaySchedule) withFlush() int {
	if len(s.procs[0].flushes) > 0 {
		return 0
	}
	return 1
}

// withNotification is the process a drain delivers to next: the one with a notification still
// waiting on its lane, process A first where both have one.
func (s *relaySchedule) withNotification() int {
	if len(s.procs[0].inbox) > 0 {
		return 0
	}
	return 1
}

// begin starts op on a thread of its own, as far as its first window. An operation whose room has
// nothing for it - a flush with no window armed, a delivery with nothing on the lane or one
// already being handled, a close of a room with no local client - is a step that does nothing,
// which the schedule records as it ran.
func (s *relaySchedule) begin(op relayOp) {
	process := s.procs[op.proc]
	action := relayAction{kind: op.kind, process: process.name}
	switch op.kind {
	case opAnnounce:
		client := s.clients[op.client]
		client.clock++
		if op.move {
			client.at++
		}
		state := fmt.Sprintf(`{"cursor":%d}`, client.at)
		update := awarenessStates(client.id, 1, client.clock, state)
		action.client, action.clock, action.text = client.id, client.clock, state
		s.start(action, nil, func() {
			s.applied(process, update, "a reader's frame")
		})
	case opDepart:
		client := s.clients[op.client]
		update := awarenessStates(client.id, 1, client.clock, "null")
		action.client, action.clock = client.id, client.clock
		s.start(action, nil, func() {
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
		action.client, action.clock, action.text = client.id, client.clock, state
		action.echoed, action.echoClock = echoed.id, echoed.clock
		s.start(action, nil, func() {
			s.applied(process, update, "a reader's frame carrying another reader's client")
		})
	case opClose:
		s.start(action, nil, func() {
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
		process.peer.inbox = append(process.peer.inbox, string(payload))
		action.peer = process.peer.name
		s.note(action)
	case opPurge:
		s.start(action, nil, func() {
			reclaimAwarenessSlots(nil, scheduleRoom, process.aw)
		})
	case opFlush:
		if len(process.flushes) == 0 {
			action.kind = opEmptyFlush
			s.note(action)
			return
		}
		flush := process.flushes[0]
		process.flushes = process.flushes[1:]
		s.start(action, nil, flush)
	case opDeliver:
		if process.delivering {
			action.kind = opBusyLane
			s.note(action)
			return
		}
		if len(process.inbox) == 0 {
			action.kind = opEmptyLane
			s.note(action)
			return
		}
		payload := process.inbox[0]
		process.inbox = process.inbox[1:]
		process.delivering = true
		action.text = payload
		s.start(action, func() { process.delivering = false }, func() {
			process.relay.received(context.Background(), payload)
		})
	}
}

// relayStateEntry is one client's entry of an awareness update: its id, its clock and its state,
// as awarenessRemoval writes the entry that takes a client away.
func relayStateEntry(client, clock uint64, state string) []byte {
	return encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarUint(client)
		encoder.WriteVarUint(clock)
		encoder.WriteVarString(state)
	})
}

// start runs body on a thread of its own, as far as its first window, and records what it is
// doing. onDone runs once the thread has finished, where the operation holds something until
// then.
func (s *relaySchedule) start(action relayAction, onDone func(), body func()) {
	s.started++
	action.number = s.started
	thread := &relayThread{
		action:  s.note(action),
		resume:  make(chan struct{}),
		stopped: make(chan struct{}),
		onDone:  onDone,
	}
	s.threads = append(s.threads, thread)
	go func() {
		defer func() {
			if panicked := recover(); panicked != nil {
				s.fail(fmt.Sprintf("%s panicked: %v", s.actions[thread.action], panicked))
			}
			thread.done = true
			thread.stopped <- struct{}{}
		}()
		<-thread.resume
		body()
	}()
	s.step(thread)
}

// resume carries a parked thread a step further.
func (s *relaySchedule) resume(thread *relayThread, drain bool) {
	s.steps = append(s.steps, relayStep{action: thread.action, where: thread.where, drain: drain})
	s.step(thread)
}

// step hands the thread the baton and waits for it to park or finish. If the
// shared wait gives up, the scheduler reports the stuck thread without touching
// the state it holds.
func (s *relaySchedule) step(thread *relayThread) {
	failures := s.failures
	s.running = thread
	thread.resume <- struct{}{}
	select {
	case <-thread.stopped:
	case <-s.deadline:
		s.stuckFailures = append(slices.Clone(failures), fmt.Sprintf(
			"%s neither parked nor finished before the shared wait gave up (testwait.Context): it is stuck in the relay",
			s.actions[thread.action]))
		return
	}
	s.running = nil
	if !thread.done {
		return
	}
	s.threads = slices.DeleteFunc(s.threads, func(other *relayThread) bool { return other == thread })
	if thread.onDone != nil {
		thread.onDone()
	}
}

// park hands the baton back to the scheduler from inside the running thread's own code: where is
// the window it is parked in (awarenessWindows).
func (s *relaySchedule) park(where string) {
	thread := s.running
	thread.where = where
	thread.stopped <- struct{}{}
	<-thread.resume
}

// applied applies one update to a process's room, as a socket's frame, a disconnect and a close
// each reach it.
func (s *relaySchedule) applied(process *relayProcess, update []byte, what string) {
	if err := s.applies(process, update, what); err != nil {
		s.fail(fmt.Sprintf("%s: apply %s: %v", process.name, what, err))
	}
}

// applies applies update to process's room and to the browser standing in for the readers
// connected to it (browser), and checks what its removals take away as they land (takesAway).
// Every update a room applies comes through here: its own readers' frames (applied) and the
// other process's relayed ones (injectAwareness).
func (s *relaySchedule) applies(process *relayProcess, update []byte, what string) error {
	s.takesAway(process, update, what)
	err := process.aw.ApplyUpdate(update, what)
	if browsed := process.browser.ApplyUpdate(update, what); browsed != nil {
		s.fail(fmt.Sprintf("%s: apply %s to the browser connected to its room: %v", process.name, what, browsed))
	}
	return err
}

// takesAway checks the removals update carries of clients that read on the other process, as
// they land: a removal of a client that process holds live, at the removal's clock or below,
// takes a reader who is in the room out of this one (b). ygo takes a null at the clock it holds
// a client at (awareness/awareness.go:669-686), so the room this is applied to drops that
// reader, and the reader's own process has nothing later to put it back with - its next frame
// stands one clock on from where it is now, which is no higher than the removal.
//
// It is checked where the update lands rather than once the schedule has come to rest, because
// a room heals itself of such a removal: the reader's own next frame, or the purge every apply
// ends with (reclaimAwarenessSlots), which frees the tombstone and leaves the room free to take
// a state at the clock it just dropped. A browser frees nothing (browser) and the reader's
// cursor is gone from it until that reader moves again.
//
// A removal of this process's own reader is its own room's to make - a socket closing, a close
// of the room - and says nothing about the other process.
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

// reader is the schedule's reader announcing that awareness client, or nil where the client is
// none of theirs.
func (s *relaySchedule) reader(client uint64) *relayClient {
	for _, reader := range s.clients {
		if reader.id == client {
			return reader
		}
	}
	return nil
}

func (s *relaySchedule) note(action relayAction) int {
	index := len(s.actions)
	s.actions = append(s.actions, action)
	s.steps = append(s.steps, relayStep{action: index})
	return index
}

func (s *relaySchedule) fail(what string) { s.failures = append(s.failures, what) }

// check is what must hold once the schedule has come to rest, of every reader of either room:
//
//   - a reader that is not in its own process's room is in no room of the other's, and in no
//     browser connected to that room either (I1): a cursor the other process keeps sits in its
//     readers' rooms until it expires, thirty seconds later (awarenessExpiry).
//   - a reader that is in its own process's room is in the other's, and in the browsers
//     connected to it, at the same state and the same clock (I2): a cursor the other process
//     lost shows nothing of a reader who is there, until that reader's own next frame.
//   - the relay's list of the clients it relays (local) holds that room's readers and no others
//     (I3): what a query is answered from (localClients), what a close removes (localRemoval)
//     and what a removal stands at (touched) all come off that list, so a client listed that has
//     left, or one in the room that is not listed, is what the next of those three gets wrong.
//     It is the relay's to keep, not a window into the room, and it holds once a schedule has
//     come to rest because the room's own observer hears every change the room makes and every
//     entry it hands record is settled against the room where its own clock cannot place it.
//     The list holds no client of the other process's (I4): the clients an inbound apply names
//     are marked as that process's for the apply, so the observer ygo fires inside it leaves
//     them where they came from (received, mark, touched).
//   - neither relay counts an inbound apply that has ended (I5), which is that same mark.
//
// The first two are checked against the browser of the other process as well as its room
// (settled), because the two part company: a room frees a departed client's entry after every
// change it makes (reclaimAwarenessSlots) and is then free to take a state at the clock that
// tombstone stood at, where a browser holds the tombstone and drops the state (y-protocols).
// So a room that heals itself of a removal it should never have been sent leaves every reader
// of it without that cursor, which is what the removal cost (takesAway).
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
		counted := len(process.relay.inbound)
		process.relay.mu.Unlock()
		if counted > 0 {
			s.fail(fmt.Sprintf("%s still counts an inbound apply of %d rooms (I5)", process.name, counted))
		}
	}
}

// settled is I1 and I2 of one reader against what the other process holds of it: its room, or
// the browser standing in for the readers connected to that room (check). where names which of
// the two, as a failure reads.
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

// report is the failure and the schedule that produced it: the seed to replay it with, the
// readers, what each room and the browser connected to it ended up holding, and every step in
// the order it ran.
func (s *relaySchedule) report() string {
	var out strings.Builder
	fmt.Fprintf(&out, "seed %d:\n", s.seed)
	failures := s.stuckFailures
	if failures == nil {
		failures = s.failures
	}
	for _, failure := range failures {
		fmt.Fprintf(&out, "  %s\n", failure)
	}
	for _, client := range s.clients {
		fmt.Fprintf(&out, "  client %d reads on %s\n", client.id, s.procs[client.home].name)
	}
	if s.stuckFailures == nil {
		for _, process := range s.procs {
			process.relay.mu.Lock()
			listed := fmt.Sprint(process.relay.local[scheduleRoom])
			process.relay.mu.Unlock()
			fmt.Fprintf(&out, "  %s's room holds [%s]; its relay lists %s; the browser connected to it holds [%s]\n",
				process.name, relayHeld(process.aw), listed, relayHeld(process.browser))
		}
	}
	for i, step := range s.steps {
		action := s.actions[step.action]
		if step.where == "" {
			fmt.Fprintf(&out, "  %3d. %s\n", i+1, action)
			continue
		}
		prefix := ""
		if step.drain {
			prefix = "drain: "
		}
		fmt.Fprintf(&out, "  %3d. %sresume %s, parked %s\n", i+1, prefix, action, step.where)
	}
	return out.String()
}

// relayHeld is what one awareness holds now, in client order, as a report reads.
func relayHeld(aw *awareness.Awareness) string {
	states := aw.GetStates()
	held := make([]string, 0, len(states))
	for _, client := range slices.Sorted(maps.Keys(states)) {
		held = append(held, fmt.Sprintf("%d at clock %d, %v", client, states[client].Clock, states[client].State))
	}
	return strings.Join(held, "; ")
}

// describeNotification is what one awareness notification carries, as a schedule's steps name it.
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

// relayNotificationUpdate is the client entries one state notification carries.
func relayNotificationUpdate(message awarenessMessage) ([]awarenessEntry, error) {
	update, err := base64.StdEncoding.DecodeString(message.Data)
	if err != nil {
		return nil, err
	}
	return decodeAwarenessEntries(update)
}

// playRelaySchedule runs the schedule seed builds and returns what it broke, or the empty string
// when every invariant held.
func playRelaySchedule(deadline <-chan struct{}, seed uint64) string {
	schedule := newRelaySchedule(deadline, seed)
	schedule.play()
	if schedule.stuckFailures == nil && len(schedule.failures) == 0 {
		return ""
	}
	return schedule.report()
}

// Every interleaving of a room's comings and goings leaves the two processes holding the same
// readers: what a reader's own process's room holds of it, the other process's room holds too,
// and what it no longer holds is gone from both (check). The seeds that once broke that run
// first, then as many randomized ones as scheduleCountEnv asks for.
func TestEveryInterleavingOfARoomsAwarenessSettlesOnBothProcesses(t *testing.T) {
	t.Parallel()
	deadline := testwait.Context(t).Done()
	for _, seed := range relayScheduleRegressions {
		if report := playRelaySchedule(deadline, seed); report != "" {
			t.Fatalf("a schedule that once broke an invariant breaks it again:\n%s", report)
		}
	}
	count := relaySchedules(t)
	// The seeds are shared out among as many workers as the machine has processors, each
	// schedule being its own two processes; the test reports the lowest seed any of them broke,
	// which is the one a run of this test names whatever the machine is.
	workers := min(runtime.GOMAXPROCS(0), count)
	var (
		group   sync.WaitGroup
		broke   = make([]uint64, workers)
		reports = make([]string, workers)
	)
	for worker := range workers {
		group.Go(func() {
			for seed := uint64(worker) + 1; seed <= uint64(count); seed += uint64(workers) {
				report := playRelaySchedule(deadline, seed)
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
		t.Fatalf("a schedule breaks an invariant; add %d to relayScheduleRegressions once it is fixed:\n%s", lowest, report)
	}
	t.Logf("%d schedules on %d workers, and the %d seeds that once failed", count, workers, len(relayScheduleRegressions))
}

// relaySchedules is how many randomized schedules to run: scheduleCount, or what scheduleCountEnv
// names.
func relaySchedules(t *testing.T) int {
	t.Helper()
	raw := os.Getenv(scheduleCountEnv)
	if raw == "" {
		return scheduleCount
	}
	count, err := strconv.Atoi(raw)
	if err != nil || count < 1 {
		t.Fatalf("%s is %q, want a count of one or more", scheduleCountEnv, raw)
	}
	return count
}
