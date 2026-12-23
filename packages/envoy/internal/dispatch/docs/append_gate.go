package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type documentCursor interface {
	heldThrough() int64
	droppedRefusal() bool
	outlivedDelete(deletes int64) bool
}

// ErrRoomBehindHead refuses an append the gate cannot admit from the room it was made in
// (gateAppend): a derived write from a room whose instance does not hold the durable head - with
// two envoy-dispatch processes on one Postgres, an update the other process appended has not been
// caught up into it yet, and a version, an ask reconciliation or a conditional edit rendered from
// it would be written over text this process has not seen - and any append from a room whose
// stored history was replaced under it (historyReplaced). It is ErrServiceUnavailable, which is
// what it is for a caller: this process cannot serve that write until the room catches up, or for
// a replaced history until it reloads.
var ErrRoomBehindHead = fmt.Errorf("%w: the document's room is behind its durable head", ErrServiceUnavailable)

// ErrDocumentDeleted refuses an update of a room to a document its delete marked, and every
// update of a room instance that was loaded before a delete the document has had since, whether
// or not the document's restore has cleared the mark by then (gateAppend,
// roomCursor.outlivedDelete): a room of this build that a person held open when the delete
// committed, on a process that has not closed it yet - the delete's announcement on its way, or
// its listener redialing - stores nothing after the delete, nothing it took while the document
// was deleted among it, and what it holds is not stored after the restore either. Its room is
// closed (Service.refuseDeletedDocumentAppend), as the announcement closes it
// (Service.documentRemoved).
var ErrDocumentDeleted = errors.New("docs: the document is deleted")

var errRoomDroppedRefusal = fmt.Errorf("%w: the document's room holds an update the store never will, so nothing more of that room is stored", ErrServiceUnavailable)

type appendKind int

const (
	appendBrowser appendKind = iota
	appendDerived
)

const closeMargin = 2 * time.Second

const appendGateStatement = `
	select h.latest, h.oldest, d.closed_micros, h.ceiling, coalesce(d.deleted, false), coalesce(d.deletes, 0)
	from (
		select coalesce(max(version), 0) as latest, coalesce(min(version), 0) as oldest,
			(select ceiling from doc_checkpoints where artifact_id = $1) as ceiling
		from doc_updates where artifact_id = $1 and version >= ` + historyFloor + ` and ($2::bigint is null or version <= $2)
	) h
	left join lateral (
		select (extract(epoch from clock_timestamp() - i.closed_at) * 1000000)::bigint as closed_micros,
			ad.deleted_at is not null as deleted, coalesce(ad.delete_count, 0) as deletes
		from artifacts a left join issues i on i.key = a.issue_key
		left join artifact_deletions ad on ad.artifact_id = a.id
		where a.id = $1
	) d on true`

type appendGateRead struct {
	latest       int64
	oldest       int64
	closedFor    *time.Duration
	pruneCeiling *int64
	deleted      bool
	deletes      int64
}

func (read appendGateRead) after(pending *pendingRoom) appendGateRead {
	if pending == nil {
		return read
	}
	read.latest = pending.head
	if pending.rebuilt {
		read.oldest = 0
	}
	return read
}

func (read appendGateRead) historyIntact(through int64) bool {
	return read.oldest != 0 && read.oldest <= through
}

func (read *appendGateRead) scan(row pgx.Row) error {
	var closedMicros *int64
	if err := row.Scan(&read.latest, &read.oldest, &closedMicros, &read.pruneCeiling, &read.deleted, &read.deletes); err != nil {
		return fmt.Errorf("read the document's head for the append gate: %w", err)
	}
	if closedMicros != nil {
		closed := time.Duration(*closedMicros) * time.Microsecond
		read.closedFor = &closed
	}
	return nil
}

func readAppendGate(ctx context.Context, q store.Queryer, room string, ceiling *int64) (appendGateRead, error) {
	var read appendGateRead
	if err := read.scan(q.QueryRow(ctx, appendGateStatement, room, ceiling)); err != nil {
		return appendGateRead{}, err
	}
	return read, nil
}

type appendGate struct {
	room string
	ran  bool
	err  error
	read appendGateRead
}

func queueAppendGate(b *pgx.Batch, room string, ceiling *int64) *appendGate {
	gate := &appendGate{room: room}
	b.Queue(appendGateStatement, room, ceiling).QueryRow(gate.scan)
	return gate
}

