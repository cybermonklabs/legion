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
	"github.com/sjawhar/envoy/poolguard"
)

type settleStep int

const (
	settleDone settleStep = iota
	settleOn
	settleWithoutRepairs
)

type settlement struct {
	service        *Service
	room           string
	state          *roomState
	doc            *crdt.Doc
	generation     uint64
	started        time.Time
	stoppedShort   func(error) settleOutcome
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
	reconciliation settlementReconciliation
	readHead       int64
	snapshotCursor int64
	published      []model.Event
	release        func()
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

func (s *Service) settleRoomWithin(parent context.Context, room string, generation uint64, mayLoad bool) (ended settleOutcome) {
	parent = store.WithRun(parent, "")
	settle := &settlement{service: s, room: room, generation: generation, started: time.Now()}
	settle.stoppedShort = func(err error) settleOutcome {
		if endsOnRefusal(err) {
			return settle.endOnRefusedUpdate()
		}
		next := settleRetry
		switch {
		case parent.Err() != nil:
			next = settleOutOfBudget
		case settle.documentRemoved(parent):
			settle.gone = true
			return settleOutcome{}
		case s.shuttingDown(room) && errors.Is(err, ErrServiceUnavailable):
			next = settleRefusedInShutdown
		}
		return settleOutcome{next: next, err: err, generation: settle.generation}
	}
	s.settleSeams.beforeStart(room)
	state := s.lockState(room)
	for retiring := state.retiring; retiring != nil; retiring = state.retiring {
		s.unlockState(room, state)
		if err := s.awaitRetirement(parent, room, retiring); err != nil {
			return settle.stoppedShort(err)
		}
		state = s.lockState(room)
	}
	if s.stopping.Load() || state.failed != nil || state.roomGeneration != generation {
		s.unlockState(room, state)
		return settleOutcome{}
	}
	state.settling++
	s.unlockState(room, state)
	defer func() {
		state.mu.Lock()
		state.settling--
		s.unlockState(room, state)
		if settle.gone && ended.next == settleEnded && ended.err == nil {
			s.roomReread.roomRemoved(parent, room)
		}
	}()
	settle.state = state
	if step, outcome := settle.take(parent, mayLoad); step != settleOn {
		return outcome
	}
	defer func() {
		if settle.full {
			s.postponeFullDocument(parent, room)
		}
	}()
	ledger := &Ledger{service: s, ownTx: true}
	settle.ledger = ledger
	defer func() { settle.ledger.Discard() }()
	defer settle.letClose()
	settle.cursor = s.cursorOf(settle.doc)
	ctx := withWholeVersionBound(withRoomCursor(poolguard.WithTransactionTracking(withLedger(parent, ledger)), settle.cursor))
	tx, err := s.store.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: wholeVersionBeginQuery})
	if err != nil {
		return settle.stoppedShort(fmt.Errorf("begin document transaction: %w", err))
	}
	defer tx.Rollback(ctx)
	if err := s.hooks.nameSettlement(ctx, tx); err != nil {
		return settle.stoppedShort(fmt.Errorf("name the settlement transaction: %w", err))
	}
	ledger.openQueue(tx)
	settle.tx = tx
	owner, open, err := lockArtifactOwner(ctx, tx, room)
	if err != nil {
		return settle.stoppedShort(err)
	}
	settle.owner, settle.issueClosed = owner, !open
	settle.gone = owner.Removed || owner.Retired
	if owner.Removed {
		return settleOutcome{}
	}
	if err := lockSettlementFence(ctx, tx, room); err != nil {
		return settle.stoppedShort(err)
	}
	ctx = withOwnerVerified(ctx)
	if step, outcome := settle.readLocked(ctx, parent); step != settleOn {
		return outcome
	}
	switch step, outcome := settle.applyStamp(ctx); step {
	case settleWithoutRepairs:
		if outcome.err != nil {
			return settle.dropRefusedRepairs(ctx, outcome)
		}
		_, outcome := settle.commitWithoutRepairs(ctx)
		return outcome
	case settleDone:
		return outcome
	}
	if step, outcome := settle.planRepairs(ctx); step != settleOn {
		return outcome
	}
	switch step, outcome := settle.commitRepairs(ctx); step {
	case settleWithoutRepairs:
		return settle.dropRefusedRepairs(ctx, outcome)
	case settleDone:
		return outcome
	}
	_, outcome := settle.commitVersion(ctx)
	return outcome
}

func lockSettlementFence(ctx context.Context, tx pgx.Tx, artifactID string) error {
	return write(ctx, tx, func(b *store.WriteBatch) error {
		b.QueueLockWait(fmt.Sprintf("take the revision fence of document %s", artifactID), `
		select 1 from document_block_versions where artifact_id = $1 for no key update
	`, artifactID)
		return nil
	})
}

