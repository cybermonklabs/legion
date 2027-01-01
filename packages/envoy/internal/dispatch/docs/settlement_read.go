package docs

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync/atomic"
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

var lockProbeSettled atomic.Bool

func (st *settlement) readLocked(ctx context.Context) (settleStep, settleOutcome) {
	s, room, state, tx := st.service, st.room, st.state, st.tx
	latest, err := latestVersion(ctx, tx, room)
	if err != nil {
		return settleDone, st.stoppedShort(err)
	}
	st.latest = latest
	slog.Warn("PROBE a settlement asks for the document", "room", room, "at", time.Now().UTC().Format("15:04:05.000000"))
	if err := s.lockSettlementCursor(ctx, tx, room); err != nil {
		slog.Warn("PROBE a settlement did not get the document", "room", room, "at", time.Now().UTC().Format("15:04:05.000000"), "error", err)
		if s.shuttingDown(room) {
			s.log().Warn("dispatch: skip shutdown document settlement while cursor lock is held", "room", room, "error", err)
			return settleDone, settleOutcome{}
		}
		return settleDone, st.stoppedShort(fmt.Errorf("lock document cursor: %w", err))
	}
	s.settleSeams.afterLock(room)
	slog.Warn("PROBE a settlement has the document", "room", room, "at", time.Now().UTC().Format("15:04:05.000000"), "edits_queued", s.ProbeQueuedEdits())
	var bound int64
	if err := tx.QueryRow(ctx, `select coalesce(max(classid::bigint), 0) from pg_locks where locktype = 'advisory' and classid in (7361, 7362) and objid::bigint = $1 and granted
		and database = (select oid from pg_database where datname = current_database())`, os.Getpid()).Scan(&bound); err != nil {
		return settleDone, st.stoppedShort(err)
	}
	if bound != 0 && lockProbeSettled.CompareAndSwap(false, true) {
		slog.Warn("PROBE a settlement holds the document", "room", room)
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(7360, $1::int)`, os.Getpid()); err != nil {
			return settleDone, st.stoppedShort(err)
		}
		for range 400 {
			var held bool
			if err := tx.QueryRow(ctx, `select exists (select from pg_locks where relation = 'public.doc_updates'::regclass and mode = 'ShareLock' and granted)`).Scan(&held); err != nil {
				return settleDone, st.stoppedShort(err)
			}
			if held {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(300 * time.Millisecond)
		if bound == 7362 {
			if _, err := tx.Exec(ctx, `set local statement_timeout = '20s'`); err != nil {
				return settleDone, st.stoppedShort(err)
			}
		}
		slog.Warn("PROBE the settlement reads on", "room", room, "edits_queued", s.ProbeQueuedEdits())
	}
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
			if st.parent.Err() != nil {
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

	st.markdown, st.offsets, st.renderErr = renderTreeWithOffsets(st.read)
	s.serviceSeams.runAfterSettleRead(room)
	return settleOn, settleOutcome{}
}
