package docs

import (
	"context"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
)

type roomInstance struct {
	hold     roomHold
	cursor   roomCursor
	catchUp  sync.Mutex
	resident *residentLoad
	// retired is the clients the document's rebuilds retired (doc_retired_clients), which the
	// room's load read (readRetiredClients), nil for a document no rebuild retired a client of. Set
	// once, where the instance is kept (keepInstance). A rebuild that would retire more while the
	// room is open is refused in the cases holdRoomForRebuild names, which also says what it does
	// not fence: a rebuild that still runs replaced the history the load read, and the room's
	// catch-up closes it. A browser update carrying any of their structs is refused
	// (refuseRetiredClients).
	retired map[crdt.ClientID]struct{}
	// refused is, by client, the first clock of the suffix the document refused of that client
	// (doc_refused_clients): the room's load reads it (readRefusedSuffixes), each refusal this
	// process stores adds what the table holds for its clients, won here or by another process
	// (refuseGuardedLater), and each append whose cut took a refused suffix adds that suffix
	// (storeParkedEntry), the one way this process learns a refusal another process committed. A
	// page's update that carries a struct of a refused suffix is refused at once, with the refusal
	// message (refuseRefusedSuffixes), as a resent refused part is: such a struct can never
	// integrate, and its frame must get no 1.
	refusedMu sync.Mutex
	refused   map[crdt.ClientID]uint64

	// refusedAppendClose holds which refusal started this instance's close. The first
	// refusal retires the instance; later refusals need not start another close.
	refusedAppendClose atomic.Uint32

	unstoredMu sync.Mutex
	unstored   []*queuedClass
	// delivery is the store hold's state of this instance: what it has stored, the repairs and
	// document messages that wait for the store, its failure and its sockets (send_hold.go).
	// unstoredMu guards it, but for its commit position.
	delivery roomDelivery
	// resyncs is the page frames whose apply runs and the senders owed a resync for a frame ygo
	// answered 0 because part of it waits outside the store (parked_resync.go).
	resyncs parkedResyncs
}

type roomLoad struct {
	mu       sync.Mutex
	head     int64
	state    []byte
	guarded  []byte
	appended []int64
	instance *roomInstance
	size     int
	rendered admissionRendering
}

func (s *Service) beginRoomLoad(room string) *roomLoad {
	load := &roomLoad{}
	s.roomLoads.Store(room, load)
	return load
}

func (load *roomLoad) read(loaded guardedLoadResult, rendered admissionRendering) {
	load.mu.Lock()
	defer load.mu.Unlock()
	load.head = int64(loaded.Version)
	load.state, load.size, load.rendered = loaded.Update, len(loaded.Update), rendered
	load.guarded = loaded.guarded
}

func (load *roomLoad) takeState() []byte {
	load.mu.Lock()
	defer load.mu.Unlock()
	state := load.state
	load.state = nil
	return state
}

func (load *roomLoad) takeGuarded() []byte {
	load.mu.Lock()
	defer load.mu.Unlock()
	guarded := load.guarded
	load.guarded = nil
	return guarded
}

func (load *roomLoad) takeLoaded() (size int, rendered admissionRendering) {
	load.mu.Lock()
	defer load.mu.Unlock()
	size, rendered = load.size, load.rendered
	load.rendered = admissionRendering{}
	return size, rendered
}

func (s *Service) takeLoadedState(room string) []byte {
	if loading, ok := s.roomLoads.Load(room); ok {
		return loading.(*roomLoad).takeState()
	}
	return nil
}

func (load *roomLoad) took(version persistence.Version) {
	load.mu.Lock()
	defer load.mu.Unlock()
	if load.instance != nil {
		advanceRoomCursor(&load.instance.cursor, version)
		return
	}
	load.appended = append(load.appended, int64(version))
}

func (load *roomLoad) start(deletes int64) *roomInstance {
	load.mu.Lock()
	defer load.mu.Unlock()
	load.instance = &roomInstance{hold: roomHold{loaded: load.head}, cursor: roomCursor{through: load.head, deletes: deletes}}
	for _, version := range load.appended {
		advanceRoomCursor(&load.instance.cursor, persistence.Version(version))
	}
	load.appended = nil
	return load.instance
}

func (s *Service) tookResidentVersion(room string, version persistence.Version) {
	if loading, ok := s.roomLoads.Load(room); ok {
		loading.(*roomLoad).took(version)
	}
	if live := s.srv.GetDoc(room); live != nil {
		advanceRoomCursor(s.cursorOf(live), version)
	}
}

