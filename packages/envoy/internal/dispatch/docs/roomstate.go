package docs

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type roomState struct {
	mu                sync.Mutex
	connected         map[uint64]model.Actor
	writers           map[uint64]struct{}
	inflight          map[uint64]*inflightCredit
	creditSeq         atomic.Uint64
	askBlocks         map[string]struct{}
	askAuthors        map[string]model.Actor
	pendingAskAuthors map[string]model.Actor
	// lastActor is the most recent edit's source this process saw: the actor of a service
	// mutation, or the sole connected peer of a browser edit. A settlement names the source the
	// document's pending-settlement row holds, which every process's appends and commits write
	// (settlementAuthors), not this one; the record keeps its own for what has not reached that row
	// - closing an issue writes it there (setRoomIssueOpen) - and takes the row's when a room loads.
	lastActor *model.Actor
	// unsettled marks a lastActor no settlement has read since: the settlement it was recorded
	// for names it, so the state holds it until one commits (settleRoomWithin). Closing persists
	// it on the pending-settlement row before clearing it (setRoomIssueOpen), so that row carries it
	// through a room release or restart. The authors themselves are in F and R, never only here.
	unsettled bool
	// updateClasses is the queue of classes the room's update observer recorded, in the order it
	// recorded them, which is seq order for each room instance (queuedClass). pendingUpdates
	// counts the durable classes whose update no call of the room's persistence has taken yet,
	// and queuedBytes is the bytes of the queue's updates, which a batch of the room's browser
	// appends is bounded by (roomAppendBatchBytes).
	updateClasses  []*queuedClass
	pendingUpdates int
	queuedBytes    int
	// appendLinger is what a lingering browser append of the room waits on, woken to end every
	// linger at once: when a wait for the room's appends begins (waitForRoomIdle) or another
	// process's room query asks for them (askRoomAppends) - each records appendsFlushed, so an
	// update recorded before the ask no longer lingers, and counts itself in appendWaiters, so
	// no append lingers while it waits - when the queue reaches a batch's cap
	// (queueUpdateClass), and when the record is handed over (handOverFailedRoomLocked).
	appendLinger   wakeSignal
	appendsFlushed time.Time
	appendWaiters  int
	// idle is the room's idle signal: what a wait for the room's appends waits on
	// (waitForRoomIdle) once it finds pendingUpdates or durableAppends above zero, woken once both
	// are zero again (countsFellLocked), or when the record is handed over with its counts
	// (handOverFailedRoomLocked). Every place either count falls tells countsFellLocked.
	idle wakeSignal
	// parked are the parked bytes of commits that parked something and changed nothing, which no
	// OnUpdate hands to the room's persistence (classifyDrained). They wait here, with the room
	// instance that parked them, until the room's appender, which holds no room's deliver and no
	// document lock, takes them (appendParked): a drain can run under a settlement's document lock,
	// and the store takes that lock. appendingParked is whether an appender runs for the room
	// (handOffParked), which holds the record until it ends.
	parked          []parkedBytes
	appendingParked bool
	// shadow is what the latest committed live write left the room to measure again the classes
	// of the browser updates stored after its own (roomShadow), nil while none is left.
	shadow *roomShadow
	settle clock.Timer
	// settleDue is when settle was armed to fire, on the service's clock (Deps.Clock): the moment
	// scheduleSettleAfterLocked armed it plus its delay. Only IdleForTest reads it
	// (settlesBeforeForTest).
	settleDue  time.Time
	unrecorded map[pmdoc.MarkRef]time.Time
	// departed is when each user whose browsers have all left this room lost the last of them,
	// under both spellings a mark's `by` can carry (recordMarkAuthorDeparture). An unrecorded
	// mark ages from its author's entry rather than from the sweep that last saw that author, so
	// a browser that drops between two sweeps keeps its mark for the whole TTL after the drop.
	// Coming back clears the entry, and the sweep drops one older than the TTL, which can no
	// longer change what it decides (sweepUnrecordedMarks).
	departed       map[string]time.Time
	durableAppends atomic.Int64
	// roomGeneration moves at each of this room's own in-process invalidations (a reload, a
	// failure, a settlement's own commit): a settlement compares the value it started at against
	// the room's current one to tell a read still good from one a change since has invalidated.
	// Every value is drawn from the service's one counter (nextRoomGeneration), so it also tells
	// this state from any state that replaced it.
	roomGeneration uint64
	// liveWriter is the open transaction writing this document (see liveWrite), or nil. While
	// it is set no settlement is armed; settleDeferred records one that opening the write took
	// over (armed, fired or running) or that was asked for meanwhile, which finishing the write
	// arms.
	liveWriter     *liveWrite
	settleDeferred bool
	// settleWarming is set while a settlement loads the room it is about to settle, so that load
	// arms no second settlement for the document's pending-settlement row (onLoadDocument).
	settleWarming bool
	// warmed is the room instance a late departure's settlement loaded (withSettlementLoad): its
	// warm-up's load, or the load the retire of that room made, unless a writer held the record's
	// writer slot as that load took the record (onLoadDocument). It is retired once nothing holds
	// the record (retireSettlementRoom). It is forgotten when a browser joins the room or a writer
	// takes the record's writer slot, which take the room up (takeUpSettlementRoom, openLiveWrite),
	// and once its load's count has ended, which only that room's leaving ygo's map allows
	// (warmedRoom): a retirement's close ends it by the room's unload, and a close ygo refused
	// leaves it for the next retirement. So it keeps no retired room alive and is kept for a room
	// still loading.
	warmed *warmedRoom
	// retiring is the reservation a retirement of that room holds on the record from its last look
	// at the record until ygo's close of the room has returned (reserveRetirement, endRetirement),
	// closed as it ends. A writer taking the writer slot, a settlement taking the room and another
	// retirement wait for it (awaitRetirement). So no writer or settlement takes up a room the close
	// then takes away, and a retirement whose close the other's presence in the room refused is
	// followed by one that closes the room once the other has left it. Each goes on with the room
	// once the close was refused, or with no room once it closed. It holds the record
	// (unusedLocked), so it is ended on the record it was taken on.
	retiring       chan struct{}
	settleFailures int
	// settling counts the settlements running on this state (settleRoomWithin), which hold it
	// across their database work.
	settling int
	// closed is whether the document's issue is closed as of closedRead: when the newest read of
	// the issue recorded here began, or when a close or reopen of the issue was recorded
	// (setRoomIssueOpen). A read that began earlier than the one recorded never replaces it
	// (recordIssueLocked), so the record is at least as fresh as any read a holder made before it.
	// A zero closedRead is no record, and closed then says nothing.
	closed     bool
	closedRead time.Time
	// admitting counts the document sockets whose admission holds this record (holdForAdmission):
	// from the moment it records its read of the issue here until the socket ends. A cold room's
	// load takes that read instead of reading the issue again (admittedIssueRead), and a close of
	// the issue while the socket loads its document reaches the socket through it.
	admitting  int
	failed     error
	failedDone chan struct{}
	// reloading marks a state whose room a close is about to retire because the room stands behind
	// the durable head (reserveRoomCloseLocked): no transaction takes its writer slot from then on
	// (openLiveWrite), until the close has returned, whether or not it closed the room it checked
	// (closeReservedRoom). reservedFor is the instance that close checked: a reservation outlasts
	// that instance when it is retired and a load replaces it on this state before the close
	// returns, and the replacement is not the reserving close's to answer for (closeRoomBehindHead).
	reloading   bool
	reservedFor *crdt.Doc
	// released marks a state the service has forgotten (forgetLocked), so a lookup that found it
	// before it went takes the document's current state instead.
	released bool
}

