package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

func (s *Service) roomSeq(live *crdt.Doc) (uint64, bool) {
	rendering := s.renderingOf(live)
	if rendering == nil {
		return 0, false
	}
	var seq uint64
	live.View(func(*crdt.ApplyView) { seq = rendering.seq })
	return seq, true
}

func (state *roomState) holdsUnstoredLocked(point roomPoint) bool {
	for _, class := range state.updateClasses {
		if class.cursor == point.cursor && class.durable && class.seq <= point.seq && !class.stored.Load() {
			return true
		}
	}
	return false
}

const documentRemovedStatement = `select not exists(select 1 from artifacts a where a.id = $1
	and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null))`

func (st *settlement) documentRemoved(ctx context.Context) bool {
	var q store.Queryer = st.service.store.Pool
	if st.tx != nil {
		q = st.tx
	}
	var removed bool
	if err := q.QueryRow(ctx, documentRemovedStatement, st.room).Scan(&removed); err != nil {
		return false
	}
	return removed
}

func (st *settlement) try(parent context.Context) settleOutcome {
	s, room := st.service, st.room
	st.run.resetTry()
	defer st.run.endTry()
	defer st.endWatch()
	if step, outcome := st.readBeforeLock(parent); step != settleOn {
		return outcome
	}
	ledger := &Ledger{service: s, ownTx: true}
	defer ledger.Discard()
	st.cursor = s.cursorOf(st.doc)
	ctx := withWholeVersionBound(withRoomCursor(poolguard.WithTransactionTracking(withLedger(parent, ledger)), st.cursor))
	tx, err := s.store.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: wholeVersionBeginQuery})
	if err != nil {
		return st.stoppedShort(fmt.Errorf("begin document transaction: %w", err))
	}
	if s.afterSettleTransaction != nil {
		defer s.afterSettleTransaction(room)
	}
	defer tx.Rollback(ctx)
	if s.hooks != nil {
		if _, err := tx.Exec(ctx, `select set_config('application_name', $1, true)`, SettlementApplicationName); err != nil {
			return st.stoppedShort(fmt.Errorf("name the settlement transaction: %w", err))
		}
	}
	ledger.writer = tx
	st.ledger, st.tx = ledger, tx
	owner, open, err := lockArtifactOwner(ctx, tx, room)
	if err != nil {
		return st.stoppedShort(err)
	}
	st.owner, st.issueClosed = owner, !open
	if owner.Removed {
		return settleOutcome{}
	}
	if err := lockSettlementFence(ctx, tx, room); err != nil {
		return st.stoppedShort(err)
	}
	ctx = withOwnerVerified(ctx)
	if step, outcome := st.readLocked(ctx, parent); step != settleOn {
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

func (st *settlement) readBeforeLock(ctx context.Context) (settleStep, settleOutcome) {
	s, room, state := st.service, st.room, st.state
	state.mu.Lock()
	st.supersede = state.supersede
	s.unlockState(room, state)
	// Registered before the tree is read: a store that commits an update the read lacks commits
	// after the read, so the watch notes it (readLocked).
	st.watch = s.cursorOf(st.doc).watchRead()
	first, err := s.readSettlementTree(state, st.doc, room, s.afterSettleAuthorsTake, false)
	if err != nil {
		if skipUnreadableSettlement(s.logger, room, err) {
			return settleDone, settleOutcome{}
		}
		return settleDone, st.stoppedShort(err)
	}
	st.first, st.read = first, first.tree
	st.watch.place(first.point.seq)
	spelled := first.tree
	if pmdoc.BlockIDRepairCount(first.tree) > 0 {
		st.stamped = withBlockIDs(first.tree, nil)
		pmdoc.EnsureBlockIDsCount(st.stamped)
		spelled = st.stamped
	}
	if !pmdoc.HoldsCandidate(spelled) {
		st.seedsUnderLock = true
		if s.afterSettleReadBeforeLock != nil {
			s.afterSettleReadBeforeLock(room)
		}
		return settleOn, settleOutcome{}
	}
	var markdown string
	st.latestBeforeLock, markdown, err = s.latestStoredVersion(ctx, room)
	if err != nil {
		return settleDone, st.stoppedShort(fmt.Errorf("read the latest document version before the settlement's lock: %w", err))
	}
	st.seeds = seedsOf(markdown)
	if err := st.seeds.seed(spelled); err != nil {
		return settleDone, st.stoppedShort(err)
	}
	st.readSpelling, _ = s.spellInRun(ctx, room, pathSettlement, settlementForm, spelled)
	if s.afterSettleReadBeforeLock != nil {
		s.afterSettleReadBeforeLock(room)
	}
	return settleOn, settleOutcome{}
}

func (st *settlement) endWatch() {
	st.watch.end()
}

func (s *Service) latestStoredVersion(ctx context.Context, artifactID string) (number int, markdown string, err error) {
	err = s.store.Pool.QueryRow(ctx, `
		select v.number, coalesce(`+versions.TextOf("v")+`, '') from artifact_versions v where v.artifact_id = $1
		order by v.number desc limit 1
	`, artifactID).Scan(&number, &markdown)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			err = nil
		}
		return -1, "", err
	}
	return number, markdown, nil
}

