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

// appendUpdateTxClass appends one update inside tx under the gate: a run of one
// (appendUpdatesTx), with no credit and no flush gating it, owes saying whether it leaves the
// document owing a settlement (appendWrites). The version returned is the one it stored; a run of
// one is stored whole or refused.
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
// transaction-level one every writer takes (the room's own persistence worker in its batch's first
// pipeline), taken before the head the flush is gated on was read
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
// A run of an instance that has dropped an update the gate refused is refused whole
// (errRoomDroppedRefusal, roomCursor.refusalDropped), and so is every other append of that
// instance in the transaction, the update a write derived and a repair included.
func (p *PgVersioned) AppendRoomUpdatesTx(ctx context.Context, tx pgx.Tx, room string, flush *RoomFlush, updates []BrowserUpdate) (persistence.Version, int, error) {
	return p.appendUpdatesTx(ctx, tx, room, updates, appendBrowser, flush, true, true)
}

// appendUpdatesTx appends updates inside tx under the gate, at consecutive versions from the head
// it reads: the document's advisory lock where the caller holds none (roomLocked) and the
// transaction took none to read the head (historyHeadUnderDocumentLock), the gate's read
// (readAppendGate), a crashed prune's recovery where one stands, the gate's verdict (gateAppend)
// and the append's writes (appendWrites, owes saying whether they mark the document owing a
// settlement), put on the transaction's write phase as one step (write). It answers the first
// version the run stored and how many of the run it stored, which the gate's prefix rule can leave
// short of the run it was handed.
func (p *PgVersioned) appendUpdatesTx(ctx context.Context, tx pgx.Tx, room string, updates []BrowserUpdate, kind appendKind, flush *RoomFlush, roomLocked, owes bool) (persistence.Version, int, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	// A transaction that has already queued a write of this document's history holds the
	// document's lock from that write's own read and knows the head its queue leaves
	// (pendingRoom): the table holds none of those rows yet, so the head and the intact flag come
	// from the queue (appendGateRead.after) and the rest of the verdict from this read, and the
	// prune recovery is the first write's alone. A transaction that read the document's head
	// under its lock before any such write holds the lock too, with the gate's read it made then
	// (takeLockedRoom), which nothing has moved since: no other writer appends or prunes while
	// the lock is held, and a write of this transaction's own to the history drops the read
	// (recordPendingRoom). Its first append takes both rather than sending either again, and only
	// a derived append takes the read as its gate's: a browser's run is gated on how long ago its
	// issue closed as of the gate's own read (gateAppend). Every other append takes the lock here,
	// once: before the cursor the gate reads and before the gate's own read, and not again, since
	// a second acquisition in the transaction that holds it grants what the transaction has and
	// costs the round trip every other writer of the document waits out.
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
	// One read answers the gate's three questions and carries the prune checkpoint with it: a
	// crashed prune's recovery (recoverPruneTx) runs only where a checkpoint stands, and the gate
	// is read again under the ceiling that recovery leaves, since its deletes of the rows above
	// it are queued with the transaction's other writes.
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
			// The recovery's deletes go on the transaction's write phase, so the gate is read
			// again under the ceiling they leave rather than over rows they have not taken out
			// yet.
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
	// A closed issue admits only the updates the room took in time, a prefix of the run
	// (gateAppend): the rest are not stored here and are left queued, as the room's own batch
	// path leaves them (appendRoomTx). A flush left short this way is failed by its caller, which
	// rolls this prefix back with it (Service.flushThrough).
	updates = updates[:admitted]
	plan, err := p.appendWrites(ctx, tx, tx, room, head, updates, owes)
	if err != nil {
		return 0, 0, err
	}
	if err := plan.send(ctx, tx); err != nil {
		return 0, 0, err
	}
	// A queued statement writes nothing until the write phase runs, so the history its queue
	// leaves is recorded for the reads of this transaction that follow it (pendingRoom): a later
	// append of the same document in the same transaction goes after this one, and a read of the
	// head takes it from there. What the pending-author and ask-block-author statements will
	// leave is recorded by the helpers that queued them (queuePendingAuthors, queueAskAuthors).
	if pending != nil {
		pending.head = int64(plan.last)
		pending.appended += int64(len(updates))
		for _, appended := range updates {
			pending.changed = pending.changed || appended.ContentChanged
		}
	}
	return persistence.Version(head + 1), len(updates), nil
}

