package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
	"weak"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type connectionState struct {
	room          string
	id            uint64
	caller        SocketCaller
	issue         issueRead
	added         bool
	admission     *schemaAdmission
	config        websocket.ConnectionConfig
	page          *pageAwareness
	held          *roomState
	previousHolds []*roomState
	received      time.Time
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

type roomCloseContextKey struct{}

func withRoomClose(ctx context.Context) context.Context {
	return context.WithValue(ctx, roomCloseContextKey{}, true)
}

func isRoomClose(ctx context.Context) bool {
	closes, _ := ctx.Value(roomCloseContextKey{}).(bool)
	return closes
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

var _ websocket.PersistenceAdapterLoadContext = (*servicePersistenceAdapter)(nil)

func (a *servicePersistenceAdapter) LoadDocContext(ctx context.Context, room string) ([]byte, error) {
	if isRoomClose(ctx) {
		return nil, fmt.Errorf("%w: %w", ErrServiceUnavailable, websocket.ErrRoomNotFound)
	}
	if err := a.service.refuseIfRebuilding(room); err != nil {
		a.service.logLoadFailure(room, "load_doc", &err)
		return nil, err
	}
	defer accesslog.EditOf(ctx).Load()()
	return a.load(ctx, room)
}

func (a *servicePersistenceAdapter) LoadDoc(room string) ([]byte, error) {
	return a.load(context.Background(), room)
}

func (a *servicePersistenceAdapter) load(ctx context.Context, room string) (_ []byte, err error) {
	defer a.service.logLoadFailure(room, "load_doc", &err)
	attempt := store.RoomAttemptFrom(ctx)
	load := a.service.beginRoomLoad(attempt, room)
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("%w: %v", errLoadPanic, recovered)
		}
		if err != nil {
			a.service.failRoomLoad(attempt, room, load, err)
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

func (a *servicePersistenceAdapter) StoreUpdateContext(ctx context.Context, room string, update []byte) error {
	_, err := a.StoreUpdateStored(ctx, room, update)
	return err
}

var _ websocket.PersistenceAdapterStored = (*servicePersistenceAdapter)(nil)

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
		started := time.Now()
		err = a.service.safeDeleteHooks.BeforeAppend(room)
		if err == nil {
			_, err = a.store.AppendUpdatesWithCredit(withRoomCursor(ctx, class.cursor), room, updates)
		}
		if err != nil {
			return false, a.service.appendFailed(room, class.instance, started, err)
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
	started := time.Now()
	err = a.service.safeDeleteHooks.BeforeAppend(room)
	if err == nil {
		_, err = a.store.AppendRoomFlush(ctx, room, flush, through, class.credit)
	}
	if err != nil {
		return false, a.service.appendFailed(room, class.instance, started, err)
	}
	a.service.refuseCutSenders(flush)
	if flush.storedContentChange() {
		a.service.scheduleSettleAfterAppend(room)
	}
	if class.cursor.takeReplaced() {
		a.service.closeRoomOnReplacedHistory(room, class.instance)
	}
	if slices.Contains(flush.cut, class) {
		a.service.refuseClosedIssueAppend(room, class.instance, started)
		return false, nil
	}
	return class.stored.Load(), nil
}

func (s *Service) appendFailed(room string, instance *roomInstance, started time.Time, err error) error {
	switch {
	case errors.Is(err, ErrIssueClosed):
		s.refuseClosedIssueAppend(room, instance, started)
		return nil
	case errors.Is(err, errSocketProjectAccess):
		s.closeRefusedAppend(room, instance, appendCloseAccess, err, time.Time{})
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
	failed, leaveRows := a.service.readForCompaction(room)
	if leaveRows {
		return nil
	}
	if failed {
		a.service.hooks.countLockWaitingCompaction(room)
	}
	_, err := a.store.compactRoom(ctx, room, tailRule, failed)
	return err
}

func (s *Service) readForCompaction(room string) (failed, leaveRows bool) {
	state := s.lockExistingState(room)
	if state == nil {
		return false, false
	}
	defer s.unlockState(room, state)
	if state.retiring != nil {
		return state.failed != nil, state.retiring.leaveRows
	}
	return state.failed != nil, s.shuttingDown(room) && state.everKeptLocked()
}

func (s *Service) failRoomLoad(attempt *store.Attempt, room string, load *roomLoad, cause error) {
	s.roomLoads.CompareAndDelete(room, load)
	if !errors.Is(cause, errLoadTimedOut) {
		s.failRoomOf(attempt, room, cause)
	}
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
	countStoredDecode(len(state))
	return crdt.ApplyUpdateV1(doc, state, nil)
}

func (s *Service) bootstrapLoadedState(room string, doc *crdt.Doc, state []byte) (err error) {
	doc.SetFormatCleanup(false)
	if len(state) == 0 {
		return nil
	}
	s.serviceSeams.runBootstrapping(room, state)
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("decode room %q: %w: %v", room, errLoadPanic, recovered)
		}
	}()
	return s.applyPastDeletionLimit(doc, state, nil)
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
	if isRoomClose(ctx) {
		if !s.roomHeld(info.Room) {
			return websocket.ErrRoomNotFound
		}
		return nil
	}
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

type loadRendering struct {
	admissionRendering
	schema    pmdoc.Schema
	askBlocks map[string]struct{}
	blocks    []roomBlock
	err       error
}

func (s *Service) onLoadDocument(ctx context.Context, room string, doc *crdt.Doc) (err error) {
	defer accesslog.EditOf(ctx).Load()()
	defer func() {
		err = clientEndedLoad(ctx, err)
		s.logLoadFailure(room, "on_load_document", &err)
	}()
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
	var rows storedLog
	if held {
		rows = load.(*roomLoad).storedLog()
	}
	counted := s.roomLoaded(room, rows)
	resident := false
	defer func() {
		if !resident {
			s.roomLoadFailed(room, counted)
		}
	}()
	if err := s.bootstrapLoadedState(room, doc, stored); err != nil {
		attempt := store.RoomAttemptFrom(ctx)
		if held {
			s.failRoomLoad(attempt, room, load.(*roomLoad), err)
		} else {
			s.failRoomOf(attempt, room, err)
		}
		return err
	}
	rooms, err := s.store.Pool.Rooms()
	if err != nil {
		return err
	}
	s.warmRoomAppends()
	issue, admitted := s.admittedIssueRead(ctx, room)
	if !admitted {
		if issue, err = s.readIssue(ctx, rooms, room); err != nil {
			return err
		}
	}
	owed, err := settlementPending(ctx, rooms, room)
	if err != nil {
		return err
	}
	retired, err := readRetiredClients(ctx, rooms, room)
	if err != nil {
		return err
	}
	refused, tooLarge, err := readRefusedSuffixes(ctx, rooms, room)
	if err != nil {
		return err
	}
	deletes, err := readLiveDeletes(ctx, rooms, room)
	if err != nil {
		return err
	}
	s.serviceSeams.runAfterLoadDeletesRead(room)
	var size int
	var rendered admissionRendering
	if value, ok := s.roomLoads.Load(room); ok {
		size, rendered = value.(*roomLoad).takeLoaded()
	}
	loaded, err := underOneSchema(ctx, func(_ context.Context, schema pmdoc.Schema) (loadRendering, error) {
		attempt := loadRendering{admissionRendering: rendered, schema: schema}
		if attempt.tree == nil || !attempt.rendering.madeUnder(schema) {
			attempt.tree, attempt.err = treeOf(doc)
			if attempt.err == nil {
				s.serviceSeams.runAdmissionRendered(room)
				attempt.rendering, attempt.err = layoutRenderingOf(schema, attempt.tree)
			}
		}
		if attempt.tree != nil {
			attempt.askBlocks = askBlockIDs(attempt.tree)
		}
		if attempt.err == nil {
			attempt.blocks = blocksWithAsks(doc, attempt.tree)
		}
		return attempt, schemaMovedFrom(schema)
	})
	if err != nil {
		return err
	}
	s.serviceSeams.runAfterLoadRendered(room)
	rendered, schema, renderErr := loaded.admissionRendering, loaded.schema, loaded.err
	switch {
	case errors.Is(renderErr, ErrDocOutsideSchema):
		s.log().Warn("dispatch: loaded document outside Proof schema; a replacement from markdown repairs it", "room", room, "error", LoggedError(renderErr))
	case errors.Is(renderErr, ErrDocNewerContent):
		s.log().Warn("dispatch: loaded document holding an element this build cannot read; another build may serve it", "room", room, "error", LoggedError(renderErr))
	case renderErr != nil:
		return renderErr
	}
	s.chargeLoaded(counted, doc, int64(size), rows)
	if current, err := readLiveDeletes(ctx, rooms, room); err != nil {
		return err
	} else if current != deletes {
		return fmt.Errorf("%w: the document's count of deletes moved from %d to %d while its room loaded",
			ErrServiceUnavailable, deletes, current)
	}
	s.serviceSeams.runAfterLoadDeletesVerified(room)
	issue, gone, err := s.roomReread.readAtLoad(ctx, rooms, room, issue)
	if err != nil {
		return err
	}
	state := s.lockState(room)
	settlementLoads := state.settleWarming > 0
	state.opened = true
	state.recordIssueLocked(issue)
	if isSettlementLoad(ctx) && state.liveWriter == nil {
		state.warmed = &warmedRoom{doc: doc, load: counted}
	}
	if value, ok := s.preloads.LoadAndDelete(room); ok {
		value.(*preloadedDocument).release()
	}
	if rendered.tree == nil {
		state.askBlocks = nil
	} else {
		state.observeAskBlocks(loaded.askBlocks, nil)
		if state.liveWriter == nil {
			state.pendingAskAuthors = nil
		}
	}
	if state.failed == nil && owed && !settlementLoads {
		s.scheduleSettleLocked(room, state)
	}
	s.unlockState(room, state)
	if gone && !settlementLoads {
		s.roomReread.roomRemoved(ctx, room)
	}
	rendering := s.keepRendering(room, doc, doc.OpenUpdateLog(), counted, rendered.rendering, loaded.blocks, renderErr, schema)
	rendering.noteRefusedForSize(tooLarge)
	instance := s.keepInstance(room, doc, counted, &roomClients{retired: retired, refused: refused}, deletes)
	instance.waitingRemovals = removalsWaitingIn(doc)
	rendering.cursor, rendering.instance = &instance.cursor, instance
	rendering.recordsFacts = s.recordsMessageFacts
	instance.rendering = weak.Make(rendering)
	rendering.classify = func(logged crdt.LoggedUpdate, seq uint64, contentChanged bool, asks readAsks) (bool, bool, bool) {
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
			s.safeDeleteHooks.DelayObserver()
			s.serviceSeams.runBeforeObserveUpdate(room)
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
	s.roomLoadSucceeded(counted)
	return nil
}

func (s *Service) onPeerUpdate(info websocket.PeerUpdateInfo, apply func() error) error {
	applied := false
	if received := socketReceipt(info.Context); !received.IsZero() {
		defer func() { s.metered.observeRoundTrip(received, applied) }()
	}
	if refusal := refuseClosedSocket(info.Context); refusal != nil {
		return refusal
	}
	if refusal := s.refuseRetiredClients(info); refusal != nil {
		return refusal
	}
	if refusal := s.refuseRefusedSuffixes(info); refusal != nil {
		return refusal
	}
	instance := s.instanceOf(info.Doc)
	s.placeBeforeFirstEdit(info, instance)
	s.pageApplies.Store(info.Origin, info.Update)
	defer s.pageApplies.Delete(info.Origin)
	admission := socketAdmissionOf(info.Context)
	instance.notePeer(info.Origin, admission)
	s.serviceSeams.runBeforePeerApply(info.Room)
	instance.beginFrame(info.Doc, info.Origin, admission, info.Update)
	stood := false
	defer func() { instance.endFrame(info.Doc, info.Origin, stood) }()
	panicked := true
	defer func() {
		if panicked {
			s.observeRoomDoc(info.Room, info.Doc)
		}
	}()
	err := instance.withinDeletionLimit(apply)
	panicked = false
	stood = err == nil || errors.Is(err, crdt.ErrApplyCheckDrain)
	applied = stood
	if frameBlocked(err) {
		asked := instance.awaitProgress(info.Doc, info.Origin, err)
		if errors.Is(frameRefusal(err), crdt.ErrStagedReads) {
			s.log().Warn("dispatch: the document stopped reading a page's document update whose parts wait for each other", "room", info.Room, "asked_again", asked)
		}
	}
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
	s.serviceSeams.runAfterCreditUpdate(room, outcome.changed)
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

var (
	errUnobservedCommit   = errors.New("the document's room holds a commit no observer saw, which no store will hold")
	errUnmeasuredDeletion = errors.New("the document's room holds a deletion whose size nothing measured, which no store will hold")
)

func (s *Service) classifyDrained(room string, instance *roomInstance, logged crdt.LoggedUpdate, seq uint64, contentChanged bool, asks readAsks) (settles, changed, local bool) {
	if logged.Unobserved {
		instance.failDelivery(errUnobservedCommit)
		instance.cursor.dropRefused()
		s.failRoom(room, errUnobservedCommit)
		return false, false, false
	}
	origin, published := logged.Origin.(*liveWriteOrigin)
	others, remote := logged.Origin.(*remoteUpdateOrigin)
	if remote {
		instance.cursor.othersMeasured.Store(others.through)
	}
	othersMeasured := instance.cursor.othersMeasured.Load()
	held := len(logged.Parked) > 0 || len(logged.Guarded) > 0
	if published && held {
		s.countTakenUpdates(instance.resident, logged.Parked, logged.Guarded)
	}
	note, _ := logged.Note.(*commitNote)
	if note != nil && note.unmeasured {
		instance.cursor.dropRefused()
		s.failRoom(room, errUnmeasuredDeletion)
		return false, false, false
	}
	landing := isGuardedLanding(logged.Origin)
	repair, identityRepair := logged.Origin.(*identityClosureOrigin)
	var waiting, deletes []guardedRange
	var err error
	if len(logged.Guarded) > 0 {
		if waiting, err = insertedRanges(logged.Guarded); err == nil && len(logged.Parked) > 0 {
			deletes, err = deletedRanges(logged.Parked)
		}
	}
	guarded := logged.Guarded
	if err == nil && note != nil && note.staged {
		if joined := withoutRanges(waiting, note.guarded); len(joined) > 0 {
			guarded, _, err = cutRanges(guarded, rangesForIDs(idsForRanges(joined)))
			if waiting = withoutRanges(waiting, joined); len(waiting) == 0 {
				guarded = nil
			}
		}
	}
	changes := !bytes.Equal(logged.Update, emptyUpdateV1)
	owing := note != nil && note.owing
	var parts [][]byte
	if changes {
		parts = append(parts, logged.Update)
	}
	for _, part := range [][]byte{guarded, logged.Parked} {
		if len(part) > 0 {
			parts = append(parts, part)
		}
	}
	var row []byte
	sharesRow := (owing || len(guarded) > 0 && changes) && len(parts) > 0 && !published && !remote && !identityRepair
	switch {
	case err != nil || !sharesRow:
	case len(parts) == 1:
		row = parts[0]
	default:
		row, err = mergeUpdates(parts)
	}
	if err != nil {
		instance.cursor.dropRefused()
		s.failRoom(room, fmt.Errorf("read a page message's waiting part: %w", err))
		return false, false, false
	}
	var message *messageRecord
	if rendering := instance.rendering.Value(); rendering != nil && !landing {
		message = rendering.settleArrival(note, guarded, waiting, deletes)
	}
	var wrote bool
	if held {
		wrote, instance.waitingRemovals = wroteWhileWaiting(instance.waitingRemovals, logged.Parked, guarded)
	}
	if !published && !remote && held && !sharesRow {
		var entries []parkedBytes
		var credit *UpdateCredit
		if wrote {
			credit = s.unchangedCredit(room, logged.Origin, &instance.hold)
		}
		queue := func(part []byte, guarded bool, message *messageRecord) {
			seq, admission := instance.queueParked(logged.Origin)
			entries = append(entries, parkedBytes{
				update:   BrowserUpdate{Update: part, admission: admission, message: message, othersMeasured: othersMeasured, unmeasuredCredit: credit},
				instance: instance, seq: seq, guarded: guarded, origin: logged.Origin,
			})
		}
		if len(logged.Parked) > 0 {
			queue(logged.Parked, false, nil)
		}
		if len(guarded) > 0 {
			queue(guarded, true, message)
		}
		state := s.lockState(room)
		if message != nil {
			message.marks = &state.mu
		}
		state.parked = append(state.parked, entries...)
		for _, entry := range entries {
			state.parkedUnstored += len(entry.update.Update)
			s.countTakenUpdates(instance.resident, entry.update.Update)
		}
		s.unlockState(room, state)
	}
	if !changes && !sharesRow && (held || note != nil && note.staged) {
		return false, false, false
	}
	class := documentUpdateClass{
		seq:            seq,
		contentChanged: contentChanged,
		cursor:         &instance.cursor,
		observed:       time.Now(),
		admission:      instance.senderAdmission(logged.Origin),
		othersMeasured: othersMeasured,
	}
	if sharesRow {
		class.row, class.guarded, class.message, class.origin = row, waiting, message, logged.Origin
		class.continues = note != nil && note.continued != nil
		if owing && message != nil && !class.continues {
			class.owed = message.facts.Load().owedCost().charge()
		}
	}
	if !remote && !landing {
		class.resident = instance.resident
	}
	if note != nil {
		partial := note.partial
		if err := markHeld(partial, logged.Update); err != nil {
			instance.cursor.dropRefused()
			s.failRoom(room, fmt.Errorf("read the clocks a waiting message's text arrived with: %w", err))
			return false, false, false
		}
		switch {
		case published:
			instance.factsToStore = append(instance.factsToStore, partial...)
		case remote || identityRepair:
			class.partial = partial
		default:
			class.partial, instance.factsToStore = append(instance.factsToStore, partial...), nil
		}
	}
	if identityRepair {
		s.queueUpdateClass(room, logged.Update, class, true)
		s.listRepair(instance, seq, repair.slot)
		return false, false, false
	}
	attributed := s.observeAskBlocksForUpdate(room, asks, logged.Origin)
	class.durable = true
	if contentChanged {
		class.credit = s.creditContentChange(room, logged.Origin, &instance.hold, attributed)
		class.unmeasuredCredit = class.credit
	} else {
		class.roomCredit = s.unchangedCredit(room, logged.Origin, &instance.hold)
		switch {
		case class.roomCredit == nil:
		case wroteTextOrBlock(logged.Update):
			class.unmeasuredCredit = class.roomCredit
		case sharesRow && wrote:
			class.unmeasuredCredit = s.unchangedCredit(room, logged.Origin, &instance.hold)
			if len(logged.Parked) == 0 {
				class.guardedCredit = class.unmeasuredCredit
			}
		}
	}
	if !published && !remote {
		class.instance = instance
	}
	update := logged.Update
	if sharesRow && !changes {
		update = bytes.Clone(emptyUpdateV1)
	}
	queued := s.queueUpdateClass(room, update, class, published || remote)
	if class.instance != nil {
		instance.listUnstored(queued)
	}
	if sharesRow && !changes {
		seq, _ := instance.queueParked(logged.Origin)
		state := s.lockState(room)
		state.parked = append(state.parked, parkedBytes{class: queued, instance: instance, origin: logged.Origin, seq: seq})
		s.unlockState(room, state)
		return false, false, false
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

func (s *Service) observeAskBlocksForUpdate(room string, asks readAsks, origin any) map[string]model.Actor {
	if asks.ids == nil {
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
	if asks.partial {
		return state.observeMoreAskBlocks(asks.ids, author)
	}
	return state.observeAskBlocks(asks.ids, author)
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
	record.seq, record.askAuthors = state.creditSeq.Add(1), askAuthors
	state.inflight[record.seq] = record
	return &UpdateCredit{service: s, room: room, state: state, record: record, hold: hold}
}

func (s *Service) unchangedCredit(room string, origin any, hold *roomHold) *UpdateCredit {
	if s.originCreditsNoOne(origin) {
		return nil
	}
	state := s.lockState(room)
	defer s.unlockState(room, state)
	return &UpdateCredit{service: s, room: room, state: state, record: connectedCreditLocked(state), hold: hold}
}

func putsIn(update []byte, content ...crdt.ContentKind) bool {
	probe := crdt.New(crdt.WithRefusedContent(func(any) []crdt.ContentKind { return content }))
	return errors.Is(crdt.ApplyUpdateV1(probe, update, nil), crdt.ErrContentNotAllowed)
}

func wroteTextOrBlock(update []byte) bool {
	return putsIn(update, crdt.ContentKindString, crdt.ContentKindType)
}

func wroteWhileWaiting(waiting *crdt.IDSet, parts ...[]byte) (wrote bool, waits *crdt.IDSet) {
	var inserted, deleted uint64
	for _, part := range parts {
		if len(part) == 0 {
			continue
		}
		ids, err := crdt.ContentIDsFromUpdateV1(part)
		if err != nil {
			wrote = true
			continue
		}
		wrote = wrote || putsIn(part, crdt.ContentKindString, crdt.ContentKindType, crdt.ContentKindFormat)
		inserted += unitsOf(ids.Inserts)
		deleted += unitsOf(crdt.ExcludeIDSet(ids.Deletes, waiting))
		waiting = crdt.MergeIDSets(waiting, ids.Deletes)
	}
	return wrote || deleted > inserted, waiting
}

func removalsWaitingIn(doc *crdt.Doc) *crdt.IDSet {
	if doc.PendingStats().DeleteRanges == 0 {
		return nil
	}
	ids, err := crdt.ContentIDsFromUpdateV1(crdt.EncodeStateAsUpdateV1(doc, doc.StateVector()))
	if err != nil {
		return nil
	}
	return ids.Deletes
}

func unitsOf(ids *crdt.IDSet) (units uint64) {
	for _, client := range ids.Clients() {
		for _, span := range ids.Ranges(client) {
			units += span.Len
		}
	}
	return units
}

func connectedCreditLocked(state *roomState) *inflightCredit {
	record := &inflightCredit{authors: make(map[string]model.Actor, len(state.writers))}
	for id := range state.writers {
		mergeAuthor(record.authors, state.connected[id])
	}
	record.lastActor, _ = soleWriter(state)
	return record
}

func (s *Service) registerConnectionLocked(state *roomState, id uint64, actor model.Actor, writable, open bool, cancel context.CancelCauseFunc) {
	state.connected[id] = actor
	state.issueAdmissions[id] = connectionIssueAdmission{open: open, cancel: cancel}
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
		delete(state.issueAdmissions, id)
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
	s.settleAdmittedLocked(withSettlementLoad(context.Background()), room, state)
}

func (s *Service) settleAdmittedLocked(ctx context.Context, room string, state *roomState) {
	generation := state.roomGeneration
	state.settling++
	s.unlockState(room, state)
	defer s.settles.Done()
	defer func() {
		state.mu.Lock()
		state.settling--
		s.unlockState(room, state)
	}()
	s.followUpSettlement(room, s.settleRoomWithin(ctx, room, generation, false))
}
