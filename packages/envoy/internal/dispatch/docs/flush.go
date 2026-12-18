package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A room's updates are stored in the order the room committed them. The room's commit note gives
// each commit its position in the room instance under the document's lock (roomRendering.seq,
// commitNote), its drains deliver each with that position (documentUpdateClass.seq), and every
// durable writer of the room stores,
// under the document's advisory lock and before an append of its own, every update of the
// instance through the position it read the room at that no writer has stored yet (flushThrough).
// The room's own persistence is one such writer, through the position its batch takes, its own
// update's at least (roomBatchThrough, StoreUpdateStored), so the order ygo hands it updates in
// never decides the stored order.

// roomPoint is an exact position in one room instance's commits: cursor names the instance (its
// roomCursor), and seq is the position of the last commit a read of it holds (readPoint). The zero
// point is a read of a document with no room instance, which has nothing unstored.
type roomPoint struct {
	cursor *roomCursor
	seq    uint64
}

// atPoint reads live, the room document resident for room, as of an exact commit position: take
// runs inside one live-document read (crdt.Doc.View), with point.seq read from the room's rendering
// state in that same read, so what take reads and point are of one commit. After the read returns,
// atPoint drains the room's update log under deliver so every class through point.seq is queued
// before any caller's flushThrough. Entries the drain handed over beyond point.seq - commits that
// landed after the read - have their settlements armed as their own observers would
// (armDrainedSettle), and atPoint answers settles for entries through point.seq alone, without
// arming them: each read above it does what it must with settles, since a settlement's own read
// may arm none (treePoint).
//
// A document whose load listed no rendering state is read under View at position 0 with nothing
// known of it beyond the state. The caller holds no state lock and is not inside a Yjs transaction
// on live.
func (s *Service) atPoint(room string, live *crdt.Doc, take func(point roomPoint, view *crdt.ApplyView)) (point roomPoint, read pointRead, settles bool, err error) {
	if live == nil {
		return roomPoint{}, pointRead{}, false, errDocUnloaded
	}
	point = roomPoint{cursor: s.cursorOf(live)}
	rendering := s.renderingOf(live)
	if rendering == nil {
		live.View(func(view *crdt.ApplyView) {
			take(point, view)
		})
		return point, pointRead{}, false, nil
	}
	live.View(func(view *crdt.ApplyView) {
		point.seq = rendering.seq
		read.mark = forkReadMark{roomPoint: point}
		if rendering.rendering != nil {
			read.markdown = &rendering.rendering.markdown
		}
		take(point, view)
	})
	if hook := s.commitHooks.beforeReadPointDrain.Load(); hook != nil {
		(*hook)(room)
	}
	_, before, after := rendering.drain(point.seq)
	s.armDrainedSettle(room, after)
	return point, read, before.settles, nil
}

// readPoint is live, the room document resident for room, as of an exact commit position: its
// state encoded inside one live-document read (ApplyView.EncodeStateAsUpdateV1), the position it
// holds every update through, and what the room knows of that state beyond the state itself
// (atPoint, pointRead). The updates the drain delivered arm the room's settlement, as their
// update observers would have.
func (s *Service) readPoint(room string, live *crdt.Doc) ([]byte, roomPoint, pointRead, error) {
	var encoded []byte
	point, read, settles, err := s.atPoint(room, live, func(_ roomPoint, view *crdt.ApplyView) {
		encoded = view.EncodeStateAsUpdateV1()
	})
	if settles {
		s.scheduleSettle(room)
	}
	if err != nil {
		return nil, roomPoint{}, pointRead{}, err
	}
	return encoded, point, read, nil
}

