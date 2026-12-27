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
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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

// LoadDocument is ygo's load of room's document: the room's read of the durable state it loads
// (readRoom). Where that read takes a cold socket's preload holding the document the socket's
// admission decoded (takePreload, preloadedDocument.doc), it hands ygo that document as the
// room's own. ygo makes it the room's document in place of the empty one it made, sets its pending
// caps and runs the room's load hook on it (onLoadDocument), as on a document decoded from bytes,
// so the room's load decodes the stored state no second time, and the admission's tree and
// rendering, which the room keeps (keepRendering), hold strings of the room's own document rather
// than of a second decode of the same state. The admission decoded it as the room's load decodes
// (loadDecodedTree), with ygo's format cleanup off, which is turned on here, before ygo hands the
// document to anyone, as the room's own decode turns it on once it has decoded
// (bootstrapLoadedState). A preload with no document - an empty history, a guarded landing - or a
// stale one, and a read of the store, are answered nil: the state is on the load's record for the
// load hook to decode, and LoadDoc, which ygo calls next, makes no read of its own.
//
// ctx is the context of the call that made the room. The read does not take it: every caller
// waiting for the room shares the load, and a read cut short by the first caller's end would fail
// the room for all of them.
func (a *servicePersistenceAdapter) LoadDocument(_ context.Context, room string) (*crdt.Doc, error) {
	doc, load, err := a.readRoom(room, true)
	if err == nil && doc == nil {
		load.markReadForLoadDoc()
	}
	return doc, err
}

var _ websocket.PersistenceAdapterLoadDocument = (*servicePersistenceAdapter)(nil)

// LoadDoc hands ygo no bytes. ygo calls it only after LoadDocument answered no document, whose
// read is on the load's record (takeReadForLoadDoc), so it reads nothing again; a call that no
// LoadDocument came before, a test's or a benchmark's, makes that read itself (readRoom), and
// takes a preload's state without its document.
func (a *servicePersistenceAdapter) LoadDoc(room string) ([]byte, error) {
	if value, ok := a.service.roomLoads.Load(room); ok && value.(*roomLoad).takeReadForLoadDoc() {
		return nil, nil
	}
	_, _, err := a.readRoom(room, false)
	return nil, err
}

func (a *servicePersistenceAdapter) readRoom(room string, handover bool) (_ *crdt.Doc, load *roomLoad, err error) {
	production := pmdoc.BeginSchemaProduction()
	defer production.Close()
	defer a.service.logLoadFailure(room, "load_doc", &err)
	load = a.service.beginRoomLoad(room)
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("%w: %v", errLoadPanic, recovered)
		}
		if err != nil {
			a.service.failRoomLoad(room, load, err)
		}
	}()
	if loaded, rendered, doc, ok := a.service.takePreload(room); ok {
		if rendered.rendering != nil {
			if err := production.PrepareRendering(context.Background(), rendered.rendering.schema, schemaTreeReader(rendered.tree)); err != nil {
				rendered.rendering.schema.Discard()
				return nil, load, err
			}
		}
		load.read(loaded, rendered)
		if !handover || doc == nil {
			return nil, load, nil
		}
		// The document holds the state: the record keeps its head and size, and nothing for the
		// load hook to decode.
		load.takeState()
		doc.SetFormatCleanup(true)
		return doc, load, nil
	}
	result, err := loadRoomHistory(context.Background(), a.store, room)
	if err == nil {
		err = loadableHistory(result.Update)
	}
	if err != nil {
		return nil, load, err
	}
	load.read(result, admissionRendering{})
	return nil, load, nil
}

func (a *servicePersistenceAdapter) StoreUpdate(room string, update []byte) error {
	return a.StoreUpdateContext(context.Background(), room, update)
}

func (a *servicePersistenceAdapter) StoreUpdateContext(ctx context.Context, room string, update []byte) error {
	_, err := a.StoreUpdateStored(ctx, room, update)
	return err
}

var _ websocket.PersistenceAdapterStored = (*servicePersistenceAdapter)(nil)

// persistence only what a commit integrated, and the room's appender stores the parked bytes on
// their own (parked_appender.go); the store hold keeps the frame's SyncStatus back until they are
// stored (send_hold.go, "The receipt"). StoreUpdateStored reads, in this order, since a
func (a *servicePersistenceAdapter) StoreUpdateStored(ctx context.Context, room string, update []byte) (stored bool, err error) {
	if a.service.roomFailed(room) {
		a.dropUpdate(room, update)
		return false, nil
	}
	class, counted, found := a.service.consumeUpdateClass(room, update)
	if found {
		defer a.service.finishUpdateClass(room, counted, class)
	}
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
	load.mu.Lock()
	rendered := load.rendered
	load.rendered = admissionRendering{}
	load.state, load.guarded, load.appended = nil, nil, nil
	load.mu.Unlock()
	if rendered.rendering != nil {
		rendered.rendering.schema.Discard()
	}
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
	production := pmdoc.BeginSchemaProduction()
	defer production.Close()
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
	refused, err := readRefusedSuffixes(ctx, rooms, room)
	if err != nil {
		return err
	}
	deletes, err := readLiveDeletes(ctx, rooms, room)
	if err != nil {
		return err
	}
	if s.afterLoadDeletesRead != nil {
		s.afterLoadDeletesRead(room)
	}
	var size int
	var rendered admissionRendering
	defer func() {
		if err != nil && rendered.rendering != nil {
			rendered.rendering.schema.Discard()
		}
	}()
	if value, ok := s.roomLoads.Load(room); ok {
		size, rendered = value.(*roomLoad).takeLoaded()
	}
	var renderErr error
	if rendered.tree == nil || rendered.rendering == nil {
		rendered.tree, renderErr = treeOfSchema(doc, production.Context())
		if renderErr == nil {
			if s.admissionRendered != nil {
				s.admissionRendered(room)
			}
			rendered.rendering, renderErr = layoutRenderingForSchema(production.Context(), rendered.tree)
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
	if renderErr == nil && rendered.rendering != nil {
		withTotals, err := s.roomTotalsOf(ctx, rooms, room, doc, rendered.tree, rendered.rendering)
		if err != nil {
			s.log().Warn("dispatch: a room loaded without its rendering's stored totals", "room", room, "error", LoggedError(err))
		}
		rendered.rendering = withTotals
	}
	if rendered.rendering != nil && rendered.tree != nil {
		if err := production.PrepareRendering(ctx, rendered.rendering.schema, schemaTreeReader(rendered.tree)); err != nil {
			rendered.rendering.schema.Discard()
			return err
		}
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
		_, released, _ := value.(*preloadedDocument).release()
		if released.rendering != nil {
			released.rendering.schema.Discard()
		}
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
	s.pageApplies.Store(info.Origin, struct{}{})
	defer s.pageApplies.Delete(info.Origin)
	instance := s.instanceOf(info.Doc)
	admission := socketAdmissionOf(info.Context)
	instance.notePeer(info.Origin, admission)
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
			listed := &queuedClass{documentUpdateClass: documentUpdateClass{update: logged.Parked, instance: instance}}
			instance.listParked(listed)
			entries = append(entries, parkedBytes{update: logged.Parked, instance: instance, seq: seq, admission: admission, listed: listed})
		}
		if len(logged.Guarded) > 0 {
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
