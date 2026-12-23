package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (p *PgVersioned) appendUpdateTxClass(ctx context.Context, tx pgx.Tx, room string, update []byte, contentChanged bool, kind appendKind, owes bool) (persistence.Version, error) {
	version, _, err := p.appendUpdatesTx(ctx, tx, room, []BrowserUpdate{{Update: update, ContentChanged: contentChanged}}, kind, nil, false, owes)
	return version, err
}

// AppendRoomUpdatesTx appends inside tx the run of updates a room of this process has already
// applied, in the room's commit order, with the class and the in-flight credit its update observer
// recorded for each, as one append of flush, the run the appending transaction stores of that room
// instance (flushThrough). The room decoded each when it applied it, so none is decoded again.
// flush is what gates the append: the instance's cursor with the versions this flush has appended
// for it folded in, since a transaction that flushes a room it holds no write of (a settlement, a
// version's capture, the block-id backfill) gates its flush appends by that flush
// (appendingCursor). The room's own persistence worker reaches the gate another way, in its
// batch's first pipeline (queueAppendGate, PgVersioned.AppendRoomFlush).
//
// It takes no lock of its own: every flush runs under the room's advisory lock already, the
// session-level one on the room's own persistence worker's connection and the transaction-level
// one on every other writer's, taken before the head the flush is gated on was read
// (Service.flushThrough states the rule and names the callers). A second acquisition would cost a
// round trip and grant what the caller holds.
//
// It answers the first version the run stored and how many of the run it stored, which the caller
// judges (Service.flushThrough): the gate admits a prefix of a browser's run and no more, cutting
// it at the first update its document's closed issue no longer admits (gateAppend), and a flush
// left short of its run fails with ErrIssueClosed, so the transaction that joined it rolls back
// and stores nothing of the run. The prefix rule is the room's own batch path's (appendRoomTx),
// which stores what the room took in time and leaves the refused rest queued, unstored and
// unmarked, for its own call to meet the gate again, which refuses it and closes the room for its
// issue.
//
// A run of an instance that holds an update the store never will is refused whole
// (errRoomDroppedRefusal, roomCursor.refusalDropped), and so is every other append of that
// instance in the transaction, the update a write derived and a repair included.
func (p *PgVersioned) AppendRoomUpdatesTx(ctx context.Context, tx pgx.Tx, room string, flush *RoomFlush, updates []BrowserUpdate) (persistence.Version, int, error) {
	return p.appendUpdatesTx(ctx, tx, room, updates, appendBrowser, flush, true, true)
}

func (p *PgVersioned) appendUpdatesTx(ctx context.Context, tx pgx.Tx, room string, updates []BrowserUpdate, kind appendKind, flush *RoomFlush, roomLocked, owes bool) (persistence.Version, int, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	pending := pendingRoomOf(ctx, tx, room)
	var kept *appendGateRead
	if pending == nil {
		var locked bool
		locked, kept = takeLockedRoom(ctx, tx, room)
		roomLocked = roomLocked || locked
		if kind != appendDerived {
			kept = nil
		}
	}
	if !roomLocked && pending == nil {
		if err := lockDocumentRoom(ctx, tx, room); err != nil {
			return 0, 0, err
		}
	}
	var read appendGateRead
	var err error
	if kept != nil {
		read = *kept
	} else if read, err = readAppendGate(ctx, tx, room, nil); err != nil {
		return 0, 0, err
	}
	if pending == nil {
		var recovered *int64
		if read.pruneCeiling != nil {
			ceiling, recovering, err := p.recoverPruneTx(ctx, tx, room)
			if err != nil {
				return 0, 0, err
			}
			recovered = ceilingOf(ceiling, recovering)
			if read, err = readAppendGate(ctx, tx, room, recovered); err != nil {
				return 0, 0, err
			}
		}
		pending = recordPendingRoom(ctx, tx, room, read.latest, read.deletes, recovered)
	}
	read = read.after(pending)
	cursor := appendingCursor(ctx, room, flush)
	head, admitted := read.latest, len(updates)
	if cursor != nil {
		var replaced bool
		head, admitted, replaced, err = gateAppend(ctx, p.logger, tx, room, cursor, kind, updates, read, p.maxPendingItems, p.closeMargin)
		if err != nil {
			return 0, 0, err
		}
		if replaced {
			p.markRunReplaced(room, roomCursorFrom(ctx), flush)
		}
	}
	updates = updates[:admitted]
	if err := checkSocketProjectAccess(ctx, tx, room, flush, updates); err != nil {
		return 0, 0, err
	}
	plan, err := p.appendWrites(ctx, tx, tx, room, head, updates, owes)
	if err != nil {
		return 0, 0, err
	}
	if err := plan.send(ctx, tx); err != nil {
		return 0, 0, err
	}
	if pending != nil {
		pending.head = int64(plan.last)
		pending.appended += int64(len(updates))
		for _, appended := range updates {
			pending.changed = pending.changed || appended.ContentChanged
		}
	}
	return persistence.Version(head + 1), len(updates), nil
}

func (p *PgVersioned) markRunReplaced(room string, cursor *roomCursor, flush *RoomFlush) {
	if cursor == nil && flush != nil {
		cursor = flush.cursor
	}
	if cursor != nil {
		cursor.markReplaced()
	}
	if p.storedHistoryHeld != nil {
		p.storedHistoryHeld(room)
	}
}

