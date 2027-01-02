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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type roomState struct {
	mu                sync.Mutex
	connected         map[uint64]model.Actor
	writers           map[uint64]struct{}
	issueAdmissions   map[uint64]connectionIssueAdmission
	inflight          map[uint64]*inflightCredit
	creditSeq         atomic.Uint64
	askBlocks         map[string]struct{}
	askAuthors        map[string]model.Actor
	pendingAskAuthors map[string]model.Actor
	updateClasses     []*queuedClass
	pendingUpdates    int
	queuedBytes       int
	appendLinger      wakeSignal
	appendsFlushed    time.Time
	appendWaiters     int
	idle              wakeSignal
	parked            []parkedBytes
	appendingParked   bool
	parkedUnstored    int
	shadow            *roomShadow
	settle            clock.Timer
	settleDue         roomSettleDue
	unrecorded        map[pmdoc.MarkRef]time.Time
	departed          map[string]time.Time
	wordingSearched   sync.Map
	durableAppends    atomic.Int64
	settleNext        time.Time
	roomGeneration    uint64
	editsFrom         uint64
	editsThrough      uint64
	liveWriter        *liveWrite
	settleDeferred    bool
	settleWarming     int
	opened            bool
	warmed            *warmedRoom
	retiring          *retirement
	settleFailures    int
	settling          int
	saving            int
	retained          int
	closed            bool
	closedRead        time.Time
	admitting         int
	keptUntil         time.Time
	failed            error
	failedAt          time.Time
	failedDone        chan struct{}
	reloading         bool
	reservedFor       *crdt.Doc
	released          bool
}

type connectionIssueAdmission struct {
	open   bool
	cancel context.CancelCauseFunc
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
	partial        []waitingMessage
	row            []byte
	guarded        []guardedRange
	message        *messageRecord
	origin         any
	continues      bool
	owed           int64
	othersMeasured int64
}

func (c *documentUpdateClass) charged() int { return len(c.content()) + int(c.owed) }

func (c *documentUpdateClass) content() []byte {
	if c.row != nil {
		return c.row
	}
	return c.update
}

type queuedClass struct {
	documentUpdateClass
	refusedCut    [][2]uint64
	handed        bool
	stored        atomic.Bool
	shadowed      bool
	shadowChanged bool
	queuedAt      time.Time
	committedAt   atomic.Int64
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
		issueAdmissions:   make(map[uint64]connectionIssueAdmission),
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
		s.serviceSeams.runAfterStateLookup(room)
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
	s.serviceSeams.runBeforeUnloadEndsLoad(room)
	s.roomUnloaded(room)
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
	state.release()
	s.rooms.CompareAndDelete(room, state)
}

// The context of a page outlives its room on an idle database connection, and it holds this record.
func (state *roomState) release() {
	state.released = true
	state.parked, state.shadow, state.warmed = nil, nil, nil
}

func (s *Service) handOverFailedRoomLocked(room string, state *roomState) {
	state.release()
	state.idle.wake()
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
		carriedBytes += class.charged()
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
	maps.Copy(successor.issueAdmissions, state.issueAdmissions)
	successor.closed, successor.closedRead, successor.opened = state.closed, state.closedRead, state.opened
	successor.keptUntil = state.keptUntil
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
	return state.idleLocked() && !s.isSettleTimerArmed(state.settle)
}

type parkedBytes struct {
	update    []byte
	instance  *roomInstance
	seq       uint64
	guarded   bool
	origin    any
	admission *schemaAdmission
	message   *messageRecord
	class     *queuedClass

	othersMeasured int64
	credit         *UpdateCredit
}