// forkPoint is live, the room document resident for room, forked for a write whose items client
// authors (warmFork, rebuildFork): live cloned inside one live-document read (ApplyView.Clone) at
// an exact commit position, with that position and what the room knows of the state it cloned
// (atPoint, pointRead), whose mark it completes with whether the room held a pending delete
// range there (forkReadMark.noPendingDeletes), read on the private fork itself once it is made:
// the fork carries the room's pending queue, so that read takes no lock of the room's. The drain,
// what it delivers and what it arms are the read point's.
//
// The clone is the document a decode of the room's state builds - byte for byte in its encoding,
// its state vector and its delete set (ApplyView.Clone), since nothing encodes or decodes the
// state - and is built with the options that decode uses (forkOptions), so the two cannot drift.
//
// at, when it is not nil, is the point the room must still stand at (rebuildFork): a read that
// finds the room at another point copies nothing and answers errForkReleased. The caller holds no
// state lock and is not inside a Yjs transaction on live.
func (s *Service) forkPoint(room string, live *crdt.Doc, client crdt.ClientID, at *roomPoint) (*crdt.Doc, roomPoint, pointRead, error) {
	var fork *crdt.Doc
	point, read, settles, err := s.atPoint(room, live, func(point roomPoint, view *crdt.ApplyView) {
		if at != nil && *at != point {
			return
		}
		if hook := s.commitHooks.afterForkPointPosition.Load(); hook != nil {
			(*hook)(room)
		}
		fork = view.Clone(forkOptions(client)...)
	})
	if settles {
		s.scheduleSettle(room)
	}
	switch {
	case err != nil:
		return nil, roomPoint{}, pointRead{}, err
	case at != nil && *at != point:
		return nil, roomPoint{}, pointRead{}, errForkReleased
	}
	read.mark.noPendingDeletes = fork.PendingStats().DeleteRanges == 0
	return fork, point, read, nil
}

// treePoint is the tree live, the room document resident for room, holds as of an exact commit
// position (readSettlementTree): an owned tree read inside one live-document read
// (pmdoc.ReadOwnedInView) and validated once the read returns (pmdoc.ValidateReadDocument,
// documentSchemaError), with the position it was read at (atPoint).
//
// It arms no settlement for the updates through point.seq that its drain delivered and reports
// instead whether any is one a settlement follows: the settlement reading them is the one they
// would arm, and arming another moves the room's generation under it, which ends it as superseded.
// Commits past point.seq that its drain delivered have their settlements armed by atPoint. It
// reports settles whether or not the tree could be read, so its caller arms what the drain
// classified exactly where a caller of readPoint would. The caller holds no state lock and is not
// inside a Yjs transaction on live.
func (s *Service) treePoint(room string, live *crdt.Doc) (*pmdoc.Node, roomPoint, bool, error) {
	if live == nil {
		return nil, roomPoint{}, false, errDocUnloaded
	}
	fragment := s.fragmentOf(live)
	var snapshot *pmdoc.Node
	var readErr error
	point, _, settles, err := s.atPoint(room, live, func(_ roomPoint, view *crdt.ApplyView) {
		snapshot, readErr = pmdoc.ReadOwnedInView(view, fragment)
	})
	if err != nil {
		return nil, roomPoint{}, settles, err
	}
	valid, validErr := validOwnedTree(snapshot, readErr)
	if validErr != nil {
		return nil, point, settles, validErr
	}
	return valid.Node(), point, settles, nil
}

// stateTree is the tree of state, a room's state as a read point copied it (readPoint): a
// version's capture of the room it versions.
func stateTree(state []byte) (*pmdoc.Node, error) {
	doc := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(doc, state, nil); err != nil {
		return nil, fmt.Errorf("decode the room's read state: %w", err)
	}
	return treeOf(doc)
}

// committedSince reports whether live, the room document resident for room, has committed anything
// since point, an earlier read point of it (readPoint). It reads the position inside one live-document
// read and drains the room's log as readPoint does, delivering what it drains, but copies nothing,
// so a reader that needs the room's state only when the room has moved pays for the copy only then.
// A point of another room instance, or of none, is one the room has moved past, and so is any point
// of a room whose load listed no rendering state, which cannot say. The caller holds no state lock
// and is not inside a Yjs transaction on live.
func (s *Service) committedSince(room string, live *crdt.Doc, point roomPoint) bool {
	if point.cursor == nil || point.cursor != s.cursorOf(live) {
		return true
	}
	rendering := s.renderingOf(live)
	if rendering == nil {
		return true
	}
	seq := rendering.position(live)
	s.deliverRoom(room, rendering)
	return seq != point.seq
}

