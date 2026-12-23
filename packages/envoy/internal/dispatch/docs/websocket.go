package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type connectionState struct {
	room      string
	id        uint64
	caller    SocketCaller
	issue     issueRead
	added     bool
	admission *schemaAdmission
}

type connectionContextKey struct{}

// socketAdmissionOf is the schema admission of the socket whose request context ctx is, or which
// ygo hands a hook beside it (connectionState.admission): nil for a nil ctx, which only a direct
// call from outside ygo passes, and for a context that carries no connection or a connection with
// no admission.
func socketAdmissionOf(ctx context.Context) *schemaAdmission {
	if ctx == nil {
		return nil
	}
	if connection, _ := ctx.Value(connectionContextKey{}).(*connectionState); connection != nil {
		return connection.admission
	}
	return nil
}

type ownerVerifiedContextKey struct{}

type ownerVerifiedToken struct{ _ byte }

func withOwnerVerified(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownerVerifiedContextKey{}, &ownerVerifiedToken{})
}

func isOwnerVerified(ctx context.Context) bool {
	_, ok := ctx.Value(ownerVerifiedContextKey{}).(*ownerVerifiedToken)
	return ok
}

type commentMarksContextKey struct{}

// WithCommentMarks marks ctx as a comment's writes to the document its anchor is in, made by a
// caller whose joined transaction holds the document owner's lock (store.LockOwner) and decided
// under it that the comment is written, or that the body its author wrote there is that author's
// to replace or to withdraw. A closed issue still takes a comment, and takes its author's
// correction of it, so its document still takes the writes that comment makes there. Every
// operation that takes its context through commentMarkOperation runs owner-verified under this
// context. For a comment's anchor that is the comment mark MarkQuote places and VerifyMark reads,
// the version SnapshotVersion pins the anchor to, the margin record ProjectMark writes, and the
// SuggestionKind read a projection makes - of the thread root a reply projects, and of the
// comment's own mark where an edit projects it.
//
// For the delete of a comment it is also the reject of the comment's pending suggestion
// (RejectDeletedCommentSuggestion) and the version that settles the document without an insert's
// words (SettleVersion). A closed issue still takes that delete, so its document takes that
// reject, which carries the suggestion's text out of it with the comment's body, and that version,
// which holds the document without it. Every other way a suggestion's mark is placed or settled,
// and a content edit, a named version or a rebuild made under this context, is still refused on a
// closed issue.
func WithCommentMarks(ctx context.Context) context.Context {
	return context.WithValue(ctx, commentMarksContextKey{}, true)
}

func commentMarkOperation(ctx context.Context) context.Context {
	if commentMarks(ctx) {
		return withOwnerVerified(ctx)
	}
	return ctx
}

func commentMarks(ctx context.Context) bool {
	marked, _ := ctx.Value(commentMarksContextKey{}).(bool)
	return marked
}

func commentMarkAnchor(ctx context.Context) bool {
	return commentMarks(ctx) && isOwnerVerified(ctx)
}

func (s *Service) closedIssueCommentAnchor(ctx context.Context, q store.Queryer, artifactID string) (bool, error) {
	if !commentMarkAnchor(ctx) {
		return false, nil
	}
	open, err := s.issueOpen(ctx, q, artifactID)
	if err != nil {
		return false, err
	}
	return !open, nil
}

type shutdownLoadContextKey struct{}

func withShutdownLoad(ctx context.Context) context.Context {
	return context.WithValue(ctx, shutdownLoadContextKey{}, true)
}

func isShutdownLoad(ctx context.Context) bool {
	load, _ := ctx.Value(shutdownLoadContextKey{}).(bool)
	return load
}

type settlementLoadContextKey struct{}

func withSettlementLoad(ctx context.Context) context.Context {
	return context.WithValue(ctx, settlementLoadContextKey{}, true)
}

func isSettlementLoad(ctx context.Context) bool {
	load, _ := ctx.Value(settlementLoadContextKey{}).(bool)
	return load
}

type servicePersistenceAdapter struct {
	store   VersionedStore
	service *Service
}

