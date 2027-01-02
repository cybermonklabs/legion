package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type documentCursor interface {
	heldThrough() int64
	historyGeneration() int64
	resolved(ctx context.Context) error
	droppedRefusal() bool
	outlivedDelete(deletes int64) bool
	tookOthersAfter(version int64) bool
}

var ErrRoomBehindHead = fmt.Errorf("%w: the document's room is behind its durable head", ErrServiceUnavailable)

// (Service.documentRemoved). A rebuild of a document a delete marked is refused with it too, read
// under the owner's lock the delete takes (RebuildDocument).
var ErrDocumentDeleted = errors.New("docs: the document is deleted")

var errRoomDroppedRefusal = fmt.Errorf("%w: the document's room holds an update the store never will, so nothing more of that room is stored", ErrServiceUnavailable)

type appendKind int

const (
	appendBrowser appendKind = iota
	appendDerived
)

const closeMargin = 2 * time.Second

const appendGateStatement = `
	select h.latest, h.oldest, h.generation, d.closed_micros, h.ceiling, coalesce(d.deleted, false), coalesce(d.deletes, 0),
		` + hasMoveArchiveSQL + `
	from (
		select coalesce(max(version), 0) as latest, coalesce(min(version), 0) as oldest,
			` + historyGenerationSQL + ` as generation,
			(select ceiling from doc_checkpoints where artifact_id = $1) as ceiling
		from doc_updates where artifact_id = $1 and ($2::bigint is null or version <= $2)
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
	generation   int64
	closedFor    *time.Duration
	pruneCeiling *int64
	deleted      bool
	deletes      int64
	moveArchive  bool
}

func (read appendGateRead) after(pending *pendingRoom) appendGateRead {
	if pending == nil {
		return read
	}
	read.latest = pending.head
	if pending.rebuilt {
		read.oldest = 0
		read.generation = pending.generation
	}
	return read
}

func (read appendGateRead) historyIntact(through int64) bool {
	return read.oldest != 0 && read.oldest <= through
}

func (read appendGateRead) historyHead() historyHead {
	return historyHead{head: read.latest, generation: read.generation}
}

func (read *appendGateRead) scan(row pgx.Row) error {
	var closedMicros *int64
	if err := row.Scan(&read.latest, &read.oldest, &read.generation, &closedMicros, &read.pruneCeiling, &read.deleted, &read.deletes, &read.moveArchive); err != nil {
		return fmt.Errorf("read the document's head for the append gate: %w", err)
	}
	if closedMicros != nil {
		closed := time.Duration(*closedMicros) * time.Microsecond
		read.closedFor = &closed
	}
	return nil
}

func (read appendGateRead) requireMoveProjection(ctx context.Context, q store.Queryer, room string, updates []BrowserUpdate) error {
	if !read.moveArchive {
		return nil
	}
	replay := func() error {
		return fmt.Errorf("%w: a queued update to room %s must be replayed through its move archive", ErrRoomBehindHead, room)
	}
	if slices.ContainsFunc(updates, func(update BrowserUpdate) bool {
		if update.moveText != nil {
			return false
		}
		return !update.moveFenced
	}) {
		return replay()
	}
	through := read.latest
	var dependencies []*crdt.IDSet
	for _, update := range updates {
		proof := update.moveText
		if proof == nil {
			continue
		}
		if proof.generation != read.generation || proof.deletes != read.deletes || proof.through > read.latest {
			return replay()
		}
		through = min(through, proof.through)
		dependencies = append(dependencies, proof.depends)
	}
	if through == read.latest {
		return nil
	}
	if read.latest-through > roomAppendBatchUpdates {
		return replay()
	}
	rows, err := readMoveRows(ctx, q, room, through, read.latest, nil)
	if err != nil {
		return err
	}
	if len(rows) == 0 || rows[len(rows)-1].version != read.latest {
		return replay()
	}
	watched := crdt.MergeIDSets(dependencies...)
	for i, row := range rows {
		want := through + 1
		if i > 0 {
			want = rows[i-1].version + 1
		}
		if row.version != want && (i != 0 || row.version != read.oldest) {
			return replay()
		}
		ids, err := crdt.ContentIDsFromUpdateV1(row.update)
		if err != nil {
			return fmt.Errorf("recheck the room's text owners after update %d: %w", row.version, err)
		}
		if !crdt.IntersectIDSets(watched, ids.Deletes).IsEmpty() {
			return replay()
		}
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

type statementQueue interface {
	Queue(sql string, args ...any) *pgx.QueuedQuery
}

func queueAppendGate(b statementQueue, room string, ceiling *int64) *appendGate {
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

func gateAppend(ctx context.Context, logger *slog.Logger, tx store.OpenTransaction, room string, cursor documentCursor, kind appendKind, updates []BrowserUpdate, read appendGateRead, maxPending int, margin time.Duration) (latest int64, admitted int, replaced bool, err error) {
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
	stand := standOf(cursor)
	through := stand.through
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
	case historyReplaced(stand, read.latest, read.generation, read.historyIntact(through)):
		if kind == appendBrowser && latest > through {
			holds, err := replacedHistoryHolds(ctx, logger, tx, room, latest, updates, maxPending)
			if err != nil {
				return 0, 0, false, err
			}
			if holds {
				return latest, admitted, true, nil
			}
		}
		return 0, 0, false, fmt.Errorf("%w: room %s holds the document through update %d of history generation %d, and the stored history was replaced under it (head %d, generation %d)",
			ErrRoomBehindHead, room, through, stand.generation, latest, read.generation)
	case kind == appendDerived && through != latest:
		return 0, 0, false, fmt.Errorf("%w: room %s holds the document through update %d, the stored document stands at %d",
			ErrRoomBehindHead, room, through, latest)
	}
	return latest, admitted, false, nil
}

func countUnmeasured(updates []BrowserUpdate, cursor documentCursor, head int64) []BrowserUpdate {
	behind := head > standOf(cursor).through
	counted := slices.Clone(updates)
	for index := range counted {
		update := &counted[index]
		if !update.ContentChanged && (behind || cursor.tookOthersAfter(update.othersMeasured)) {
			update.ContentChanged = true
			update.Credit = update.unmeasuredCredit
		}
	}
	return counted
}

func replacedHistoryHolds(ctx context.Context, logger *slog.Logger, tx store.OpenTransaction, room string, head int64, updates []BrowserUpdate, maxPending int) (holds bool, err error) {
	err = idleWhileLoading(ctx, tx, func() error {
		return loadTimedOut(store.Within(ctx, logTo(logger), coldReadTimeout, "an append's read of the stored document", func(ctx context.Context) (err error) {
			holds, err = storedHistoryHolds(ctx, logger, tx, room, head, updates, maxPending)
			return err
		}))
	})
	return holds && err == nil, err
}

func storedHistoryHolds(ctx context.Context, logger *slog.Logger, q store.Queryer, room string, head int64, updates []BrowserUpdate, maxPending int) (bool, error) {
	version := persistence.Version(head)
	cuts, err := readGuardedCuts(ctx, q, room, head)
	if err != nil {
		return false, err
	}
	doc, err := documentThrough(ctx, logger, room, version, storedUpdates(q, room, version, cuts), maxPending)
	if err != nil || doc == nil {
		return false, err
	}
	defer doc.Destroy()
	if err := cuts.restore(ctx, doc); err != nil {
		return false, err
	}
	if parksOrGuards(doc) {
		return false, nil
	}
	for _, update := range updates {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if err := crdt.ApplyUpdateV1(doc, update.Update, nil); err != nil {
			return false, nil
		}
		if parksOrGuards(doc) {
			return false, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return true, nil
}

func historyReplaced(stand roomStand, latest, generation int64, intact bool) bool {
	return generation > stand.generation || latest < stand.through || (stand.through > 0 && !intact)
}

func roomOffHistory(stand roomStand, stored historyHead) bool {
	return stored.generation > stand.generation || stand.through != stored.head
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