// RoomFlush is what one transaction stored of one room instance - a joined transaction's
// flushThrough calls, or a room's own batch (appendRoomTx, through flushRun) - the one
// cursor names: the classes, in commit order, with the version each was appended at, the class it
// was stored with (changed) and the credit its append took (credits; storedClasses). repairs are
// the versions of the repairs a settlement wrote into the instance and stored between its flushes
// (storeRepair). state is the record whose queue the classes were last taken from, which a joined
// transaction's commit holds locked while it commits and marks them (commitConsuming). through is
// the highest cutoff flushRun has read the room's queue through for this flush, set before any of
// that run is written. cut is, for a room's own batch that committed (appendRoomTx), the classes
// of its run the closed issue's gate cut (gateAppend), left queued and unstored. caller is, for a
// room's own batch, the class of the update whose call runs it (StoreUpdateStored): the update
// that call drops when the gate refuses the run or cuts caller from it, in which case appendRoomTx
// marks the room's instance (roomCursor.dropRefused) before a writer that takes the document's
// lock next can meet the gate: a refusal while the batch's transaction still holds that lock, a
// cut before the committed run lands (roomCursor.resolved). A joined transaction's flush has
// none. service is the service the flushed room belongs to, which the store calls back into to
// run the flush (AppendRoomFlush).
//
// It crosses VersionedStore, which a test store outside this package wraps, so it is exported
// with its fields unexported: such a store can only pass it on, as it can an UpdateCredit.
type RoomFlush struct {
	service  *Service
	room     string
	cursor   *roomCursor
	state    *roomState
	through  uint64
	classes  []*queuedClass
	versions []persistence.Version
	changed  []bool
	credits  []*UpdateCredit
	repairs  []persistence.Version
	cut      []*queuedClass
	caller   *queuedClass
}

// appended is the run of versions one transaction appended for the instance, ascending: the room
// updates the flush stored, the repairs it stored between them, and own, the versions the caller
// appended for that same instance itself - a write's of this transaction (withOwnAppends,
// takeRoomCursors). It is the one fold of the two, which every reader of what a transaction
// appended for one room instance takes. A nil flush stored none of them, so the run is own alone.
func (f *RoomFlush) appended(own []persistence.Version) []persistence.Version {
	if f == nil || (len(f.versions) == 0 && len(f.repairs) == 0) {
		return own
	}
	if len(f.repairs) == 0 && len(own) == 0 {
		return f.versions
	}
	appended := slices.Concat(f.versions, f.repairs, own)
	slices.Sort(appended)
	return appended
}

func (f *RoomFlush) heldThrough() int64 {
	return foldAppended(f.cursor.heldThrough(), f.appended(nil))
}

// historyGeneration is the history generation the instance this flush stores of loaded: a flush
// appends versions, never a generation, so it is the instance's own (roomCursor).
func (f *RoomFlush) historyGeneration() int64 {
	return f.cursor.historyGeneration()
}

// resolved waits for the in-flight versions of the instance this flush stores of: the versions
// the flush has appended itself are the caller's own transaction's, which no commit has answered
// for either, and the gate counts them through heldThrough rather than waiting for them.
func (f *RoomFlush) resolved(ctx context.Context) error {
	return f.cursor.resolved(ctx)
}

// droppedRefusal is the mark of the room instance the flush stored from (roomCursor.refusalDropped).
func (f *RoomFlush) droppedRefusal() bool {
	return f.cursor.droppedRefusal()
}

// outlivedDelete is whether the document has been deleted since the room instance the flush
// stored from loaded (roomCursor.outlivedDelete).
func (f *RoomFlush) outlivedDelete(deletes int64) bool {
	return f.cursor.outlivedDelete(deletes)
}

// storedContentChange reports whether f stored an update as a change to the document's content,
// for which a settlement is owed, whether or not the room's shadow measured it again. A nil flush
// stored nothing.
func (f *RoomFlush) storedContentChange() bool {
	return f != nil && slices.Contains(f.changed, true)
}

// foldAppended folds into base, the version a document stands at, each of versions, ascending,
// that follows it: the run of versions one transaction appended past it.
func foldAppended(base int64, versions []persistence.Version) int64 {
	for _, version := range versions {
		if int64(version) == base+1 {
			base++
		}
	}
	return base
}