// LoadDoc reads the durable state a room loads and hands ygo none of it: the state goes on the
// load's record (roomLoad.read), and the room's own load hook decodes it (bootstrapLoadedState,
// whose comment states how), because ygo's own apply runs the format cleanup a remote apply runs
// and the room's stored history already holds every cleanup the room made. A preload
// (takePreload), which the socket's admission check decoded, goes on the record as a read would.
//
// The record also carries the history's size and what a socket's admission made of that history
// when the load takes that socket's preload: the tree it read from it and the rendering it made of
// that tree (roomLoad.read, takeLoaded, admissionRendering).
//
// It records the load before it reads, and what it read after: the room's load (onLoadDocument)
// takes the record next on the same goroutine (ygo's loadRoom) to start the instance's roomHold
// and its cursor, and a version this process appends between the two reaches that instance through
// the record (roomLoad) rather than no instance at all. The read itself takes no advisory lock - a
// durable writer holds that one across its whole transaction, and a load that waited for it would
// wedge a write that forks the room it loads - so the record, not the lock, is what keeps a room
// from being born behind the head.
//
// Nothing of ygo's own runs between this read and the hook it calls next: there is no decode of
// what this returns (sjawhar/ygo v1.55.1-sami.2, provider/websocket/server.go:2013-2018), and the
// only way a load fails with nothing of this service still to run on its goroutine is a panic out
// of this read. Every way the read ends short is therefore failed here, on the load's own
// goroutine and before ygo closes the room's barrier: the store's refusal, a stored history whose
// header declares more items than one update may hold (loadableHistory), and a panic out of any
// of it, recovered here as the hook recovers its own (bootstrapLoadedState, foldDocument). ygo
// recovers such a panic too and hands every waiter the load's error (server.go:2004-2023), but it
// does so with the record this load began still standing under the room's name and the room
// healthy, which left the failure to whichever caller's Apply met it - a caller that cannot tell
// the load it waited on from the load that began after it, since ygo removes the room before any
// waiter wakes (server.go:2025-2034). Recovered here, a load's failure is the load's own
// (sjawhar/legion#2519). The recovered panic is errLoadPanic, so its message is what it was and
// a log names it by class without the panic's value.
//
// Every unsuccessful return is logged by its class alone, at the stage "load_doc", before ygo
// receives it (logLoadFailure).
func (a *servicePersistenceAdapter) LoadDoc(room string) (_ []byte, err error) {
	defer a.service.logLoadFailure(room, "load_doc", &err)
	load := a.service.beginRoomLoad(room)
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("%w: %v", errLoadPanic, recovered)
		}
		if err != nil {
			a.service.failRoomLoad(room, load, err)
		}
	}()
	if loaded, rendered, ok := a.service.takePreload(room); ok {
		load.read(loaded, rendered)
		return nil, nil
	}
	result, err := loadRoomHistory(context.Background(), a.store, room)
	if err == nil {
		err = loadableHistory(result.Update)
	}
	if err != nil {
		return nil, err
	}
	load.read(result, admissionRendering{})
	return nil, nil
}

func (a *servicePersistenceAdapter) StoreUpdate(room string, update []byte) error {
	return a.StoreUpdateContext(context.Background(), room, update)
}

// StoreUpdateContext stores a room's update, which ygo's persistence hands it. For an update with
// a class, it runs a batch (AppendRoomFlush, flushRun): one transaction under the document's
// advisory lock over the run of the same room instance's updates whose classes are not marked
// stored, recorded up to the position its batch runs through (roomBatchThrough), in the room's
// commit order, each with the in-flight credit and the class its observer recorded. So the order
// of the calls does not decide the order the updates are stored in. Whether a committed
// transaction holds the update once the call returns is StoreUpdateStored's report, which this
// call leaves out (room_appends.go, "The report").
//
// Unless something waits on the room, the call lingers for the room's queue to fill before its
// batch goes, at most roomAppendLinger from the update's recording (room_appends.go).
//
// Each append carries what the observer recorded with its updates: the room instance they were
// made in (documentUpdateClass.cursor) and when the room took each (documentUpdateClass.observed),
// which the store passes to the gate as a browser's append (BrowserUpdate, appendBrowser). So the
// gate admits them from a room behind the head with its history intact - they land at the head,
// and the instance's cursor folds them in once catch-up fills the gap - and refuses them only when
// the room's stored history was replaced under it, or when the document's issue is closed and the
// room took the update later than closeMargin after the close. A history a compaction folded past
// the room's cursor is no replacement for the run when it still holds every item the run builds
// on (storedHistoryHolds): it is stored, and the room, which cannot catch up to that history, is
// closed and reloaded at the head once it is (closeRoomOnReplacedHistory): this append asks for
// that itself, so it needs no room-sync lane and waits on no later notification. An update the
// room took before the close and whose append reaches the gate after it - queued behind the
// room's earlier appends, waiting on the document's lock behind a settlement or a compaction, or
// handed here by the close of the room itself (setRoomIssueOpen) - is stored, a compaction's fold
// of the history meanwhile included: a room closing for its issue takes in no catch-up while its
// close waits for this append (holdOpen), and that close is the reload a folded history needs.
// The document's next settlement saves it as it saves any stored update, whether or not the issue
// is closed (settleRoomWithin).
//
// A replaced history fails the room, as any failed append does: the room reloads from the store,
// which is the close-and-reload a replaced history needs (plan D3.3).
// A refused update on a closed issue - refused with its whole run, or cut from the run whose
// prefix this call stored (RoomFlush.cut) - is not stored, and this call calls
// refuseClosedIssueAppend for the update's room instance. Either is decided under the document's
// advisory lock, so it is never this process's own write in flight, and needs no room-sync lane
// to run.
//
// An update the gate refused is dropped, for the delete or the closed issue, and the instance that
// took it is marked by the append that dropped it (roomCursor.dropRefused), under the document's
// lock and so before the update leaves the room's queue at this call's end: the room holds that
// update and the store never will, and the room's later updates can build on it. A writer that
// takes the document's lock once the append has given it back reads the queue and finds the update
// there, so the mark has to be there with it. This call drops every later update of that instance
// as it dropped the refused one, whatever the gate would read of the document by then: the restore
// and the reopen both lift the gate's refusal, and an update the gate then stored would leave the
// store holding an update whose predecessor it lacks. The instance closes over the refusal, and
// its browsers reconnect to a room loaded from the store.
//
// Whichever way the call ends, it lands the update's credit (UpdateCredit.landed) and the update
// leaves its instance's unstored updates.
//
// It is StoreUpdateStored's call and returns that call's error: nil both for an update the call
// reports stored and for one it reports not stored with no error, which only StoreUpdateStored's
// report tells apart. ygo's persistence calls StoreUpdateStored in its place, since the service
// answers a browser's edit once what the room integrated of it is stored (New,
// Server.AnswerOnceStored).
func (a *servicePersistenceAdapter) StoreUpdateContext(ctx context.Context, room string, update []byte) error {
	_, err := a.StoreUpdateStored(ctx, room, update)
	return err
}

