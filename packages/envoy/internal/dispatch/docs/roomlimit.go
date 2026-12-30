package docs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/poolguard"
)

// The prices of an open document, in bytes of heap. Before a document loads, only the bytes of its
// stored rows are known, so one price for each of those bytes has to cover the densest document
// that TestTheChargeOfAnOpenDocumentCoversItsHeap loads. That one, which many writers typed and
// half deleted, holds about 83 bytes of heap for each.
const (
	roomHeapPerStoredByte = 96
	roomHeapFixed         = 512 << 10
	// An open document keeps each item it took on its own. A fold joins the items of a run, so the
	// rows it leaves say too little, and the items are priced too.
	roomHeapPerStruct = 512
)

// OpenDocumentsShare is the part of the process's memory limit that open documents may take, as a
// divisor. The Go heap grows to about twice what is live before a collection, and the caches need
// room beside it.
const OpenDocumentsShare = 4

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

func foldedRoomCharge(stored int64, structs int) int64 {
	return max(roomCharge(stored), roomHeapFixed+int64(structs)*roomHeapPerStruct)
}

// reserveRoom counts a socket on room and answers what its document is charged. A document that is
// not open takes its charge here, before its load: pages that connect together after a restart
// would all pass a check made after it. It does not fit when those in use leave it no space. A page
// that left while it waited gets its context's error, so that it is not counted as refused.
func (s *Service) reserveRoom(ctx context.Context, room string) (charge int64, fits bool, err error) {
	stored, err := readStoredLog(ctx, s.queryFrom(ctx), room)
	if err != nil {
		return 0, false, err
	}
	charge = roomCharge(stored.bytes)
	fits, err = s.takeSpace(ctx, room, charge)
	return charge, fits, err
}

// takeSpace closes unused documents until charge fits, and gives up when none is left or ctx ends.
func (s *Service) takeSpace(ctx context.Context, room string, charge int64) (fits bool, err error) {
	if s.takeSocket(room, charge) {
		return true, nil
	}
	select {
	case s.limitTurn <- struct{}{}:
	case <-ctx.Done():
		return false, ctx.Err()
	}
	defer func() { <-s.limitTurn }()
	for !s.takeSocket(room, charge) {
		if !s.closeUnusedRoom() {
			return false, ctx.Err()
		}
	}
	return true, nil
}

// awaitRoomRetirement waits for a close of room that began before the caller held its record.
// Without the wait, the caller could join a document that is closing and load it again uncharged.
func (s *Service) awaitRoomRetirement(ctx context.Context, room string) error {
	state := s.lockExistingState(room)
	if state == nil {
		return nil
	}
	retiring := state.retiring
	s.unlockState(room, state)
	if retiring == nil {
		return nil
	}
	return s.awaitRetirement(ctx, room, retiring)
}

// closeOverLimit follows the end of a use of a document. The check made when the document passed
// the limit found it in use and left it open.
func (s *Service) closeOverLimit() {
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	s.closeOverLimitLocked()
}

// closeOverLimitLocked starts closing unused documents while the open ones are past the limit.
// Nothing refuses an edit, a write or a save that takes them there. The caller holds roomSlots.mu.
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

// closeUnusedRoom closes one open document that nothing uses, and answers whether it did. The
// caller holds limitTurn, so two pages that need space do not each close a document for it.
func (s *Service) closeUnusedRoom() bool {
	ctx := withRoomClose(poolguard.WithTransactionTracking(context.Background()))
	for _, room := range s.openRooms() {
		state := s.lockExistingState(room)
		if state == nil {
			continue
		}
		unused := s.unusedLocked(state)
		s.unlockState(room, state)
		if !unused {
			continue
		}
		closed, err := s.retireRoom(ctx, room, func(*roomState, *crdt.Doc) bool { return true })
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
	for room, slot := range s.roomSlots.rooms {
		if len(slot.loads) > 0 {
			rooms = append(rooms, room)
		}
	}
	return rooms
}

const documentFoldedChannel = "dispatch_doc_folded"

type documentFolded struct {
	Room    string `json:"r"`
	Process string `json:"p"`
}

// roomFolded lowers the charge of room after this process folded its stored rows, and tells the
// other processes that may have it open to do the same.
func (s *Service) roomFolded(ctx context.Context, room string) {
	s.reviseRoomCharge(ctx, room)
	payload, err := json.Marshal(documentFolded{Room: room, Process: s.processID})
	if err == nil {
		sending, cancel := s.clock.WithTimeout(ctx, roomSyncSendTimeout)
		defer cancel()
		err = s.roomSyncSender.Notify(sending, documentFoldedChannel, string(payload))
	}
	if err != nil && ctx.Err() == nil {
		s.log().Warn("dispatch: tell the other processes that a document's stored updates folded; one that has it open charges it as before until the next fold", "room", room, "error", err)
	}
}

func (s *Service) foldNotified(ctx context.Context, payload string) {
	var folded documentFolded
	if err := json.Unmarshal([]byte(payload), &folded); err != nil || folded.Room == "" {
		s.log().Warn("dispatch: drop a document fold notification that does not decode", "payload", payload, "error", err)
		return
	}
	if folded.Process != s.processID {
		s.reviseRoomCharge(ctx, folded.Room)
	}
}

// reviseRoomCharges reads every open document's charge anew, for the folds announced while this
// process was not listening.
func (s *Service) reviseRoomCharges(ctx context.Context) {
	for _, room := range s.openRooms() {
		s.reviseRoomCharge(ctx, room)
	}
}

// reviseRoomCharge lowers the charge of an open document to its stored rows, once they folded.
func (s *Service) reviseRoomCharge(ctx context.Context, room string) {
	live := s.srv.GetDoc(room)
	if live == nil {
		return
	}
	instance := s.instanceOf(live)
	if instance == nil || instance.resident == nil {
		return
	}
	taken, unstored := s.takenByRoom(room, instance.resident)
	stored, err := readStoredLog(ctx, s.store.Pool, room)
	if err != nil {
		if ctx.Err() == nil {
			s.log().Warn("dispatch: read what an open document's stored updates fold to; its charge stays as it is", "room", room, "error", err)
		}
		return
	}
	charge := foldedRoomCharge(stored.bytes+unstored, live.StructCount())
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	load := instance.resident
	if load.ended {
		return
	}
	s.roomSlots.chargeLoadLocked(load, min(load.uncapped, charge+load.taken-taken))
}

// takenByRoom reads, at one moment, what load was charged for updates and how many of their bytes
// no row holds yet. A read of the rows that starts later misses at most those.
func (s *Service) takenByRoom(room string, load *residentLoad) (taken, unstored int64) {
	if state := s.lockExistingState(room); state != nil {
		defer s.unlockState(room, state)
		unstored = int64(state.queuedBytes + state.parkedUnstored)
	}
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	return load.taken, unstored
}

// refusalsQuiet is longer than a page's longest wait between two attempts (30 s), so the refusals
// of a page that still waits do not read as ended.
const refusalsQuiet = time.Minute

type busyRefusals struct {
	mu        sync.Mutex
	total     int64
	since     time.Time
	streak    int
	oversized map[string]struct{}
	quiet     clock.Timer
}

// refuseBusy closes a page's socket with the code that the page shows as "Dispatch is busy". The
// caller gives back the socket's place first, since the close can wait for the page's answer.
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
		s.log().Warn("dispatch: pages are refused as busy; each connects by itself once there is space", "room", room,
			"document_bytes", charge, "charged_bytes", charged, "limit_bytes", limit,
			"connections", s.connections.Load(), "max_doc_connections", s.connectionCap)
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
