package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/poolguard"
)

type settleStep int

const (
	settleDone settleStep = iota
	settleOn
	settleCopyLockBusy
)

type settledRoom struct {
	service        *Service
	room           string
	state          *roomState
	doc            *crdt.Doc
	generation     uint64
	started        time.Time
	parent         context.Context
	limit          *settlementLimit
	slot           *settlementSlot
	pageWaits      bool
	steady         bool
	outrun         bool
	stored         bool
	waited         bool
	waitsSince     time.Time
	unsettledSince time.Time
}

type settlementTry struct {
	over           chan struct{}
	repaired       bool
	cursor         *roomCursor
	ledger         *Ledger
	tx             pgx.Tx
	owner          artifactOwner
	latest         latestVersionRow
	issueClosed    bool
	first          settlementRead
	read           *pmdoc.Node
	markdown       string
	offsets        []pmdoc.BlockOffset
	renderErr      error
	credit         settlementVersionCredit
	slots          []*suppressSlot
	updates        [][]byte
	stamp          []byte
	full           bool
	gone           bool
	renamed        []stampedAsk
	carried        map[string]model.Actor
	reconciled     *pmdoc.Node
	reconciledAt   settlementRead
	versioned      *pmdoc.Node
	staged         stagedVersion
	reconciliation settlementReconciliation
	readHead       int64
	snapshotCursor int64
	published      []model.Event
	places         settledPlaces
	copyLockFirst  bool
	release        func()
}

type settlement struct {
	settledRoom
	settlementTry
}

func (st *settlement) writeRoom(ctx context.Context, mutate func(doc *crdt.Doc, origin any) error) (*suppressSlot, []byte, error) {
	if st.release == nil {
		release, open := st.service.srv.holdOpen(st.room, st.doc)
		if !open {
			return nil, nil, errRoomReplaced
		}
		st.release = release
	}
	return st.service.applyHeld(ctx, st.room, st.doc, mutate)
}

func (st *settlement) letClose() {
	if st.release != nil {
		st.release()
		st.release = nil
	}
}

func (st *settlement) savedNothing(versioning bool) bool {
	return !versioning && st.snapshotCursor == st.readHead && len(st.credit.authors) == 0
}

func skipUnreadableSettlement(logger *slog.Logger, room string, err error) bool {
	switch {
	case errors.Is(err, ErrDocNewerContent):
		var newer *NewerContentError
		var elements []string
		var heldIn slog.Attr
		if errors.As(err, &newer) {
			elements = newer.Elements
			if newer.Version > 0 {
				heldIn = slog.String("held_in", fmt.Sprintf("version %d", newer.Version))
			}
		}
		logTo(logger).Warn("dispatch: settle document holding an element this build cannot read; no version written; a build that reads the element writes it",
			"room", room, "error", LoggedError(err), "elements", elements, heldIn)
	case errors.Is(err, ErrDocSchema):
		logTo(logger).Error("dispatch: settle document outside Proof schema", "room", room, "error", LoggedError(err))
	default:
		return false
	}
	return true
}

func (s *Service) settleRoomWithin(parent context.Context, room string, generation uint64, mayLoad bool) (outcome settleOutcome) {
	s.settleSeams.beforeStart(room)
	parent = store.WithRun(parent, "")
	ctx, limit := s.limitSettlement(parent)
	defer limit.close()
	st := &settlement{settledRoom: settledRoom{
		service: s, room: room, generation: generation, started: time.Now(), parent: parent,
		limit: limit, waitsSince: s.clock.Now(),
	}, settlementTry: settlementTry{over: make(chan struct{})}}
	state := s.lockState(room)
	for retiring := state.retiring; retiring != nil; retiring = state.retiring {
		st.state = state
		s.unlockState(room, state)
		if err := s.awaitRetirement(ctx, room, retiring); err != nil {
			return st.stoppedShort(err)
		}
		state = s.lockState(room)
	}
	st.state = state
	if s.stopping.Load() || state.failed != nil || state.roomGeneration != generation || !st.takePlaceLocked() {
		s.unlockState(room, state)
		return settleOutcome{}
	}
	state.settling++
	s.unlockState(room, state)
	defer func() {
		st.leave(outcome.next)
		if st.gone && outcome.next == settleEnded && outcome.err == nil {
			s.roomReread.roomRemoved(parent, room)
		}
	}()
	if outcome = st.run(ctx, mayLoad); outcome.next == settleStopped {
		outcome.at = st.noteStop(outcome.err)
	}
	if st.full {
		s.postponeFullDocument(parent, room)
	}
	return outcome
}

