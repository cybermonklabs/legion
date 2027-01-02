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
	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type roomInstance struct {
	hold      roomHold
	cursor    roomCursor
	committed roomHeadWatermark
	catchUp   *semaphore.Weighted
	rendering weak.Pointer[roomRendering]
	resident  *residentLoad
	clients   weak.Pointer[roomClients]

	raiseCharge        func(by int64)
	refusedAppendClose atomic.Uint32

	catchUpTurn *semaphore.Weighted

	refusingMu sync.Mutex
	refusing   []*refusalWrite

	unstoredMu   sync.Mutex
	unstored     []*queuedClass
	delivery     roomDelivery
	resyncs      parkedResyncs
	factsToStore []waitingMessage

	placing sync.Mutex
	placed  atomic.Bool

	waitingRemovals *crdt.IDSet
	deletionLimit   sync.RWMutex
	text            atomic.Int64
}

type roomLoad struct {
	mu           sync.Mutex
	attempt      *store.Attempt
	head         int64
	generation   int64
	state        []byte
	guarded      guardedPart
	reservations []*loadReservation
	instance     *roomInstance
	size         int
	stored       storedLog
	rendered     admissionRendering
	refused      []crdt.ID
	tooLarge     []crdt.ClientID
}

type loadReservation struct {
	generation int64
	versions   []persistence.Version
	cursor     *roomCursor
	resolved   bool
	stored     bool
}

func (s *Service) beginRoomLoad(attempt *store.Attempt, room string) *roomLoad {
	load := &roomLoad{attempt: attempt}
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
	load.head, load.generation = int64(loaded.Version), loaded.Generation
	load.state, load.size, load.rendered = loaded.Update, len(loaded.Update)+loaded.guarded.size(), rendered
	load.guarded, load.stored = loaded.guarded, loaded.log
}

func (load *roomLoad) storedLog() storedLog {
	load.mu.Lock()
	defer load.mu.Unlock()
	return load.stored
}

func (load *roomLoad) takeState() []byte {
	load.mu.Lock()
	defer load.mu.Unlock()
	state := load.state
	load.state = nil
	return state
}

func (load *roomLoad) takeGuarded() (guarded guardedPart, attempt *store.Attempt) {
	load.mu.Lock()
	defer load.mu.Unlock()
	guarded, attempt = load.guarded, load.attempt
	load.guarded, load.attempt = guardedPart{}, nil
	return guarded, attempt
}

func (load *roomLoad) takeLoaded() (size int, rendered admissionRendering) {
	load.mu.Lock()
	defer load.mu.Unlock()
	size, rendered = load.size, load.rendered
	load.rendered = admissionRendering{}
	return size, rendered
}

func (s *Service) takeLoadedState(room string) []byte {
	if load := s.currentLoad(room); load != nil {
		return load.takeState()
	}
	return nil
}

func (load *roomLoad) took(runs []inFlightRun, generation int64, versions []persistence.Version) []inFlightRun {
	load.mu.Lock()
	defer load.mu.Unlock()
	if load.instance != nil {
		if load.instance.cursor.historyGeneration() == generation {
			return recordInFlightRun(runs, &load.instance.cursor, versions, inFlightUnpublished)
		}
		return runs
	}
	reservation := &loadReservation{generation: generation, versions: versions}
	load.reservations = append(load.reservations, reservation)
	return append(runs, inFlightRun{load: load, reservation: reservation})
}

func (load *roomLoad) resolve(reservation *loadReservation, stored bool) {
	load.mu.Lock()
	defer load.mu.Unlock()
	reservation.resolved, reservation.stored = true, stored
	resolveInFlight(reservation.cursor, reservation.versions, inFlightUnpublished.ifStored(stored))
}

func (load *roomLoad) refuse(items []crdt.ID, tooLarge []crdt.ClientID) *roomInstance {
	load.mu.Lock()
	defer load.mu.Unlock()
	if load.instance == nil {
		load.refused = append(load.refused, items...)
		load.tooLarge = append(load.tooLarge, tooLarge...)
	}
	return load.instance
}

func (load *roomLoad) start(counted *residentLoad, clients *roomClients, deletes int64) (instance *roomInstance, refused []crdt.ID, tooLarge []crdt.ClientID) {
	load.mu.Lock()
	defer load.mu.Unlock()
	load.instance = &roomInstance{
		resident:  counted,
		clients:   weak.Make(clients),
		hold:      roomHold{loaded: load.head},
		cursor:    roomCursor{through: load.head, generation: load.generation, deletes: deletes},
		committed: roomHeadWatermark{generation: load.generation, head: load.head},
		catchUp:   semaphore.NewWeighted(1),

		catchUpTurn: semaphore.NewWeighted(1),
	}
	for _, reservation := range load.reservations {
		if reservation.generation != load.generation {
			continue
		}
		if !reservation.resolved {
			reservation.cursor = &load.instance.cursor
			recordInFlight(reservation.cursor, reservation.versions)
		} else if reservation.stored {
			for _, version := range reservation.versions {
				takeUnpublishedVersion(&load.instance.cursor, version)
			}
		}
	}
	refused, tooLarge = load.refused, load.tooLarge
	load.reservations, load.refused, load.tooLarge = nil, nil, nil
	return load.instance, refused, tooLarge
}