var _ websocket.PersistenceAdapterStored = (*servicePersistenceAdapter)(nil)

// StoreUpdateStored is the call StoreUpdateContext describes, and reports whether a committed
// transaction holds update once the call returns (websocket.PersistenceAdapterStored): ygo answers
// a browser's edit 1 only once what the room integrated of it is reported stored
// (Server.AnswerOnceStored). The bytes a frame parks are outside the report: ygo hands the room's
// persistence only what a commit integrated, and the room's appender stores the parked bytes on
// their own (parked_appender.go); the store hold keeps the frame's SyncStatus back until they are
// stored (send_hold.go, "The receipt"). StoreUpdateStored reads, in this order, since a
// repair's class is marked stored before the repair's transaction commits and a discarded slot is
// a writer's transaction that stored nothing:
//
//   - the room has failed as the call starts: the update is dropped (dropUpdate), not stored;
//   - the update took a suppression slot its writer discarded (a failed block-ID backfill, a
//     settlement that did not store its stamp), or the room has failed by the time its slot wait
//     ends, a failure purging the room's slots, a repair's among them: not stored;
//   - the update's class is marked stored, by a committed batch, a joined flush, a settlement, a
//     live write, a catch-up or a repair, or a writer's slot took an update with no class: stored;
//   - the update's instance holds an update the store never will, one the gate refused or one
//     ygo logged unobserved (roomCursor.refusalDropped): not stored;
//   - an update with no class is appended on its own: stored once that append commits, not stored
//     when the gate refuses it for the delete or a closed issue or the append fails;
//   - a fresh copy cannot decode the update, which fails the room: not stored;
//   - before its batch, after any linger and any test hold, the room has failed: not stored; or
//     another writer stored the class meanwhile: stored;
//   - the batch is refused whole for the delete or a closed issue, or fails: not stored; it
//     commits with the update's class in its cut (RoomFlush.cut): not stored; it commits
//     otherwise: the class's stored mark, which a run that held nothing of the class leaves false
//     (flushRun).
//
// A report of not stored comes with a nil error, but for a failed append and an update a fresh
// copy cannot decode: those fail the room (failRoom) and return the error.
func (a *servicePersistenceAdapter) StoreUpdateStored(ctx context.Context, room string, update []byte) (stored bool, err error) {
	if a.service.roomFailed(room) {
		a.dropUpdate(room, update)
		return false, nil
	}
	class, counted, found := a.service.consumeUpdateClass(room, update)
	if found {
		defer a.service.finishUpdateClass(room, counted, class)
	}
	// A class that leaves its instance's list unstored fails the instance, and the room with it
	// where no refusal or failure closes the room already (failInstance).
	defer func() {
		if class.instance.unlistUnstored(class) {
			a.service.failInstance(room, class.instance, errStoreDropped)
		}
	}()
	defer class.credit.landed()
	taken, discarded := a.service.consumeSuppressedPersistence(room, update)
	if discarded || a.service.roomFailed(room) {
		return false, nil
	}
	if class.stored.Load() || (taken && !found) {
		return true, nil
	}
	a.service.hooks.awaitPersistenceHold(ctx, room)
	if class.cursor.droppedRefusal() {
		return false, nil
	}
	if !found {
		updates := []BrowserUpdate{{
			Update:         update,
			ContentChanged: class.contentChanged,
			Credit:         class.credit,
			Observed:       class.observed,
			admission:      class.admission,
			instance:       class.instance,
		}}
		err = a.service.failNextAppend(room)
		if err == nil {
			_, err = a.store.AppendUpdatesWithCredit(withRoomCursor(ctx, class.cursor), room, updates)
		}
		if err != nil {
			return false, a.service.appendFailed(room, class.instance, err)
		}
		return true, nil
	}
	if err := crdt.ApplyUpdateV1(newDocumentCopy(), update, nil); err != nil {
		a.service.failRoom(room, err)
		return false, err
	}
	through, wake, wait := a.service.roomBatchThrough(room, class, true)
	if wake != nil {
		timer := time.NewTimer(wait)
		select {
		case <-wake:
		case <-timer.C:
		}
		timer.Stop()
		through, _, _ = a.service.roomBatchThrough(room, class, false)
	}
	if a.service.roomFailed(room) {
		return false, nil
	}
	if class.stored.Load() {
		return true, nil
	}
	flush := &RoomFlush{service: a.service, room: room, cursor: class.cursor, caller: class}
	err = a.service.failNextAppend(room)
	if err == nil {
		_, err = a.store.AppendRoomFlush(ctx, room, flush, through, class.credit)
	}
	if err != nil {
		// A refusal for the delete or the closed issue starts the close and drops the update,
		// whose instance the append has marked already (appendRoomTx).
		return false, a.service.appendFailed(room, class.instance, err)
	}
	if flush.storedContentChange() {
		a.service.scheduleSettleAfterAppend(room)
	}
	if class.cursor.takeReplaced() {
		a.service.closeRoomOnReplacedHistory(room, class.instance)
	}
	if slices.Contains(flush.cut, class) {
		a.service.refuseClosedIssueAppend(room, class.instance)
		return false, nil
	}
	return class.stored.Load(), nil
}