// markRunReplaced marks the room instance an admitted run was made in as standing on a replaced
// history, once for the run: its caller closes and reloads the room after the append
// (roomCursor.takeReplaced, Service.closeRoomOnReplacedHistory). The instance is the one the
// context carries, or the flush's when the run is a flush's.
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

// appendUpdatesStatement stores every update of one append transaction, writes the document's
// room state row and announces the change, in one statement: the insert of one doc_updates row
// per update, at consecutive versions from the head the gate read, each with its own content
// class, is a data-modifying CTE, and so are the document's name in doc_compaction_owed, the
// documents the compaction sweep reads (compactionCandidates), and the row's write, which leaves
// the head the run's last version ($3) and the generation as it stands, since an append replaces
// no history; the select they feed is announceDocumentHead, which sends both notifications,
// documentHeadChannel's {r,v,p,g} naming the row the write leaves and documentChangedChannel's
// bare id. One update or a room's whole batch, the transaction spends one round trip under the
// document's advisory lock on its rows, its room state and its announcement, and sends each
// notification once. Why the write and the announcement belong inside this transaction is
// announceDocumentReplacement's doc comment, which carries a rebuild's, a prune's and a
// deletion's. The row's write names its own columns alone, so the columns a later change adds to
// it survive every append. The room is passed twice because its two parameters are different
// types: pg_notify takes text ($1), and doc_updates.artifact_id is a uuid ($2).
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

// appendUpdatesJoinedStatement is appendUpdatesStatement inside a transaction a caller joined
// (Service.Join), which writes each document's room state row and announces it once at its
// commit, with the last version it appended (Ledger.announceAppends), rather than once per
// append. It takes the document's id once, as the uuid its rows carry: with no row write and no
// announcement it sends no notification, so it needs neither the text spelling of the id nor the
// version and the process the notification names, and a parameter it did not read would be one
// Postgres could find no type for.
const appendUpdatesJoinedStatement = `
	with appended as (
		insert into doc_updates (artifact_id, version, update, content_changed)
		select $1::uuid, version, update, content_changed
		from unnest($2::bigint[], $3::bytea[], $4::boolean[]) as appended(version, update, content_changed)
	)
	insert into doc_compaction_owed (artifact_id) select $1::uuid where $5 on conflict do nothing`

// appendPlan is what one write owes: statements, in the order the transaction runs them, and
// last, the version the last of its updates takes (0 for a write that appends none). A caller
// puts them on its transaction's write phase (send), or queues them into a batch it commits
// itself (appendRoomTx, writeStatement.queue).
//
// A writer with one statement to make gathers it here too, so that statement is queued by the
// same helper the append queues it through and cannot be queued without what the helper records
// beside it (queueAskAuthors, queuePendingAuthors): it sends a plan of one.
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

// send puts every statement of the plan on the transaction's write phase, in the order it queued
// them, so a failure is reported as its own statement's: where the transaction queues its writes
// they join its one pipelined batch, and where it does not they are a batch of their own, one
// round trip (write, store.RunWrite). A plan with nothing in it writes nothing: a step of no
// statements would still cost the round trip a write of its own takes.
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

