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
	hold      roomHold
	cursor    roomCursor
	catchUp   sync.Mutex
	resident  *residentLoad
	retired   map[crdt.ClientID]struct{}
	refusedMu sync.Mutex
	refused   map[crdt.ClientID]uint64

	refusedAppendClose atomic.Uint32

	unstoredMu sync.Mutex
	unstored   []*queuedClass
	delivery   roomDelivery
	resyncs    parkedResyncs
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
	reads                []*readWatch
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

type readWatch struct {
	cursor *roomCursor
	at     uint64
	placed bool
	early  []storedCommit
	head   int64
	passed bool
}

type storedCommit struct {
	seq     uint64
	version int64
}

func (cursor *roomCursor) watchRead() *readWatch {
	if cursor == nil {
		return nil
	}
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	watch := &readWatch{cursor: cursor, head: cursor.through}
	cursor.reads = append(cursor.reads, watch)
	return watch
}

func (watch *readWatch) place(seq uint64) {
	if watch == nil {
		return
	}
	watch.cursor.mu.Lock()
	defer watch.cursor.mu.Unlock()
	watch.at, watch.placed = seq, true
	for _, commit := range watch.early {
		watch.noteLocked(commit)
	}
	watch.early = nil
}

func (watch *readWatch) noteLocked(commit storedCommit) {
	switch {
	case !watch.placed:
		watch.early = append(watch.early, commit)
	case commit.seq <= watch.at:
		watch.head = max(watch.head, commit.version)
	default:
		watch.passed = true
	}
}

func (watch *readWatch) stored() (head int64, passed bool) {
	if watch == nil {
		return -1, false
	}
	watch.cursor.mu.Lock()
	defer watch.cursor.mu.Unlock()
	return watch.head, watch.passed
}

func (watch *readWatch) end() {
	if watch == nil {
		return
	}
	watch.cursor.mu.Lock()
	defer watch.cursor.mu.Unlock()
	watch.cursor.reads = slices.DeleteFunc(watch.cursor.reads, func(read *readWatch) bool { return read == watch })
}