// flushThrough stores, in tx, every update of flush's room instance that its update observer
// recorded at a commit position through `through` and no writer has stored yet: in commit order,
// each with its class and its credit (storedClasses: the ones its observer recorded, or for a
// browser update stored after a live write it was measured without, the ones the room's shadow
// measures), as the one insert statement of one row per update that every append of a room writes
// (AppendRoomUpdatesTx, appendWrites, whose UpdateCredit.take writes each credit's authors), gated
// on that instance's cursor as any append of the room is (appendingCursor). It stores the run
// whole or fails: the gate cuts a browser's run at the first update its document's closed issue
// no longer admits and stores the prefix before it (gateAppend), and a flush the gate cut that
// way answers ErrIssueClosed and records nothing on flush, so the transaction that joined this
// flush rolls back and stores nothing of the run - neither the prefix nor the writer's own
// update, which it would otherwise derive from a room state holding a keystroke the store
// refused. The prefix rule is the room's own batch path's (appendRoomTx, RoomFlush.cut).
// A run this stores whole is recorded on flush, and the transaction's commit marks those classes
// stored and lands their credits (markStored); a transaction that rolls back marks nothing.
//
// Every flush runs in a transaction that already holds the room's advisory lock, taken before
// the head it is gated on was read: the room's own persistence worker takes it in the pipeline
// that begins its transaction (AppendRoomFlush, appendRoomTx), and every caller of
// Ledger.flushThrough took the same lock in the same transaction - a live write's one read of
// the document (readFork, historyHeadUnderDocumentLock), a version capture's
// (captureLiveTextAndAuthors) and the write's own (captureWrite, through its read), a
// settlement's (lockSettlementCursor) and the block-id backfill's (lockDocumentRoom), which a
// repair's flush runs under too (storeRepair). So the append this makes takes no lock of its
// own: a second acquisition would cost a round trip and grant what the caller holds
// (appendUpdatesTx). The caller calls this before its own append.
// The classes are read under that lock, and every writer holds its room's state from before the
// commit that stores its run until it has marked that run stored, so a writer that takes the
// document's lock the instant a commit drops it reads the room's queue only once the run it
// committed is marked and no update is stored twice (appendRoomTx, commitConsuming). Every class
// is measured before the append: it renders and decodes nothing between the read of the room's
// queue and the write, so the flush is the lock, that read, the measures, and one statement.
//
// A flush of an instance that has dropped an update the gate refused stores nothing: the gate
// refuses its run and the flush answers errRoomDroppedRefusal (gateAppend,
// roomCursor.refusalDropped), as it does every other append of that instance in the transaction.
// The room's state the transaction read holds that update, which the store never will, so neither
// the instance's queued updates nor the transaction's own write rendered from that state may be
// stored. The writers that read a room fork such an instance from the store instead (readFork,
// captureLiveTextAndAuthors) and a settlement ends on it (settlement.roomRefusedUpdate), so this
// answer is for a transaction that read the room before the instance's persistence marked it.
func (s *Service) flushThrough(ctx context.Context, tx pgx.Tx, flush *RoomFlush, through uint64) error {
	updates, taking := s.flushRun(flush, through)
	if len(updates) == 0 {
		return nil
	}
	first, stored, err := s.persistence.AppendRoomUpdatesTx(ctx, tx, flush.room, flush, updates)
	if err != nil {
		return s.askCatchUpOn(flush.room, err, ErrRoomBehindHead)
	}
	if stored < len(updates) {
		return fmt.Errorf("%w: room %s's document belongs to a closed issue, which refused %d of the %d updates this transaction flushed",
			ErrIssueClosed, flush.room, len(updates)-stored, len(updates))
	}
	flush.appendedRun(taking, updates, first)
	return nil
}

// flushRun is the run a flush of flush's room instance through `through` stores, read under the
// room's state lock: the classes its update observer recorded at a commit position through that
// one which no writer has stored yet and this flush has not stored already, in commit order, and
// the updates they are stored as - each class's bytes with the content class and credit its
// append takes (storedClasses). It records on flush the record it read the queue from and how far
// the flush has stored, whether or not it took anything. It judges nothing: the gate, which the
// run's append meets under the document's lock, refuses the run of an instance that has dropped an
// update it refused (gateAppend, roomCursor.refusalDropped).
func (s *Service) flushRun(flush *RoomFlush, through uint64) ([]BrowserUpdate, []*queuedClass) {
	state := s.lockExistingState(flush.room)
	if state == nil {
		return nil, nil
	}
	var taking []*queuedClass
	for _, class := range state.updateClasses {
		if class.cursor != flush.cursor || !class.durable || class.seq > through || class.stored.Load() ||
			class.seq <= flush.through {
			continue
		}
		taking = append(taking, class)
	}
	window := state.shadowWindowLocked()
	s.unlockState(flush.room, state)
	flush.state = state
	flush.through = max(flush.through, through)
	if len(taking) == 0 {
		return nil, nil
	}
	if s.beforeFlushMeasure != nil {
		s.beforeFlushMeasure(flush.room)
	}
	stored := storedClasses(flush.room, window, taking)
	updates := make([]BrowserUpdate, len(taking))
	for index, class := range taking {
		updates[index] = BrowserUpdate{
			Update:         class.update,
			ContentChanged: stored[index].changed,
			Credit:         stored[index].credit,
			Observed:       class.observed,
			landed:         class.landed,
		}
	}
	return updates, taking
}

