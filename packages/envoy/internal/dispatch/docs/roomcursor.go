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
	committed roomHeadWatermark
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
	mu         sync.Mutex
	head       int64
	generation int64
	state      []byte
	guarded    []byte
	appended   []int64
	reserved   []int64
	instance   *roomInstance
	size       int
	rendered   admissionRendering
}

func (s *Service) beginRoomLoad(room string) *roomLoad {
	load := &roomLoad{}
	s.roomLoads.Store(room, load)
	return load
}

func (load *roomLoad) read(loaded guardedLoadResult, rendered admissionRendering) {
	load.mu.Lock()
	defer load.mu.Unlock()
	load.head, load.generation = int64(loaded.Version), loaded.Generation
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

func (load *roomLoad) took(versions []persistence.Version) {
	load.mu.Lock()
	defer load.mu.Unlock()
	if load.instance != nil {
		recordInFlight(&load.instance.cursor, versions)
		return
	}
	for _, version := range versions {
		load.reserved = append(load.reserved, int64(version))
	}
}

func (load *roomLoad) resolve(versions []persistence.Version, stored bool) {
	load.mu.Lock()
	defer load.mu.Unlock()
	if load.instance != nil {
		resolveInFlight(&load.instance.cursor, versions, stored)
		return
	}
	for _, version := range versions {
		if load.dropReservedLocked(int64(version)) && stored {
			load.appended = append(load.appended, int64(version))
		}
	}
}

func (load *roomLoad) dropReservedLocked(version int64) bool {
	at := slices.Index(load.reserved, version)
	if at < 0 {
		return false
	}
	load.reserved = slices.Delete(load.reserved, at, at+1)
	return true
}

func (load *roomLoad) start(deletes int64) *roomInstance {
	load.mu.Lock()
	defer load.mu.Unlock()
	load.instance = &roomInstance{
		hold:      roomHold{loaded: load.head},
		cursor:    roomCursor{through: load.head, generation: load.generation, deletes: deletes},
		committed: roomHeadWatermark{generation: load.generation, head: load.head},
	}
	for _, version := range load.appended {
		advanceRoomCursor(&load.instance.cursor, persistence.Version(version))
	}
	slices.Sort(load.reserved)
	load.instance.cursor.inFlight = load.reserved
	load.appended, load.reserved = nil, nil
	return load.instance
}

func (s *Service) tookResidentVersions(room string, versions []persistence.Version) []inFlightRun {
	if len(versions) == 0 {
		return nil
	}
	var runs []inFlightRun
	if loading, ok := s.roomLoads.Load(room); ok {
		load := loading.(*roomLoad)
		load.took(versions)
		runs = append(runs, inFlightRun{load: load, versions: versions})
	}
	if live := s.srv.GetDoc(room); live != nil {
		runs = recordInFlightRun(runs, s.cursorOf(live), versions)
	}
	return runs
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

func (s *Service) residentCursorResolved(ctx context.Context, room string) error {
	live := s.srv.GetDoc(room)
	if live == nil {
		return nil
	}
	return s.cursorOf(live).resolved(ctx)
}

type roomCursor struct {
	generation int64

	mu                   sync.Mutex
	through              int64
	above                []int64
	inFlight             []int64
	waiting              int
	settled              wakeSignal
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
	cursor.advanceLocked(int64(version))
}

func (cursor *roomCursor) advanceLocked(at int64) {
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

func recordInFlight(cursor *roomCursor, versions []persistence.Version) {
	if cursor == nil || len(versions) == 0 {
		return
	}
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	for _, version := range versions {
		at := int64(version)
		if index, found := slices.BinarySearch(cursor.inFlight, at); !found {
			cursor.inFlight = slices.Insert(cursor.inFlight, index, at)
		}
	}
}

func recordInFlightRun(runs []inFlightRun, cursor *roomCursor, versions []persistence.Version) []inFlightRun {
	if cursor == nil || len(versions) == 0 {
		return runs
	}
	recordInFlight(cursor, versions)
	return append(runs, inFlightRun{cursor: cursor, versions: versions})
}

func landInFlight(cursor *roomCursor, versions []persistence.Version) {
	resolveInFlight(cursor, versions, true)
}

func dropInFlight(cursor *roomCursor, versions []persistence.Version) {
	resolveInFlight(cursor, versions, false)
}

func resolveInFlight(cursor *roomCursor, versions []persistence.Version, stored bool) {
	if cursor == nil || len(versions) == 0 {
		return
	}
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	for place := len(versions) - 1; place >= 0; place-- {
		if index, found := slices.BinarySearch(cursor.inFlight, int64(versions[place])); found {
			cursor.inFlight = slices.Delete(cursor.inFlight, index, index+1)
		}
	}
	if stored {
		for _, version := range versions {
			cursor.advanceLocked(int64(version))
		}
	}
	if len(cursor.inFlight) == 0 {
		cursor.settled.wake()
	}
}

type inFlightRun struct {
	cursor   *roomCursor
	load     *roomLoad
	versions []persistence.Version
}

func resolveInFlightRuns(runs []inFlightRun, stored bool) {
	for _, run := range runs {
		if run.load != nil {
			run.load.resolve(run.versions, stored)
			continue
		}
		resolveInFlight(run.cursor, run.versions, stored)
	}
}

func (cursor *roomCursor) resolved(ctx context.Context) error {
	if cursor == nil {
		return nil
	}
	for {
		cursor.mu.Lock()
		if len(cursor.inFlight) == 0 {
			cursor.mu.Unlock()
			return nil
		}
		settled := cursor.settled.wait()
		cursor.waiting++
		cursor.mu.Unlock()
		select {
		case <-settled:
		case <-ctx.Done():
			cursor.endWait()
			return ctx.Err()
		}
		cursor.endWait()
	}
}

func (cursor *roomCursor) endWait() {
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	cursor.waiting--
}

func (cursor *roomCursor) resolutionWaiters() int {
	if cursor == nil {
		return 0
	}
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	return cursor.waiting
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

func (cursor *roomCursor) historyGeneration() int64 {
	return cursor.generation
}

func standOf(c documentCursor) roomStand {
	return roomStand{through: c.heldThrough(), generation: c.historyGeneration()}
}

func (cursor *roomCursor) stand() roomStand {
	return standOf(cursor)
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

type roomStand struct {
	through    int64
	generation int64
}

func resolvedAppendingCursor(ctx context.Context, room string, flush *RoomFlush) (documentCursor, error) {
	cursor := appendingCursor(ctx, room, flush)
	if cursor == nil {
		return nil, nil
	}
	if err := cursor.resolved(ctx); err != nil {
		return nil, err
	}
	return cursor, nil
}