type documentUpdateClass struct {
	update         []byte
	seq            uint64
	contentChanged bool
	durable        bool
	credit         *UpdateCredit
	roomCredit     *UpdateCredit
	cursor         *roomCursor
	resident       *residentLoad
	observed       time.Time
	instance       *roomInstance
	admission      *schemaAdmission
	landed         []guardedRange
}

type queuedClass struct {
	documentUpdateClass
	handed        bool
	stored        atomic.Bool
	shadowed      bool
	shadowChanged bool
	// queuedAt is when the class was classified (queueUpdateClass), and committedAt when the
	// room append that stored it committed, in Unix nanoseconds, 0 until then: the store wait's
	// parts (holdTimings).
	queuedAt    time.Time
	committedAt atomic.Int64
}

func (s *Service) lockState(room string) *roomState {
	return s.lookUpState(room, true)
}

func (s *Service) lockExistingState(room string) *roomState {
	return s.lookUpState(room, false)
}

func newRoomState() *roomState {
	return &roomState{
		connected:         make(map[uint64]model.Actor),
		writers:           make(map[uint64]struct{}),
		inflight:          make(map[uint64]*inflightCredit),
		askBlocks:         make(map[string]struct{}),
		askAuthors:        make(map[string]model.Actor),
		pendingAskAuthors: make(map[string]model.Actor),
		unrecorded:        make(map[pmdoc.MarkRef]time.Time),
		departed:          make(map[string]time.Time),
	}
}