func (s *Service) appendFailed(room string, instance *roomInstance, err error) error {
	switch {
	case errors.Is(err, ErrIssueClosed):
		s.refuseClosedIssueAppend(room, instance)
		return nil
	case errors.Is(err, errSocketProjectAccess):
		s.closeRefusedAppend(room, instance, appendCloseAccess, err)
		return nil
	case errors.Is(err, ErrDocumentDeleted):
		s.refuseDeletedDocumentAppend(room, instance)
		return nil
	case instance == nil:
		s.failRoom(room, err)
	default:
		s.failInstance(room, instance, err)
	}
	return err
}

// Compact is ygo's room-close compaction: its persistence worker calls it as it exits, the server's
// shutdown included, and it runs the tail rule (compactRoom) inline on that worker. roomServer
// keeps that exit from racing a repair, but intentionally does not gate a published live write: it
// is already durable, and its room can still retire under publishLiveUpdate's Apply. Compaction is
// housekeeping, so the worker leaves a room whose lock another holder has to a later compaction
// rather than waiting behind that holder. A failed room's eviction is the exception: it waits for
// the lock and compacts before recovery, and with nothing to fold it still waits for the lock
// (passRoomLock), so a repair written into the failed room commits before the room reloads.
func (a *servicePersistenceAdapter) Compact(ctx context.Context, room string) error {
	failed := a.service.roomFailed(room)
	if failed {
		a.service.hooks.countLockWaitingCompaction(room)
	}
	_, err := a.store.compactRoom(ctx, room, tailRule, failed)
	return err
}

func (s *Service) failRoomLoad(room string, load *roomLoad, cause error) {
	s.roomLoads.CompareAndDelete(room, load)
	s.failRoom(room, cause)
}

var errLoadPanic = errors.New("panic")

func (s *Service) logLoadFailure(room, stage string, err *error) {
	if *err != nil {
		s.log().Warn("dispatch: a document room's load failed", "room", room, "stage", stage, "error", roomFailureClass(*err), roomFailureSQLState(*err))
	}
}

func validateUpdate(update []byte, maxPending int) error {
	if len(update) == 0 {
		return nil
	}
	return decodeStoredState(newCappedDocumentCopy(maxPending), update)
}

func decodeStoredState(doc *crdt.Doc, state []byte) error {
	return crdt.ApplyUpdateV1(doc, state, nil)
}

func (s *Service) bootstrapLoadedState(room string, doc *crdt.Doc, state []byte) (err error) {
	if len(state) == 0 {
		return nil
	}
	if s.bootstrapping != nil {
		s.bootstrapping(room, state)
	}
	doc.SetFormatCleanup(false)
	defer doc.SetFormatCleanup(true)
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("decode room %q: %w: %v", room, errLoadPanic, recovered)
		}
	}()
	return decodeStoredState(doc, state)
}