func (s *Service) queueUpdateClass(room string, update []byte, class documentUpdateClass, stored bool) *queuedClass {
	state := s.lockState(room)
	defer s.unlockState(room, state)
	class.update = update
	queued := &queuedClass{documentUpdateClass: class, queuedAt: time.Now()}
	queued.stored.Store(stored)
	state.updateClasses = append(state.updateClasses, queued)
	s.commitHooks.classQueued(room, class.cursor, class.seq, class.contentChanged, stored)
	if class.durable {
		state.pendingUpdates++
		state.durableAppends.Add(1)
	} else {
		state.recordRepairLocked(class)
	}
	state.queuedBytes += class.charged()
	s.countTakenUpdates(class.resident, class.content())
	s.countWaiting(class.resident, class.owed)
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
	state.queuedBytes -= class.charged()
	if class.durable {
		state.durableAppends.Add(-1)
	}
	s.countsFellLocked(room, state)
	s.unlockState(room, state)
	s.closeOverLimit()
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

func (s *Service) admittedIssueRead(ctx context.Context, room string) (issueRead, bool) {
	connection, _ := ctx.Value(connectionContextKey{}).(*connectionState)
	if connection == nil {
		return issueRead{}, false
	}
	state := s.lockExistingState(room)
	if state == nil {
		return issueRead{}, false
	}
	defer s.unlockState(room, state)
	if state != connection.held {
		return issueRead{}, false
	}
	return issueRead{open: !state.closed, at: state.closedRead}, true
}

func (s *Service) holdForAdmission(room string) *roomState {
	state := s.lockState(room)
	state.admitting++
	s.unlockState(room, state)
	return state
}

func (s *Service) releaseAdmission(room string, state *roomState) {
	state.mu.Lock()
	state.admitting--
	s.unlockState(room, state)
}

type roomSlots struct {
	mu         sync.Mutex
	rooms      map[string]roomSlot
	limit      int64
	charged    int64
	closing    bool
	idlePass   clock.Timer
	chargeFell chan struct{}
}

type roomSlot struct {
	sockets  int
	reserved int64
	loads    []*residentLoad
}

type residentLoad struct {
	oldest   int64
	bytes    int64
	taken    int64
	kept     int64
	reload   int64
	charge   int64
	uncapped int64
	used     time.Time
	loaded   bool
	ended    bool
}

func (slots *roomSlots) chargeLocked(held *int64, charge int64) {
	charge = min(charge, slots.limit)
	if charge < *held {
		slots.wakeWaitingLocked()
	}
	slots.charged += charge - *held
	*held = charge
}

func (slots *roomSlots) chargeLoadLocked(load *residentLoad, charge int64) {
	load.uncapped = charge
	slots.chargeLocked(&load.charge, charge)
}

func (slots *roomSlots) overLocked() bool {
	if slots.charged != slots.limit {
		return slots.charged > slots.limit
	}
	for _, slot := range slots.rooms {
		for _, load := range slot.loads {
			if load.uncapped > slots.limit {
				return true
			}
		}
	}
	return false
}

func (slots *roomSlots) wakeWaitingLocked() {
	if slots.chargeFell != nil {
		close(slots.chargeFell)
		slots.chargeFell = nil
	}
}

func (slot roomSlot) loading() bool {
	return slot.reserved > 0 || slices.ContainsFunc(slot.loads, func(load *residentLoad) bool { return !load.loaded })
}

func (slots *roomSlots) loadingLocked() <-chan struct{} {
	for _, slot := range slots.rooms {
		if !slot.loading() {
			continue
		}
		if slots.chargeFell == nil {
			slots.chargeFell = make(chan struct{})
		}
		return slots.chargeFell
	}
	return nil
}

func (s *Service) chargeLoaded(load *residentLoad, doc *crdt.Doc, held int64, stored storedLog) {
	charge := openCharge(doc, held, stored)
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	if load.ended {
		return
	}
	load.bytes += held
	s.residentBytes.Add(held)
	s.roomSlots.chargeLoadLocked(load, charge)
	s.closeOverLimitLocked()
}

func (s *Service) roomLoadSucceeded(load *residentLoad) {
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	load.loaded = true
	s.roomSlots.wakeWaitingLocked()
}

func (s *Service) countTakenUpdates(load *residentLoad, updates ...[]byte) {
	if load == nil {
		return
	}
	var n, charge int64
	for _, update := range updates {
		n += int64(len(update))
		charge += takenCharge(update)
	}
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	if load.ended {
		return
	}
	load.bytes += n
	load.taken += charge
	load.reload += n * roomHeapPerStoredByte
	s.residentBytes.Add(n)
	s.roomSlots.chargeLoadLocked(load, load.uncapped+charge)
	s.closeOverLimitLocked()
}

func (s *Service) countWaiting(load *residentLoad, n int64) {
	if load == nil || n == 0 {
		return
	}
	charge := n * roomHeapPerStoredByte
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	if load.ended {
		return
	}
	load.bytes += n
	load.taken += charge
	load.reload += charge
	s.residentBytes.Add(n)
	s.roomSlots.chargeLoadLocked(load, load.uncapped+charge)
	s.closeOverLimitLocked()
}

func (s *Service) raiseCharge(load *residentLoad, by int64) {
	if load == nil {
		return
	}
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	if load.ended {
		return
	}
	load.taken += by
	load.reload += by
	s.roomSlots.chargeLoadLocked(load, load.uncapped+by)
	s.closeOverLimitLocked()
}

func (s *Service) chargeKept(load *residentLoad, kept int64) {
	if load == nil {
		return
	}
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	if load.ended {
		return
	}
	charge := load.uncapped + kept - load.kept
	load.kept = kept
	s.roomSlots.chargeLoadLocked(load, charge)
	s.closeOverLimitLocked()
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

func (s *Service) takeSocket(room string, charge int64) (taken bool, loads <-chan struct{}) {
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	slot := s.roomSlots.rooms[room]
	if slot.reserved == 0 && len(slot.loads) == 0 {
		if s.roomSlots.charged+min(charge, s.roomSlots.limit) > s.roomSlots.limit {
			return false, s.roomSlots.loadingLocked()
		}
		s.roomSlots.chargeLocked(&slot.reserved, charge)
	}
	slot.sockets++
	s.roomSlots.setLocked(room, slot)
	return true, nil
}

func (s *Service) releaseRoom(room string) {
	left := s.roomIdleClock.Now()
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	s.roomSlots.noteUseLocked(room, left)
	slot := s.roomSlots.rooms[room]
	slot.sockets--
	if slot.sockets <= 0 {
		s.roomSlots.chargeLocked(&slot.reserved, 0)
	}
	s.roomSlots.setLocked(room, slot)
}

func (s *Service) roomLoaded(room string, stored storedLog) *residentLoad {
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	load := &residentLoad{oldest: stored.oldest, used: s.roomIdleClock.Now(), reload: stored.charge()}
	slot := s.roomSlots.rooms[room]
	s.roomSlots.chargeLocked(&slot.reserved, 0)
	s.roomSlots.chargeLoadLocked(load, stored.charge())
	slot.loads = append(slot.loads, load)
	s.roomSlots.setLocked(room, slot)
	s.residentRooms.Add(1)
	s.closeOverLimitLocked()
	s.armIdlePassLocked()
	return load
}

func (s *Service) roomLoadedHere(room string) bool {
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	return len(s.roomSlots.rooms[room].loads) > 0
}

func (s *Service) roomLoadFailed(room string, load *residentLoad) {
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	s.endLoadLocked(room, slices.Index(s.roomSlots.rooms[room].loads, load))
}

func (s *Service) roomUnloaded(room string) {
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	s.endLoadLocked(room, 0)
}

func (s *Service) endLoadLocked(room string, at int) {
	slot := s.roomSlots.rooms[room]
	if at >= 0 && at < len(slot.loads) {
		load := slot.loads[at]
		slot.loads = slices.Delete(slot.loads, at, at+1)
		load.ended = true
		s.residentBytes.Add(-load.bytes)
		charge := max(load.uncapped, load.reload)
		s.roomSlots.chargeLocked(&load.charge, 0)
		if slot.sockets > 0 && len(slot.loads) == 0 && slot.reserved == 0 {
			s.roomSlots.chargeLocked(&slot.reserved, charge)
		}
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
