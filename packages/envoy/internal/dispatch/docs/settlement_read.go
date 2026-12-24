package docs

import (
	"context"
	"fmt"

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

func (st *settlement) readLocked(ctx context.Context, parent context.Context) (settleStep, settleOutcome) {
	s, room, state, tx := st.service, st.room, st.state, st.tx
	latest, err := latestVersion(ctx, tx, room)
	if err != nil {
		return settleDone, st.stoppedShort(err)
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
	if step, outcome := st.catchUpToHead(ctx, parent, st.stoppedShort); step != settleOn {
		return settleDone, outcome
	}
	first, err := s.readSettlementTree(state, st.doc, room, s.afterSettleAuthorsTake, false)
	if err != nil {
		if skipUnreadableSettlement(s.logger, room, err) {
			return settleDone, settleOutcome{}
		}
		return settleDone, st.stoppedShort(err)
	}
	st.first, st.read = first, first.tree
	if s.afterSettleTreeRead != nil {
		s.afterSettleTreeRead(room, st.read)
	}
	credit, err := s.settlementCredit(ctx, tx, state, room, first)
	if err != nil {
		return settleDone, st.stoppedShort(err)
	}
	st.credit = credit

	st.markdown, st.offsets, st.renderErr = renderTreeWithOffsets(st.read)
	if s.afterSettleRead != nil {
		s.afterSettleRead(room)
	}
	return settleOn, settleOutcome{}
}

func (st *settlement) catchUpToHead(ctx context.Context, parent context.Context, stop func(error) settleOutcome) (settleStep, settleOutcome) {
	s, room, tx := st.service, st.room, st.tx
	if st.roomRefusedUpdate() {
		return settleDone, st.endOnRefusedUpdate()
	}
	head, deletes, err := currentHeadAndDeletes(ctx, tx, room)
	if err != nil {
		return settleDone, stop(err)
	}
	if s.closeStaleRoom(room, s.instanceOf(st.doc), deletes) {
		return settleDone, st.endOnRefusedUpdate()
	}
	st.readHead = head
	if st.cursor == nil || st.cursor.heldThrough() == head {
		return settleOn, settleOutcome{}
	}
	outcome, err := s.catchUpRoom(ctx, tx, room, st.doc)
	switch {
	case err != nil:
		return settleDone, stop(err)
	case outcome == catchUpGone:
		return settleDone, stop(fmt.Errorf("catch the room up to the durable head: %w", errRoomReplaced))
	case outcome == catchUpReplaced:
		_ = tx.Rollback(ctx)
		refusal := fmt.Errorf("%w: room %s holds the document through update %d, and the stored history was replaced under it (head %d)",
			ErrRoomBehindHead, room, st.cursor.heldThrough(), head)
		if parent.Err() != nil || len(st.slots) > 0 {
			return settleDone, stop(refusal)
		}
		s.reloadReplacedRoom(parent, room, st.state, st.generation, st.doc, refusal)
		return settleDone, settleOutcome{next: settleReloaded}
	}
	if through := st.cursor.heldThrough(); through != head {
		return settleDone, stop(fmt.Errorf("%w: room %s holds the document through update %d after its catch-up, the stored document stands at %d",
			ErrRoomBehindHead, room, through, head))
	}
	return settleOn, settleOutcome{}
}
