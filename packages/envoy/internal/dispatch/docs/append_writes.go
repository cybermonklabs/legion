package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (p *PgVersioned) appendUpdateTxClass(ctx context.Context, tx pgx.Tx, room string, update []byte, contentChanged bool, kind appendKind, owes bool) (persistence.Version, error) {
	version, _, err := p.appendUpdatesTx(ctx, tx, room, []BrowserUpdate{{Update: update, ContentChanged: contentChanged, direct: true}}, kind, nil, false, owes)
	return version, err
}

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
		pending = recordPendingRoom(ctx, tx, room, read.historyHead(), read.deletes, recovered)
	}
	read = read.after(pending)
	cursor, err := resolvedAppendingCursor(ctx, room, flush)
	if err != nil {
		return 0, 0, err
	}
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
	if updates, err = cutRefusedGuards(ctx, tx, room, updates); err != nil {
		return 0, 0, err
	}
	plan, err := p.appendWrites(ctx, tx, tx, room, head, flush, updates, owes, read.waiting)
	if err != nil {
		return 0, 0, err
	}
	if err := plan.send(ctx, tx); err != nil {
		return 0, 0, err
	}
	if plan.announces {
		noteDocumentChanges(ctx, tx, 1)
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
	), state as (
		insert into doc_room_state (artifact_id, head) values ($2::uuid, $3::bigint)
		on conflict (artifact_id) do update set head = excluded.head
		returning generation, head
	)
	select ` + announceDocumentHead("$1::text", "state.head", "$8::text", "state.generation") + `
	from state`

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
	announces  bool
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

func (p *PgVersioned) appendWrites(ctx context.Context, tx pgx.Tx, reads store.Queryer, room string, head int64, flush *RoomFlush, updates []BrowserUpdate, owes, waiting bool) (appendPlan, error) {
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
		if include {
			owed.fold(updateActor, updateAuthors)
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
		what: writeRoomStateWhat + " and append the document's updates",
	}
	ledger := ledgerFrom(ctx)
	joined := ledger != nil && ledger.tx != nil
	if joined {
		insert.sql = appendUpdatesJoinedStatement
		insert.args = []any{room, versions, contents, classes, folds}
		insert.what = "append document update"
	}
	plan := appendPlan{statements: []writeStatement{insert}, last: persistence.Version(last), announces: !joined}
	var landed, continued, refused []guardedRange
	var partial []waitingMessage
	arrivals := flush.arrivals()
	for index, update := range updates {
		if update.refused != nil {
			refused = update.refused
		}
		if waiting || len(arrivals) > 0 || slices.ContainsFunc(update.partial, func(message waitingMessage) bool {
			return message.before != nil && (message.before.unfinished() || update.refused != nil)
		}) {
			ranges, err := insertedRanges(update.Update)
			if err != nil {
				return appendPlan{}, fmt.Errorf("read the clocks of a document update: %w", err)
			}
			if len(update.guarded) > 0 {
				ranges = withoutRanges(ranges, update.guarded)
			}
			landed = append(landed, ranges...)
			partial = append(partial, update.partial...)
			for _, arrival := range arrivals {
				statements, err := arrival.land(room, ranges, update.partial, update.direct)
				if err != nil {
					return appendPlan{}, err
				}
				plan.statements = append(plan.statements, statements...)
			}
		}
		if len(update.guarded) == 0 && (update.message == nil || update.continues) {
			continue
		}
		if update.continues {
			if err := unreadByRoom(ctx, reads, room, flush, head, waitingMessage{ranges: update.guarded}); err != nil {
				return appendPlan{}, err
			}
			statements, arrival, err := continuedBy(room, versions[index], update, arrivals)
			if err != nil {
				return appendPlan{}, err
			}
			if arrival != nil {
				if !slices.ContainsFunc(arrivals, func(known *storedArrival) bool { return known.record == update.message }) {
					continued = append(continued, arrival.ranges...)
				}
				plan.statements = append(plan.statements, statements...)
				arrivals = append(arrivals, arrival)
			}
			continue
		}
		message := waitingMessage{ranges: update.guarded}
		if update.message != nil {
			message = update.message.atAppend()
			message.record = update.message
			if err := unreadByRoom(ctx, reads, room, flush, head, message); err != nil {
				return appendPlan{}, err
			}
		}
		message.version = versions[index]
		message.ranges = withoutRanges(message.ranges, update.refused)
		if len(message.ranges) == 0 {
			continue
		}
		arrival := &storedArrival{waitingMessage: message, row: update.Update}
		plan.add(arrival.markersWrite(room, arrival.version))
		arrivals = append(arrivals, arrival)
	}
	flush.keepArrivals(arrivals)
	// Where the transaction's writes run at once, a read finds its own arrivals too.
	through := head
	if len(arrivals) > 0 {
		through = min(head, arrivals[0].version-1)
	}
	rewrites, err := landedGuardRewrites(ctx, reads, room, through, landed, partial, continued, refused, updates[0].direct)
	if err != nil {
		return appendPlan{}, err
	}
	if err := fitsStoredOwed(ctx, reads, room, through, arrivals, partial); err != nil {
		return appendPlan{}, err
	}
	for _, rewrite := range rewrites {
		plan.add(rewrite)
	}
	if owes {
		if err := queueOwedUpdates(ctx, tx, &plan, room, owed); err != nil {
			return appendPlan{}, err
		}
		if err := queuePendingAuthors(ctx, tx, &plan, room, authors); err != nil {
			return appendPlan{}, err
		}
		if err := queueAskAuthors(ctx, tx, &plan, room, askAuthors); err != nil {
			return appendPlan{}, err
		}
	}
	if joined {
		ledger.deferAnnouncement(room, persistence.Version(last))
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