func loadableHistory(update []byte) error {
	if items, named := updateItems(update); named && items > maxUpdateItems {
		return itemCapRefusal(items, maxUpdateItems)
	}
	return nil
}

func (s *Service) refuseIfRebuilding(room string) error {
	if _, rebuilding := s.rebuilding.Load(room); rebuilding {
		return fmt.Errorf("%w: the document is being rebuilt; retry", ErrServiceUnavailable)
	}
	return nil
}

func (s *Service) allowInject(ctx context.Context, info websocket.InjectInfo) error {
	return s.allowInjectOf(ctx, info, nil)
}

func (s *Service) allowWriteInject(ctx context.Context, info websocket.InjectInfo, open bool) error {
	return s.allowInjectOf(ctx, info, &open)
}

func (s *Service) allowInjectOf(ctx context.Context, info websocket.InjectInfo, open *bool) error {
	if err := s.refuseIfRebuilding(info.Room); err != nil {
		return err
	}
	if s.shuttingDown(info.Room) && !isShutdownLoad(ctx) {
		return ErrServiceUnavailable
	}
	if err := s.awaitRoomRecovery(ctx, info.Room); err != nil {
		return err
	}
	if isOwnerVerified(ctx) {
		return nil
	}
	if s.roomClosed(info.Room) {
		return ErrIssueClosed
	}
	if open == nil {
		read, err := s.issueOpen(ctx, s.queryFrom(ctx), info.Room)
		if err != nil {
			return err
		}
		open = &read
	}
	if !*open {
		return ErrIssueClosed
	}
	return nil
}

