package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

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
	copies         string
	needsCopies    bool
	needsCarry     bool
	lists          []store.Owner
	needsLists     bool
	needsCatchUp   bool
	readCursor     int64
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

func (s *Service) settleRoomWithin(parent context.Context, room string, generation uint64, mayLoad bool) settleOutcome {
	parent = store.WithRun(parent, "")
	// Under the test hooks the settlement is one invocation of its writer: every wait of every
	// attempt, and every attempt's transaction, shows the one name store.TestHookName gives it.
	if s.hooks != nil {
		parent = store.WithHoldApplicationName(parent, store.TestHookName(SettlementApplicationName, s.testBoot))
	}
	if s.beforeSettleStart != nil {
		s.beforeSettleStart(room)
	}
	return s.newSettlement(parent, room, generation).claimRoom(parent, mayLoad)
}

// newSettlement is a settlement of room at generation, as settleRoomWithin runs it under parent.
func (s *Service) newSettlement(parent context.Context, room string, generation uint64) *settlement {
	settle := &settlement{service: s, room: room, generation: generation}
	settle.stoppedShort = func(err error) settleOutcome {
		if endsOnRefusal(err) {
			return settle.endOnRefusedUpdate()
		}
		if errors.Is(err, ErrFormGateBusy) && parent.Err() == nil {
			return settle.waitForCarry(err)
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
	return settle
}

// claimRoom is one settlement of settleRoomWithin's: once no retirement holds the room's record, it
// claims the record (roomState.settling) unless the service is stopping, the room has failed or its
// generation has moved, takes the room (take), and runs attempts (inTransaction) until one ends the
// settlement; it gives the claim back as it returns.
func (settle *settlement) claimRoom(parent context.Context, mayLoad bool) settleOutcome {
	s, room := settle.service, settle.room
	state := s.lockState(room)
	for retiring := state.retiring; retiring != nil; retiring = state.retiring {
		s.unlockState(room, state)
		if err := s.awaitRetirement(parent, room, retiring); err != nil {
			return settle.stoppedShort(err)
		}
		state = s.lockState(room)
	}
	if s.stopping.Load() || state.failed != nil || state.roomGeneration != settle.generation {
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
	for {
		settle.needsCatchUp, settle.needsCopies, settle.needsCarry, settle.needsLists = false, false, false, false
		outcome := settle.inTransaction(parent)
		if settle.needsCarry {
			// inTransaction's deferred rollback has released every database lock and connection
			// and discarded the ledger: the lock of the list of terms is waited for holding
			// nothing, and the next attempt holds it again, read afresh, before it begins.
			if err := s.waitForCarryHold(parent, room); err != nil {
				return settle.stoppedShort(err)
			}
			continue
		}
		if settle.needsCopies || settle.needsLists {
			// inTransaction's deferred rollback has released every database lock and connection;
			// the next attempt holds the project's copy lock, or the lists' watermark rows, before
			// it begins.
			continue
		}
		if !settle.needsCatchUp {
			return outcome
		}
		// inTransaction's deferred rollback has released every database lock and connection.
		if step, outcome := settle.catchUpOutside(parent); step != settleOn {
			return outcome
		}
	}
}

func (settle *settlement) inTransaction(parent context.Context) settleOutcome {
	s, room := settle.service, settle.room
	ledger := &Ledger{service: s, ownTx: true}
	defer ledger.Discard()
	defer func() { settle.tx, settle.ledger = nil, nil }()
	settle.cursor = s.cursorOf(settle.doc)
	// A take of the project's copy lock in this transaction tries it rather than wait for it
	// (withCopyTries): an attempt that finds it held ends, and the next holds it first. So does the
	// carry's take of the lock of the list of terms (WithCarryTry): an attempt whose carry finds it
	// held ends with ErrFormGateBusy, and claimRoom waits for it before the next (waitForCarry).
	ctx := WithCarryTry(withCopyTries(withRoomCursor(poolguard.WithTransactionTracking(withLedger(parent, ledger)), settle.cursor)))
	hold, lists, err := s.settlementHold(ctx, room, settle.copies)
	if err != nil {
		return settle.stoppedShort(err)
	}
	settle.lists = lists
	tx, err := s.store.Pool.BeginHolding(ctx, pgx.TxOptions{}, hold...)
	if err != nil {
		return settle.stoppedShort(fmt.Errorf("begin document transaction: %w", err))
	}
	// Registered ahead of the rollback, so it runs once the transaction has ended: committed below
	// or rolled back by the deferred call that follows.
	if s.afterSettleTransaction != nil {
		defer s.afterSettleTransaction(room)
	}
	defer tx.Rollback(ctx)
	if name := store.HoldApplicationName(ctx); s.hooks != nil && name != "" {
		if _, err := tx.Exec(ctx, `select set_config('application_name', $1, true)`, name); err != nil {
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
	// The carry's lock is only tried, so the settlement waits inside for no holder of the list of terms.
	if step, outcome := settle.tryCarry(ctx); step != settleOn {
		return outcome
	}
	if step, outcome := settle.checkReplyLists(ctx); step != settleOn {
		return outcome
	}
	ctx = withOwnerVerified(ctx)
	if step, outcome := settle.readLocked(ctx); step != settleOn {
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

func (s *Service) settlementHold(ctx context.Context, room, copies string) ([]store.HoldStep, []store.Owner, error) {
	owner, ok, err := s.artifactOwnerHold(ctx, room)
	if err != nil || !ok {
		return nil, nil, err
	}
	steps := []store.HoldStep{
		owner.Then(func(context.Context, store.Queryer) error {
			if s.shuttingDown(room) {
				return store.ErrHoldEnds
			}
			return nil
		}),
		store.HoldKeys(store.RoomKey(room)),
	}
	if copies != "" {
		steps = append(steps, store.HoldKeys(ProjectCopiesKey(copies)))
	}
	carry, err := s.carryHold(ctx, room)
	if err != nil {
		return nil, nil, err
	}
	steps = append(steps, carry...)
	lists, err := replyListsOf(ctx, s.store.Pool, room)
	if err != nil {
		return nil, nil, err
	}
	if len(lists) > 0 {
		steps = append(steps, store.HoldStep{}.AwaitingCommentWatermarks(lists...))
	}
	return steps, lists, nil
}

const replyListsRead = `
	select distinct reply.issue_key, reply.artifact_id::text
	from (
		select a.id from asks a where a.block_artifact_id = $1::uuid
		union
		select a.id from asks a
		where a.kind = 'approval' and a.state = 'open' and ` + ApprovalDocumentsJSONPath + ` ? $2::text
	) owned
	join ask_blocks b on b.ask_id = owned.id
	join comments reply on reply.replies_to_block = b.node_id
	order by 1, 2`

func replyListsOf(ctx context.Context, q store.Queryer, room string) ([]store.Owner, error) {
	rows, err := q.Query(ctx, replyListsRead, room, room)
	if err != nil {
		return nil, fmt.Errorf("read the comment lists replying to the asks of document %s: %w", room, err)
	}
	lists, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.Owner, error) {
		var issue, artifact *string
		if err := row.Scan(&issue, &artifact); err != nil {
			return store.Owner{}, err
		}
		return *store.OwnerOf(issue, artifact), nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the comment lists replying to the asks of document %s: %w", room, err)
	}
	return lists, nil
}

const artifactOwnerRead = `select issue_key from artifacts where id = $1`

func (s *Service) artifactOwnerHold(ctx context.Context, artifactID string) (store.HoldStep, bool, error) {
	var issue *string
	switch err := s.store.Pool.QueryRow(ctx, artifactOwnerRead, artifactID).Scan(&issue); {
	case errors.Is(err, pgx.ErrNoRows):
		return store.HoldStep{}, false, nil
	case err != nil:
		return store.HoldStep{}, false, fmt.Errorf("read the owner of document %s before its transaction: %w", artifactID, err)
	}
	return store.HoldOwners(*store.OwnerOf(issue, &artifactID)), true, nil
}

func lockSettlementFence(ctx context.Context, tx pgx.Tx, artifactID string) error {
	return writeExec(ctx, tx, fmt.Sprintf("take the revision fence of document %s", artifactID), `
		select 1 from document_block_versions where artifact_id = $1 for no key update
	`, artifactID)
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
	return errors.Is(err, ErrIssueClosed) || errors.Is(err, errRoomDroppedRefusal)
}

func (st *settlement) endOnRefusedUpdate() settleOutcome {
	s := st.service
	s.discardSuppressedPersistence(st.room, st.slots...)
	instance := s.instanceOf(st.doc)
	if instance != nil && instance.cursor.droppedRefusal() && !instance.issueCloseStarted.Load() {
		s.log().Info("dispatch: document settlement ended on a room update the store will never hold: its document's delete or its issue's close refused it, or ygo logged it unobserved; the room closes and the document settles from the store",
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
	return instance != nil && (instance.issueCloseStarted.Load() || instance.cursor.droppedRefusal())
}

func (st *settlement) commitFailed(advanced bool, err error) settleOutcome {
	if advanced && len(st.slots) == 0 {
		st.service.failRoom(st.room, err)
		return settleOutcome{next: settleRoomFailed, err: err}
	}
	return st.abandon(err)
}

func (st *settlement) lockCopiesBeforeStamp(ctx context.Context) (settleStep, settleOutcome) {
	may, err := mayTakeProjectCopies(ctx, st.tx, st.room, st.owner, st.read)
	if err != nil {
		return settleDone, st.stoppedShort(err)
	}
	if !may {
		return settleOn, settleOutcome{}
	}
	err = lockProjectCopies(ctx, st.tx, st.owner)
	if held := (*copiesHeldError)(nil); errors.As(err, &held) {
		return settleDone, st.waitForCopies(held.project)
	}
	if err != nil {
		return settleDone, st.stoppedShort(err)
	}
	return settleOn, settleOutcome{}
}

func (st *settlement) waitForCopies(project string) settleOutcome {
	if st.service.shuttingDown(st.room) {
		st.service.log().Warn("dispatch: skip shutdown document settlement while its project's copy lock is held",
			"room", st.room, "project", project)
		return settleOutcome{}
	}
	if st.copies == project {
		return st.stoppedShort(fmt.Errorf("the copy lock of project %s, held before the settlement's transaction began, is held by another transaction", project))
	}
	st.copies, st.needsCopies = project, true
	return settleOutcome{}
}

func (st *settlement) tryCarry(ctx context.Context) (settleStep, settleOutcome) {
	err := st.service.tryCarryHold(ctx, st.tx, st.room)
	if errors.Is(err, ErrFormGateBusy) {
		return settleDone, st.waitForCarry(err)
	}
	if err != nil {
		return settleDone, st.stoppedShort(err)
	}
	return settleOn, settleOutcome{}
}

func (st *settlement) waitForCarry(err error) settleOutcome {
	if st.service.shuttingDown(st.room) {
		st.service.log().Warn("dispatch: skip shutdown document settlement while the form's lock is held",
			"room", st.room, "error", err)
		return settleOutcome{}
	}
	st.needsCarry = true
	return settleOutcome{}
}

func (st *settlement) checkReplyLists(ctx context.Context) (settleStep, settleOutcome) {
	lists, err := replyListsOf(ctx, st.tx, st.room)
	if err != nil {
		return settleDone, st.stoppedShort(err)
	}
	shuttingDown := st.service.shuttingDown(st.room)
	for _, list := range lists {
		if slices.Contains(st.lists, list) {
			continue
		}
		if shuttingDown {
			st.service.log().Warn("dispatch: skip shutdown document settlement while a comment list it marks is not held",
				"room", st.room, "list", list.Key)
			return settleDone, settleOutcome{}
		}
		st.needsLists = true
		return settleDone, settleOutcome{}
	}
	if shuttingDown && len(lists) > 0 {
		_, err := st.tx.Exec(ctx, store.CommentWatermarkRows, listKeys(lists, store.OwnerIssue), listKeys(lists, store.OwnerArtifact))
		if store.IsLockNotAvailable(err) {
			st.service.log().Warn("dispatch: skip shutdown document settlement while a comment list it marks is held",
				"room", st.room, "error", err)
			return settleDone, settleOutcome{}
		}
		if err != nil {
			return settleDone, st.stoppedShort(fmt.Errorf("take the watermark rows of the comment lists document %s marks: %w", st.room, err))
		}
	}
	return settleOn, settleOutcome{}
}

func listKeys(lists []store.Owner, kind store.OwnerKind) []string {
	keys := []string{}
	for _, list := range lists {
		if list.Kind == kind {
			keys = append(keys, list.Key)
		}
	}
	return keys
}

func (st *settlement) applyStamp(ctx context.Context) (settleStep, settleOutcome) {
	s, room, state := st.service, st.room, st.state
	st.reconciled = st.read
	if pmdoc.BlockIDRepairCount(st.read) > 0 {
		if step, outcome := st.lockCopiesBeforeStamp(ctx); step != settleOn {
			return step, outcome
		}
		slot, update, err := s.applySuppressed(ctx, room, st.doc, func(doc *crdt.Doc, origin any) error {
			var stampErr error
			st.reconciled, _, st.renamed, stampErr = stampBlockIDs(doc, origin)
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
	if held := (*copiesHeldError)(nil); errors.As(err, &held) && len(st.slots) == 0 {
		return settleDone, st.waitForCopies(held.project)
	}
	if err != nil {
		return settleDone, st.abandon(err)
	}
	// kept for one release: roll-window-attributes
	reconciliation.withholdAnswersWithoutRoom(s.logger, st.room, st.reconciled, st.markdown)
	if err := reconciliation.reconcileCICheckBlocks(ctx, st.tx, s.log(), s.ciOKBaselineReadOf(), st.room, st.owner, st.reconciled, st.credit.actor); err != nil {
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
	if err := ledger.flushThrough(ctx, tx, room, st.first.point); err != nil {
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
	versionRead := st.first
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
	credit, err := settlementCredit(ctx, tx, st.state, room, versionRead)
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