func (s *Service) lookUpState(room string, create bool) *roomState {
	for {
		value, ok := s.rooms.Load(room)
		if !ok {
			if !create {
				return nil
			}
			value, _ = s.rooms.LoadOrStore(room, newRoomState())
		}
		state := value.(*roomState)
		if s.afterStateLookup != nil {
			s.afterStateLookup(room)
		}
		state.mu.Lock()
		if !state.released {
			return state
		}
		state.mu.Unlock()
	}
}

func (s *Service) unlockState(room string, state *roomState) {
	s.releaseIfUnusedLocked(room, state)
	state.mu.Unlock()
}

func (s *Service) releaseIfUnused(room string) {
	if state := s.lockExistingState(room); state != nil {
		s.unlockState(room, state)
	}
}

func (s *Service) releaseUnloadedRoom(_ context.Context, room string) {
	if s.beforeUnloadEndsLoad != nil {
		s.beforeUnloadEndsLoad(room)
	}
	s.roomUnloaded(room, nil)
	if state := s.lockExistingState(room); state != nil {
		if state.warmed != nil && s.loadEnded(state.warmed.load) {
			state.warmed = nil
		}
		s.unlockState(room, state)
	}
}

func (s *Service) releaseIfUnusedLocked(room string, state *roomState) {
	if state.released || s.srv.GetDoc(room) != nil || !s.unusedLocked(state) || slices.Contains(s.srv.Rooms(), room) {
		return
	}
	s.forgetLocked(room, state)
}

func (s *Service) forgetLocked(room string, state *roomState) {
	state.released = true
	s.rooms.CompareAndDelete(room, state)
}

func (s *Service) handOverFailedRoomLocked(room string, state *roomState) {
	state.released = true
	state.idle.wake()
	state.shadow = nil
	var carried []*queuedClass
	var durable int64
	var carriedBytes int
	kept := state.updateClasses[:0]
	for _, class := range state.updateClasses {
		if class.handed {
			kept = append(kept, class)
			continue
		}
		carried = append(carried, class)
		carriedBytes += len(class.update)
		if class.durable {
			durable++
		}
	}
	clear(state.updateClasses[len(kept):])
	state.updateClasses = kept
	if len(state.connected) == 0 && len(carried) == 0 {
		s.rooms.CompareAndDelete(room, state)
		return
	}
	successor := newRoomState()
	maps.Copy(successor.connected, state.connected)
	maps.Copy(successor.writers, state.writers)
	successor.updateClasses = carried
	successor.pendingUpdates = state.pendingUpdates
	successor.queuedBytes = carriedBytes
	successor.durableAppends.Store(durable)
	state.pendingUpdates = 0
	state.queuedBytes -= carriedBytes
	state.durableAppends.Add(-durable)
	state.appendLinger.wake()
	s.rooms.CompareAndSwap(room, state, successor)
}

func (s *Service) unusedLocked(state *roomState) bool {
	return state.liveWriter == nil && state.settling == 0 && !s.isSettleTimerArmed(state.settle) &&
		!state.unsettled && state.failed == nil && len(state.connected) == 0 && state.admitting == 0 &&
		state.pendingUpdates == 0 && state.durableAppends.Load() == 0 && len(state.inflight) == 0 &&
		len(state.parked) == 0 && !state.appendingParked && state.retiring == nil
}

type parkedBytes struct {
	update    []byte
	instance  *roomInstance
	seq       uint64
	guarded   bool
	origin    any
	admission *schemaAdmission
}