func (g *appendGate) scan(row pgx.Row) error {
	if err := g.read.scan(row); err != nil {
		g.err = err
		return err
	}
	g.ran = true
	return nil
}

func (g *appendGate) result() (appendGateRead, error) {
	if g.err != nil {
		return appendGateRead{}, g.err
	}
	if !g.ran {
		return appendGateRead{}, fmt.Errorf("read the document's head for the append gate: room %s's read did not run", g.room)
	}
	return g.read, nil
}

func observedBeforeClose(observed time.Time, age, closedFor, margin time.Duration) bool {
	return !observed.IsZero() && age+margin >= closedFor
}

func updateAge(observed time.Time) time.Duration {
	if observed.IsZero() {
		return 0
	}
	return time.Since(observed)
}

func gateAppend(ctx context.Context, logger *slog.Logger, q store.Queryer, room string, cursor documentCursor, kind appendKind, updates []BrowserUpdate, read appendGateRead, maxPending int, margin time.Duration) (latest int64, admitted int, replaced bool, err error) {
	return gateAppendChecking(room, cursor, kind, updates, read, margin, func(head int64, run []BrowserUpdate) (bool, error) {
		return storedHistoryHolds(ctx, logger, q, room, head, run, maxPending)
	})
}

// historyCheck reports whether the document's stored history through head, which the gate found
// replaced under the run's room, holds every item run builds on (historyTakes).
type historyCheck func(head int64, run []BrowserUpdate) (bool, error)

// gateAppendChecking is gateAppend with the replaced history's check handed in as holds, which it
// calls only on that rare path: a browser's run from a room whose stored history was replaced
// under it, with the head past the room's cursor.
func gateAppendChecking(room string, cursor documentCursor, kind appendKind, updates []BrowserUpdate, read appendGateRead, margin time.Duration, holds historyCheck) (latest int64, admitted int, replaced bool, err error) {
	if len(updates) == 0 {
		return 0, 0, false, fmt.Errorf("append document updates: no update to append")
	}
	if cursor.droppedRefusal() {
		return 0, 0, false, fmt.Errorf("%w: room %s", errRoomDroppedRefusal, room)
	}
	if cursor.outlivedDelete(read.deletes) {
		return 0, 0, false, fmt.Errorf("%w: room %s was loaded before the document's delete number %d",
			ErrDocumentDeleted, room, read.deletes)
	}
	through := cursor.heldThrough()
	latest, admitted = read.latest, len(updates)
	if kind == appendBrowser && read.deleted {
		return 0, 0, false, fmt.Errorf("%w: room %s's document was deleted", ErrDocumentDeleted, room)
	}
	if kind == appendBrowser && read.closedFor != nil {
		for admitted = 0; admitted < len(updates); admitted++ {
			observed := updates[admitted].Observed
			if !observedBeforeClose(observed, updateAge(observed), *read.closedFor, margin) {
				break
			}
		}
		if admitted == 0 {
			return 0, 0, false, fmt.Errorf("%w: room %s's document belongs to an issue closed %s ago, and the room took the update %s ago",
				ErrIssueClosed, room, read.closedFor.Round(time.Millisecond), updateAge(updates[0].Observed).Round(time.Millisecond))
		}
		updates = updates[:admitted]
	}
	switch {
	case historyReplaced(through, latest, read.historyIntact(through)):
		if kind == appendBrowser && latest > through {
			held, holdsErr := holds(latest, updates)
			if holdsErr != nil {
				return 0, 0, false, holdsErr
			}
			if held {
				return latest, admitted, true, nil
			}
		}
		return 0, 0, false, fmt.Errorf("%w: room %s holds the document through update %d, and the stored history was replaced under it (head %d)",
			ErrRoomBehindHead, room, through, latest)
	case kind == appendDerived && through != latest:
		return 0, 0, false, fmt.Errorf("%w: room %s holds the document through update %d, the stored document stands at %d",
			ErrRoomBehindHead, room, through, latest)
	}
	return latest, admitted, false, nil
}