// appendedRun records on f the run its transaction appended, taking's classes stored as updates at
// consecutive versions from first.
func (f *RoomFlush) appendedRun(taking []*queuedClass, updates []BrowserUpdate, first persistence.Version) {
	for index, class := range taking {
		f.classes = append(f.classes, class)
		f.versions = append(f.versions, first+persistence.Version(index))
		f.changed = append(f.changed, updates[index].ContentChanged)
		f.credits = append(f.credits, updates[index].Credit)
	}
}

// markStored marks what f stored once its transaction has committed: each class stored, the
// credit its append took held at the class's version (UpdateCredit.held), and its in-flight
// credit landed (landed), whether its append took that credit or the room's shadow measured its
// update as no change. A credit whose state locked reports its caller holds lands through
// landedLocked; the others are returned, for the caller to land once it holds no state lock. A nil
// locked holds none.
func (f *RoomFlush) markStored(locked func(*roomState) bool) (unlanded []*UpdateCredit) {
	for index, class := range f.classes {
		class.stored.Store(true)
		f.credits[index].held(f.versions[index])
		credit := class.credit
		if credit == nil {
			continue
		}
		if locked != nil && locked(credit.state) {
			credit.landedLocked()
		} else {
			unlanded = append(unlanded, credit)
		}
	}
	return unlanded
}

// flushThrough is Service.flushThrough for a transaction joined to l (or settlement's own), which
// keeps one flush per document for the whole transaction: its commit advances the instance's
// cursor with the versions the flush appended (takeRoomCursors), marks the classes stored
// (commitConsuming), and publishes none of them, since the room holds them already. A write of the
// same transaction to the document folds them into the head it is gated on (withOwnAppends). A
// transaction flushes one instance of a document: a later read point of another instance, one
// that replaced the room since, is refused, as the gate would refuse its appends.
//
// It is what every writer that records durable state without a write of its own - a settlement's
// version, a snapshot's, a named version's, a repair's (storeRepair) - stores before it records
// the room's state at a read point of it (readPoint): the stored updates then fold to that state,
// so the head after them, which the version records as its doc_update_version, holds every update
// its text does. A write of its own stores them ahead of its first append, for the same reason
// (recordLiveOperation). A point of no room instance has nothing unstored and stores nothing: a
// cold fork, read from the store, and a document no room of this process holds.
func (l *Ledger) flushThrough(ctx context.Context, tx pgx.Tx, room string, through roomPoint) error {
	if through.cursor == nil {
		return nil
	}
	flush := l.flushFor(room)
	if flush == nil {
		flush = &RoomFlush{service: l.service, room: room, cursor: through.cursor}
		l.flushes = append(l.flushes, flush)
		if write := l.liveWriteFor(room); write != nil {
			write.flushed = flush
		}
	} else if flush.cursor != through.cursor {
		return fmt.Errorf("%w: room %s was replaced since this transaction stored its updates", ErrRoomBehindHead, room)
	}
	return l.service.flushThrough(ctx, tx, flush, through.seq)
}

func (l *Ledger) flushFor(room string) *RoomFlush {
	if l == nil {
		return nil
	}
	for _, flush := range l.flushes {
		if flush.room == room {
			return flush
		}
	}
	return nil
}

var errUnclassifiedRepair = errors.New("the room recorded no class for a repair written into it")