func (s *Service) onLoadDocument(ctx context.Context, room string, doc *crdt.Doc) (err error) {
	defer s.logLoadFailure(room, "on_load_document", &err)
	load, held := s.roomLoads.Load(room)
	defer func() {
		if err != nil && held {
			s.roomLoads.CompareAndDelete(room, load)
		}
	}()
	stored := s.takeLoadedState(room)
	if err := s.refuseIfRebuilding(room); err != nil {
		return err
	}
	if err := s.roomFailure(room); err != nil {
		return err
	}
	counted := s.roomLoaded(room)
	resident := false
	defer func() {
		if !resident {
			s.roomUnloaded(room, counted)
		}
	}()
	if err := s.bootstrapLoadedState(room, doc, stored); err != nil {
		if held {
			s.failRoomLoad(room, load.(*roomLoad), err)
		} else {
			s.failRoom(room, err)
		}
		return err
	}
	rooms, err := s.store.Pool.Rooms()
	if err != nil {
		return err
	}
	s.warmRoomAppends()
	issue, admitted := s.admittedIssueRead(room)
	if !admitted {
		if issue, err = s.readIssue(ctx, rooms, room); err != nil {
			return err
		}
	}
	mark := s.markEditSource(room)
	owed, lastActor, err := readOwedSettlement(ctx, rooms, room)
	if err != nil {
		return err
	}
	retired, err := readRetiredClients(ctx, rooms, room)
	if err != nil {
		return err
	}
	// The suffixes of clients the document refused, which the room refuses a page's update of at
	// once (refuseRefusedSuffixes).
	refused, err := readRefusedSuffixes(ctx, rooms, room)
	if err != nil {
		return err
	}
	// The document's count of deletes, read from a live row, is the instance's own from here: the
	// gate refuses every run of an instance that recorded a count below the row's, so a room that
	// is open when the document is deleted stores nothing after it, whether or not the room's
	// close has run by the time a restore commits. A document deleted since the issue was read
	// above, or since the admission read it, fails this load as the issue's read fails the load of
	// a deleted document (issueOpen). No browser types into the room before this hook returns, so
	// none types before the instance holds the count.
	deletes, err := readLiveDeletes(ctx, rooms, room)
	if err != nil {
		return err
	}
	if s.afterLoadDeletesRead != nil {
		s.afterLoadDeletesRead(room)
	}
	var size int
	var rendered admissionRendering
	if value, ok := s.roomLoads.Load(room); ok {
		size, rendered = value.(*roomLoad).takeLoaded()
	}
	var renderErr error
	if rendered.tree == nil || rendered.rendering == nil {
		rendered.tree, renderErr = treeOf(doc)
		if renderErr == nil {
			if s.admissionRendered != nil {
				s.admissionRendered(room)
			}
			rendered.rendering, renderErr = layoutRenderingOf(rendered.tree)
		}
	}
	var askBlocks map[string]struct{}
	switch {
	case errors.Is(renderErr, ErrDocOutsideSchema):
		s.log().Warn("dispatch: loaded document outside Proof schema; a replacement from markdown repairs it", "room", room, "error", LoggedError(renderErr))
	case errors.Is(renderErr, ErrDocNewerContent):
		s.log().Warn("dispatch: loaded document holding an element this build cannot read; another build may serve it", "room", room, "error", LoggedError(renderErr))
	case renderErr != nil:
		return renderErr
	default:
		askBlocks = askBlockIDs(rendered.tree)
	}
	s.countResidentBytes(counted, int64(size))
	if current, err := readLiveDeletes(ctx, rooms, room); err != nil {
		return err
	} else if current != deletes {
		return fmt.Errorf("%w: the document's count of deletes moved from %d to %d while its room loaded",
			ErrServiceUnavailable, deletes, current)
	}
	if s.afterLoadDeletesVerified != nil {
		s.afterLoadDeletesVerified(room)
	}
	state := s.lockState(room)
	state.recordIssueLocked(issue)
	open := !state.closed
	if isSettlementLoad(ctx) && state.liveWriter == nil {
		state.warmed = &warmedRoom{doc: doc, load: counted}
	}
	if value, ok := s.preloads.LoadAndDelete(room); ok {
		value.(*preloadedDocument).release()
	}
	if askBlocks == nil {
		state.askBlocks = nil
	} else {
		state.observeAskBlocks(askBlocks, nil)
	}
	switch {
	case !open || !mark.rowIsCurrent(state):
	case owed && lastActor != nil:
		state.lastActor = lastActor
		state.unsettled = true
	default:
		state.lastActor = nil
		state.unsettled = false
	}
	if state.failed == nil && owed && !state.settleWarming {
		s.scheduleSettleLocked(room, state)
	}
	s.unlockState(room, state)
	rendering := s.keepRendering(room, doc, doc.OpenUpdateLog(), rendered.rendering, rendered.tree, renderErr)
	instance := s.keepInstance(room, doc, counted, retired, refused, deletes)
	rendering.cursor, rendering.instance = &instance.cursor, instance
	rendering.classify = func(logged crdt.LoggedUpdate, seq uint64, contentChanged bool, asks map[string]struct{}) (bool, bool, bool) {
		return s.classifyDrained(room, instance, logged, seq, contentChanged, asks)
	}
	rendering.dropLogBase(doc)
	doc.OnUpdate(func(update []byte, origin any) {
		switch durable := origin.(type) {
		case *liveWriteOrigin:
			s.finishSuppressedPersistence(durable.slot, update)
		case *remoteUpdateOrigin:
			s.finishSuppressedPersistence(durable.slot, update)
		}
		if repair, identityRepair := origin.(*identityClosureOrigin); identityRepair {
			s.recordSuppressedCommit(repair.slot, update)
			// A repair's update is classified like any other, and its class names the room
			// instance it was made in. A browser update carrying the repair's exact bytes can
			// take the repair's slot first (consumeSuppressedPersistence); the repair's own update
			// then finds its class queued stored (classifyDrained) and is not stored again: the
			// repair's writer stores it (storeRepair).
		} else {
			s.delayObserver()
			if s.beforeObserveUpdate != nil {
				s.beforeObserveUpdate(room)
			}
		}
		s.observeRoomUpdates(room, rendering)
	})
	doc.OnAfterTransaction(func(txn *crdt.Transaction) {
		if rendering.log.Pending() > 0 && len(txn.ChangedTypes()) == 0 {
			s.observeRoomUpdates(room, rendering)
		}
	})
	rendering.sizeHolds = s.installPageUpdateCheck(room, doc)
	rendering.arm(doc)
	resident = true
	return nil
}

func (s *Service) onPeerUpdate(info websocket.PeerUpdateInfo, apply func() error) error {
	if refusal := refuseClosedSocket(info.Context); refusal != nil {
		return refusal
	}
	if refusal := s.refuseRetiredClients(info); refusal != nil {
		return refusal
	}
	if refusal := s.refuseRefusedSuffixes(info); refusal != nil {
		return refusal
	}
	// The origin is visible to the document's judged-origin predicate for this apply alone: ygo
	// applies the update once, and reads the peer's next frame only after the hook returns. The
	// delete is deferred so that an apply check's panic, which ygo raises again once the commit is
	// done, does not leave the origin, a peer with its connection, in pageApplies for the life of
	// the process.
	s.pageApplies.Store(info.Origin, struct{}{})
	defer s.pageApplies.Delete(info.Origin)
	// The socket is named by the origin its updates apply with before the apply, so a guarded
	// entry the apply queues names it whichever drain classifies the commit (classifyDrained).
	// Only a direct call from outside ygo passes no context, and names no socket.
	instance := s.instanceOf(info.Doc)
	admission := socketAdmissionOf(info.Context)
	instance.notePeer(info.Origin, admission)
	// The listing ends however the apply ends, a panic of its apply check included, which ygo
	// raises again once the commit is done.
	instance.beginFrame(info.Origin, admission, info.Update)
	stood := false
	defer func() { instance.endFrame(info.Doc, info.Origin, stood) }()
	if s.beforePeerApply != nil {
		s.beforePeerApply(info.Room)
	}
	err := apply()
	stood = err == nil || errors.Is(err, crdt.ErrApplyCheckDrain)
	s.handOffParked(info.Room)
	return s.refusePageUpdate(info, err)
}