func (st *settlement) take(parent context.Context, mayLoad bool) (settleStep, settleOutcome) {
	s, room, state := st.service, st.room, st.state
	shuttingDown := s.shuttingDown(room)
	if shuttingDown && !mayLoad && s.srv.GetDoc(room) == nil {
		return settleDone, settleOutcome{}
	}
	if s.srv.GetDoc(room) == nil {
		state.mu.Lock()
		state.settleWarming++
		s.unlockState(room, state)
		warmCtx := withOwnerVerified(parent)
		if shuttingDown {
			warmCtx = withShutdownLoad(warmCtx)
		}
		err := s.srv.Apply(warmCtx, room, func(_ *crdt.Doc, _ func(func(*crdt.Transaction))) {})
		state.mu.Lock()
		state.settleWarming--
		s.unlockState(room, state)
		if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
			return settleDone, st.stoppedShort(fmt.Errorf("warm document for settlement: %w", err))
		}
	}
	if s.afterSettleWarm != nil {
		s.afterSettleWarm(room)
	}
	doc := s.srv.GetDoc(room)
	if doc == nil {
		return settleDone, st.stoppedShort(fmt.Errorf("hold the room to settle: %w", errRoomReplaced))
	}
	st.doc = doc
	state.mu.Lock()
	st.generation = state.roomGeneration
	s.unlockState(room, state)
	return settleOn, settleOutcome{}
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

func (st *settlement) refuseWrite(err error) (settleStep, settleOutcome) {
	switch {
	case errors.Is(err, ErrDocumentTooLarge):
		st.full = true
		st.service.log().Warn("dispatch: a document at its item limit has no room for its settlement, which it still owes", "room", st.room, "error", err)
	case errors.Is(err, errEditsOutranItemCount):
		st.service.log().Info("dispatch: leave a document to the settlement its latest edit armed", "room", st.room, "error", err)
	default:
		return settleDone, st.abandon(err)
	}
	if st.full || st.stamp != nil || len(st.reconciliation.askAuthors) > 0 {
		return settleWithoutRepairs, settleOutcome{err: err}
	}
	return settleDone, settleOutcome{err: err}
}

