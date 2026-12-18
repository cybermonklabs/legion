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
// would apply one row twice. Lock order: the document's advisory lock (only a caller that already
// holds it, a settlement), then catchUp, then the room's state.mu; the catch-up itself never takes
// the advisory lock.
//
// unstored is every update made in this instance that only the room holds - a browser's, or a
// service repair the room's persistence stores - from the moment the room's update observer
// classified it until its append has returned, in the order the room committed them (the update
// log's order, which the observer classifies in). A room query of another process reads them to
// answer what this room holds and the store may not (unstoredShare). unstoredMu guards it alone.
type roomInstance struct {
	hold   roomHold
	cursor roomCursor
	// committed is the room head contract's kept value (RoomHead, Service.ResidentRoomHead): the
	// greatest (generation, head) pair this process has seen a committed transaction leave on the
	// document's room state row, set at the load and raised by each head notification carrying a
	// generation and by each catch-up's read (roomHeadWatermark). It is kept apart from the
	// cursor, which is where this instance's document stands rather than where the store does.
	committed roomHeadWatermark
	catchUp   sync.Mutex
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

// roomLoad is one room load's record of the durable history behind the room it loads, kept from
// before the load reads the store (servicePersistenceAdapter.LoadDoc) until the instance that
// load leaves behind stands in its place (keepInstance, which onLoadDocument calls on the same
// goroutine, ygo's loadRoom). ygo publishes no document for a room while it loads (Server.GetDoc
// reports a loading room as absent), so a version this process appends in that window reaches no
// instance of its own: it reaches this instead (took), and the instance takes it in with the head
// the load read. Without that the fresh room would stand at the head of the read alone while the
// store stood one past it, and the gate would refuse its every durable write until it reloaded -
// a room born behind, which no reload is guaranteed to fix, since the next load can lose the same
// race.
type roomLoad struct {
	mu   sync.Mutex
	head int64
	// generation is the history generation the load's read saw beside that head (StoredLoad),
	// which the instance this load leaves behind records on its cursor and every decision taken
	// under the document's advisory lock compares with the stored row's (roomCursor).
	generation int64
	// state is the durable state the load read (read), until the room's load hook takes it
	// (takeState, takeLoadedState) and decodes it itself (bootstrapLoadedState) rather than ygo:
	// nil once taken, and for a load that read an empty history.
	state []byte
	// guarded is restored only in OnRoomReady, after persistence and relay observers exist.
	guarded []byte
	// appended are the versions took recorded before the instance existed and a commit has
	// landed, folded into its cursor when the instance exists (start). reserved are the versions
	// took recorded that no commit has answered for yet, kept apart from appended because the
	// transaction that is about to store them can still fail: start carries them onto the new
	// instance as its in-flight versions, and land or drop takes each off (roomCursor). instance
	// is that instance, which took, land and drop reach directly from then on.
	appended []int64
	reserved []int64
	instance *roomInstance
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
// loads holds every update through; its generation, the history generation that read saw beside
// that head (StoredLoad); its update, the state through that head, which the room's load applies
// next (takeState); and its guarded bytes, which the room restores once it is ready
// (takeGuarded). rendered is what a document socket's admission read and rendered of that state,
// when the load took that socket's preload, zero when the load read the store itself (takeLoaded).
// The head and the generation are of one read, so the room this load leaves behind stands on one
// history.
func (load *roomLoad) read(loaded guardedLoadResult, rendered admissionRendering) {
	load.mu.Lock()
	defer load.mu.Unlock()
	load.head, load.generation = int64(loaded.Version), loaded.Generation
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

// took records versions, which this process is about to make durable for the room while its load
// runs, as in flight: on the load until the instance exists, and on that instance's cursor after
// (start). The commit that stores them lands them, and one that failed drops them (resolve).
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

// resolve takes versions, which the commit that recorded them has answered for, off the
// reservations took left: stored, which that commit made durable, join the versions the instance
// this load leaves behind holds, and the rest, which it never stored, join nothing - the room
// this load leaves behind never holds them. It resolves them on the instance where one exists by
// now, which it reaches through that instance's cursor, and on the load's record otherwise,
// where the stored ones join appended for start to fold in.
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

// dropReservedLocked takes version off the load's reservations and reports whether it held one:
// a version landed or dropped twice is taken off once. Its caller holds the load's mu.
func (load *roomLoad) dropReservedLocked(version int64) bool {
	at := slices.Index(load.reserved, version)
	if at < 0 {
		return false
	}
	load.reserved = slices.Delete(load.reserved, at, at+1)
	return true
}

// start is the instance this load leaves behind: it stands at the head the load read, at the
// history generation that read saw, with every version took recorded and a commit landed since
// folded in, in order and only where each follows the one before, as every advance of a cursor is
// (advanceRoomCursor), and with the reservations no commit has answered for yet in flight on its
// cursor. It records deletes, the document's count of deletes as the load read it from a live row
// (readLiveDeletes), which the gate holds every run of the instance to
// (roomCursor.outlivedDelete). The generation is set here and never moves: an instance stands on
// the history it loaded, and a stored history at a higher generation is one it can only be closed
// and loaded again for (historyReplaced). The load holds the instance from here, so a version
// appended before ygo publishes the loaded room still reaches it.
//
// The pair the load read is also the instance's kept room head, the committed value the contract
// answers for a resident room (roomHeadWatermark): the read was of one snapshot of the stored
// history and its room state row, so nothing it names is ahead of that row, and every commit
// since raises it through the document's head notification or a catch-up's read.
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

// tookResidentVersions records versions, which this process is about to make durable for room
// outside the room itself, as in flight on the instance that has to take them in: the resident
// one, or the one the load under way is about to leave behind (roomLoad). It answers the runs it
// recorded, which its caller's commit lands or drops (inFlightRun). A document this process holds
// no room or load for takes nothing: the room that loads next reads the versions from the store.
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

// residentCursorResolved waits until the cursor of the instance resident for room holds no
// in-flight version (roomCursor.resolved), for a decision taken under the document's advisory
// lock that reads that instance before it has a transaction's own write or flush of it: a
// version's capture of the room it versions (captureLiveTextAndAuthors) and a live write's
// lookup of the room it forks from (roomToForkFrom), which read the instance's mark
// (roomCursor.dropRefused) as well as its cursor. A document no room of this process holds waits
// for nothing.
func (s *Service) residentCursorResolved(ctx context.Context, room string) error {
	live := s.srv.GetDoc(room)
	if live == nil {
		return nil
	}
	return s.cursorOf(live).resolved(ctx)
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
	// generation is the history generation the instance's load read beside its head (StoredLoad,
	// roomLoad.start), 0 for a document with no room state row. It is set where the cursor is
	// made and never written again, so every reader reads it without the mutex: an instance
	// stands on the history it loaded, and a prune, a rebuild or a history delete raises the row's
	// generation past it. A decision taken under the document's advisory lock compares it with
	// the generation the stored history holds now, beside the bounds (historyReplaced): the
	// bounds cannot tell a history replaced at a head the room's own cursor reuses, and the
	// generation can.
	generation int64

	mu      sync.Mutex
	through int64
	above   []int64
	// inFlight are the versions a writer of this instance has recorded before its commit and
	// neither landed nor dropped (recordInFlight): the run one transaction is about to make
	// durable, which the instance does not hold yet and may never hold - the commit can fail, and
	// another process can then store its own update at that number. They are kept apart from
	// above, which is what the instance holds: a decision taken under the document's advisory
	// lock waits for them (resolved) and then reads through and above alone (heldThrough, held),
	// a catch-up reads those two without waiting and so applies the stored row at an in-flight
	// version, whoever wrote it, and a read that takes no lock reads them without waiting too.
	inFlight []int64
	// waiting counts the resolution waiters inside resolved, and settled is the signal each of
	// them waits on, woken by the land or the drop that empties inFlight (wakeSignal). A waiter
	// holds no mutex of the cursor while it waits, so the owner of the in-flight versions needs
	// nothing of it to resolve them.
	waiting int
	settled wakeSignal
	// replaced is set once the gate admitted a browser's append from the instance on a stored
	// history replaced under it (storedHistoryHolds, markReplaced): no stored row at or below
	// through remains, so no catch-up fills the gap above it and the instance never stands at the
	// head again. closeTaken is set once an append stored that way has asked for the instance's
	// close (takeReplaced), so later ones do not ask again.
	replaced, closeTaken bool
	// refusalDropped is set once the instance's persistence has dropped an update of it that the
	// append gate refused, for the document's delete or its closed issue (appendRoomTx,
	// dropRefused). The instance holds that update and the store never will, and every later
	// update of the instance can build on it, so from then on nothing of the instance is stored:
	// the gate refuses every run of it (gateAppend, errRoomDroppedRefusal), whichever path stores
	// the run - its persistence's batch, the bytes it parks, a writer's flush, the update a
	// write derives, a repair - since each reaches the gate with this cursor. A read of it that
	// comes before the gate only spares the gate its connection and lock (StoreUpdateStored,
	// storeParked), or chooses what a writer renders from, which the gate does not judge
	// (readFork, captureLiveTextAndAuthors, settlement.roomRefusedUpdate). The call whose append
	// set it starts the instance's close once it returns, not before (refuseDeletedDocumentAppend,
	// refuseClosedIssueAppend), and so does the writer that set it for an instance it found
	// outlived a delete (dropOutlivedInstance); a room that loads after it is a new instance, read
	// from the store. It sits on the cursor, which is the instance's, because every path that
	// stores the instance's updates carries the cursor, where some carry nothing else of it (a
	// flush, a parked append).
	//
	// It is set where the update is dropped, not where it is refused, and that is what keeps the
	// rule to updates that build on the dropped one. The closed issue's other refusals drop nothing
	// of the room's tree: a settlement's own flush that the gate refused rolls back and leaves the
	// update queued, and a commit's parked bytes are in no tree (storeParked). After either the
	// room's persistence still stores what the room took inside the close margin, as the close's
	// own flush does (issueCloseStarted, which they take, says only that the close has started).
	// The append that drops the update sets it before a writer that takes the document's advisory
	// lock after that append can read it: under the lock for a run the gate refused, and for a run
	// the gate cut the update from, after its commit and before that run's versions land, which
	// such a writer waits for (appendRoomTx, roomCursor.resolved). The update leaves the room's
	// queue only when that append's call returns (finishUpdateClass). A writer that reads the
	// queue holds the same lock, so it reads either before the append's gate has refused the
	// update, which its own append's gate then judges, or after the mark: it never finds the
	// refused update still queued with no mark, which its own append's gate - lifted by the
	// restore or the reopen it may be part of - would no longer refuse. For the document's delete
	// the gate refuses a stale instance by its count whatever this mark says (deletes), so a
	// writer that finds an instance that outlived the delete sets the mark itself where it chooses
	// what to render from (dropOutlivedInstance), and the choosers and the settlement's reads then
	// treat it as one that dropped an update.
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

// dropRefused records that the instance's persistence is dropping an update of it the append
// gate refused (refusalDropped). A nil cursor, an update no class was recorded for, records
// nothing: nothing says which instance took it. The room's append calls it holding the
// document's lock for a run the gate refused, and, for a run the gate cut the caller's update
// from, once its commit has answered and before the run lands (appendRoomTx): a reader under
// that lock reads the mark once the cursor holds no in-flight version (roomCursor.resolved).
func (cursor *roomCursor) dropRefused() {
	if cursor != nil {
		cursor.refusalDropped.Store(true)
	}
}

// droppedRefusal reports whether the instance has dropped an update the append gate refused
// (refusalDropped), false for a nil cursor. The gate reads it for every run it judges
// (gateAppend).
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
//   - every writer whose commit lands a run it recorded in flight first, through landInFlight,
//     which advances by each version it lands: a room's batch of browser updates and an append
//     of updates no class holds (appendRoomTx), a live write's commit and a joined transaction's
//     commit for the room updates it flushed (Ledger.takeRoomCursors), a settlement's commit for
//     its repairs and the room updates it stored around them, its superseded path included
//     (commitSettlement), and the block-id backfill's stamp, which commits through that same
//     path (backfillBlockIDs);
//   - a published live write, for the version it applies to the room (publishLiveUpdate);
//   - catch-up, for each stored row it applied (catchUpRoom).
//
// Only one writer records its versions on a second instance as well: a live write's commit,
// which records them through Service.tookResidentVersions so the room its publish is about to
// reach - a room still loading, or one that replaced the write's fork - takes them in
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
	cursor.advanceLocked(int64(version))
}

// advanceLocked is advanceRoomCursor for a caller holding the cursor's mu: the landing of an
// in-flight run takes the versions off inFlight and advances by each under one hold of it, so no
// waiter it wakes can read a cursor that has resolved a version and not taken it in.
func (cursor *roomCursor) advanceLocked(at int64) {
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

// recordInFlight records versions, the run one transaction is about to commit for cursor's room
// instance, as in flight on it: from here until that commit answers, a decision taken under the
// document's advisory lock waits rather than reading the cursor (resolved), because the run is
// neither held by the room nor, until the commit, held by the store. Its caller records them
// under that same lock, after its own locked reads, and lands or drops them as the commit
// answers: appendRoomTx for a room's own batch, Ledger.takeRoomCursors for a live write and the
// room updates a transaction flushed, and commitSettlement for a settlement's.
//
// A version already in flight is recorded once: a live write's commit records its versions on the
// instance it wrote and again on the instance its publish will reach (tookResidentVersions),
// which are one and the same for a warm write.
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

// recordInFlightRun records versions in flight on cursor (recordInFlight) and keeps the run in
// runs, which the transaction about to commit them lands or drops as a whole
// (resolveInFlightRuns). A nil cursor, a document no room instance holds, and an empty run
// record nothing and keep no run.
func recordInFlightRun(runs []inFlightRun, cursor *roomCursor, versions []persistence.Version) []inFlightRun {
	if cursor == nil || len(versions) == 0 {
		return runs
	}
	recordInFlight(cursor, versions)
	return append(runs, inFlightRun{cursor: cursor, versions: versions})
}

// landInFlight takes versions, which the commit that recorded them in flight has made durable,
// off cursor's in-flight versions and advances the cursor by each (advanceRoomCursor), under one
// hold of the cursor's mu, and wakes the resolution waiters once none is left.
func landInFlight(cursor *roomCursor, versions []persistence.Version) {
	resolveInFlight(cursor, versions, true)
}

// dropInFlight takes versions, which the commit that recorded them in flight did not store, off
// cursor's in-flight versions without advancing it, and wakes the resolution waiters once none is
// left: the room never held them, and another process's update can stand at those numbers.
func dropInFlight(cursor *roomCursor, versions []persistence.Version) {
	resolveInFlight(cursor, versions, false)
}

// resolveInFlight is landInFlight and dropInFlight. It takes the run off the in-flight versions
// from its back, so each deletion moves only what stands above the run rather than the rest of
// the run itself, and advances by the landed versions after, in the order they were appended in.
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

// inFlightRun is one run of versions recorded in flight on one holder: a room instance's cursor,
// or the record of a room still loading (roomLoad), whose reservations the instance that load
// leaves behind takes over (roomLoad.start). A transaction that recorded runs lands them all when
// its commit returns without error and drops them all otherwise.
type inFlightRun struct {
	cursor   *roomCursor
	load     *roomLoad
	versions []persistence.Version
}

// resolveInFlightRuns resolves each run the transaction that recorded it answers for: landed,
// which its commit has made durable, or dropped, which it did not store.
func resolveInFlightRuns(runs []inFlightRun, stored bool) {
	for _, run := range runs {
		if run.load != nil {
			run.load.resolve(run.versions, stored)
			continue
		}
		resolveInFlight(run.cursor, run.versions, stored)
	}
}

// resolved waits until cursor holds no in-flight version, under ctx, and is what a decision taken
// under the document's advisory lock calls before it reads the cursor. The lock passes on at the
// commit that makes such a run durable, so the writer queued on it can take the lock while the
// run's versions are still in flight: an unresolved version is no proof that the room holds the
// update the store holds at that number, and a reader that trusted one could version a document
// missing another process's edit. The wait ends with the commit's round trip, as the wait on the
// session lock the writers held before this build did.
//
// It holds the cursor's mu only to read the in-flight versions and to take a place in the queue,
// never while it waits, and the owner of those versions needs no lock a waiter holds to land or
// drop them: it holds the document's advisory lock until its commit, so no waiter can be inside
// the state lock that owner takes around it (commitConsuming, appendRoomTx). A nil cursor, a
// document no room instance holds, waits for nothing.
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

// endWait takes one resolution waiter out of the count resolutionWaiters answers.
func (cursor *roomCursor) endWait() {
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	cursor.waiting--
}

// resolutionWaiters is how many callers wait inside resolved for cursor's in-flight versions to
// land or drop. Tests read it to hold the window after a commit open while a writer that took the
// document's lock waits in it.
func (cursor *roomCursor) resolutionWaiters() int {
	if cursor == nil {
		return 0
	}
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	return cursor.waiting
}

// heldThrough is the version cursor's instance holds every durable update through: the committed
// run, which counts no version another writer has in flight (recordInFlight).
func (cursor *roomCursor) heldThrough() int64 {
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	return cursor.through
}

// held is the committed run cursor's instance holds: every version through through, and the
// versions above it past a gap. It names no in-flight version, so a catch-up reading it applies
// the stored row at such a version rather than skipping it (catchUpRoom).
func (cursor *roomCursor) held() (through int64, above []int64) {
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	return cursor.through, slices.Clone(cursor.above)
}

// historyGeneration is the history generation cursor's instance loaded. It takes no mutex: the
// generation is set where the cursor is made and never written again (roomCursor).
func (cursor *roomCursor) historyGeneration() int64 {
	return cursor.generation
}

// standOf is where c stands against its document's stored history: the committed run it holds
// every update through and the history generation the room instance loaded, the pair every
// decision taken under the document's advisory lock compares with one read of that history
// (historyReplaced). The caller has waited for the in-flight versions first (resolved).
func standOf(c documentCursor) roomStand {
	return roomStand{through: c.heldThrough(), generation: c.historyGeneration()}
}

// stand is standOf for cursor's own instance.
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
// The gate takes the cursor its caller read here once it holds the document's advisory lock and
// the cursor holds no in-flight version (resolvedAppendingCursor, gateAppend): a peer of the same
// room whose append committed under that lock has landed its versions on it by then, and an
// append that dropped a refused update under that lock has already marked the instance
// (droppedRefusal).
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

// roomStand is where a room instance stands against its document's stored history: through, the
// version it holds every update through, and generation, the history generation its load read.
// Every decision taken under the document's advisory lock compares the pair with one read of the
// stored history - the bounds and the row's generation - rather than the head alone
// (historyReplaced, appendGateRead).
type roomStand struct {
	through    int64
	generation int64
}

// resolvedAppendingCursor is appendingCursor once that cursor holds no in-flight version
// (roomCursor.resolved): the cursor an append made under ctx hands its gate (gateAppend), nil
// when no cursor gates the append. Its caller reads it once it holds the document's advisory
// lock. The lock passes on at a writer's commit, so the run a peer of the same room is storing
// can still be unresolved when this append takes the lock, and the gate reads the committed run
// alone (standOf).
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