func refuseClosedSocket(ctx context.Context) error {
	if ctx == nil || ctx.Err() == nil {
		return nil
	}
	cause := context.Cause(ctx)
	var closer interface{ CloseCode() (int, string) }
	if !errors.As(cause, &closer) {
		return cause
	}
	code, reason := closer.CloseCode()
	return &websocket.PeerClose{Code: code, Reason: reason}
}

func (s *Service) observeRoomUpdates(room string, rendering *roomRendering) {
	outcome := rendering.observe()
	if outcome.changed && s.afterCreditUpdate != nil {
		s.afterCreditUpdate(room)
	}
	s.armDrainedSettle(room, outcome)
}

func (s *Service) deliverRoom(room string, rendering *roomRendering) {
	s.armDrainedSettle(room, rendering.observe())
}

func (s *Service) observeRoomDoc(room string, live *crdt.Doc) {
	rendering := s.renderingOf(live)
	if rendering == nil {
		return
	}
	s.deliverRoom(room, rendering)
}

func (s *Service) armDrainedSettle(room string, outcome drainedOutcome) {
	switch {
	case outcome.local:
		s.scheduleSettle(room)
	case outcome.settles && outcome.changed:
		s.rearmSettle(room)
	}
}

// errUnobservedCommit fails a room whose update log handed its drain a commit ygo called no
// observer for (crdt.LoggedUpdate.Unobserved, classifyDrained): the live document holds what that
// commit changed, and no store will.
var errUnobservedCommit = errors.New("the document's room holds a commit no observer saw, which no store will hold")

func (s *Service) classifyDrained(room string, instance *roomInstance, logged crdt.LoggedUpdate, seq uint64, contentChanged bool, asks map[string]struct{}) (settles, changed, local bool) {
	if logged.Unobserved {
		instance.cursor.dropRefused()
		s.failRoom(room, errUnobservedCommit)
		return false, false, false
	}
	origin, published := logged.Origin.(*liveWriteOrigin)
	_, remote := logged.Origin.(*remoteUpdateOrigin)
	held := len(logged.Parked) > 0 || len(logged.Guarded) > 0
	if !published && !remote && held {
		var entries []parkedBytes
		if len(logged.Parked) > 0 {
			seq, admission := instance.queueParked(logged.Origin)
			entries = append(entries, parkedBytes{update: logged.Parked, instance: instance, seq: seq, admission: admission})
		}
		if len(logged.Guarded) > 0 {
			// The sender goes with the guarded bytes, by its origin and its socket: where a refusal
			// that committed meanwhile cuts them, all or part, the appender refuses that sender
			// (storeParkedEntry), whose frame must get no 1.
			seq, admission := instance.queueParked(logged.Origin)
			entries = append(entries, parkedBytes{update: logged.Guarded, instance: instance, guarded: true, origin: logged.Origin, admission: admission, seq: seq})
		}
		state := s.lockState(room)
		state.parked = append(state.parked, entries...)
		s.unlockState(room, state)
	}
	if held && bytes.Equal(logged.Update, emptyUpdateV1) {
		return false, false, false
	}
	class := documentUpdateClass{
		seq:            seq,
		contentChanged: contentChanged,
		cursor:         &instance.cursor,
		resident:       instance.resident,
		observed:       time.Now(),
		admission:      instance.senderAdmission(logged.Origin),
	}
	if _, landing := logged.Origin.(*crdt.GuardedLanding); landing {
		if ranges, err := insertedRanges(logged.Update); err == nil {
			class.landed = ranges
		} else {
			s.log().Warn("dispatch: read the clocks a guarded landing stored", "room", room, "error", err)
		}
	}
	if repair, identityRepair := logged.Origin.(*identityClosureOrigin); identityRepair {
		// A repair's writer appends its update in its own transaction, under the document's
		// advisory lock it holds while the room takes the update, so the class is queued stored:
		// no durable writer of the room stores it again, and it is no work the room's state
		// waits on. It is queued all the same, so the room's persistence, which ygo hands it as
		// any other update, finds it stored when it falls outside its suppression slot
		// (consumeSuppressedPersistence). The room sends the repair to its sockets before that
		// transaction commits, so the instance holds it among its open repairs, which a document
		// message waits for (send_hold.go).
		s.queueUpdateClass(room, logged.Update, class, true)
		s.listRepair(instance, seq, repair.slot)
		return false, false, false
	}
	var attributed map[string]model.Actor
	if asks != nil {
		attributed = s.observeAskBlocksForUpdate(room, asks, logged.Origin)
	}
	class.durable = true
	if contentChanged {
		class.credit = s.creditContentChange(room, logged.Origin, &instance.hold, attributed)
	} else {
		class.roomCredit = s.unchangedCredit(room, logged.Origin, &instance.hold)
	}
	if !published && !remote {
		class.instance = instance
	}
	queued := s.queueUpdateClass(room, logged.Update, class, published || remote)
	if class.instance != nil {
		instance.listUnstored(queued)
	}
	if published && origin.shadow != nil {
		s.reachShadow(room, origin.shadow, &instance.cursor, seq)
	}
	return true, contentChanged, !remote
}