// storeRepair stores, in l's transaction, update, a repair a settlement wrote into the room
// instance cursor names (applySuppressed), at its place in the room's commit order: every update
// the room committed before it that no writer has stored first (flushThrough), then the repair,
// with the class the room measured for it (repairClass). Stored ahead of those updates, the repair
// would sit before updates made without it, and they after it. Its version joins the flush's
// (RoomFlush.repairs), which gate the transaction's later appends and which the instance takes in
// just before the settlement commits (commitSettlement): a settlement can still end without
// committing - its room closed under it - and the room's persistence then stores the room's
// updates against the head the store still stands at.
//
// What it stores of the room is decided under the document's advisory lock its caller holds, so
// it waits first for the versions another writer's commit left in flight on the instance: that
// lock passes on at the commit, and both the class this reads and the run its flush stores are
// read from the room's committed run (roomCursor.resolved).
func (l *Ledger) storeRepair(ctx context.Context, tx pgx.Tx, room string, cursor *roomCursor, update []byte) error {
	if err := cursor.resolved(ctx); err != nil {
		return err
	}
	seq, changed, err := l.service.repairClass(room, cursor, update)
	if err != nil {
		return err
	}
	if err := l.flushThrough(ctx, tx, room, roomPoint{cursor: cursor, seq: seq - 1}); err != nil {
		return err
	}
	version, err := l.service.persistence.AppendUpdateTx(ctx, tx, room, update, changed)
	if err != nil {
		if errors.Is(err, ErrRoomBehindHead) {
			// The repair is in the room already (applySuppressed) and will never be stored, so
			// the room has to reload from the store, which failing it does: its browsers
			// reconnect to a room loaded at the stored head. The settlement answers the same way
			// once this returns, for the slots it holds (settlement.abandon), and this is the
			// answer for a caller that reaches no settlement. A catch-up asked of the follower
			// instead would wait inside its lane for the suppression slot this repair still
			// holds, since only a failed room's persistence skips that slot
			// (StoreUpdateStored).
			l.service.failRoom(room, err)
		}
		return err
	}
	flush := l.flushFor(room)
	flush.repairs = append(flush.repairs, version)
	return nil
}

// askCatchUpOn asks the follower for one catch-up of room where err is refusal, and answers err
// as it was. The two refusals asked for are a write refused because the room does not stand on
// the stored history (ErrRoomBehindHead, flushThrough), and a rebuild refused because the
// history it judged is not the one stored (ErrDocumentLive, RebuildDocument, rebuildUpload), so
// this process's room of the document, where it holds one, can stand on a history that was
// replaced under it. The caller holds the document's advisory lock, so it cannot close the room
// itself: a close flushes the room's persistence, whose appends take that lock. The catch-up
// runs on room sync's lane once the caller's transaction has ended, and reads the bounds and the
// history generation itself: it applies what the room lacks, or, for a history replaced under
// the room, closes and reloads it (catchUpFor, closeReplaced). Requests coalesce per room, so a
// burst of refusals costs one catch-up.
func (s *Service) askCatchUpOn(room string, err, refusal error) error {
	if errors.Is(err, refusal) {
		s.catchUps.request(room, catchUpAsked)
	}
	return err
}

// repairClass is the commit position the room's update observer recorded for update, a repair
// written into the instance cursor names, and whether it changed the rendered markdown: the class
// the observer measured against the room as the commit before it left it (classifyDrained), which
// is the state the stored updates before the repair fold to once they are stored in commit order.
// A repair inside the window of the room's shadow is measured on the shadow, as each update stored
// after a live write it was made without is (storedClasses). The observer runs on the repair's
// committing goroutine before its Apply returns, so the class is queued by the time the repair's
// writer asks.
func (s *Service) repairClass(room string, cursor *roomCursor, update []byte) (uint64, bool, error) {
	state := s.lockExistingState(room)
	if state == nil {
		return 0, false, errUnclassifiedRepair
	}
	var repair *queuedClass
	for _, class := range state.updateClasses {
		if !class.durable && class.cursor == cursor && bytes.Equal(class.update, update) {
			repair = class
		}
	}
	window := state.shadowWindowLocked()
	s.unlockState(room, state)
	if repair == nil {
		return 0, false, errUnclassifiedRepair
	}
	if window.shadow != nil && window.provisional(cursor, repair.seq) {
		return repair.seq, window.shadow.measure(room, repair, window.repairs), nil
	}
	return repair.seq, repair.contentChanged, nil
}