// appendWrites is every write of an append transaction whose gate passed at head, in the order the
// transaction runs them, and the last version they store: the insert with its announcement and the
// document's compaction entry (appendUpdatesStatement), the owed settlement written once
// (updateOwedStatement), one doc_pending_authors upsert of every credited update's authors at that
// update's own version (pendingAuthorsStatement), left out when no update credits anyone, and the
// authors of the ask blocks the run's renders first showed (askAuthorsStatement), recorded with
// the updates so a settlement on any process finds them, consumed credit or not: a version lists
// authors, not ask blocks. The rows are exactly those the same updates leave appended one at a
// time. A caller puts the statements on its transaction's write phase (appendPlan.send, which
// queues each with writeStatement.queueWrite) or queues them itself into the batch its own
// connection commits with (writeStatement.queue, appendRoomTx in room_appends.go).
//
// owes is whether the document owes a settlement from these updates. It is false for a room's
// parked bytes alone (AppendParkedUpdate), which change nothing a settlement reads and credit
// nobody: they write no owed row and no pending authors, and the commit that later integrates
// them marks the document owed itself. It is false too for the seed of a document CreateDocument
// creates whose tree needs no settlement (SeedText, withUnowedAppend), which credits nobody and
// whose version its caller writes at the head it leaves, so nothing it appends is owed one.
//
// Each update's credit is taken here (UpdateCredit.take), so the caller holds the document's
// advisory lock from before the gate until the transaction ends. The owed row is taken with the
// write, so a route that goes on to append an event (an upload, issue creation) holds it before
// its event, as an answer marking this document a copy owed does (owedCopiesOf);
// Ledger.Commit's later recordLatestEditSource then waits on nothing.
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
		// An edit credited to authors names its latest edit source, none included when no one
		// peer made it, and does to the latest person sender what latestPersonOf says; an update
		// no one is credited with keeps the row's.
		if include && (len(updateAuthors) > 0 || updateActor != nil) {
			owed.credit(updateActor, anyPerson(updateAuthors))
		}
		if include {
			authors = append(authors, pendingAuthorsAt(updateAuthors, persistence.Version(version))...)
		}
		// The ask block authors of the whole run go in one statement, earliest update first:
		// the statement writes each block once (on conflict do nothing), so the earliest update
		// that showed a block names its author, as it would have appending alone.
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
	// The document is named in doc_compaction_owed once a row the run appends is not the
	// document's first: a first row has nothing to fold into, and a document already named stays
	// as it is.
	folds := head > 0 || len(updates) > 1
	insert := writeStatement{
		sql:  appendUpdatesStatement,
		args: []any{room, room, last, versions, contents, classes, folds, p.processID},
		// The statement writes the document's room state row with the updates, so its failure
		// is reported as every writer of that row's is (writeRoomStateWhat).
		what: writeRoomStateWhat + " and append the document's updates",
	}
	// Inside a transaction a caller joined (Service.Join) the insert carries no announcement: the
	// ledger announces once at its commit, with the last version the transaction appended since
	// it last replaced the document's history (Ledger.replacedHistory), and writes each
	// document's room state row there (Ledger.announceAppends). Its statement reads the id, the
	// rows and that one flag, and nothing else. The version is deferred to the commit only once
	// the plan below is complete, so a plan that fails leaves the ledger nothing to announce.
	ledger := ledgerFrom(ctx)
	joined := ledger != nil && ledger.tx != nil
	if joined {
		insert.sql = appendUpdatesJoinedStatement
		insert.args = []any{room, versions, contents, classes, folds}
		insert.what = "append document update"
	}
	plan := appendPlan{statements: []writeStatement{insert}, last: persistence.Version(last)}
	// A guarded part's markers are stored with its row. A landing moves the bytes it landed out of
	// the guarded rows and drops their markers, reading those rows through reads, under the same
	// durable room lock as this append (landedGuardRewrites).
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
	if owes {
		owedStatement, err := updateOwedStatement(room, owed)
		if err != nil {
			return appendPlan{}, err
		}
		plan.add(owedStatement)
		// The pending authors and the authors of the ask blocks this run's renders first showed go
		// through the one helper per table that queues the statement and records what it will leave
		// on the ledger (queuePendingAuthors, queueAskAuthors), so no writer can do one without the
		// other. The ask blocks are recorded with the updates whether or not their credit was
		// consumed: a version lists authors, not ask blocks.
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

// writeStatement is one statement of a durable write, with the words its error is wrapped in. A
// caller runs it in its own transaction (exec), puts it on that transaction's write phase (write,
// queueWrite), or queues it into a batch it sends itself (queue), so one SQL serves a write made
// any of those ways.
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

// queue queues the statement into b (store.QueueExec); its error, wrapped as exec wraps it, is
// what b's Close returns when the statement is the first of b's to fail.
func (s writeStatement) queue(b *pgx.Batch) {
	store.QueueExec(b, s.what, s.sql, s.args...)
}