func storedHistoryHolds(ctx context.Context, logger *slog.Logger, q store.Queryer, room string, head int64, updates []BrowserUpdate, maxPending int) (bool, error) {
	version := persistence.Version(head)
	cuts, err := readGuardedCuts(ctx, q, room, head)
	if err != nil {
		return false, err
	}
	doc, err := documentThrough(logger, room, version, storedUpdates(ctx, q, room, version, cuts), maxPending)
	if err != nil || doc == nil {
		return false, err
	}
	return historyTakes(doc, cuts, updates)
}

// heldHistoryHolds is storedHistoryHolds for a room's own batch (appendRoomTx), whose connection
// holds the document's advisory lock at session level and has ended its read transaction: the
// history is read as a load reads it (foldRead, on the pool that owns loads, in a read-only
// transaction of its own that commits before the decode, within the process's fold slots and fold
// buffer), and decoded holding no transaction anywhere. Every writer of the document's stored rows
// takes that advisory lock, so the rows read are the ones the gate read. The guarded ranges of
// those rows are read in the same transaction, in the snapshot of their count, where that snapshot
// holds any (readGuardedCuts), and cut out as the decode replays the rows (foldLog.cuts).
func (p *PgVersioned) heldHistoryHolds(ctx context.Context, room string, head int64, updates []BrowserUpdate) (bool, error) {
	rooms, err := p.store.Pool.Rooms()
	if err != nil {
		return false, err
	}
	var doc *crdt.Doc
	var cuts *guardedCuts
	if err := p.foldRead(ctx, rooms, room, "replaced history check", func(tx pgx.Tx) (foldLog, error) {
		var log foldLog
		var marked bool
		if err := tx.QueryRow(ctx, `
			select count(*), coalesce(sum(octet_length(update)), 0)::bigint,
				exists (select 1 from doc_guarded_ranges g where g.artifact_id = $1 and g.version <= $2)
			from doc_updates where artifact_id = $1 and version >= `+historyFloor+` and version <= $2
		`, room, head).Scan(&log.rows, &log.bytes, &marked); err != nil {
			return foldLog{}, fmt.Errorf("read the document's stored updates: %w", err)
		}
		if log.rows == 0 {
			return log, nil
		}
		log.through = persistence.Version(head)
		if marked {
			var err error
			if log.cuts, err = readGuardedCuts(ctx, tx, room, head); err != nil {
				return foldLog{}, err
			}
		}
		return log, nil
	}, func(snapshot foldLog, history updateSource) error {
		var err error
		cuts = snapshot.cuts
		doc, err = documentThrough(p.logger, room, snapshot.through, history, p.maxPendingItems)
		return err
	}); err != nil || doc == nil {
		return false, err
	}
	return historyTakes(doc, cuts, updates)
}

// historyTakes reports whether doc, a stored history decoded once for the whole run with the
// guarded parts of cuts cut out of it, takes every update of updates applied in the room's commit
// order. It first lands those guarded parts through the judged landing (restoreGuardedScratch), as
// a room's load does, and then answers false where the history parks or guards anything - an item
// whose origin or predecessor is missing, a delete of an item the history lacks, or a guarded part
// no landing placed - and where the run cannot be applied or leaves any of those: the run is
// admitted whole or not at all. It destroys doc.
func historyTakes(doc *crdt.Doc, cuts *guardedCuts, updates []BrowserUpdate) (bool, error) {
	defer doc.Destroy()
	guarded, err := cuts.guarded()
	if err != nil {
		return false, err
	}
	if err := restoreGuardedScratch(doc, guarded); err != nil {
		return false, err
	}
	if parksOrGuards(doc) {
		return false, nil
	}
	for _, update := range updates {
		if err := crdt.ApplyUpdateV1(doc, update.Update, nil); err != nil {
			return false, nil
		}
		if parksOrGuards(doc) {
			return false, nil
		}
	}
	return true, nil
}

func historyReplaced(through, latest int64, intact bool) bool {
	return latest < through || (through > 0 && !intact)
}

type roomCursorContextKey struct{}

func withRoomCursor(ctx context.Context, cursor *roomCursor) context.Context {
	if cursor == nil {
		return ctx
	}
	return context.WithValue(ctx, roomCursorContextKey{}, cursor)
}

func roomCursorFrom(ctx context.Context) *roomCursor {
	cursor, _ := ctx.Value(roomCursorContextKey{}).(*roomCursor)
	return cursor
}