var appendUpdatesStatement = `
	with appended as (
		insert into doc_updates (artifact_id, version, update, content_changed)
		select $2::uuid, version, update, content_changed
		from unnest($4::bigint[], $5::bytea[], $6::boolean[]) as appended(version, update, content_changed)
	), owed as (
		insert into doc_compaction_owed (artifact_id) select $2::uuid where $7 on conflict do nothing
	)
	select ` + announceDocumentHead("$1::text", "$3::bigint", "$8::text")

const appendUpdatesJoinedStatement = `
	with appended as (
		insert into doc_updates (artifact_id, version, update, content_changed)
		select $1::uuid, version, update, content_changed
		from unnest($2::bigint[], $3::bytea[], $4::boolean[]) as appended(version, update, content_changed)
	)
	insert into doc_compaction_owed (artifact_id) select $1::uuid where $5 on conflict do nothing`

type appendPlan struct {
	statements []writeStatement
	last       persistence.Version
}

func (p *appendPlan) queue(what, sql string, args ...any) {
	p.add(writeStatement{sql: sql, args: args, what: what})
}

func (p *appendPlan) add(statement writeStatement) {
	p.statements = append(p.statements, statement)
}

func (p *appendPlan) send(ctx context.Context, tx pgx.Tx) error {
	if len(p.statements) == 0 {
		return nil
	}
	return write(ctx, tx, func(b *store.WriteBatch) error {
		for _, statement := range p.statements {
			statement.queueWrite(b)
		}
		return nil
	})
}

func (p *PgVersioned) appendWrites(ctx context.Context, tx pgx.Tx, reads store.Queryer, room string, head int64, updates []BrowserUpdate, owes bool) (appendPlan, error) {
	if len(updates) == 0 {
		return appendPlan{}, errors.New("append document updates: no update to append")
	}
	versions := make([]int64, len(updates))
	contents := make([][]byte, len(updates))
	classes := make([]bool, len(updates))
	var owed owedUpdates
	var authors []pendingAuthor
	var askAuthors map[string]model.Actor
	for index, appended := range updates {
		version := head + int64(index) + 1
		versions[index], contents[index], classes[index] = version, appended.Update, appended.ContentChanged
		updateAuthors, updateActor, include := appended.Credit.take()
		if include && (len(updateAuthors) > 0 || updateActor != nil) {
			owed.credit(updateActor, anyPerson(updateAuthors))
		}
		if include {
			authors = append(authors, pendingAuthorsAt(updateAuthors, persistence.Version(version))...)
		}
		for block, actor := range appended.Credit.takeAskAuthors() {
			if askAuthors == nil {
				askAuthors = make(map[string]model.Actor)
			}
			if _, named := askAuthors[block]; !named {
				askAuthors[block] = actor
			}
		}
	}
	last := versions[len(versions)-1]
	folds := head > 0 || len(updates) > 1
	insert := writeStatement{
		sql:  appendUpdatesStatement,
		args: []any{room, room, last, versions, contents, classes, folds, p.processID},
		what: "append document update",
	}
	if ledger := ledgerFrom(ctx); ledger != nil && ledger.tx != nil {
		insert.sql = appendUpdatesJoinedStatement
		insert.args = []any{room, versions, contents, classes, folds}
		ledger.deferAnnouncement(room, persistence.Version(last))
	}
	plan := appendPlan{statements: []writeStatement{insert}, last: persistence.Version(last)}
	var landed []guardedRange
	for index, update := range updates {
		if len(update.guarded) > 0 {
			clients, clocks, lengths := rangeColumns(update.guarded)
			plan.queue("store the document update's guarded markers", insertGuardedRangesStatement,
				room, versions[index], clients, clocks, lengths)
		}
		landed = append(landed, update.landed...)
	}
	rewrites, err := landedGuardRewrites(ctx, reads, room, landed)
	if err != nil {
		return appendPlan{}, err
	}
	for _, rewrite := range rewrites {
		plan.add(rewrite)
	}
	if !owes {
		return plan, nil
	}
	owedStatement, err := updateOwedStatement(room, owed)
	if err != nil {
		return appendPlan{}, err
	}
	plan.add(owedStatement)
	if err := queuePendingAuthors(ctx, tx, &plan, room, authors); err != nil {
		return appendPlan{}, err
	}
	if err := queueAskAuthors(ctx, tx, &plan, room, askAuthors); err != nil {
		return appendPlan{}, err
	}
	return plan, nil
}

type writeStatement struct {
	sql  string
	args []any
	what string
}

func (s writeStatement) exec(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
		return fmt.Errorf("%s: %w", s.what, err)
	}
	return nil
}

func (s writeStatement) write(ctx context.Context, tx pgx.Tx) error {
	return writeExec(ctx, tx, s.what, s.sql, s.args...)
}

func (s writeStatement) queueWrite(b *store.WriteBatch) {
	b.Queue(s.what, s.sql, s.args...)
}

func (s writeStatement) queue(b *pgx.Batch) {
	store.QueueExec(b, s.what, s.sql, s.args...)
}