func (st *settlement) readLocked(ctx context.Context, parent context.Context) (settleStep, settleOutcome) {
	s, room, state, tx := st.service, st.room, st.state, st.tx
	latest, err := latestVersion(ctx, tx, room)
	if err != nil {
		return settleDone, st.stoppedShort(err)
	}
	if st.seedsUnderLock {
		st.seeds = seedsOf(latest.markdown)
	} else if latest.Number != st.latestBeforeLock {
		return st.startAgain()
	}
	st.latest = latest
	if err := s.lockSettlementCursor(ctx, tx, room); err != nil {
		if s.shuttingDown(room) {
			s.log().Warn("dispatch: skip shutdown document settlement while cursor lock is held", "room", room, "error", err)
			return settleDone, settleOutcome{}
		}
		return settleDone, st.stoppedShort(fmt.Errorf("lock document cursor: %w", err))
	}
	if s.afterSettleLock != nil {
		s.afterSettleLock(room)
	}
	if st.roomRefusedUpdate() {
		return settleDone, st.endOnRefusedUpdate()
	}
	head, deletes, err := currentHeadAndDeletes(ctx, tx, room)
	if err != nil {
		return settleDone, st.stoppedShort(err)
	}
	if s.closeStaleRoom(room, s.instanceOf(st.doc), deletes) {
		return settleDone, st.endOnRefusedUpdate()
	}
	st.readHead = head
	if seq, known := s.roomSeq(st.doc); !known || seq != st.first.point.seq {
		state.mu.Lock()
		unstored := state.holdsUnstoredLocked(st.first.point)
		storedAt, passed := st.watch.stored()
		s.unlockState(room, state)
		st.storedAtRead = -1
		// Every writer stores the instance's updates in commit order (flushRun, storeRepair), so
		// while an update the read holds is unstored, none after it is. A version committed since
		// that records a later head holds updates the read lacks, and this one would follow it with
		// older text.
		switch {
		case unstored:
		case !known || st.watch == nil || (passed && storedAt < latest.docUpdateVersion):
			return st.startAgain()
		case passed:
			st.storedAtRead = storedAt
		}
		st.owesAfterRead = true
	}
	if st.cursor != nil && st.cursor.heldThrough() != head {
		outcome, err := s.catchUpRoom(ctx, tx, room, st.doc)
		switch {
		case err != nil:
			return settleDone, st.stoppedShort(err)
		case outcome == catchUpGone:
			return settleDone, st.stoppedShort(fmt.Errorf("catch the room up to the durable head: %w", errRoomReplaced))
		case outcome == catchUpReplaced:
			_ = tx.Rollback(ctx)
			refusal := fmt.Errorf("%w: room %s holds the document through update %d, and the stored history was replaced under it (head %d)",
				ErrRoomBehindHead, room, st.cursor.heldThrough(), head)
			if parent.Err() != nil {
				return settleDone, st.stoppedShort(refusal)
			}
			s.reloadReplacedRoom(parent, room, state, st.generation, st.doc, refusal)
			return settleDone, settleOutcome{next: settleReloaded}
		}
		if through := st.cursor.heldThrough(); through != head {
			return settleDone, st.stoppedShort(fmt.Errorf("%w: room %s holds the document through update %d after its catch-up, the stored document stands at %d",
				ErrRoomBehindHead, room, through, head))
		}
		state.mu.Lock()
		superseded := state.supersede != st.supersede
		s.unlockState(room, state)
		if superseded {
			return settleDone, settleOutcome{}
		}
		return st.startAgain()
	}
	if s.afterSettleTreeRead != nil {
		s.afterSettleTreeRead(room, st.read)
	}
	credit, err := s.settlementCredit(ctx, tx, state, room, st.first)
	if err != nil {
		return settleDone, st.stoppedShort(err)
	}
	st.credit = credit

	rendered := st.read
	if st.stamped != nil {
		rendered = st.stamped
	}
	st.markdown, st.offsets, st.renderErr = st.rendering(ctx, rendered)
	if errors.Is(st.renderErr, errSpellBeforeLock) {
		return st.startAgain()
	}
	if s.afterSettleRead != nil {
		s.afterSettleRead(room)
	}
	return settleOn, settleOutcome{}
}