func soleWriter(state *roomState) (sole *model.Actor, ambiguous bool) {
	for id := range state.writers {
		actor := state.connected[id]
		if sole == nil {
			sole = new(actor)
		} else if actorKey(actor) != actorKey(*sole) {
			ambiguous = true
		}
	}
	if ambiguous {
		sole = nil
	}
	return sole, ambiguous
}

func (s *Service) observeAskBlocksForUpdate(room string, askBlocks map[string]struct{}, origin any) map[string]model.Actor {
	if askBlocks == nil {
		return nil
	}
	state := s.lockState(room)
	defer s.unlockState(room, state)
	var author *model.Actor
	if _, remote := origin.(*remoteUpdateOrigin); remote {
		author = nil
	} else if sole, ambiguous := soleWriter(state); ambiguous {
		author = new(SettlementActor)
	} else {
		author = sole
	}
	return state.observeAskBlocks(askBlocks, author)
}

func (s *Service) originCreditsNoOne(origin any) bool {
	if origin == nil {
		return true
	}
	switch origin.(type) {
	case *liveWriteOrigin, *remoteUpdateOrigin:
		return true
	}
	_, service := s.serviceOrigins.Load(origin)
	return service
}

func (s *Service) creditContentChange(room string, origin any, hold *roomHold, askAuthors map[string]model.Actor) *UpdateCredit {
	if s.originCreditsNoOne(origin) {
		return nil
	}
	state := s.lockState(room)
	defer s.unlockState(room, state)
	record := connectedCreditLocked(state)
	record.seq = state.creditSeq.Add(1)
	state.inflight[record.seq] = record
	state.lastActor = record.lastActor
	state.unsettled = true
	return &UpdateCredit{service: s, room: room, state: state, record: record, hold: hold, askAuthors: askAuthors}
}

func (s *Service) unchangedCredit(room string, origin any, hold *roomHold) *UpdateCredit {
	if s.originCreditsNoOne(origin) {
		return nil
	}
	state := s.lockState(room)
	defer s.unlockState(room, state)
	if state.liveWriter == nil {
		return nil
	}
	return &UpdateCredit{service: s, room: room, state: state, record: connectedCreditLocked(state), hold: hold}
}

func connectedCreditLocked(state *roomState) *inflightCredit {
	record := &inflightCredit{authors: make(map[string]model.Actor, len(state.writers))}
	for id := range state.writers {
		mergeAuthor(record.authors, state.connected[id])
	}
	record.lastActor, _ = soleWriter(state)
	return record
}

func (s *Service) registerConnectionLocked(state *roomState, id uint64, actor model.Actor, writable bool) {
	state.connected[id] = actor
	if writable {
		state.writers[id] = struct{}{}
	} else {
		delete(state.writers, id)
	}
	forgetMarkAuthorDeparture(state, actor)
}

func (s *Service) removeConnection(room string, id uint64) {
	state := s.lockExistingState(room)
	if state == nil {
		return
	}
	actor, registered := state.connected[id]
	if registered {
		delete(state.connected, id)
		delete(state.writers, id)
		s.connections.Add(-1)
		recordMarkAuthorDeparture(state, actor, s.now())
	}
	s.unlockState(room, state)
}

func (s *Service) settleLastPeer(_ context.Context, room string) {
	if s.liveInstance(room).deliveryFailure() != nil {
		return
	}
	state := s.lockExistingState(room)
	if state == nil {
		return
	}
	if !s.takeSettleTimer(state.settle) {
		s.unlockState(room, state)
		return
	}
	generation := state.roomGeneration
	state.settling++
	s.unlockState(room, state)
	defer s.settles.Done()
	defer func() {
		state.mu.Lock()
		state.settling--
		s.unlockState(room, state)
	}()
	s.followUpSettlement(room, s.settleRoomWithin(withSettlementLoad(context.Background()), room, generation, false))
}
