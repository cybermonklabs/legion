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
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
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
	parent         context.Context
	limit          *settlementLimit
	slot           *settlementSlot
	over           chan struct{}
	steady         bool
	overtaken      bool
	stored         bool
	waited         bool
	waitsSince     time.Time
	unsettledSince time.Time
	room           string
	state          *roomState
	doc            *crdt.Doc
	generation     uint64
	started        time.Time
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

func (s *Service) settleRoomWithin(parent context.Context, room string, generation uint64, mayLoad bool) (outcome settleOutcome) {
	if s.beforeSettleStart != nil {
		s.beforeSettleStart(room)
	}
	parent = store.WithRun(parent, "")
	ctx, limit := s.limitSettlement(parent)
	defer limit.close()
	st := &settlement{service: s, parent: parent, room: room, generation: generation, started: time.Now(), waitsSince: s.clock.Now(), limit: limit, over: make(chan struct{})}
	state := s.lockState(room)
	for retiring := state.retiring; retiring != nil; retiring = state.retiring {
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
	defer func() { st.leave(outcome.next) }()
	if outcome = st.run(ctx, mayLoad); outcome.next == settleStopped {
		outcome.at = st.noteStop(outcome.err)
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
	fromPage := st.parent.Value(settlementLoadKeyForFault{}) != nil && store.Fault("a-page-that-leaves-brings-the-next-try-forward")
	if !st.mayGoEarly() && !fromPage && !store.Fault("an-edit-brings-the-next-try-forward") && next.After(s.clock.Now()) {
		return settleOutcome{next: settleLater, at: next}
	}
	st.steady = stops > 0 && !store.Fault("an-edit-ends-a-try-after-a-stop")
	st.limit.stoppedBefore(stops)
	if step, outcome := st.take(ctx, mayLoad); step != settleOn {
		return outcome
	}
	return st.inTurn(ctx)
}

func (st *settlement) inTurn(ctx context.Context) settleOutcome {
	s := st.service
	st.cursor = s.cursorOf(st.doc)
	ctx = withWholeVersionBound(withRoomCursor(poolguard.WithTransactionTracking(ctx), st.cursor))
	var outcome settleOutcome
	worked := false
	err := s.store.Pool.InBackground(ctx, store.BackgroundStep{
		Name:     "settlement",
		Subject:  st.room,
		GiveWay:  st.giveWay(),
		Hold:     st.limit.hold(),
		Admit:    st.admit,
		GiveBack: func() {
			if !store.Fault("a-slot-is-kept-before-10-s") {
				st.giveBack()
			}
		},
		OutsidePlaces: store.Fault("settlements-wait-outside-the-8"),
		Options:  pgx.TxOptions{BeginQuery: wholeVersionBeginQuery},
		Opening:  st.open,
		Work: func(ctx context.Context, tx pgx.Tx) error {
			worked = true
			if outcome = st.settleLocked(withLedger(ctx, st.ledger)); outcome.err == nil {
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
		return outcome
	}
	return st.stoppedShort(err)
}

func (st *settlement) open(ctx context.Context, tx pgx.Tx, _ int) error {
	s := st.service
	if st.ledger != nil {
		st.ledger.Discard()
	}
	st.ledger, st.tx = &Ledger{service: s, ownTx: true}, tx
	ctx = withLedger(ctx, st.ledger)
	if s.hooks != nil {
		if _, err := tx.Exec(ctx, `select set_config('application_name', $1, true)`, SettlementApplicationName); err != nil {
			return fmt.Errorf("name the settlement transaction: %w", err)
		}
	}
	st.ledger.openQueue(tx, writequeue.Hooks{})
	owner, open, err := lockArtifactOwner(ctx, tx, st.room)
	st.owner, st.issueClosed = owner, !open
	return err
}

func (st *settlement) settleLocked(ctx context.Context) settleOutcome {
	if err := st.hasLock(); err != nil {
		return st.stoppedShort(err)
	}
	if st.owner.Removed {
		return settleOutcome{}
	}
	if err := lockSettlementFence(ctx, st.tx, st.room); err != nil {
		return st.stoppedShort(err)
	}
	ctx = withOwnerVerified(ctx)
	if step, outcome := st.readLocked(ctx, st.parent); step != settleOn {
		return outcome
	}
	switch step, outcome := st.applyStamp(ctx); step {
	case settleStampOnly:
		_, stamped := st.commitStamp(ctx)
		return stamped
	case settleDone:
		return outcome
	}
	if step, outcome := st.planRepairs(ctx); step != settleOn {
		return outcome
	}
	if step, outcome := st.commitRepairs(ctx); step != settleOn {
		return outcome
	}
	_, outcome := st.commitVersion(ctx)
	return outcome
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
		if store.Fault("a-caught-up-document-stays-open-at-its-limit") {
			return settleOutcome{next: settleRetry, err: err, generation: st.countedGeneration()}
		}
		s.failRoom(st.room, err)
		return settleOutcome{next: settleRoomFailed, err: err}
	case errors.Is(cause, errSettlementOvertaken) || errors.Is(err, errSettlementOvertaken):
		st.overtaken = true
		return settleOutcome{}
	}
	next := settleRetry
	switch {
	case endedByTime(cause, err, changed):
		next = settleStopped
		if store.Fault("a-stop-counts-as-a-failure") {
			next = settleRetry
		}
	case cause != nil || st.parent.Err() != nil:
		next = settleOutOfBudget
	case st.documentRemoved(st.parent):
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
	if rendering := s.renderingOf(doc); rendering != nil {
		st.limit.holdsBlocks(rendering.blockCount(doc))
	}
	return settleOn, settleOutcome{}
}

func (st *settlement) load(ctx context.Context, shuttingDown bool) error {
	s, room, state := st.service, st.room, st.state
	warmCtx := withOwnerVerified(st.parent)
	if store.Fault("a-load-ends-with-its-settlement") {
		warmCtx = withOwnerVerified(ctx)
	}
	if shuttingDown {
		warmCtx = withShutdownLoad(warmCtx)
	}
	state.mu.Lock()
	state.settling++
	state.settleWarming = true
	s.unlockState(room, state)
	load := func(ctx context.Context) (last bool, err error) {
		err = s.srv.Apply(ctx, room, func(_ *crdt.Doc, _ func(func(*crdt.Transaction))) {})
		state.mu.Lock()
		defer s.unlockState(room, state)
		state.settling--
		state.settleWarming = false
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
	case <-store.FaultNever(ctx.Done(), "a-settlement-waits-for-its-load"):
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
		st.service.discardSuppressedPersistence(st.room, st.slots...)
		if store.Fault("a-stamped-document-stays-open-at-its-limit") {
			return settleOutcome{next: settleRetry, err: err, generation: st.countedGeneration()}
		}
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
		if err := st.changes(); err != nil {
			return settleDone, st.abandon(err)
		}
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
	superseded := st.overtakenLocked()
	if state.liveWriter != nil {
		state.settleDeferred = true
		superseded = true
	}
	if superseded {
		st.overtaken = true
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
	if err := st.writes(); err != nil {
		return settleDone, st.abandon(err)
	}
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
	if err := st.ledger.writes.Send(ctx); err != nil {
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
		if err := st.changes(); err != nil {
			return settleDone, st.abandon(err)
		}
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
