package docs

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	roomHeapPerStoredByte = 96
	roomHeapFixed         = 512 << 10
	roomHeapPerClient     = 40
	roomHeapPerShownByte  = 2
	roomHeapPerBlock      = 192
)

const loadWait = 45 * time.Second

// OpenDocumentsShare is the part of the process's memory limit that open documents may take, as a
// divisor. The Go heap grows to as much as twice what is live before a collection, and the caches
// need room beside it. The runs that measured a third cover a process with 24 GiB that holds up to
// about 4 GiB beside its documents.
const OpenDocumentsShare = 3

// OpenDocumentsUnknownMemory is the limit on open documents where no memory limit is known.
const OpenDocumentsUnknownMemory = 1 << 30

func roomLimitFor(memory int64) int64 {
	if memory <= 0 {
		return OpenDocumentsUnknownMemory
	}
	return memory / OpenDocumentsShare
}

func roomCharge(stored int64) int64 {
	return roomHeapFixed + stored*roomHeapPerStoredByte
}

func (stored storedLog) charge() int64 {
	return roomCharge(stored.bytes+stored.owed.charge()) + stored.clients*roomHeapPerClient
}

func openCharge(doc *crdt.Doc, held int64, stored storedLog) int64 {
	return roomHeapFixed + doc.HeldBytes() + doc.CutBytes() + held*roomHeapPerShownByte +
		stored.clients*roomHeapPerClient + stored.owed.charge()*roomHeapPerStoredByte
}

func takenCharge(update []byte) int64 {
	size := int64(len(update))
	return crdt.UpdateHeldBytes(update) + size + size*roomHeapPerShownByte
}

func (s *Service) reserveRoom(ctx context.Context, room string) (charge int64, fits bool, err error) {
	stored, err := readStoredLog(ctx, s.queryFrom(ctx), room)
	if err != nil {
		return 0, false, err
	}
	charge = stored.charge()
	fits, err = s.takeSpace(ctx, room, charge)
	return charge, fits, err
}

func (s *Service) takeSpace(ctx context.Context, room string, charge int64) (fits bool, err error) {
	if fits, _, err := s.lookForSpace(ctx, room, charge); fits || err != nil {
		return fits, err
	}
	search, end := s.clock.WithTimeout(ctx, loadWait)
	defer end()
	defer context.AfterFunc(s.spaceWaits, end)()
	for {
		last := search.Err() != nil
		fits, loads, closes, err := s.makeSpace(ctx, search.Done(), room, charge)
		if fits || err != nil || last || loads == nil && closes == nil {
			return fits, err
		}
		if loads != nil {
			s.serviceSeams.runAwaitingLoads(room)
		}
		select {
		case <-loads:
		case <-closes:
		case <-search.Done():
		}
	}
}

func (s *Service) makeSpace(ctx context.Context, ended <-chan struct{}, room string, charge int64) (fits bool, loads, closes <-chan struct{}, err error) {
	select {
	case s.limitTurn <- struct{}{}:
	default:
		select {
		case s.limitTurn <- struct{}{}:
		case <-ended:
			fits, loads, err = s.lookForSpace(ctx, room, charge)
			return fits, loads, nil, err
		}
	}
	defer func() { <-s.limitTurn }()
	for {
		if fits, _, err := s.lookForSpace(ctx, room, charge); fits || err != nil {
			return fits, nil, nil, err
		}
		if !s.closeUnusedRoom() {
			break
		}
	}
	closing, retiring := s.closingRoom()
	fits, loads, err = s.lookForSpace(ctx, room, charge)
	if fits || err != nil || retiring == nil {
		return fits, loads, nil, err
	}
	s.serviceSeams.runAwaitingRetirement(closing)
	return false, loads, retiring.done, nil
}

func (s *Service) lookForSpace(ctx context.Context, room string, charge int64) (fits bool, loads <-chan struct{}, err error) {
	if ctx.Err() != nil {
		return false, nil, ctx.Err()
	}
	if s.spaceWaits.Err() != nil {
		return false, nil, ErrServiceUnavailable
	}
	fits, loads = s.takeSocket(room, charge)
	return fits, loads, nil
}

func (s *Service) closingRoom() (room string, retiring *retirement) {
	for _, room := range s.openRooms() {
		if retiring := s.retirementOf(room); retiring != nil {
			return room, retiring
		}
	}
	return "", nil
}

func (s *Service) retirementOf(room string) *retirement {
	state := s.lockExistingState(room)
	if state == nil {
		return nil
	}
	defer s.unlockState(room, state)
	return state.retiring
}

func (s *Service) awaitRoomRetirement(ctx context.Context, room string) error {
	retiring := s.retirementOf(room)
	if retiring == nil {
		return nil
	}
	return s.awaitRetirement(ctx, room, retiring)
}

func (s *Service) closeOverLimit() {
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	s.closeOverLimitLocked()
}

func (s *Service) closeOverLimitLocked() {
	slots := &s.roomSlots
	if !slots.overLocked() || slots.closing || !s.admit(&s.evictions) {
		return
	}
	slots.closing = true
	go func() {
		defer s.evictions.Done()
		s.limitTurn <- struct{}{}
		defer func() { <-s.limitTurn }()
		slots.mu.Lock()
		slots.closing = false
		slots.mu.Unlock()
		for s.overRoomLimit() && s.closeUnusedRoom() {
		}
	}()
}

func (s *Service) overRoomLimit() bool {
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	return s.roomSlots.overLocked()
}