func (st *settlement) run(ctx context.Context, mayLoad bool) settleOutcome {
	s := st.service
	if err := st.admit(ctx, false); err != nil {
		return st.stoppedShort(err)
	}
	stops, next, err := s.settlementStops(ctx, st.room)
	if err != nil {
		return st.stoppedShort(err)
	}
	if !st.mayGoEarly() && next.After(s.clock.Now()) {
		return settleOutcome{next: settleLater, at: next}
	}
	st.steady = stops > 0
	st.limit.stoppedBefore(stops)
	if step, outcome := st.take(ctx, mayLoad); step != settleOn {
		return outcome
	}
	step, outcome := st.inTurn(ctx)
	if step == settleCopyLockBusy {
		st.again()
		_, outcome = st.inTurn(ctx)
	}
	return outcome
}

func (st *settlement) again() {
	st.waited, st.waitsSince = false, st.service.clock.Now()
	state := st.state
	state.mu.Lock()
	defer state.mu.Unlock()
	close(st.over)
	st.settlementTry = settlementTry{copyLockFirst: true, over: make(chan struct{})}
	st.limit.beginAgain()
	if !st.unsettledSince.IsZero() {
		state.unsettledSince = st.unsettledSince
	}
	if state.settlementRunning == st {
		state.settlementRunning = nil
	}
	if state.settlementWaiting != nil {
		st.limit.leave(errSettlementOvertaken)
		return
	}
	state.settlementWaiting = st
}

func (st *settlement) inTurn(ctx context.Context) (settleStep, settleOutcome) {
	s := st.service
	st.cursor = s.cursorOf(st.doc)
	ctx = withWholeVersionBound(withRoomCursor(poolguard.WithTransactionTracking(ctx), st.cursor))
	step, outcome := settleDone, settleOutcome{}
	worked := false
	defer st.letClose()
	err := s.store.Pool.InBackground(ctx, store.BackgroundStep{
		Name:     "settlement",
		Subject:  st.room,
		GiveWay:  st.giveWay(),
		Hold:     st.limit.hold(),
		Admit:    st.admit,
		GiveBack: st.giveBack,
		Settings: store.StatementTimeoutSetting(wholeVersionStatementTimeout),
		Opening:  st.open,
		Work: func(ctx context.Context, tx pgx.Tx) error {
			worked = true
			if step, outcome = st.settleLocked(withLedger(ctx, st.ledger)); outcome.err == nil {
				_ = tx.Rollback(ctx)
			}
			return outcome.err
		},
	})
	if st.ledger != nil {
		st.ledger.Discard()
	}
	st.tx = nil
	var held *store.HoldEndedError
	if worked && !errors.As(err, &held) {
		return step, outcome
	}
	return settleDone, st.stoppedShort(err)
}

func (st *settlement) open(ctx context.Context, tx pgx.Tx, _ int) error {
	s := st.service
	if st.ledger != nil {
		st.ledger.Discard()
	}
	st.ledger, st.tx = &Ledger{service: s, ownTx: true, schema: pmdoc.ServedSchema(), pinned: true}, tx
	ctx = withLedger(ctx, st.ledger)
	if err := s.hooks.nameSettlement(ctx, s.store.Pool, tx); err != nil {
		return fmt.Errorf("name the settlement transaction: %w", err)
	}
	st.ledger.openQueue(tx)
	owner, open, err := lockArtifactOwner(ctx, tx, st.room)
	st.owner, st.issueClosed = owner, !open
	st.gone = owner.Removed || owner.Retired
	if err != nil || owner.Removed {
		return err
	}
	if st.copyLockFirst && owner.IssueKey == nil && owner.Project != "" {
		lock := store.AdvisoryLock{Space: advisorystore.ProjectCopiesNamespace, Key: `hashtext($1)`, Arg: owner.Project}
		if err := store.LockAdvisoryTake(ctx, tx, lock, advisorystore.LockProjectCopies(owner.Project)); err != nil {
			return fmt.Errorf("lock the project's copied asks: %w", err)
		}
	}
	return store.ClaimDocument(tx, *store.OwnerOf(owner.IssueKey, &st.room), st.room)
}