func (st *settlement) dropRefusedRepairs(ctx context.Context, refused settleOutcome) settleOutcome {
	st.ledger.Discard()
	st.ledger = &Ledger{service: st.service, ownTx: true}
	st.ledger.openQueue(st.tx)
	ctx = withLedger(ctx, st.ledger)
	if err := lockSettlementFence(ctx, st.tx, st.room); err != nil {
		return st.abandon(err)
	}
	if _, outcome := st.commitWithoutRepairs(ctx); outcome.err != nil || outcome.next != settleEnded {
		return outcome
	}
	return refused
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
	if pmdoc.BlockIDRepairCount(st.read) > 0 {
		rendering := s.renderingOf(st.doc)
		read := settlementRead{point: roomPoint{cursor: st.cursor}, through: state.creditSeq.Load()}
		positioned := false
		slot, update, err := st.writeRoom(ctx, func(doc *crdt.Doc, origin any) error {
			var stampErr error
			st.reconciled, _, st.renamed, stampErr = s.stampBlockIDs(ctx, doc, origin, func() {
				if rendering != nil {
					read.point.seq, positioned = rendering.seq, true
				}
			})
			return stampErr
		})
		st.keep(slot, update)
		if err != nil {
			if len(st.slots) == 0 && skipUnreadableSettlement(s.logger, room, err) {
				return settleDone, settleOutcome{}
			}
			st.renamed = nil
			return st.refuseWrite(err)
		}
		if slot != nil {
			st.stamp = update
		}
		if positioned {
			if err := st.stampRead(ctx, read, rendering); err != nil {
				return settleDone, st.abandon(err)
			}
		}
	}

	state.mu.Lock()
	st.carried = state.recordStampedAskBlocks(st.renamed)
	if s.stopping.Load() || state.failed != nil {
		s.unlockState(room, state)
		s.discardSuppressedPersistence(room, st.slots...)
		return settleDone, settleOutcome{}
	}
	superseded := state.roomGeneration != st.generation
	if state.liveWriter != nil {
		state.settleDeferred = true
		superseded = true
	}
	if superseded {
		s.unlockState(room, state)
		if len(st.slots) == 0 {
			return settleDone, settleOutcome{}
		}
		return settleWithoutRepairs, settleOutcome{}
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

func (st *settlement) commitWithoutRepairs(ctx context.Context) (settleStep, settleOutcome) {
	s, room, tx := st.service, st.room, st.tx
	if st.stamp != nil {
		if step, outcome := st.storeStamp(ctx); step != settleOn {
			return step, outcome
		}
	}
	if err := recordStampedAskAuthors(ctx, tx, room, st.renamed, st.carried); err != nil {
		return settleDone, st.abandon(err)
	}
	if err := recordChosenAskAuthors(ctx, tx, room, st.reconciliation.askAuthors); err != nil {
		return settleDone, st.abandon(err)
	}
	settled, err := s.committedTree(ctx, tx, room, st.queuedUpdates(st.stamp))
	if err != nil {
		return settleDone, st.abandon(err)
	}
	if err := s.refreshSettledAnchors(ctx, tx, room, settled, SettlementActor); err != nil {
		return settleDone, st.abandon(err)
	}
	if err := st.ledger.writes.Send(ctx); err != nil {
		return settleDone, st.abandon(err)
	}
	st.published = st.ledger.events
	if advanced, err := s.commitSettlement(ctx, tx, st.ledger, room, authorCapture{}, nil); err != nil {
		return settleDone, st.commitFailed(advanced, fmt.Errorf("commit the settlement without its repairs: %w", err))
	}
	st.finishSlots()
	for _, event := range st.published {
		s.events.Publish(event)
	}
	return settleDone, settleOutcome{}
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
	doc, err := documentThrough(ctx, s.log(), artifactID, head, storedUpdates(ctx, tx, artifactID, head, cuts), s.maxPendingItems)
	if err != nil {
		return nil, fmt.Errorf("read the stored document of %s: %w", artifactID, err)
	}
	if doc == nil {
		doc = newDocumentCopy()
	}
	for _, update := range queued {
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			return nil, fmt.Errorf("apply the queued updates of %s to its stored document: %w", artifactID, err)
		}
	}
	guarded, err := cuts.guarded()
	if err != nil {
		return nil, err
	}
	if err := restoreGuardedScratch(doc, guarded); err != nil {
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
	reconciliation, err := s.reconcileAskBlocks(ctx, st.tx, st.room, st.owner, st.reconciled, st.credit, st.issueClosed)
	if err != nil {
		return settleDone, st.abandon(err)
	}
	if err := reconciliation.reconcileCICheckBlocks(ctx, st.tx, s.log(), st.room, st.owner, st.reconciled, st.credit.actor); err != nil {
		return settleDone, st.abandon(err)
	}
	if err := reconciliation.reconcileDecisionBlocks(ctx, st.tx, st.room, st.reconciled); err != nil {
		return settleDone, st.abandon(err)
	}
	if st.issueClosed {
		for index := range reconciliation.events {
			reconciliation.events[index].event.Actor = SettlementActor
		}
	}
	st.reconciliation = reconciliation
	if s.afterSettleReconcile != nil {
		s.afterSettleReconcile(st.room)
	}
	return settleOn, settleOutcome{}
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
	if len(st.reconciliation.repairs) > 0 {
		slot, update, err := st.writeRoom(ctx, func(doc *crdt.Doc, origin any) error {
			return s.rewriteLiveWithinItemLimit(ctx, doc, origin, st.reconciliation.repairLive)
		})
		st.keep(slot, update)
		if err != nil {
			return st.refuseWrite(fmt.Errorf("write reconciled typed blocks: %w", err))
		}
		if slot != nil {
			if err := ledger.storeRepair(ctx, tx, room, st.cursor, update); err != nil {
				return settleDone, st.abandon(fmt.Errorf("store reconciled typed blocks: %w", err))
			}
		}
	}

	st.versioned = st.reconciled
	versionRead := st.reconciledAt
	if len(st.slots) > 0 {
		update, err := mergeUpdates(st.updates)
		if err != nil {
			return settleDone, st.abandon(err)
		}
		if err := s.srv.BroadcastUpdate(ctx, room, update); err != nil {
			return settleDone, st.abandon(fmt.Errorf("broadcast document closure update: %w", err))
		}
		if versionRead, err = s.readSettlementTree(st.state, st.doc, room, s.afterSettleAuthorsTake, true); err != nil {
			return settleDone, st.abandon(err)
		}
		if err := ledger.flushThrough(ctx, tx, room, versionRead.point); err != nil {
			return settleDone, st.abandon(fmt.Errorf("store the room's updates through the settlement's version read: %w", err))
		}
		st.versioned = versionRead.tree
	}
	credit, err := s.settlementCredit(ctx, tx, st.state, room, versionRead)
	if err != nil {
		return settleDone, st.abandon(err)
	}
	st.credit = credit
	stored, err := transactionHistoryHead(ctx, tx, room)
	if err != nil {
		return settleDone, st.abandon(err)
	}
	st.snapshotCursor = stored.head
	if len(st.slots) > 0 && s.afterSettleVersionRead != nil {
		s.afterSettleVersionRead(room)
	}
	return settleOn, settleOutcome{}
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