func (s *Service) closeUnusedRoom() bool {
	ctx := withRoomClose(poolguard.WithTransactionTracking(context.Background()))
	for _, room := range s.openRooms() {
		state := s.lockExistingState(room)
		if state == nil {
			continue
		}
		unused, kept := s.unusedLocked(state), state.everKeptLocked()
		s.unlockState(room, state)
		if !unused {
			continue
		}
		closed, err := s.retireRoom(ctx, room, func(state *roomState, _ *crdt.Doc) bool { return !s.isSettleTimerArmed(state.settle) }, retireOptions{leaveRows: kept})
		if err != nil && !errors.Is(err, websocket.ErrRoomNotFound) {
			s.log().Warn("dispatch: close an unused document for the limit on open documents", "room", room, "error", err)
		}
		if closed {
			s.limitCloses.Add(1)
			return true
		}
	}
	return false
}

func (s *Service) openRooms() []string {
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	rooms := make([]string, 0, len(s.roomSlots.rooms))
	used := make(map[string]time.Time, len(s.roomSlots.rooms))
	for room, slot := range s.roomSlots.rooms {
		if len(slot.loads) > 0 {
			rooms = append(rooms, room)
			used[room] = slot.loads[len(slot.loads)-1].used
		}
	}
	slices.SortFunc(rooms, func(a, b string) int { return used[a].Compare(used[b]) })
	return rooms
}

func (s *Service) foldedSinceCharged(room string, oldest int64) bool {
	instance := s.liveInstance(room)
	if instance == nil || instance.resident == nil {
		return false
	}
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	return instance.resident.oldest != oldest
}

func (s *Service) reviseRoomCharge(ctx context.Context, room string) {
	live := s.srv.GetDoc(room)
	if live == nil {
		return
	}
	instance := s.instanceOf(live)
	if instance == nil || instance.resident == nil {
		return
	}
	load := instance.resident
	received, taken, unstored, owed := s.receivedByRoom(room, load)
	held := instance.cursor.heldThrough()
	stored, err := readStoredLog(ctx, s.store.Pool, room)
	if err != nil {
		if ctx.Err() == nil {
			s.log().Warn("dispatch: read what an open document's stored updates fold to; its charge stays as it is", "room", room, "error", err)
		}
		return
	}
	if stored.generation != instance.cursor.historyGeneration() || stored.stamp.Version < held || instance.cursor.heldInDocument() < stored.stamp.Version {
		return
	}
	open := stored
	open.clients = instance.clients.Value().count()
	charge := openCharge(live, stored.bytes+unstored, open)
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	if load.ended {
		return
	}
	load.oldest = stored.oldest
	load.reload = stored.charge() + (unstored+owed+load.bytes-received)*roomHeapPerStoredByte
	s.roomSlots.chargeLoadLocked(load, charge+owed*roomHeapPerStoredByte+load.kept+load.taken-taken)
	s.closeOverLimitLocked()
}

func (s *Service) EndWaitsForSpace() { s.endSpaceWaits() }

func (s *Service) receivedByRoom(room string, load *residentLoad) (received, taken, unstored, owed int64) {
	if state := s.lockExistingState(room); state != nil {
		defer s.unlockState(room, state)
		for _, class := range state.updateClasses {
			owed += class.owed
		}
		unstored = int64(state.queuedBytes+state.parkedUnstored) - owed
	}
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	return load.bytes, load.taken, unstored, owed
}

const (
	refusalsQuiet       = time.Minute
	unreadCharge  int64 = 0
)

type busyRefusals struct {
	mu        sync.Mutex
	total     int64
	since     time.Time
	streak    int
	oversized map[string]struct{}
	quiet     clock.Timer
}

func (s *Service) refuseBusy(w http.ResponseWriter, r *http.Request, room string, charge int64) {
	s.recordRefusal(room, charge)
	s.closeRefusedSocket(w, r, contracts.DocumentBusyCloseCode, contracts.DocumentBusyCloseReason)
}

func (s *Service) recordRefusal(room string, charge int64) {
	s.roomSlots.mu.Lock()
	charged, limit := s.roomSlots.charged, s.roomSlots.limit
	s.roomSlots.mu.Unlock()
	busy := &s.busy
	busy.mu.Lock()
	defer busy.mu.Unlock()
	busy.total++
	busy.streak++
	if busy.since.IsZero() {
		busy.since = s.clock.Now()
		busy.streak = 1
		busy.oversized = make(map[string]struct{})
		busy.quiet = s.clock.AfterFunc(refusalsQuiet, s.refusalsEnded)
		state := []any{"room", room, "charged_bytes", charged, "limit_bytes", limit,
			"connections", s.connections.Load(), "max_doc_connections", s.connectionCap}
		if charge != unreadCharge {
			state = append(state, "document_bytes", charge)
		}
		s.log().Warn("dispatch: pages are refused as busy; each connects by itself once there is space", state...)
	} else {
		busy.quiet.Reset(refusalsQuiet)
	}
	if _, named := busy.oversized[room]; charge > limit && !named {
		busy.oversized[room] = struct{}{}
		s.log().Warn("dispatch: a document larger than the whole limit on open documents waits until no other document is in use",
			"room", room, "document_bytes", charge, "limit_bytes", limit)
	}
}

func (s *Service) refusalsEnded() {
	busy := &s.busy
	busy.mu.Lock()
	defer busy.mu.Unlock()
	if busy.since.IsZero() {
		return
	}
	s.log().Info("dispatch: no page was refused as busy for a minute", "refused_pages", busy.streak, "since", busy.since)
	busy.since = time.Time{}
}

func (b *busyRefusals) stop() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.quiet != nil {
		b.quiet.Stop()
	}
}