func (st *settlement) settleLocked(ctx context.Context) (settleStep, settleOutcome) {
	if err := st.hasLock(); err != nil {
		return settleDone, st.stoppedShort(err)
	}
	if st.owner.Removed {
		return settleDone, settleOutcome{}
	}
	if err := lockSettlementFence(ctx, st.tx, st.room); err != nil {
		return settleDone, st.stoppedShort(err)
	}
	ctx = withOwnerVerified(ctx)
	if step, outcome := st.readLocked(ctx); step != settleOn {
		return step, outcome
	}
	ctx = withRoomHeld(ctx)
	if step, outcome := st.applyStamp(ctx); step != settleOn {
		return step, outcome
	}
	if step, outcome := st.planRepairs(ctx); step != settleOn {
		return step, outcome
	}
	if step, outcome := st.commitRepairs(ctx); step != settleOn {
		return step, outcome
	}
	return st.commitVersion(ctx)
}

func (st *settlement) stoppedShort(err error) settleOutcome {
	s := st.service
	if endsOnRefusal(err) {
		return st.endOnRefusedUpdate()
	}
	cause, changed := st.limit.ended()
	switch {
	case cause != nil && changed:
		err = fmt.Errorf("%w: %w", cause, err)
		s.failRoom(st.room, err)
		return settleOutcome{next: settleRoomFailed, err: err}
	case errors.Is(cause, errSettlementOvertaken) || errors.Is(err, errSettlementOvertaken):
		st.outrun = true
		return settleOutcome{}
	}
	next := settleRetry
	switch {
	case endedByTime(cause, err, changed):
		next = settleStopped
	case cause != nil || st.parent.Err() != nil:
		next = settleOutOfBudget
	case st.documentRemoved(st.parent):
		st.gone = true
		return settleOutcome{}
	case s.shuttingDown(st.room) && errors.Is(err, ErrServiceUnavailable):
		next = settleRefusedInShutdown
	}
	if cause != nil && !errors.Is(err, cause) {
		err = fmt.Errorf("%w: %w", cause, err)
	}
	return settleOutcome{next: next, err: err, generation: st.countedGeneration()}
}

func lockSettlementFence(ctx context.Context, tx pgx.Tx, artifactID string) error {
	return write(ctx, tx, func(b *store.WriteBatch) error {
		b.QueueLockWait(fmt.Sprintf("take the revision fence of document %s", artifactID), `
		select 1 from document_block_versions where artifact_id = $1 for no key update
	`, artifactID)
		return nil
	})
}

func (st *settlement) take(ctx context.Context, mayLoad bool) (settleStep, settleOutcome) {
	s, room, state := st.service, st.room, st.state
	shuttingDown := s.shuttingDown(room)
	if shuttingDown && !mayLoad && s.srv.GetDoc(room) == nil {
		return settleDone, settleOutcome{}
	}
	if s.srv.GetDoc(room) == nil {
		if err := st.load(ctx, shuttingDown); err != nil && !errors.Is(err, websocket.ErrNoChanges) {
			return settleDone, st.stoppedShort(fmt.Errorf("warm document for settlement: %w", err))
		}
	}
	s.serviceSeams.runAfterSettleWarm(room)
	doc := s.srv.GetDoc(room)
	if doc == nil {
		return settleDone, st.stoppedShort(fmt.Errorf("hold the room to settle: %w", errRoomReplaced))
	}
	st.doc = doc
	state.mu.Lock()
	st.generation = state.roomGeneration
	s.unlockState(room, state)
	if rendering := s.renderingOf(doc); rendering != nil {
		st.limit.holdsBlocks(rendering.blockCount(doc))
	}
	return settleOn, settleOutcome{}
}

