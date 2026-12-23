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

func (st *settlement) readLocked(ctx context.Context) (settleStep, settleOutcome) {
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
	// Catch-up can wait behind a large follower apply, so it runs outside this transaction (catchUpOutside).
	if st.cursor != nil && st.cursor.heldThrough() != head {
		st.needsCatchUp, st.readCursor = true, st.cursor.heldThrough()
		return settleDone, settleOutcome{}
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
	credit, err := settlementCredit(ctx, tx, state, room, first)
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

// catchUpOutside runs only after the read attempt's rollback, and catches the room up through the
// shared pool holding no transaction, owner lock, document lock or preparation admission
// (catchUpRoom). It answers settleOn, for a fresh attempt, only where the room moved: the catch-up
// applied rows, or the room's cursor stands elsewhere than the attempt read it. A room it leaves
// where the attempt read it - a prune whose process died between its two transactions leaves a
// checkpoint that both a load and a catch-up count as the head (headVersion), while the attempt
// compares the cursor with the newest row - stops the settlement short with ErrRoomBehindHead, a
// retry a settle delay on that counts toward maxSettleFailures, as the catch-up under the
// attempt's own lock stopped it. A history the catch-up reads as replaced is confirmed under the
// document's lock (historyReplacedUnderLock), as the follower confirms it (closeReplaced), before
// the room is closed for a reload: read without that lock, the verdict can be a write of this
// process between its cursor's advance and its commit.
func (st *settlement) catchUpOutside(parent context.Context) (settleStep, settleOutcome) {
	s, room := st.service, st.room
	if parent.Err() != nil {
		return settleDone, st.stoppedShort(parent.Err())
	}
	outcome, err := s.catchUpRoom(parent, s.store.Pool, room, st.doc)
	switch {
	case err != nil:
		return settleDone, st.stoppedShort(err)
	case outcome == catchUpGone:
		return settleDone, st.stoppedShort(fmt.Errorf("catch the room up to the durable head: %w", errRoomReplaced))
	case outcome == catchUpReplaced:
		replaced, err := s.historyReplacedUnderLock(parent, room, st.doc)
		if err != nil {
			return settleDone, st.stoppedShort(fmt.Errorf("confirm the room's stored history was replaced: %w", err))
		}
		if replaced {
			refusal := fmt.Errorf("%w: room %s holds the document through update %d, and the stored history was replaced under it (head %d)",
				ErrRoomBehindHead, room, st.cursor.heldThrough(), st.readHead)
			if parent.Err() != nil {
				return settleDone, st.stoppedShort(refusal)
			}
			s.reloadReplacedRoom(parent, room, st.state, st.generation, st.doc, refusal)
			return settleDone, settleOutcome{next: settleReloaded}
		}
	}
	if through := st.cursor.heldThrough(); outcome != catchUpApplied && through == st.readCursor {
		return settleDone, st.stoppedShort(fmt.Errorf("%w: room %s holds the document through update %d after its catch-up, the stored document stands at %d",
			ErrRoomBehindHead, room, through, st.readHead))
	}
	return settleOn, settleOutcome{}
}
