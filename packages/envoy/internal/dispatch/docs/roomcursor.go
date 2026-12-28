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

func (s *Service) currentLoad(room string) *roomLoad {
	value, ok := s.roomLoads.Load(room)
	if !ok {
		return nil
	}
	return value.(*roomLoad)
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
		takeUnpublishedVersion(&load.instance.cursor, version)
		return
	}
	load.appended = append(load.appended, int64(version))
}

func (load *roomLoad) start(deletes int64) *roomInstance {
	load.mu.Lock()
	defer load.mu.Unlock()
	load.instance = &roomInstance{hold: roomHold{loaded: load.head}, cursor: roomCursor{through: load.head, deletes: deletes}}
	for _, version := range load.appended {
		takeUnpublishedVersion(&load.instance.cursor, persistence.Version(version))
	}
	load.appended = nil
	return load.instance
}

func (s *Service) tookResidentVersion(room string, version persistence.Version) {
	if loading, ok := s.roomLoads.Load(room); ok {
		loading.(*roomLoad).took(version)
	}
	if live := s.srv.GetDoc(room); live != nil {
		takeUnpublishedVersion(s.cursorOf(live), version)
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
	unpublished          []int64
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
	cursor.countLocked(int64(version))
}

// takeUnpublishedVersion counts a version of this process's own live write, whose text the room's
// document takes only once the write is published. It marks a version once at most, and none that
// the cursor counts already, since more than one path takes a write's version and one publish
// clears it.
func takeUnpublishedVersion(cursor *roomCursor, version persistence.Version) {
	if cursor == nil {
		return
	}
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	at := int64(version)
	if cursor.countLocked(at) {
		index, _ := slices.BinarySearch(cursor.unpublished, at)
		cursor.unpublished = slices.Insert(cursor.unpublished, index, at)
	}
}

func takeUnpublishedVersions(cursor *roomCursor, versions []persistence.Version) {
	for _, version := range versions {
		takeUnpublishedVersion(cursor, version)
	}
}

func (cursor *roomCursor) publishedVersion(version persistence.Version) {
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	if index, marked := slices.BinarySearch(cursor.unpublished, int64(version)); marked {
		cursor.unpublished = slices.Delete(cursor.unpublished, index, index+1)
	}
}

func (cursor *roomCursor) countLocked(at int64) (added bool) {
	if at <= cursor.through {
		return false
	}
	index, found := slices.BinarySearch(cursor.above, at)
	if found {
		return false
	}
	cursor.above = slices.Insert(cursor.above, index, at)
	folded := 0
	for folded < len(cursor.above) && cursor.above[folded] == cursor.through+1 {
		cursor.through++
		folded++
	}
	cursor.above = slices.Delete(cursor.above, 0, folded)
	return true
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

// heldInDocument is the version through which the room's document holds every stored update, which
// is less than heldThrough while a write of this process is committed and not yet published.
func (cursor *roomCursor) heldInDocument() int64 {
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	if len(cursor.unpublished) > 0 {
		return min(cursor.through, cursor.unpublished[0]-1)
	}
	return cursor.through
}

func (cursor *roomCursor) countsBelow(version int64) bool {
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	return (cursor.through > 0 && version > 1) || (len(cursor.above) > 0 && cursor.above[0] < version)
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
	if flush := ledgerFrom(ctx).flushOf(room, cursor); flush != nil {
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