func (s *Service) tookResidentVersions(room string, generation int64, versions []persistence.Version) []inFlightRun {
	if len(versions) == 0 {
		return nil
	}
	var runs []inFlightRun
	if load := s.currentLoad(room); load != nil {
		runs = load.took(runs, generation, versions)
	}
	if live := s.srv.GetDoc(room); live != nil && s.roomAtGeneration(room, live, generation) {
		runs = recordInFlightRun(runs, s.cursorOf(live), versions, inFlightUnpublished)
	}
	return runs
}

func (s *Service) keepInstance(room string, live *crdt.Doc, counted *residentLoad, clients *roomClients, deletes int64) *roomInstance {
	load := s.currentLoad(room)
	if load == nil {
		load = s.beginRoomLoad(nil, room)
	}
	instance, refused, tooLarge := load.start(counted, clients, deletes)
	instance.resyncs.live, instance.resyncs.resync = weak.Make(live), s.srv.ResyncPeer
	instance.raiseCharge = func(by int64) { s.raiseCharge(counted, by) }
	listResident(&s.clients, live, clients)
	listResident(&s.instances, live, instance)
	if rendering := s.renderingOf(live); rendering != nil {
		rendering.noteRefusedForSize(tooLarge)
	}
	for _, id := range refused {
		instance.refuseSuffix(id.Client, id.Clock)
	}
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

func (s *Service) clientsOf(live *crdt.Doc) *roomClients {
	if listed, ok := s.clients.Load(weak.Make(live)); ok {
		return listed.(*roomClients)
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
	unpublished          []int64
	inFlight             []int64
	resolutionWaits      resolutionWaits
	settled              wakeSignal
	replaced, closeTaken bool
	refusalDropped       atomic.Bool
	deletes              int64
	othersTaken          atomic.Int64
	othersMeasured       atomic.Int64
}

func (cursor *roomCursor) outlivedDelete(deletes int64) bool {
	return cursor != nil && cursor.deletes < deletes
}

func (cursor *roomCursor) tookOthersAfter(version int64) bool {
	return cursor.othersTaken.Load() > version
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

func takeUnpublishedVersion(cursor *roomCursor, version persistence.Version) {
	if cursor == nil {
		return
	}
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	cursor.takeUnpublishedLocked(int64(version))
}

func (cursor *roomCursor) takeUnpublishedLocked(at int64) {
	if cursor.advanceLocked(at) {
		index, _ := slices.BinarySearch(cursor.unpublished, at)
		cursor.unpublished = slices.Insert(cursor.unpublished, index, at)
	}
}

func (cursor *roomCursor) publishedVersion(version persistence.Version) {
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	if index, marked := slices.BinarySearch(cursor.unpublished, int64(version)); marked {
		cursor.unpublished = slices.Delete(cursor.unpublished, index, index+1)
	}
}

func (cursor *roomCursor) advanceLocked(at int64) (added bool) {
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

func recordInFlight(cursor *roomCursor, versions []persistence.Version) {
	if cursor == nil || len(versions) == 0 {
		return
	}
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	for _, version := range versions {
		at := int64(version)
		index, _ := slices.BinarySearch(cursor.inFlight, at)
		cursor.inFlight = slices.Insert(cursor.inFlight, index, at)
	}
}

type inFlightOutcome int

const (
	inFlightDropped inFlightOutcome = iota
	inFlightHeld
	inFlightUnpublished
)

func (landing inFlightOutcome) ifStored(stored bool) inFlightOutcome {
	if stored {
		return landing
	}
	return inFlightDropped
}

func recordInFlightRun(runs []inFlightRun, cursor *roomCursor, versions []persistence.Version, landing inFlightOutcome) []inFlightRun {
	if cursor == nil || len(versions) == 0 {
		return runs
	}
	recordInFlight(cursor, versions)
	return append(runs, inFlightRun{cursor: cursor, versions: versions, landing: landing})
}

func landInFlight(cursor *roomCursor, versions []persistence.Version) {
	resolveInFlight(cursor, versions, inFlightHeld)
}

func dropInFlight(cursor *roomCursor, versions []persistence.Version) {
	resolveInFlight(cursor, versions, inFlightDropped)
}

func resolveInFlight(cursor *roomCursor, versions []persistence.Version, outcome inFlightOutcome) {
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
	for _, version := range versions {
		switch outcome {
		case inFlightHeld:
			cursor.advanceLocked(int64(version))
		case inFlightUnpublished:
			cursor.takeUnpublishedLocked(int64(version))
		}
	}
	if len(cursor.inFlight) == 0 {
		cursor.settled.wake()
	}
}

type inFlightRun struct {
	cursor      *roomCursor
	load        *roomLoad
	reservation *loadReservation
	versions    []persistence.Version
	landing     inFlightOutcome
}

func resolveInFlightRuns(runs []inFlightRun, stored bool) {
	for _, run := range runs {
		if run.load != nil {
			run.load.resolve(run.reservation, stored)
			continue
		}
		resolveInFlight(run.cursor, run.versions, run.landing.ifStored(stored))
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
		cursor.resolutionWaits.begin()
		cursor.mu.Unlock()
		select {
		case <-settled:
		case <-ctx.Done():
			cursor.resolutionWaits.end()
			return ctx.Err()
		}
		cursor.resolutionWaits.end()
	}
}

func (cursor *roomCursor) heldThrough() int64 {
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	return cursor.through
}

func (cursor *roomCursor) heldInDocument() int64 {
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	if len(cursor.unpublished) > 0 {
		return min(cursor.through, cursor.unpublished[0]-1)
	}
	return cursor.through
}

func (cursor *roomCursor) lacksPublish() bool {
	return cursor != nil && cursor.heldInDocument() < cursor.heldThrough()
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
