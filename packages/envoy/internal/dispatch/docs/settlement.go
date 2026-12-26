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
)

type settleStep int

const (
	settleDone settleStep = iota
	settleOn
	settleStampOnly
)

type settlement struct {
	service          *Service
	room             string
	state            *roomState
	doc              *crdt.Doc
	generation       uint64
	stoppedShort     func(error) settleOutcome
	cursor           *roomCursor
	ledger           *Ledger
	tx               pgx.Tx
	owner            artifactOwner
	latest           latestVersionRow
	issueClosed      bool
	first            settlementRead
	read             *pmdoc.Node
	markdown         string
	offsets          []pmdoc.BlockOffset
	renderErr        error
	credit           settlementVersionCredit
	slots            []*suppressSlot
	updates          [][]byte
	stamp            []byte
	renamed          []stampedAsk
	carried          map[string]model.Actor
	reconciled       *pmdoc.Node
	reconciledAt     settlementRead
	versioned        *pmdoc.Node
	reconciliation   settlementReconciliation
	readHead         int64
	snapshotCursor   int64
	published        []model.Event
	repaired         []pmdoc.Loss
	capped           *pmdoc.DocumentSpelling
	deferred         bool
	run              *spellRun
	seeds            storedSeeds
	latestBeforeLock int
	seedsUnderLock   bool
	supersede        uint64
	watch            *readWatch
	storedAtRead     int64
	owesAfterRead    bool
	respell          bool
	againAfterCommit bool
	stamped          *pmdoc.Node
	repairedRead     *pmdoc.DocumentSpelling
	readSpelling     pmdoc.DocumentSpelling
	spliced          *pmdoc.DocumentSpelling
	splicedFor       *pmdoc.Node
	cappedAt         *pmdoc.Node
}

func (st *settlement) again() *settlement {
	return &settlement{service: st.service, room: st.room, state: st.state, doc: st.doc, generation: st.generation, stoppedShort: st.stoppedShort, run: st.run, cappedAt: st.cappedAt}
}

func (st *settlement) startAgain() (settleStep, settleOutcome) {
	st.respell = true
	return settleDone, settleOutcome{}
}

func (st *settlement) unspelled() (settleStep, settleOutcome) {
	if len(st.slots) == 0 {
		return st.startAgain()
	}
	st.deferred, st.againAfterCommit = true, true
	return settleOn, settleOutcome{}
}

// restartsLocked reports, with state.mu held, whether a settlement whose room's supersede mark
// moved past its read starts again: only where a finished live write alone moved it, which moves
// no generation, and no live write is open now. A supersede that moved the generation too (a close,
// a reload, an eviction, a quiesce, a live write's start, the arming a deferred write's finish
// makes) ends it as a settlement of an older room, and an open live write defers it to that
// write's finish. A new arming alone moves the generation and not the supersede mark, and leaves
// the settlement to version what it read.
func (st *settlement) restartsLocked() bool {
	state := st.state
	if state.liveWriter != nil {
		state.settleDeferred = true
		return false
	}
	return state.roomGeneration == st.generation
}

func (st *settlement) supersededLocked() (settleStep, settleOutcome) {
	again := st.restartsLocked()
	st.service.unlockState(st.room, st.state)
	if again {
		return st.startAgain()
	}
	return settleDone, settleOutcome{}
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
		if errors.Is(err, errSpellBeforeLock) {
			_, outcome := settle.unspelled()
			return outcome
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
	run := &spellRun{service: s, settlement: true, document: room, path: pathSettlement}
	defer run.end()
	settle.run = run
	ctx := withSpellRun(parent, run)
	for restarts := 0; ; restarts++ {
		outcome := settle.try(ctx)
		if !settle.respell {
			return outcome
		}
		if run.tries >= maxSpellingTries || restarts >= 2*maxSpellingTries {
			s.countSpellingEvent(spellingEventDeferral)
			s.log().Info("dispatch: a settlement deferred its version after three tries", "artifact", room)
			s.scheduleSettle(room)
			return settleOutcome{}
		}
		if err := run.spellMissed(ctx); err != nil {
			return settle.stoppedShort(err)
		}
		settle = settle.again()
	}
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
			st.reconciled, _, st.renamed, stampErr = stampBlockIDs(doc, origin, st.stamped, func() {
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
	if state.liveWriter != nil || state.supersede != st.supersede {
		if len(st.slots) == 0 {
			return st.supersededLocked()
		}
		st.againAfterCommit = st.restartsLocked()
		s.unlockState(room, state)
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
	if st.againAfterCommit {
		return st.startAgain()
	}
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
	versionRead.tree = st.reconciled
	// Another writer can give the read's blocks their ids first: the stamp then writes nothing,
	// and the tree it leaves in reconciled is the room as it stood, which holds updates the read
	// lacks, so that tree is versioned from an exact read as a repaired one is.
	reread := len(st.slots) > 0 || st.reconciled != st.read
	if reread {
		if len(st.slots) > 0 {
			update, err := mergeUpdates(st.updates)
			if err != nil {
				return settleDone, st.abandon(err)
			}
			if err := s.srv.BroadcastUpdate(ctx, room, update); err != nil {
				return settleDone, st.abandon(fmt.Errorf("broadcast document closure update: %w", err))
			}
		}
		var err error
		if versionRead, err = s.readSettlementTree(st.state, st.doc, room, s.afterSettleAuthorsTake, true); err != nil {
			return settleDone, st.abandon(err)
		}
		if err := ledger.flushThrough(ctx, tx, room, versionRead.point); err != nil {
			return settleDone, st.abandon(fmt.Errorf("store the room's updates through the settlement's version read: %w", err))
		}
		st.versioned = versionRead.tree
		st.spliced, st.splicedFor = st.splicedSpelling(ctx, versionRead.tree), versionRead.tree
	}
	versionRead, err := st.repairSpellings(ctx, versionRead)
	switch {
	case errors.Is(err, errSpellBeforeLock) || errors.Is(err, errRoomChangedSinceRead):
		if step, outcome := st.unspelled(); step != settleOn {
			return step, outcome
		}
	case err != nil:
		return settleDone, st.abandon(err)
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
	// A room that committed after the read, before the lock, may have had its persistence store
	// those updates, at versions no record ties to the room's commits, so the head can stand past
	// an update the read lacks. Where a store of a commit past the read committed before the lock,
	// the version records the head at which the read's last update was stored (storedAtRead,
	// readLocked); otherwise no update after the read is stored, and the head is the read's
	// position.
	if st.owesAfterRead && st.storedAtRead >= 0 && !reread {
		snapshotCursor = st.storedAtRead
	}
	st.snapshotCursor = snapshotCursor
	if len(st.slots) > 0 && s.afterSettleVersionRead != nil {
		s.afterSettleVersionRead(room)
	}
	return settleOn, settleOutcome{}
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
