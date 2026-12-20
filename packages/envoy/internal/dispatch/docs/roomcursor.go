package docs

import (
	"context"
	"math"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
)

// roomInstance is what one resident room instance records about the durable history behind its
// document: hold, the updates whose writes can have recorded a pending author (roomHold), and
// cursor, the durable versions the instance's document holds (roomCursor). They are different
// sets, which is why the cursor is kept beside the hold rather than read off it: a browser append
// that changed no rendered content carries a nil credit and never enters the hold, and
// settlement's own repair append carries none either, so a hold equal to the head would say
// nothing about whether the instance holds it.
//
// catchUp is held by the one catch-up of this instance that may run at a time (catchUpRoom): it
// reads the cursor, reads the stored rows past it and applies them, and two of those side by side
// would apply one row twice. A committed live write's publish whose room stands short of the
// write's base holds it for the catch-up it runs first (catchUpBeforePublish), so a catch-up still
// broadcasting finishes before the write is broadcast; the publish waits for it no longer than its
// own bound (catchUpLock.lockBefore). The follower, which runs every room's catch-ups on one lane,
// waits for it not at all and tries a busy room again shortly (tryCatchUpRoom). Lock order: the
// document's advisory lock (only a caller that already holds it, a settlement), then catchUp, then
// the room's state.mu; the catch-up itself never takes the advisory lock.
//
// unstored is every update made in this instance that only the room holds - a browser's, or a
// service repair the room's persistence stores - from the moment the room's update observer
// classified it until its append has returned, in the order the room committed them (the update
// log's order, which the observer classifies in). A room query of another process reads them to
// answer what this room holds and the store may not (unstoredShare). unstoredMu guards it alone.
type roomInstance struct {
	hold    roomHold
	cursor  roomCursor
	catchUp catchUpLock
	// resident is the token of the load this instance stands for, which the bytes of every update
	// the instance commits count against (classifyDrained, queueUpdateClass), so the unload that
	// ends the token takes them back (residentLoad). Set once, where the instance is kept
	// (keepInstance).
	resident *residentLoad
	// retired is the clients the document's rebuilds retired (doc_retired_clients), which the
	// room's load read (readRetiredClients), nil for a document no rebuild retired a client of. Set
	// once, where the instance is kept (keepInstance). A rebuild that would retire more while the
	// room is open is refused in the cases holdRoomForRebuild names, which also says what it does
	// not fence: a rebuild that still runs replaced the history the load read, and the room's
	// catch-up closes it. A browser update carrying any of their structs is refused
	// (refuseRetiredClients).
	retired map[crdt.ClientID]struct{}

	// issueCloseStarted is taken by the first refusal of this instance's updates the gate made
	// because the document's issue is closed - the room's own append of one, an append of a
	// commit's parked bytes (storeParked), or a settlement's store write of the room's updates
	// (settlement.endOnRefusedUpdate) - and that refusal alone closes the room
	// (Service.refuseClosedIssueAppend); every later refusal of this instance
	// takes nothing and closes nothing. A settlement that finds the mark taken saves nothing of
	// this instance (settlement.roomRefusedUpdate). It is kept here rather than on the room's
	// record because the record outlives the room: a room that loads again is a new instance
	// with its own mark, so nothing of a closed room's is left standing and no document load
	// writes it.
	//
	// The mark saves a goroutine and a close pass per refused keystroke, not a close of the
	// wrong room. A room stores one update per keystroke, so a burst of refused keystrokes
	// would otherwise start one close each, every one of them waiting for the room's close gate
	// in turn; one that reaches the room while the room still holds this instance - the close in
	// front of it waiting for a caller inside the room, say - takes the room's record under the
	// gate and writes the record's latest edit source to the document's pending-settlement row
	// in a transaction of its own (Service.closeRefusedAppendRoom, persistLastActor). None of
	// them would close a room this instance's close did not: a close that names an instance
	// closes the room only while the room still holds that instance (roomServer.closeOwned), so
	// a close behind the first finds the room gone, or a room a browser loaded in the gap, and
	// leaves it standing.
	issueCloseStarted atomic.Bool
	// deleteCloseStarted is taken by the first refusal of this instance's updates the gate made
	// because the document is deleted (ErrDocumentDeleted), and that refusal alone starts the
	// room's close (Service.refuseDeletedDocumentAppend), for the reason issueCloseStarted saves
	// one: a goroutine and a close pass per refused keystroke.
	deleteCloseStarted atomic.Bool

	unstoredMu sync.Mutex
	unstored   []*queuedClass
}