func (s *Service) queueUpdateClass(room string, update []byte, class documentUpdateClass, stored bool) *queuedClass {
	state := s.lockState(room)
	defer s.unlockState(room, state)
	class.update = update
	queued := &queuedClass{documentUpdateClass: class, queuedAt: time.Now()}
	queued.stored.Store(stored)
	state.updateClasses = append(state.updateClasses, queued)
	if hook := s.commitHooks.afterClassQueued.Load(); hook != nil {
		(*hook)(room, class.cursor, class.seq, class.contentChanged, stored)
	}
	if class.durable {
		state.pendingUpdates++
		state.durableAppends.Add(1)
	} else {
		state.recordRepairLocked(class)
	}
	state.queuedBytes += len(class.update)
	s.countResidentBytes(class.resident, int64(len(class.update)))
	if len(state.updateClasses) >= roomAppendBatchUpdates || state.queuedBytes >= roomAppendBatchBytes {
		state.appendLinger.wake()
	}
	return queued
}

func (s *Service) consumeUpdateClass(room string, update []byte) (*queuedClass, *roomState, bool) {
	state := s.lockExistingState(room)
	if state == nil {
		return unrecordedClass(), nil, false
	}
	defer s.unlockState(room, state)
	class := findUpdateClassLocked(state.updateClasses, update)
	if class == nil {
		return unrecordedClass(), nil, false
	}
	class.handed = true
	if class.durable {
		state.pendingUpdates--
		s.countsFellLocked(room, state)
	}
	return class, state, true
}

func findUpdateClassLocked(queue []*queuedClass, update []byte) *queuedClass {
	for _, class := range queue {
		if !class.handed && sameUpdate(class.update, update) {
			return class
		}
	}
	for _, class := range queue {
		if !class.handed && bytes.Equal(class.update, update) {
			return class
		}
	}
	return nil
}

func sameUpdate(queued, update []byte) bool {
	return len(queued) == len(update) && len(queued) > 0 && &queued[0] == &update[0]
}

func unrecordedClass() *queuedClass {
	return &queuedClass{documentUpdateClass: documentUpdateClass{contentChanged: true}}
}

func (s *Service) finishUpdateClass(room string, state *roomState, class *queuedClass) {
	state.mu.Lock()
	state.updateClasses = slices.DeleteFunc(state.updateClasses, func(queued *queuedClass) bool { return queued == class })
	state.queuedBytes -= len(class.update)
	if class.durable {
		state.durableAppends.Add(-1)
	}
	s.countsFellLocked(room, state)
	s.unlockState(room, state)
}

func (s *Service) hasPendingUpdates(room string) bool {
	state := s.lockExistingState(room)
	if state == nil {
		return false
	}
	defer s.unlockState(room, state)
	return state.pendingLocked()
}

func (state *roomState) pendingLocked() bool {
	return state.pendingUpdates > 0
}

func (s *Service) hasDurableAppend(room string) bool {
	state := s.lockExistingState(room)
	if state == nil {
		return false
	}
	defer s.unlockState(room, state)
	return state.appendingLocked()
}

func (state *roomState) appendingLocked() bool {
	return state.durableAppends.Load() > 0
}

func (s *Service) countsFellLocked(room string, state *roomState) {
	if state.pendingLocked() || state.appendingLocked() {
		return
	}
	state.idle.wake()
}

type wakeSignal struct{ ch chan struct{} }

func (w *wakeSignal) wait() <-chan struct{} {
	if w.ch == nil {
		w.ch = make(chan struct{})
	}
	return w.ch
}

func (w *wakeSignal) wake() {
	if w.ch != nil {
		close(w.ch)
		w.ch = nil
	}
}

func (state *roomState) openLiveWriteLocked() bool {
	return state.liveWriter != nil
}

type editSourceMark struct {
	state *roomState
	seq   uint64
	quiet bool
}

func (s *Service) markEditSource(room string) editSourceMark {
	state := s.lockExistingState(room)
	if state == nil {
		return editSourceMark{quiet: true}
	}
	defer s.unlockState(room, state)
	quiet := len(state.inflight) == 0 && state.pendingUpdates == 0 && state.durableAppends.Load() == 0
	return editSourceMark{state: state, seq: state.creditSeq.Load(), quiet: quiet}
}

func (mark editSourceMark) rowIsCurrent(state *roomState) bool {
	if mark.state != state {
		mark = editSourceMark{quiet: true}
	}
	return mark.quiet && state.creditSeq.Load() == mark.seq
}

func (s *Service) roomFailure(room string) error {
	state := s.lockExistingState(room)
	if state == nil {
		return nil
	}
	defer s.unlockState(room, state)
	return state.failureLocked()
}

var errRoomFailed = fmt.Errorf("%w", ErrServiceUnavailable)

