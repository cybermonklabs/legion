package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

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
	settleStampOnly
)

type settlement struct {
	service        *Service
	room           string
	state          *roomState
	doc            *crdt.Doc
	generation     uint64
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
	renamed        []stampedAsk
	carried        map[string]model.Actor
	reconciled     *pmdoc.Node
	reconciledAt   settlementRead
	versioned      *pmdoc.Node
	reconciliation settlementReconciliation
	recheckCopies  bool
	readHead       int64
	snapshotCursor int64
	published      []model.Event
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

func (s *Service) settleRoomWithin(parent context.Context, room string, generation uint64, mayLoad bool) settleOutcome {
	parent = store.WithRun(parent, "")
	settle := &settlement{service: s, room: room, generation: generation}
	settle.stoppedShort = func(err error) settleOutcome {
		if endsOnRefusal(err) {
			return settle.endOnRefusedUpdate()
		}
		next := settleRetry
		switch {
		case parent.Err() != nil:
			next = settleOutOfBudget
		case settle.documentRemoved(parent):
			return settleOutcome{}
		case s.shuttingDown(room) && errors.Is(err, ErrServiceUnavailable):
			next = settleRefusedInShutdown
		}
		return settleOutcome{next: next, err: err, generation: settle.generation}
	}
	if s.beforeSettleStart != nil {
		s.beforeSettleStart(room)
	}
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
	}()
	settle.state = state
	if step, outcome := settle.take(parent, mayLoad); step != settleOn {
		return outcome
	}
	ledger := &Ledger{service: s, ownTx: true}
	defer ledger.Discard()
	settle.cursor = s.cursorOf(settle.doc)
	ctx := withWholeVersionBound(withRoomCursor(poolguard.WithTransactionTracking(withLedger(parent, ledger)), settle.cursor))
	tx, err := s.store.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: wholeVersionBeginQuery})
	if err != nil {
		return settle.stoppedShort(fmt.Errorf("begin document transaction: %w", err))
	}
	defer tx.Rollback(ctx)
	if s.hooks != nil {
		if _, err := tx.Exec(ctx, `select set_config('application_name', $1, true)`, SettlementApplicationName); err != nil {
			return settle.stoppedShort(fmt.Errorf("name the settlement transaction: %w", err))
		}
	}
	ledger.writer = tx
	settle.ledger, settle.tx = ledger, tx
	owner, open, err := lockArtifactOwner(ctx, tx, room)
	if err != nil {
		return settle.stoppedShort(err)
	}
	settle.owner, settle.issueClosed = owner, !open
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
	case settleStampOnly:
		_, stamped := settle.commitStamp(ctx)
		return stamped
	case settleDone:
		return outcome
	}
	if step, outcome := settle.planRepairs(ctx); step != settleOn {
		return outcome
	}
	if step, outcome := settle.commitRepairs(ctx); step != settleOn {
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
		state.settleWarming = true
		s.unlockState(room, state)
		warmCtx := withOwnerVerified(parent)
		if shuttingDown {
			warmCtx = withShutdownLoad(warmCtx)
		}
		err := s.srv.Apply(warmCtx, room, func(_ *crdt.Doc, _ func(func(*crdt.Transaction))) {})
		state.mu.Lock()
		state.settleWarming = false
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
		st.service.discardSuppressedPersistence(st.room, st.slots...)
		st.service.failRoom(st.room, err)
		return settleOutcome{next: settleRoomFailed, err: err}
	}
	return st.stoppedShort(err)
}

func endsOnRefusal(err error) bool {
	return errors.Is(err, ErrIssueClosed) || errors.Is(err, errRoomDroppedRefusal) || errors.Is(err, errSocketProjectAccess)
}

func (st *settlement) endOnRefusedUpdate() settleOutcome {
	s := st.service
	s.discardSuppressedPersistence(st.room, st.slots...)
	instance := s.instanceOf(st.doc)
	if instance != nil && instance.cursor.droppedRefusal() && instance.refusedAppendClose.Load() != appendCloseIssue {
		s.log().Info("dispatch: document settlement ended on a room update the store will never hold; the room closes and the document settles from the store",
			"room", st.room)
		return settleOutcome{}
	}
	s.refuseClosedIssueAppend(st.room, instance)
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
		st.service.failRoom(st.room, err)
		return settleOutcome{next: settleRoomFailed, err: err}
	}
	return st.abandon(err)
}

