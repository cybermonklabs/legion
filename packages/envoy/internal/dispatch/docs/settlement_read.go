package docs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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

func (st *settlement) lockCursor(ctx context.Context) (settleStep, settleOutcome) {
	s, wait := st.service, settlementWaitOf(st.parent)
	shuttingDown := s.shuttingDown(st.room)
	var err error
	switch {
	case shuttingDown:
		err = lockDocumentRoomWithin(ctx, st.tx, st.room, shutdownCursorWait)
	case wait != nil:
		waited := s.countWait(wait)
		err = lockDocumentRoomWithin(ctx, st.tx, st.room, max(wait.left, time.Millisecond))
		waited()
	default:
		err = lockDocumentRoom(ctx, st.tx, st.room)
	}
	switch {
	case err == nil:
		return settleOn, settleOutcome{}
	case shuttingDown:
		s.log().Warn("dispatch: skip shutdown document settlement while cursor lock is held", "room", st.room, "error", err)
		return settleDone, settleOutcome{}
	case errors.Is(err, errDocumentRoomHeld):
		err = fmt.Errorf("%w: %w", store.ErrStepWaited, err)
	}
	return settleDone, st.stoppedShort(fmt.Errorf("lock document cursor: %w", err))
}

func (st *settlement) readLocked(ctx context.Context) (settleStep, settleOutcome) {
	s, room, state, tx := st.service, st.room, st.state, st.tx
	latest, err := latestVersion(ctx, tx, room)
	if err != nil {
		return settleDone, st.stoppedShort(err)
	}
	st.latest = latest
	if step, outcome := st.lockCursor(ctx); step != settleOn {
		return step, outcome
	}
	s.serviceSeams.runAfterSettleLock(room)
	if err := st.cursor.resolved(ctx); err != nil {
		return settleDone, st.stoppedShort(err)
	}
	if st.roomRefusedUpdate() {
		return settleDone, st.endOnRefusedUpdate()
	}
	stored, deletes, err := currentHistoryHead(ctx, tx, room)
	if err != nil {
		return settleDone, st.stoppedShort(err)
	}
	if s.closeStaleRoom(room, s.instanceOf(st.doc), deletes) {
		return settleDone, st.endOnRefusedUpdate()
	}
	head, historyGeneration := stored.head, stored.generation
	st.readHead = head
	if st.cursor != nil && roomOffHistory(st.cursor.stand(), stored) {
		outcome, err := s.catchUpRoom(ctx, tx, room, st.doc)
		switch {
		case err != nil:
			return settleDone, st.stoppedShort(err)
		case outcome == catchUpGone:
			return settleDone, st.stoppedShort(fmt.Errorf("catch the room up to the durable head: %w", errRoomReplaced))
		case outcome == catchUpReplaced:
			_ = tx.Rollback(ctx)
			refusal := fmt.Errorf("%w: room %s holds the document through update %d of history generation %d, and the stored history was replaced under it (head %d, generation %d)",
				ErrRoomBehindHead, room, st.cursor.heldThrough(), st.cursor.historyGeneration(), head, historyGeneration)
			if st.parent.Err() != nil || onPeerReadLoop(st.parent) {
				return settleDone, st.stoppedShort(refusal)
			}
			s.reloadReplacedRoom(st.parent, room, state, st.generation, st.doc, refusal)
			return settleDone, settleOutcome{next: settleReloaded}
		}
		if stand := st.cursor.stand(); roomOffHistory(stand, stored) {
			return settleDone, st.stoppedShort(fmt.Errorf("%w: room %s holds the document through update %d of history generation %d after its catch-up, the stored document stands at %d, generation %d",
				ErrRoomBehindHead, room, stand.through, stand.generation, head, historyGeneration))
		}
	}
	first, err := s.readSettlementTree(state, st.doc, room, false)
	if err != nil {
		if skipUnreadableSettlement(s.logger, room, err) {
			return settleDone, settleOutcome{}
		}
		return settleDone, st.stoppedShort(err)
	}
	st.first, st.read = first, first.tree
	s.serviceSeams.runAfterSettleTreeRead(room, st.read)
	credit, err := s.settlementCredit(ctx, tx, state, room, first)
	if err != nil {
		return settleDone, st.stoppedShort(err)
	}
	st.credit = credit

	st.markdown, st.offsets, st.layout, st.renderErr = renderTreeWithLayout(st.read)
	s.serviceSeams.runAfterSettleRead(room)
	return settleOn, settleOutcome{}
}