func (state *roomState) failureLocked() error {
	if state.failed == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", errRoomFailed, state.failed)
}

func (state *roomState) failure() error {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.failureLocked()
}

func (s *Service) roomFailed(room string) bool {
	state := s.lockExistingState(room)
	if state == nil {
		return false
	}
	defer s.unlockState(room, state)
	return state.failed != nil
}

func (s *Service) roomClosed(room string) bool {
	state := s.lockExistingState(room)
	if state == nil {
		return false
	}
	defer s.unlockState(room, state)
	return state.closed
}

type issueRead struct {
	open bool
	at   time.Time
}

func (s *Service) readIssue(ctx context.Context, q store.Queryer, room string) (issueRead, error) {
	read := issueRead{at: time.Now()}
	var err error
	read.open, err = s.issueOpen(ctx, q, room)
	return read, err
}

func (state *roomState) recordIssueLocked(read issueRead) {
	if read.at.IsZero() || read.at.Before(state.closedRead) {
		return
	}
	state.closed, state.closedRead = !read.open, read.at
}

func (s *Service) admittedIssueRead(room string) (issueRead, bool) {
	state := s.lockExistingState(room)
	if state == nil {
		return issueRead{}, false
	}
	defer s.unlockState(room, state)
	if state.admitting == 0 || state.closedRead.IsZero() {
		return issueRead{}, false
	}
	return issueRead{open: !state.closed, at: state.closedRead}, true
}

func (s *Service) holdForAdmission(room string, read issueRead) *roomState {
	state := s.lockState(room)
	state.admitting++
	state.recordIssueLocked(read)
	s.unlockState(room, state)
	return state
}

func (s *Service) releaseAdmission(room string, state *roomState) {
	state.mu.Lock()
	state.admitting--
	s.unlockState(room, state)
}

type roomSlots struct {
	mu    sync.Mutex
	rooms map[string]roomSlot
}

type roomSlot struct {
	sockets int
	loads   []*residentLoad
}

type residentLoad struct {
	bytes int64
	ended bool
}

func (s *Service) countResidentBytes(load *residentLoad, n int64) {
	if load == nil {
		return
	}
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	if load.ended {
		return
	}
	load.bytes += n
	s.residentBytes.Add(n)
}

func (slots *roomSlots) setLocked(room string, slot roomSlot) {
	if len(slot.loads) == 0 && slot.sockets <= 0 {
		delete(slots.rooms, room)
		return
	}
	if slots.rooms == nil {
		slots.rooms = make(map[string]roomSlot)
	}
	slots.rooms[room] = slot
}

func (s *Service) reserveRoom(room string) bool {
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	slot, held := s.roomSlots.rooms[room]
	if !held && len(s.roomSlots.rooms) >= s.roomCap {
		return false
	}
	slot.sockets++
	s.roomSlots.setLocked(room, slot)
	return true
}

func (s *Service) releaseRoom(room string) {
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	slot := s.roomSlots.rooms[room]
	slot.sockets--
	s.roomSlots.setLocked(room, slot)
}

func (s *Service) roomLoaded(room string) *residentLoad {
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	load := &residentLoad{}
	slot := s.roomSlots.rooms[room]
	slot.loads = append(slot.loads, load)
	s.roomSlots.setLocked(room, slot)
	s.residentRooms.Add(1)
	return load
}

func (s *Service) roomLoadedHere(room string) bool {
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	return len(s.roomSlots.rooms[room].loads) > 0
}

func (s *Service) roomUnloaded(room string, load *residentLoad) {
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	slot := s.roomSlots.rooms[room]
	at := -1
	if load != nil {
		at = slices.Index(slot.loads, load)
	} else if len(slot.loads) > 0 {
		at = 0
	}
	if at >= 0 {
		load = slot.loads[at]
		slot.loads = slices.Delete(slot.loads, at, at+1)
		load.ended = true
		s.residentBytes.Add(-load.bytes)
	}
	s.roomSlots.setLocked(room, slot)
	s.residentRooms.Add(-1)
}

func (s *Service) loadEnded(load *residentLoad) bool {
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	return load.ended
}

func (s *Service) reserveConnection() bool {
	for {
		held := s.connections.Load()
		if held >= int64(s.connectionCap) {
			return false
		}
		if s.connections.CompareAndSwap(held, held+1) {
			return true
		}
	}
}

func (s *Service) releaseConnection() {
	s.connections.Add(-1)
}