func (st *settlement) applyStamp(ctx context.Context) (settleStep, settleOutcome) {
	s, room, state := st.service, st.room, st.state
	st.reconciled, st.reconciledAt = st.read, settlementRead{point: st.first.point, through: st.first.through}
	if pmdoc.BlockIDRepairCount(st.read) > 0 {
		// The stamp's read, as each read of the settlement, loads the credit sequence before it
		// reads, and takes the room's commit position in the same transaction as the tree: the
		// callback runs under the document's write lock, which the room's commit note, the one
		// writer of rendering.seq, runs under too. A room that lists no rendering state gives the
		// stamp's read no position, and the settlement then keeps its first read and its credit.
		rendering := s.renderingOf(st.doc)
		read := settlementRead{point: roomPoint{cursor: st.cursor}, through: state.creditSeq.Load()}
		positioned := false
		slot, update, err := s.applySuppressed(ctx, room, st.doc, func(doc *crdt.Doc, origin any) error {
			var stampErr error
			st.reconciled, _, st.renamed, stampErr = stampBlockIDs(doc, origin, func() {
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
			return settleDone, st.abandon(err)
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
		return settleStampOnly, settleOutcome{}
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

func (st *settlement) commitStamp(ctx context.Context) (settleStep, settleOutcome) {
	s, room, tx := st.service, st.room, st.tx
	if err := st.ledger.storeRepair(ctx, tx, room, st.cursor, st.stamp); err != nil {
		return settleDone, st.abandon(fmt.Errorf("store superseded document identity update: %w", err))
	}
	if st.roomRefusedUpdate() {
		return settleDone, st.endOnRefusedUpdate()
	}
	identityUpdate, err := mergeUpdates(st.updates)
	if err != nil {
		return settleDone, st.abandon(err)
	}
	if err := s.srv.BroadcastUpdate(ctx, room, identityUpdate); err != nil {
		return settleDone, st.abandon(fmt.Errorf("broadcast superseded document identity update: %w", err))
	}
	if err := recordStampedAskAuthors(ctx, tx, room, st.renamed, st.carried); err != nil {
		return settleDone, st.abandon(err)
	}
	if err := st.ledger.runQueue(ctx, nil); err != nil {
		return settleDone, st.abandon(err)
	}
	if advanced, err := s.commitSettlement(ctx, tx, st.ledger, room, authorCapture{}, nil); err != nil {
		return settleDone, st.commitFailed(advanced, fmt.Errorf("commit superseded document identity update: %w", err))
	}
	st.finishSlots()
	return settleDone, settleOutcome{}
}

func (st *settlement) planRepairs(ctx context.Context) (settleStep, settleOutcome) {
	s := st.service
	reconciliation, err := s.reconcileAskBlocks(ctx, st.tx, st.room, st.owner, st.reconciled, st.credit, st.issueClosed)
	if err != nil {
		return settleDone, st.abandon(err)
	}
	// kept for one release: roll-window-attributes
	reconciliation.withholdAnswersWithoutRoom(s.logger, st.room, st.reconciled, st.markdown)
	if err := reconciliation.reconcileCICheckBlocks(ctx, st.tx, s.log(), st.room, st.owner, st.reconciled, st.credit.actor); err != nil {
		return settleDone, st.abandon(err)
	}
	if err := reconciliation.reconcileDecisionBlocks(ctx, st.tx, st.room, st.reconciled); err != nil {
		return settleDone, st.abandon(err)
	}
	if st.issueClosed {
		for index := range reconciliation.events {
			reconciliation.events[index].Actor = SettlementActor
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
		slot, update, err := s.applySuppressed(ctx, room, st.doc, st.reconciliation.writeLive)
		st.keep(slot, update)
		if err != nil {
			return settleDone, st.abandon(fmt.Errorf("write reconciled typed blocks: %w", err))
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
		versionRead, err = st.clearRewordedCopyOpeners(ctx, versionRead)
		if err != nil {
			return settleDone, st.abandon(err)
		}
		st.versioned = versionRead.tree
	}
	changedCopies := st.reconciliation.changedCopies(st.versioned)
	if len(changedCopies) > 0 {
		pmdoc.Walk(st.versioned, func(node *pmdoc.Node) bool {
			if changedCopies[node.ID()] && pmdoc.TypeWaitsOnPerson(node.Type) {
				st.recheckCopies = true
				return false
			}
			return true
		})
	}
	for id := range changedCopies {
		st.reconciliation.copiedFrom[id] = validatedBlockCopy{}
	}
	credit, err := s.settlementCredit(ctx, tx, st.state, room, versionRead)
	if err != nil {
		return settleDone, st.abandon(err)
	}
	st.credit = credit
	snapshotCursor, err := transactionHead(ctx, tx, room)
	if err != nil {
		return settleDone, st.abandon(err)
	}
	st.snapshotCursor = snapshotCursor
	if len(st.slots) > 0 && s.afterSettleVersionRead != nil {
		s.afterSettleVersionRead(room)
	}
	return settleOn, settleOutcome{}
}

// A peer can edit again after the live repair installs the opener. Persist the rewording
// together with removal of the now-unvalidated opener, then take attribution from that read.
func (st *settlement) clearRewordedCopyOpeners(ctx context.Context, read settlementRead) (settlementRead, error) {
	r := &st.reconciliation
	if len(staleCopyOpeners(read.tree, r.changedCopies(read.tree))) == 0 {
		return read, nil
	}
	s, room := st.service, st.room
	slot, update, err := s.applySuppressed(ctx, room, st.doc, func(doc *crdt.Doc, origin any) error {
		_, err := rewriteLive(doc, origin, func(live *pmdoc.Node) bool {
			stale := staleCopyOpeners(live, r.changedCopies(live))
			for _, node := range stale {
				withoutStoredAskAttributes(node)
			}
			return len(stale) != 0
		})
		return err
	})
	st.keep(slot, update)
	if err != nil {
		return settlementRead{}, fmt.Errorf("clear the stale copy opener: %w", err)
	}
	if slot != nil {
		if err := st.ledger.storeRepair(ctx, st.tx, room, st.cursor, update); err != nil {
			return settlementRead{}, fmt.Errorf("store removal of the stale copy opener: %w", err)
		}
		if err := s.srv.BroadcastUpdate(ctx, room, update); err != nil {
			return settlementRead{}, fmt.Errorf("broadcast removal of the stale copy opener: %w", err)
		}
	}
	read, err = s.readSettlementTree(st.state, st.doc, room, nil, true)
	if err != nil {
		return settlementRead{}, err
	}
	if len(staleCopyOpeners(read.tree, r.changedCopies(read.tree))) > 0 {
		return settlementRead{}, errors.New("the document's reworded copy regained its former opener during settlement")
	}
	if err := st.ledger.flushThrough(ctx, st.tx, room, read.point); err != nil {
		return settlementRead{}, fmt.Errorf("store the room's updates after clearing the stale copy opener: %w", err)
	}
	return read, nil
}

func (st *settlement) appendEvents(ctx context.Context, events []model.Event, caused map[int][]*graphstore.Uncaused) error {
	if len(events) == 0 {
		return nil
	}
	sink := eventSink(ctx)
	return write(ctx, st.tx, func(b *store.WriteBatch) error {
		for index, planned := range events {
			if err := st.service.events.QueueAppendWithLogins(b, planned, settlementEventLogins(planned), sink); err != nil {
				return err
			}
			if sourceKind, sourceID, ok := referenceSource(planned, st.room); ok {
				refs.QueueStamp(b, sourceKind, sourceID)
			}
			for _, stated := range caused[index] {
				graphstore.QueueCaused(b, *stated, graphstore.LatestEvent)
			}
		}
		return nil
	})
}