func (st *settlement) load(ctx context.Context, shuttingDown bool) error {
	s, room, state := st.service, st.room, st.state
	warmCtx := withOwnerVerified(st.parent)
	if shuttingDown {
		warmCtx = withShutdownLoad(warmCtx)
	}
	state.mu.Lock()
	state.settling++
	state.settleWarming++
	s.unlockState(room, state)
	load := func(ctx context.Context) (last bool, err error) {
		err = s.srv.Apply(ctx, room, func(_ *crdt.Doc, _ func(func(*crdt.Transaction))) {})
		state.mu.Lock()
		defer s.unlockState(room, state)
		state.settling--
		state.settleWarming--
		return state.settling == 0, err
	}
	if !s.admit(&s.settles) {
		_, err := load(warmCtx)
		return err
	}
	loaded := make(chan error, 1)
	go func() {
		defer s.settles.Done()
		last, err := load(poolguard.ForConcurrentWorker(warmCtx))
		loaded <- err
		if last {
			s.releaseIfUnused(room)
			s.retireSettlementRoom(room)
		}
	}()
	select {
	case err := <-loaded:
		return err
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (st *settlement) keep(slot *suppressSlot, update []byte) {
	if slot != nil {
		st.slots, st.updates = append(st.slots, slot), append(st.updates, update)
	}
}

func (st *settlement) finishSlots() {
	for index, slot := range st.slots {
		st.service.finishSuppressedPersistence(slot, st.updates[index])
	}
}

func (st *settlement) abandon(err error) settleOutcome {
	if endsOnRefusal(err) {
		return st.endOnRefusedUpdate()
	}
	if len(st.slots) > 0 {
		st.service.failRoom(st.room, err)
		st.service.discardSuppressedPersistence(st.room, st.slots...)
		return settleOutcome{next: settleRoomFailed, err: err}
	}
	return st.stoppedShort(err)
}

func (st *settlement) refuseWrite(ctx context.Context, err error) settleOutcome {
	switch {
	case errors.Is(err, ErrDocumentTooLarge):
		st.full = true
		st.service.log().Warn("dispatch: a document at its item limit has no room for its settlement, which it still owes", "room", st.room, "error", err)
	case errors.Is(err, errEditsOutranItemCount):
		st.service.log().Info("dispatch: leave a document to the settlement its latest edit armed", "room", st.room, "error", err)
	default:
		return st.abandon(err)
	}
	return st.storeWithoutRepairs(ctx, settleOutcome{err: err})
}

func refusedByItemCount(err error) bool {
	return errors.Is(err, ErrDocumentTooLarge) || errors.Is(err, errEditsOutranItemCount)
}

func (st *settlement) storeWithoutRepairs(ctx context.Context, next settleOutcome) settleOutcome {
	if !st.full && st.stamp == nil && len(st.reconciliation.askAuthors) == 0 {
		return next
	}
	s, room, tx := st.service, st.room, st.tx
	st.ledger.Discard()
	st.ledger = &Ledger{service: s, ownTx: true, schema: st.ledger.schema, pinned: true}
	st.ledger.openQueue(tx)
	ctx = withLedger(ctx, st.ledger)
	if err := lockSettlementFence(ctx, tx, room); err != nil {
		return st.abandon(err)
	}
	if err := st.writes(); err != nil {
		return st.abandon(err)
	}
	if st.stamp != nil {
		if step, outcome := st.storeStamp(ctx); step != settleOn {
			return outcome
		}
	}
	if err := recordStampedAskAuthors(ctx, tx, room, st.renamed, st.carried); err != nil {
		return st.abandon(err)
	}
	if err := recordChosenAskAuthors(ctx, tx, room, st.reconciliation.askAuthors); err != nil {
		return st.abandon(err)
	}
	again := next.next == settleOvertaken || errors.Is(next.err, errCopyLockBusy)
	if !again || st.places.decideRows() {
		settled, err := s.committedTree(ctx, tx, room, st.queuedUpdates(st.stamp))
		if err != nil {
			return st.abandon(err)
		}
		if again {
			err = s.refreshAnchorsOf(ctx, tx, room, settled, SettlementActor, anchorRefreshing{settled: &st.places, quoteStays: true, decidedAlone: true})
		} else {
			err = s.endWithoutVersion(ctx, tx, room, settled, SettlementActor, &st.places)
		}
		if err != nil {
			return st.abandon(err)
		}
	}
	if err := st.ledger.writes.Send(ctx); err != nil {
		return st.abandon(err)
	}
	st.published = st.ledger.events
	if advanced, err := s.commitSettlement(ctx, tx, st.ledger, room, authorCapture{}, nil); err != nil {
		return st.commitFailed(advanced, fmt.Errorf("commit the settlement without its repairs: %w", err))
	}
	st.finishSlots()
	for _, event := range st.published {
		s.events.Publish(event)
	}
	return next
}

func endsOnRefusal(err error) bool {
	return errors.Is(err, ErrIssueClosed) || errors.Is(err, errRoomDroppedRefusal) || errors.Is(err, errSocketProjectAccess)
}

func (st *settlement) endOnRefusedUpdate() settleOutcome {
	s := st.service
	defer s.discardSuppressedPersistence(st.room, st.slots...)
	instance := s.instanceOf(st.doc)
	if instance != nil && instance.cursor.droppedRefusal() && instance.refusedAppendClose.Load() != appendCloseIssue {
		s.log().Info("dispatch: document settlement ended on a room update the store will never hold; the room closes and the document settles from the store",
			"room", st.room)
		return settleOutcome{}
	}
	s.refuseClosedIssueAppend(st.room, instance, st.started)
	s.log().Info("dispatch: document settlement ended on a room update its closed issue refused; the room closes and the document settles from the store",
		"room", st.room)
	return settleOutcome{}
}

func (st *settlement) roomRefusedUpdate() bool {
	instance := st.service.instanceOf(st.doc)
	return instance != nil && (instance.refusedAppendClose.Load() == appendCloseIssue || instance.cursor.droppedRefusal())
}

func (st *settlement) commitFailed(advanced bool, err error) settleOutcome {
	if advanced && len(st.slots) == 0 {
		return settleOutcome{next: settleRoomFailed, err: err}
	}
	return st.abandon(err)
}

func (st *settlement) applyStamp(ctx context.Context) (settleStep, settleOutcome) {
	s, room, state := st.service, st.room, st.state
	st.reconciled, st.reconciledAt = st.read, settlementRead{point: st.first.point, through: st.first.through}
	marks, err := s.marksToPlace(ctx, st.tx, room, st.read)
	if err != nil {
		return settleDone, st.abandon(err)
	}
	decision, err := decidePlaces(st.read, marks)
	if err != nil {
		return settleDone, st.abandon(err)
	}
	st.places = decision.settledPlaces
	if pmdoc.BlockIDRepairCount(st.read) > 0 || decision.outside {
		rendering := s.renderingOf(st.doc)
		read := settlementRead{point: roomPoint{cursor: st.cursor}, through: state.creditSeq.Load()}
		positioned := false
		slot, update, err := st.writeRoom(ctx, func(doc *crdt.Doc, origin any) error {
			stamped, err := s.stampDocument(ctx, doc, origin, marks, st.changes, func() {
				if rendering != nil {
					read.point.seq, positioned = rendering.seq, true
				}
			})
			st.reconciled, st.renamed, st.places = stamped.tree, stamped.renamed, stamped.places
			return err
		})
		st.keep(slot, update)
		if err != nil {
			if len(st.slots) == 0 && skipUnreadableSettlement(s.logger, room, err) {
				return settleDone, settleOutcome{}
			}
			st.renamed = nil
			return settleDone, st.refuseWrite(ctx, err)
		}
		if slot != nil {
			st.stamp = update
		}
		if positioned {
			if err := st.stampRead(ctx, read, rendering); err != nil {
				return settleDone, st.abandon(err)
			}
		}
		s.serviceSeams.runAfterSettleStamp(room)
	}

	state.mu.Lock()
	st.carried = state.recordStampedAskBlocks(st.renamed)
	if s.stopping.Load() || state.failed != nil {
		s.unlockState(room, state)
		s.discardSuppressedPersistence(room, st.slots...)
		return settleDone, settleOutcome{}
	}
	superseded := st.overtakenLocked()
	if state.liveWriter != nil {
		state.settleDeferred = true
		superseded = true
	}
	if superseded {
		st.outrun = true
		s.unlockState(room, state)
		if len(st.slots) == 0 {
			return settleDone, settleOutcome{}
		}
		return settleDone, st.storeWithoutRepairs(ctx, settleOutcome{})
	}
	st.credit.askSources = state.askSources()
	state.mu.Unlock()
	if err := recordStampedAskAuthors(ctx, st.tx, room, st.renamed, st.carried); err != nil {
		return settleDone, st.abandon(err)
	}
	return settleOn, settleOutcome{}
}

func (st *settlement) stampRead(ctx context.Context, read settlementRead, rendering *roomRendering) error {
	s := st.service
	if st.stamp == nil {
		s.drainReadPoint(st.room, rendering, read.point.seq)
	}
	credit, err := s.settlementCredit(ctx, st.tx, st.state, st.room, read)
	if err != nil {
		return err
	}
	st.credit, st.reconciledAt = credit, read
	return nil
}

func (st *settlement) overtaken(by error) settleOutcome {
	return settleOutcome{next: settleOvertaken, generation: st.countedGeneration(), err: by}
}

func (st *settlement) storeStamp(ctx context.Context) (settleStep, settleOutcome) {
	if err := st.ledger.storeRepair(ctx, st.tx, st.room, st.cursor, st.stamp); err != nil {
		return settleDone, st.abandon(fmt.Errorf("store the block ids alone: %w", err))
	}
	if st.roomRefusedUpdate() {
		return settleDone, st.endOnRefusedUpdate()
	}
	identityUpdate, err := mergeUpdates(st.updates)
	if err != nil {
		return settleDone, st.abandon(err)
	}
	if err := st.service.srv.BroadcastUpdate(ctx, st.room, identityUpdate); err != nil {
		return settleDone, st.abandon(fmt.Errorf("broadcast the block ids stored alone: %w", err))
	}
	return settleOn, settleOutcome{}
}

func (s *Service) committedTree(ctx context.Context, tx pgx.Tx, artifactID string, queued [][]byte) (*pmdoc.Node, error) {
	head, err := s.persistence.pgVersioned().head(ctx, tx, artifactID)
	if err != nil {
		return nil, err
	}
	cuts, err := readGuardedCuts(ctx, tx, artifactID, int64(head))
	if err != nil {
		return nil, err
	}
	doc, err := documentThrough(ctx, s.log(), artifactID, head, storedUpdates(tx, artifactID, head, cuts), s.maxPendingItems)
	if err != nil {
		return nil, fmt.Errorf("read the stored document of %s: %w", artifactID, err)
	}
	if doc == nil {
		doc = newDocumentCopy()
	}
	for _, update := range queued {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			return nil, fmt.Errorf("apply the queued updates of %s to its stored document: %w", artifactID, err)
		}
	}
	if err := cuts.restore(ctx, doc); err != nil {
		return nil, fmt.Errorf("judge the guarded part of the stored document of %s: %w", artifactID, err)
	}
	return treeOf(doc)
}

func (st *settlement) queuedUpdates(repair []byte) [][]byte {
	var queued [][]byte
	if flush := st.ledger.flushFor(st.room); flush != nil {
		for _, class := range flush.classes {
			queued = append(queued, class.update)
		}
	}
	if repair == nil {
		return queued
	}
	return append(queued, repair)
}

func (st *settlement) planRepairs(ctx context.Context) (settleStep, settleOutcome) {
	s := st.service
	reconciliation, err := s.reconcileAskBlocks(ctx, st.tx, st.room, st.owner, st.reconciled, st.latest, st.credit, st.issueClosed)
	if errors.Is(err, errCopyLockBusy) {
		return st.copyLockBusy(ctx)
	}
	if err != nil {
		return settleDone, st.abandon(err)
	}
	if err := st.reconcileOtherBlocks(ctx, &reconciliation); err != nil {
		return settleDone, st.abandon(err)
	}
	if st.issueClosed {
		for index := range reconciliation.events {
			reconciliation.events[index].event.Actor = SettlementActor
		}
	}
	st.reconciliation = reconciliation
	s.serviceSeams.runAfterSettleReconcile(st.room)
	return settleOn, settleOutcome{}
}

func (st *settlement) copyLockBusy(ctx context.Context) (settleStep, settleOutcome) {
	busy := settleOutcome{next: settleRetry, err: errCopyLockBusy, generation: st.countedGeneration()}
	if outcome := st.storeWithoutRepairs(ctx, busy); !errors.Is(outcome.err, errCopyLockBusy) {
		return settleDone, outcome
	}
	return settleCopyLockBusy, busy
}

func (st *settlement) reconcileOtherBlocks(ctx context.Context, reconciliation *settlementReconciliation) error {
	if err := reconciliation.reconcileCICheckBlocks(ctx, st.tx, st.service.log(), st.room, st.owner, st.reconciled, st.credit.actor); err != nil {
		return err
	}
	return reconciliation.reconcileDecisionBlocks(ctx, st.tx, st.room, st.reconciled)
}

func (st *settlement) commitRepairs(ctx context.Context) (settleStep, settleOutcome) {
	s, room, tx, ledger := st.service, st.room, st.tx, st.ledger
	if err := ledger.flushThrough(ctx, tx, room, st.reconciledAt.point); err != nil {
		return settleDone, st.abandon(fmt.Errorf("store the room's updates through the settlement's read: %w", err))
	}
	if st.stamp != nil {
		if err := ledger.storeRepair(ctx, tx, room, st.cursor, st.stamp); err != nil {
			return settleDone, st.abandon(fmt.Errorf("store document identity update: %w", err))
		}
	}
	if st.reconciliation.changedTree() {
		slot, update, err := st.writeRoom(ctx, func(doc *crdt.Doc, origin any) error {
			return s.rewriteLiveWithinItemLimit(ctx, doc, origin, st.changes, st.reconciliation.writeLive)
		})
		st.keep(slot, update)
		st.repaired = slot != nil
		if err != nil {
			if errors.Is(err, errPlanOvertaken) {
				return settleDone, st.storeWithoutRepairs(ctx, st.overtaken(err))
			}
			if refusedByItemCount(err) && schemaMovedFrom(ledger.schema) != nil {
				return settleDone, st.storeWithoutRepairs(ctx, st.overtaken(errSchemaMoved))
			}
			return settleDone, st.refuseWrite(ctx, fmt.Errorf("write reconciled typed blocks: %w", err))
		}
		if slot != nil {
			if err := ledger.storeRepair(ctx, tx, room, st.cursor, update); err != nil {
				return settleDone, st.abandon(fmt.Errorf("store reconciled typed blocks: %w", err))
			}
		}
	}

	if len(st.slots) > 0 {
		update, err := mergeUpdates(st.updates)
		if err != nil {
			return settleDone, st.abandon(err)
		}
		if err := s.srv.BroadcastUpdate(ctx, room, update); err != nil {
			return settleDone, st.abandon(fmt.Errorf("broadcast document closure update: %w", err))
		}
	}
	if err := st.readVersion(ctx); err != nil {
		return settleDone, st.abandon(err)
	}
	return settleOn, settleOutcome{}
}

func (st *settlement) readVersion(ctx context.Context) error {
	s, room, tx := st.service, st.room, st.tx
	st.versioned = st.reconciled
	read := st.reconciledAt
	if len(st.slots) > 0 {
		st.ledger.tookSchema(room, pmdoc.ServedSchema())
		var err error
		if read, err = s.readSettlementTree(st.state, st.doc, room, true); err != nil {
			return err
		}
		if err := st.ledger.flushThrough(ctx, tx, room, read.point); err != nil {
			return fmt.Errorf("store the room's updates through the settlement's version read: %w", err)
		}
		st.versioned = read.tree
	}
	credit, err := s.settlementCredit(ctx, tx, st.state, room, read)
	if err != nil {
		return err
	}
	st.credit = credit
	stored, err := transactionHistoryHead(ctx, tx, room)
	if err != nil {
		return err
	}
	st.snapshotCursor = stored.head
	s.serviceSeams.runAfterSettleVersionRead(room, len(st.slots) > 0)
	return nil
}

func (st *settlement) appendEvents(ctx context.Context, events ...settlementEvent) error {
	if len(events) == 0 {
		return nil
	}
	sink := eventSink(ctx)
	return write(ctx, st.tx, func(b *store.WriteBatch) error {
		for _, planned := range events {
			if planned.ask != nil {
				if err := planned.ask.Append(b, st.service.events, sink); err != nil {
					return err
				}
				continue
			}
			if err := st.service.events.QueueAppend(b, planned.event, sink); err != nil {
				return err
			}
			if planned.event.Type == "artifact.version" {
				refs.QueueStamp(b, "artifact", st.room)
			}
			for _, facts := range planned.facts {
				graphstore.QueueCaused(b, *facts, graphstore.LatestEvent)
			}
		}
		return nil
	})
}