// catchUpLock is roomInstance.catchUp: a mutex whose holder a caller can wait for under a deadline
// (lockBefore), which sync.Mutex has no way to do. Its zero value is unlocked.
type catchUpLock struct {
	once sync.Once
	held chan struct{}
}

func (l *catchUpLock) slot() chan struct{} {
	l.once.Do(func() { l.held = make(chan struct{}, 1) })
	return l.held
}

func (l *catchUpLock) Lock() { l.slot() <- struct{}{} }

// Unlock lets the lock go. Unlocking a lock nobody holds is a bug in the caller, as it is for
// sync.Mutex, and panics rather than block for good.
func (l *catchUpLock) Unlock() {
	select {
	case <-l.slot():
	default:
		panic("docs: unlock of an unlocked catch-up lock")
	}
}

// tryLock takes the lock if it is free, and reports whether it did.
func (l *catchUpLock) tryLock() bool {
	select {
	case l.slot() <- struct{}{}:
		return true
	default:
		return false
	}
}

// lockBefore takes the lock, or gives up with ctx's error once ctx is done. A free lock is taken
// whatever ctx says: with both ready, a select picks either at random.
func (l *catchUpLock) lockBefore(ctx context.Context) error {
	if l.tryLock() {
		return nil
	}
	select {
	case l.slot() <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// roomLoad is one room load's record of the durable history behind the room it loads, kept from
// before the load reads the store (servicePersistenceAdapter.LoadDoc) until the instance that
// load leaves behind stands in its place (keepInstance, which onLoadDocument calls on the same
// goroutine, ygo's loadRoom). ygo publishes no document for a room while it loads (Server.GetDoc
// reports a loading room as absent), so a version this process appends in that window reaches no
// instance of its own: it reaches this instead (take), and the instance takes it in with the head
// the load read. Without that the fresh room would stand at the head of the read alone while the
// store stood one past it, and the gate would refuse its every durable write until it reloaded -
// a room born behind, which no reload is guaranteed to fix, since the next load can lose the same
// race.
type roomLoad struct {
	mu   sync.Mutex
	head int64
	// state is the durable state the load read (read), until the room's load hook takes it
	// (takeState, takeLoadedState) and decodes it itself (bootstrapLoadedState) rather than ygo:
	// nil once taken, and for a load that read an empty history.
	state []byte
	// guarded is restored only in OnRoomReady, after persistence and relay observers exist.
	guarded []byte
	// appended are the versions take recorded before the instance existed, folded into its cursor
	// when it does (start), and unpublished those of them take fenced as a live write's not yet
	// published, handed to its cursor with them. instance is that instance, which take and unfence
	// reach directly from then on.
	appended    []int64
	unpublished []int64
	instance    *roomInstance
	// size is the encoded bytes of the history the load read, which the room counts as resident
	// once it loads (onLoadDocument). rendered is what a document socket's admission made of the
	// state the load took (takePreload, admissionRendering): the tree it read from it and what it
	// rendered of that tree, which the room's load takes rather than reading and rendering the
	// room again (takeLoaded) and keeps as its first rendering (keepRendering); zero when the load read
	// the store itself.
	size     int
	rendered admissionRendering
}

// beginRoomLoad records that room is loading, before the load reads the store: every version
// appended from here on is one the instance this load leaves behind takes in. It replaces the
// record of the room's last load, which ygo has finished with - one room loads at a time
// (getOrCreateRoom) - so the records never outnumber the documents this process has loaded. A
// record goes when the document of the load that left it is collected (keepInstance), or, for a
// load that left none, where the failure that ended it was met (LoadDoc, onLoadDocument).
func (s *Service) beginRoomLoad(room string) *roomLoad {
	load := &roomLoad{}
	s.roomLoads.Store(room, load)
	return load
}

// read records what the load's read of the store saw, loaded: its version, the head the room it
// loads holds every update through; its update, the state through that head, which the room's load
// applies next (takeState); and its guarded bytes, which the room restores once it is ready
// (takeGuarded). rendered is what a document socket's admission read and rendered of that state,
// when the load took that socket's preload, zero when the load read the store itself (takeLoaded).
func (load *roomLoad) read(loaded guardedLoadResult, rendered admissionRendering) {
	load.mu.Lock()
	defer load.mu.Unlock()
	load.head = int64(loaded.Version)
	load.state, load.size, load.rendered = loaded.Update, len(loaded.Update), rendered
	load.guarded = loaded.guarded
}

// takeState hands over the state the load read, once, so the record holds no copy of it for as
// long as the document it loaded lives.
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

// takeLoaded is the size of the history the load read, and what a socket's admission read and
// rendered of it, and drops that: the load's record stays with the room's document for as long as
// it is resident (keepInstance), and the tree is a whole copy of it.
func (load *roomLoad) takeLoaded() (size int, rendered admissionRendering) {
	load.mu.Lock()
	defer load.mu.Unlock()
	size, rendered = load.size, load.rendered
	load.rendered = admissionRendering{}
	return size, rendered
}

// takeLoadedState is the state room's load read (servicePersistenceAdapter.LoadDoc), taken off its
// record (roomLoad.takeState): nil for a room ygo loads without that read, and for an empty
// history.
func (s *Service) takeLoadedState(room string) []byte {
	if loading, ok := s.roomLoads.Load(room); ok {
		return loading.(*roomLoad).takeState()
	}
	return nil
}

// take records versions, which this process has made durable for the room while its load runs,
// and fences them (roomCursor.fence) when fence says they are a live write's not yet published:
// on the load until the instance exists, and on that instance's cursor after (start). Both under
// one hold, so an instance the load starts takes both or neither from the record.
func (load *roomLoad) take(versions []persistence.Version, fence bool) {
	load.mu.Lock()
	defer load.mu.Unlock()
	if load.instance != nil {
		if fence {
			load.instance.cursor.fence(versions)
		}
		advanceRoomCursorThrough(&load.instance.cursor, versions)
		return
	}
	if fence {
		load.unpublished = withVersions(load.unpublished, versions)
	}
	for _, version := range versions {
		load.appended = append(load.appended, int64(version))
	}
}

// start is the instance this load leaves behind: it stands at the head the load read, with every
// version take recorded since folded in, in order and only where each follows the one before, as
// every advance of a cursor is (advanceRoomCursor), and the versions take fenced still
// unpublished, and it records deletes, the document's count of deletes as the load read it from a
// live row (readLiveDeletes), which the gate holds every run of the instance to
// (roomCursor.outlivedDelete). The load holds it from here, so a version appended before ygo
// publishes the loaded room still reaches it.
func (load *roomLoad) start(deletes int64) *roomInstance {
	load.mu.Lock()
	defer load.mu.Unlock()
	load.instance = &roomInstance{hold: roomHold{loaded: load.head}, cursor: roomCursor{through: load.head, deletes: deletes}}
	for _, version := range load.appended {
		advanceRoomCursor(&load.instance.cursor, persistence.Version(version))
	}
	load.instance.cursor.unpublished = load.unpublished
	load.appended, load.unpublished = nil, nil
	return load.instance
}

// unfence is roomCursor.unfence for the instance this load leaves behind. Before the instance
// exists no catch-up of it has run, so none has left a row for it.
func (load *roomLoad) unfence(versions []persistence.Version) bool {
	load.mu.Lock()
	defer load.mu.Unlock()
	if load.instance != nil {
		return load.instance.cursor.unfence(versions)
	}
	load.unpublished = withoutVersions(load.unpublished, versions)
	return false
}

// leftBehind is the instance this load left, or nil before it starts one.
func (load *roomLoad) leftBehind() *roomInstance {
	load.mu.Lock()
	defer load.mu.Unlock()
	return load.instance
}

// tookResidentVersions records write's versions, which this process has just made durable for its
// room outside the room itself, on the instances that have to take them in, and fences them there
// where fence says so (Service.fenceWrite): the one the load under way is about to leave behind
// (roomLoad), whose record is looked up once and takes them under one hold, and the resident one,
// fenced on the very cursor this advances. A document this process holds no room or load for takes
// nothing: the room that loads next reads the versions from the store.
func (s *Service) tookResidentVersions(write *liveWrite, fence bool) {
	if loading, ok := s.roomLoads.Load(write.artifactID); ok {
		load := loading.(*roomLoad)
		load.take(write.versions, fence)
		if fence {
			write.addFence(load)
		}
	}
	if cursor := s.cursorOf(s.srv.GetDoc(write.artifactID)); cursor != nil {
		if fence {
			cursor.fence(write.versions)
			write.addFence(cursor)
		}
		advanceRoomCursorThrough(cursor, write.versions)
	}
}

// keepInstance starts the bookkeeping of live, the document room's load read, and lists it for
// the instance's writes (instanceOf) while live is resident (listResident). The load is the first
// advance of the instance's cursor: the instance holds every durable update through the head that
// load read, and every version this process appended while it ran (roomLoad). The load's record
// goes with the document from here, as the listing does: until then take still reaches this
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
func (s *Service) keepInstance(room string, live *crdt.Doc, counted *residentLoad, retired map[crdt.ClientID]struct{}, deletes int64) *roomInstance {
	value, ok := s.roomLoads.Load(room)
	if !ok {
		// A room ygo loaded without reading the store through this service's persistence stands
		// at nothing, as a load that read an empty history does.
		value = s.beginRoomLoad(room)
	}
	load := value.(*roomLoad)
	instance := load.start(deletes)
	instance.resident, instance.retired = counted, retired
	listResident(&s.instances, live, instance)
	// The cleanup holds the service weakly because runtime.AddCleanup keeps a cleanup's closure
	// alive for as long as the object it is attached to, and the service reaches every resident
	// room document through ygo's room table (s.srv): a closure holding the service strongly
	// would be a cycle through live, which would then never be collected, and nor would anything
	// it holds. The rule covers the cleanup's argument alike, and the load reaches a document of
	// its own: through the instance it holds, the updates that instance has classified and not
	// yet stored, and the service and the room state each of their credits carries
	// (roomInstance.unstored, UpdateCredit.service, and UpdateCredit.state, whose
	// roomState.reservedFor is a *crdt.Doc). So the load is held weakly beside the service and
	// the argument is an empty struct, which reaches nothing. The nil checks skip the delete only
	// where the service or the load went first, and neither leaves anything to do: a service that
	// is gone has no map to delete from, and a load that is gone is one no entry of s.roomLoads
	// holds, since the map holds a load strongly for as long as the entry this cleanup would
	// delete exists - a load stored for the room since would not match CompareAndDelete anyway
	// (dispatch://INFRA-1085).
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

// cursorOf is live's roomCursor, nil for a document no room load listed.
func (s *Service) cursorOf(live *crdt.Doc) *roomCursor {
	if instance := s.instanceOf(live); instance != nil {
		return &instance.cursor
	}
	return nil
}

// roomCursor is which durable versions one instance of a room holds: every version through
// through - the head its load read, raised as the versions after it arrive - and the versions in
// above, each past through+1, that the instance holds with a gap below them. A version reaches it
// when that instance applied its update: a browser update its own append stored, each room update
// a flush of this process stored with it, a committed live write published into it, settlement's
// own repair, and another process's append its catch-up applied from the store
// (Service.catchUpRoom).
//
// Two processes serve one database, and a room resident in this one receives the other's appends
// only through catch-up, so between that append's commit and its catch-up the room is behind: its
// through is short of the head. Its own browsers' appends land at the head meanwhile, past the
// gap, and wait in above until the catch-up fills the gap and they fold into through, exactly as
// roomHold.since folds into roomHold.loaded. Every write that renders durable state from a room -
// a settlement's version and its ask reconciliation, an upload's or a conditional edit's version,
// a rebuild - is refused while through is not the durable head (the gate's appendDerived), because
// what it would write is rendered from a document missing that update.
type roomCursor struct {
	mu      sync.Mutex
	through int64
	above   []int64
	// unpublished is every version a committed live write of this process recorded on the cursor
	// before its commit (Ledger.takeRoomCursors) and has not yet sent the room's peers: until its
	// publish ends (unfence), no catch-up applies a stored row above the lowest of them
	// (belowFence), since the room would send that row first. deferred is set by a catch-up that
	// read such a row and left it (leftAboveFence), so the unfence that lifts the last of them asks
	// for the catch-up that takes it in.
	unpublished []int64
	deferred    bool
	// replaced is set once the gate admitted a browser's append from the instance on a stored
	// history replaced under it (storedHistoryHolds, markReplaced): no stored row at or below
	// through remains, so no catch-up fills the gap above it and the instance never stands at the
	// head again. closeTaken is set once an append stored that way has asked for the instance's
	// close (takeReplaced), so later ones do not ask again.
	replaced, closeTaken bool
	// refusalDropped is set once the instance holds an update the store never will: the append
	// gate refused it, for the document's delete or its closed issue, and the instance's
	// persistence dropped it (appendRoomTx, dropRefused), or ygo logged it unobserved, and the
	// room's drain fails the room over it (classifyDrained, dropRefused). Every later update of
	// the instance can build on that update, so from then on nothing of the instance is stored:
	// the gate refuses every run of it (gateAppend, errRoomDroppedRefusal), whichever path stores
	// the run - its persistence's batch, the bytes it parks, a writer's flush, the update a
	// write derives, a repair - since each reaches the gate with this cursor. A read of it that
	// comes before the gate only spares the gate its connection and lock (StoreUpdateStored,
	// storeParked), or chooses what a writer renders from, which the gate does not judge
	// (readFork, captureLiveTextAndAuthors, settlement.roomRefusedUpdate). The call whose append
	// set it starts the instance's close once it returns, not before (refuseDeletedDocumentAppend,
	// refuseClosedIssueAppend), and so does the writer that set it for an instance it found
	// outlived a delete (dropOutlivedInstance); the drain that set it for an unobserved commit
	// fails the room at once, and the failure's eviction closes it (failRoom). A room that loads
	// after it is a new instance, read from the store. It sits on the cursor, which is the
	// instance's, because every path that stores the instance's updates carries the cursor, where
	// some carry nothing else of it (a flush, a parked append).
	//
	// For a refusal it is set where the update is dropped, not where it is refused, and that is
	// what keeps the rule to updates that build on the dropped one. The closed issue's other
	// refusals drop nothing of the room's tree: a settlement's own flush that the gate refused
	// rolls back and leaves the update queued, and a commit's parked bytes are in no tree
	// (storeParked). After either the room's persistence still stores what the room took inside
	// the close margin, as the close's own flush does (issueCloseStarted, which they take, says
	// only that the close has started).
	// The append that drops the update sets it, under the document's advisory lock and before it
	// gives that lock back (appendRoomTx), and the update leaves the room's queue only when that
	// append's call returns (finishUpdateClass). A writer that reads the queue holds the same lock,
	// so it reads either before the append's gate has refused the update, which its own append's
	// gate then judges, or after the mark: it never finds the refused update still queued with no
	// mark, which its own append's gate - lifted by the restore or the reopen it may be part of -
	// would no longer refuse. The drain sets it for an unobserved commit under the room's deliver
	// and without that lock (classifyDrained): that commit is never queued, and the drain marks
	// the instance before it queues any later class of it, so no writer finds a later class of
	// the instance without the mark. For the document's delete the gate refuses a stale instance
	// by its count whatever this mark says (deletes), so a writer that finds an instance that
	// outlived the delete sets the mark itself where it chooses what to render from
	// (dropOutlivedInstance), and the choosers and the settlement's reads then treat it as one
	// that dropped an update.
	refusalDropped atomic.Bool
	// deletes is the count of the document's deletes (artifact_deletions.delete_count) as of the read the
	// instance's room load made of a live document (readLiveDeletes), set once when the instance
	// starts (roomLoad.start) and never changed. The document's count is raised by each delete
	// in the transaction that sets the mark and by nothing else, so a count in the row above this
	// one says a delete committed after the instance loaded: the instance was open when the
	// document was deleted, and it holds what its browsers typed while it was deleted, which no
	// restore makes safe to store. The gate refuses every run of such an instance
	// (gateAppend, outlivedDelete), the mark of the delete itself or not, so the refusal does not
	// depend on a close that may not have run, nor on the restore not having committed yet.
	deletes int64
}

// outlivedDelete reports whether the document has been deleted since the instance's room loaded,
// given deletes, the document's count as the row holds it now (appendGateRead.deletes): the
// instance recorded a lower one when it loaded (roomCursor.deletes). False for a nil cursor, which
// is an append no instance made.
func (cursor *roomCursor) outlivedDelete(deletes int64) bool {
	return cursor != nil && cursor.deletes < deletes
}

// dropRefused records that the instance holds an update the store never will (refusalDropped):
// its persistence is dropping an update of it the append gate refused, or its drain met a commit
// ygo logged unobserved. A nil cursor, an update no class was recorded for, records nothing:
// nothing says which instance took it. The room's append calls it holding the document's lock
// (appendRoomTx). The room's drain calls it under the room's deliver, without that lock, before
// it queues any later class of the instance (classifyDrained): the unobserved commit is never
// queued, so no writer finds a later class of the instance without the mark.
func (cursor *roomCursor) dropRefused() {
	if cursor != nil {
		cursor.refusalDropped.Store(true)
	}
}

// droppedRefusal reports whether the instance holds an update the store never will
// (refusalDropped): one the append gate refused, or one ygo logged unobserved. False for a nil
// cursor. The gate reads it for every run it judges (gateAppend).
func (cursor *roomCursor) droppedRefusal() bool {
	return cursor != nil && cursor.refusalDropped.Load()
}

// advanceRoomCursor records that cursor's room instance now holds the durable update stored at
// version. It is the one funnel every advance goes through, so the sites that have to advance a
// cursor are one grep away. They are every site that makes a version durable for a document a
// room of this process holds:
//
//   - the room's load, which starts the cursor at the head it read and the versions this process
//     appended while it ran (keepInstance, roomLoad);
//   - a room's batch of browser updates that committed, inside the lock it holds, for each
//     update its flush stored (PgVersioned.AppendRoomFlush), and an append of updates no class
//     holds (PgVersioned.AppendUpdatesWithCredit);
//   - a live write's commit, for the versions its publish is about to apply to the room
//     (Ledger.takeRoomCursors), and that publish itself (publishLiveUpdate), and a joined
//     transaction's commit for the room updates it flushed (Ledger.takeRoomCursors);
//   - a settlement's commit, for its repairs and the room updates it stored around them, its
//     superseded path included (commitSettlement);
//   - the block-id backfill's stamp, which commits through that same path (backfillBlockIDs);
//   - catch-up, for each stored row it applied (catchUpRoom).
//
// Only one of them records its version on a second instance as well: a live write's commit,
// which follows this call with Service.tookResidentVersions so the room its publish is about to
// reach - a room still loading, or one that replaced the write's fork - takes the version in
// (Ledger.takeRoomCursors). That is sound there because the publish then applies the update to
// that very room (publishLiveUpdate): the instance credited with the version ends up holding it.
//
// The repair appends - a settlement's and the backfill's - are the opposite case, and none of
// them calls tookResidentVersions. Their update is written into one room instance before it is
// stored (applySuppressed), and nothing replays it into a room that loaded since but catch-up: a
// room that read the store before the repair committed does not hold the repair, so this advance
// must reach the instance the repair was written into and no other. Crediting a room load in
// flight with the version would say a document holds an update it does not, so its catch-up would
// skip the row and the first derived write rendered from it would be written over text this
// process never saw. On this process no room loads across such an append: the writer holds the
// document's advisory lock from before it reads the room's queue until it commits, and a failed
// room's eviction compacts under that same lock, so the room that loads next reads the repair
// from the store and is born at the head
// (TestAFailedRoomsEvictionWaitsForTheStampsCommitAndReloadsIt). A room of the other process does
// stand behind the head across such an append and recovers through its catch-up
// (TestARoomBehindTheHeadKeepsWritingAndCatchesUp).
//
// A nil cursor is a document no room instance holds, whose writes no cursor gates.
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
	// Versions mostly arrive in ascending order, so the search lands at the end.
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

// advanceRoomCursorThrough advances cursor through versions, the run one transaction appended for
// its instance, ascending (RoomFlush.appended): a flush's room updates, the repairs stored between
// them and the transaction's own appends interleave by version, and a cursor advances only by the
// version that follows the one it stands at, so the instance takes them in that one order or
// stops where the run has a gap.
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

// fence records versions as unpublished (roomCursor.unpublished). A nil cursor holds nothing.
func (cursor *roomCursor) fence(versions []persistence.Version) {
	if cursor == nil {
		return
	}
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	cursor.unpublished = withVersions(cursor.unpublished, versions)
}

// unfence takes versions out of the unpublished ones, and reports whether a catch-up left a row
// above them that no fence now holds back: the caller asks for the catch-up that takes it in.
func (cursor *roomCursor) unfence(versions []persistence.Version) bool {
	if cursor == nil {
		return false
	}
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	cursor.unpublished = withoutVersions(cursor.unpublished, versions)
	if len(cursor.unpublished) > 0 || !cursor.deferred {
		return false
	}
	cursor.deferred = false
	return true
}

// belowFence is the highest version a catch-up may apply: one below the lowest unpublished
// version, or math.MaxInt64 with none.
func (cursor *roomCursor) belowFence() int64 {
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	if len(cursor.unpublished) == 0 {
		return math.MaxInt64
	}
	return cursor.unpublished[0] - 1
}

// leftAboveFence records that a catch-up left a row above the fence, for the unfence that lifts it
// to ask for it, and reports whether the fence is already gone: then nothing will ask, and the
// catch-up asks itself.
func (cursor *roomCursor) leftAboveFence() (lifted bool) {
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	if len(cursor.unpublished) == 0 {
		return true
	}
	cursor.deferred = true
	return false
}

// withVersions is sorted, a sorted set of versions, with versions added.
func withVersions(sorted []int64, versions []persistence.Version) []int64 {
	for _, version := range versions {
		if index, found := slices.BinarySearch(sorted, int64(version)); !found {
			sorted = slices.Insert(sorted, index, int64(version))
		}
	}
	return sorted
}

// withoutVersions is sorted, a sorted set of versions, with versions taken out.
func withoutVersions(sorted []int64, versions []persistence.Version) []int64 {
	for _, version := range versions {
		if index, found := slices.BinarySearch(sorted, int64(version)); found {
			sorted = slices.Delete(sorted, index, index+1)
		}
	}
	return sorted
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

// appendingCursor is the cursor the gate reads for an append to room: the calling transaction's
// own write to room when it has one, whose fork is what the write was made on; otherwise, for one
// of a flush's own appends, flush, the room instance its updates were made in with the versions
// the flush has appended folded in (RoomFlush); otherwise the cursor its caller marked the context
// with (withRoomCursor), with the versions the caller's transaction has appended for that instance
// folded in when it flushed the room (a settlement's repairs, storeRepair). A nil cursor is an
// append no cursor gates.
//
// flush is passed by the appends of a flush alone, and is the only way the room's own persistence
// worker reaches its flush here: its batch (appendRoomTx) passes the flush to the gate it reads in
// its first pipeline, since its transaction has no ledger. A joined transaction's flush appends
// pass it too (Service.flushThrough passes flush to the one append of the run it makes,
// AppendRoomUpdatesTx), but the write branch comes first: a live write's own flush
// (Ledger.flushThrough, from recordLiveOperation) is decided by the write, whose heldThrough folds
// the flushed versions in (withOwnAppends). The flush branch decides the flush appends of a
// transaction that holds no write of the room: a settlement's, a version's, the block-id
// backfill's. What the ledger lookup in the room-cursor branch is for is the transaction's other
// appends of that instance, the repairs storeRepair stores through AppendUpdateTx, which the
// flush's versions gate.
//
// A transaction's write decides for itself: a cold write, whose fork came from the store because
// no room of this process held the document or its room was behind (coldFork), carries no cursor
// and is not gated. The gate refuses a write rendered from a room behind the head, and a cold
// write renders from the store instead - it holds no room, its update commutes with whatever
// landed since its read, and the room that loads after its publish reads the store, which holds
// both by then.
//
// The gate takes the cursor its caller read here once it holds the document's advisory lock
// (gateAppend): a peer of the same room whose append committed under that lock has already
// advanced it, and an append that dropped a refused update under that lock has already marked the
// instance (droppedRefusal).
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