// keepInstance starts the bookkeeping of live, the document room's load read, and lists it for
// the instance's writes (instanceOf) while live is resident (listResident). The load is the first
// advance of the instance's cursor: the instance holds every durable update through the head that
// load read, and every version this process appended while it ran (roomLoad). The load's record
// goes with the document from here, as the listing does: until then took still reaches this
// instance through it, which is what ygo's loading window needs it for. counted is the token of
// the load the instance stands for, which its updates' bytes count against (classifyDrained), and
// retired the clients the document's rebuilds retired, which the load read (readRetiredClients);
// both are set before the instance is listed, so every reader of a listed instance reads them too.
// deletes is the document's count of deletes the load read (readLiveDeletes), the instance's own
// from here (roomCursor.deletes).
//
// It also schedules one catch-up of the instance (roomCatchUps.schedule), which waits for ygo to
// publish it once this load hook returns (roomCatchUps.takeLoading): a load reads the store with
// no lock, so another process's append can commit between that read and the moment this room is
// resident, and its notification can be decided while the room is still loading, when there is no
// room to catch up. Without this the room would be born behind with nothing left to come for it.
func (s *Service) keepInstance(room string, live *crdt.Doc, counted *residentLoad, retired map[crdt.ClientID]struct{}, refused map[crdt.ClientID]uint64, deletes int64) *roomInstance {
	value, ok := s.roomLoads.Load(room)
	if !ok {
		value = s.beginRoomLoad(room)
	}
	load := value.(*roomLoad)
	instance := load.start(deletes)
	instance.resident, instance.retired, instance.refused = counted, retired, refused
	instance.resyncs.resync = s.srv.ResyncPeer
	listResident(&s.instances, live, instance)
	owner, record := weak.Make(s), weak.Make(load)
	runtime.AddCleanup(live, func(struct{}) {
		if s, l := owner.Value(), record.Value(); s != nil && l != nil {
			s.roomLoads.CompareAndDelete(room, l)
		}
	}, struct{}{})
	s.catchUps.schedule(room, live)
	return instance
}

func (s *Service) instanceOf(live *crdt.Doc) *roomInstance {
	if listed, ok := s.instances.Load(weak.Make(live)); ok {
		return listed.(*roomInstance)
	}
	return nil
}

func (s *Service) cursorOf(live *crdt.Doc) *roomCursor {
	if instance := s.instanceOf(live); instance != nil {
		return &instance.cursor
	}
	return nil
}

type roomCursor struct {
	mu                   sync.Mutex
	through              int64
	above                []int64
	replaced, closeTaken bool
	refusalDropped       atomic.Bool
	deletes              int64
}

func (cursor *roomCursor) outlivedDelete(deletes int64) bool {
	return cursor != nil && cursor.deletes < deletes
}

func (cursor *roomCursor) dropRefused() {
	if cursor != nil {
		cursor.refusalDropped.Store(true)
	}
}

func (cursor *roomCursor) droppedRefusal() bool {
	return cursor != nil && cursor.refusalDropped.Load()
}

func advanceRoomCursor(cursor *roomCursor, version persistence.Version) {
	if cursor == nil {
		return
	}
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	at := int64(version)
	if at <= cursor.through {
		return
	}
	index, found := slices.BinarySearch(cursor.above, at)
	if !found {
		cursor.above = slices.Insert(cursor.above, index, at)
	}
	folded := 0
	for folded < len(cursor.above) && cursor.above[folded] == cursor.through+1 {
		cursor.through++
		folded++
	}
	cursor.above = slices.Delete(cursor.above, 0, folded)
}

func advanceRoomCursorThrough(cursor *roomCursor, versions []persistence.Version) {
	for _, version := range versions {
		advanceRoomCursor(cursor, version)
	}
}

func (cursor *roomCursor) heldThrough() int64 {
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	return cursor.through
}

func (cursor *roomCursor) held() (through int64, above []int64) {
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	return cursor.through, slices.Clone(cursor.above)
}

func (cursor *roomCursor) markReplaced() {
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	cursor.replaced = true
}

func (cursor *roomCursor) takeReplaced() bool {
	if cursor == nil {
		return false
	}
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	if !cursor.replaced || cursor.closeTaken {
		return false
	}
	cursor.closeTaken = true
	return true
}

func transactionCursor(ctx context.Context, room string, cursor *roomCursor) documentCursor {
	if flush := ledgerFrom(ctx).flushFor(room); flush != nil && flush.cursor == cursor {
		return flush
	}
	return cursor
}

func appendingCursor(ctx context.Context, room string, flush *RoomFlush) documentCursor {
	if write := ledgerFrom(ctx).liveWriteFor(room); write != nil {
		if write.point.cursor == nil {
			return nil
		}
		return write
	}
	if flush != nil && flush.room == room {
		if flush.cursor == nil {
			return nil
		}
		return flush
	}
	if cursor := roomCursorFrom(ctx); cursor != nil {
		return transactionCursor(ctx, room, cursor)
	}
	return nil
}
