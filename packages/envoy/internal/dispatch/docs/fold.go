package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func parks(doc *crdt.Doc) bool {
	parked := doc.PendingStats()
	return parked.Items > 0 || parked.DeleteRanges > 0
}

func parksOrGuards(doc *crdt.Doc) bool {
	pending := doc.PendingStats()
	return pending.Items > 0 || pending.DeleteRanges > 0 || pending.Guarded > 0
}

func stateThrough(logger *slog.Logger, room string, version persistence.Version, updates updateSource, maxPending int) ([]byte, error) {
	state, _, misread, err := fold(updates, maxPending)
	if err != nil {
		return nil, err
	}
	if misread == nil {
		return state, nil
	}
	logTo(logger).Warn(misreadWarning+"; serving them merged",
		"room", room, "version", int64(version), "error", misread)
	return mergedThrough(updates)
}

func documentThrough(logger *slog.Logger, room string, version persistence.Version, updates updateSource, maxPending int) (*crdt.Doc, error) {
	state, readBack, misread, err := fold(updates, maxPending)
	switch {
	case err != nil:
		return nil, err
	case misread != nil:
		logTo(logger).Warn(misreadWarning+"; serving them merged",
			"room", room, "version", int64(version), "error", misread)
		if state, err = mergedThrough(updates); err != nil {
			return nil, err
		}
	case readBack != nil:
		return readBack, nil
	}
	if len(state) == 0 {
		return nil, nil
	}
	doc := newCappedDocumentCopy(maxPending)
	if err := decodeStoredState(doc, state); err != nil {
		return nil, fmt.Errorf("%w: decode live document: %w", ErrDocumentUnloadable, err)
	}
	return doc, nil
}

func mergedThrough(updates updateSource) ([]byte, error) {
	var stored [][]byte
	if err := updates(func(update []byte) error {
		stored = append(stored, update)
		return nil
	}); err != nil {
		return nil, err
	}
	merged, err := crdt.MergeUpdatesV1(stored...)
	if err != nil {
		return nil, fmt.Errorf("%w: merge document updates: %w", ErrDocumentUnloadable, err)
	}
	return merged, nil
}

const foldBufferBytes = 32 << 20

const foldsAtOnce = store.RoomsPoolSize

type foldLog struct {
	through        persistence.Version
	rows           int
	bytes          int64
	cuts           *guardedCuts
	compactionRows []foldedRow
}

func (p *PgVersioned) foldRead(ctx context.Context, pool *pgxpool.Pool, room, what string, read func(pgx.Tx) (foldLog, error), use func(foldLog, updateSource) error) error {
	slotHeld := false
	defer func() {
		if slotHeld {
			<-p.foldSlots
		}
	}()
	var rows *foldRows
	for {
		var err error
		rows, err = p.readFoldRows(ctx, pool, room, what, read, &slotHeld)
		if !errors.Is(err, errNoFoldSlot) {
			if err != nil || rows == nil {
				return err
			}
			break
		}
		if p.waitingForFoldSlot != nil {
			p.waitingForFoldSlot(room)
		}
		select {
		case p.foldSlots <- struct{}{}:
			slotHeld = true
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	defer rows.remove()
	if p.beforeFold != nil {
		p.beforeFold(room)
	}
	// readFoldRows has committed, so the fold holds no connection while it runs.
	return use(rows.snapshot, rows.replay(ctx))
}

// errNoFoldSlot tells foldRead to wait for a slot and repeat its read. readFoldRows rolls its
// transaction back before returning this error.
var errNoFoldSlot = errors.New("no fold slot is free")

// readFoldRows reads one snapshot. A read that finds work takes a free fold slot without waiting,
// unless slotHeld already records one taken outside the transaction. When none is free it returns
// errNoFoldSlot without reading update bytes. A successful read commits before returning its rows.
func (p *PgVersioned) readFoldRows(ctx context.Context, pool *pgxpool.Pool, room, what string, read func(pgx.Tx) (foldLog, error), slotHeld *bool) (*foldRows, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin %s: %w", what, err)
	}
	defer tx.Rollback(ctx)
	found, err := read(tx)
	if err != nil {
		return nil, err
	}
	var rows *foldRows
	if found.through != 0 {
		if !*slotHeld {
			select {
			case p.foldSlots <- struct{}{}:
				*slotHeld = true
			default:
				return nil, errNoFoldSlot
			}
		}
		if rows, err = p.readRows(ctx, tx, room, found); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		rows.remove()
		return nil, fmt.Errorf("commit %s: %w", what, err)
	}
	if rows != nil {
		rows.snapshot = found
	}
	return rows, nil
}

// readRows reads the rows found names through tx, oldest first: into memory when they total at most
// foldBuffer, into a spool otherwise. Where found holds guarded ranges it keeps each row's version
// beside the bytes, which the replay cuts the ranges by; otherwise it keeps the bytes alone.
func (p *PgVersioned) readRows(ctx context.Context, tx pgx.Tx, room string, found foldLog) (*foldRows, error) {
	rows := &foldRows{}
	keep := func(int64) {}
	if found.cuts != nil {
		rows.versions = make([]int64, 0, found.rows)
		keep = func(version int64) { rows.versions = append(rows.versions, version) }
	}
	if found.bytes > p.foldBuffer() {
		spool, err := spoolUpdates(ctx, tx, room, found.through, p.foldSpoolDir, p.logger, keep)
		if err != nil {
			return nil, err
		}
		rows.spool = spool
		return rows, nil
	}
	rows.inMemory = make([][]byte, 0, found.rows)
	if err := eachStoredRow(ctx, tx, room, found.through, func(version int64, update []byte) error {
		keep(version)
		rows.inMemory = append(rows.inMemory, update)
		return nil
	}); err != nil {
		return nil, err
	}
	return rows, nil
}

// foldRows owns the rows and metadata of a successful read (foldRead). Update bytes are in memory,
// or in a spool when they total more than foldBuffer.
type foldRows struct {
	snapshot foldLog
	inMemory [][]byte
	spool    *updateSpool
	// versions are the rows' versions, oldest first, kept only for a snapshot with guarded ranges
	// (foldLog.cuts).
	versions []int64
}

// replay replays the rows within ctx (updateSource), from memory or from their spool, with the
// snapshot's guarded ranges cut out of them.
func (r *foldRows) replay(ctx context.Context) updateSource {
	source := memoryUpdates(ctx, r.inMemory)
	if r.spool != nil {
		source = r.spool.replay(ctx)
	}
	return r.snapshot.cuts.cutRows(r.versions, source)
}

// remove removes the rows' spool, where they have one; nil rows have none.
func (r *foldRows) remove() {
	if r != nil && r.spool != nil {
		r.spool.remove()
	}
}

func (p *PgVersioned) foldBuffer() int64 {
	if p.foldBufferLimit != 0 {
		return p.foldBufferLimit
	}
	return foldBufferBytes
}

type storedLog struct {
	stamp  DocumentStamp
	rows   int
	bytes  int64
	marked bool
}

// storedLogStatement is readStoredLog's read of the room $1.
const storedLogStatement = `
		select s.version, s.row_xmin, r.updates, r.bytes,
			exists (select 1 from doc_guarded_ranges g where g.artifact_id = $1 and g.version <= s.version)
		from (` + documentStampSQL + `
		) s
		cross join lateral (
			select count(*) as updates, coalesce(sum(octet_length(d.update)), 0)::bigint as bytes
			from doc_updates d where d.artifact_id = $1 and d.version >= ` + historyFloor + ` and d.version <= s.version
		) r
	`

func readStoredLog(ctx context.Context, tx pgx.Tx, room string) (storedLog, error) {
	var stored storedLog
	if err := tx.QueryRow(ctx, storedLogStatement, room).Scan(&stored.stamp.Version, &stored.stamp.Row, &stored.rows, &stored.bytes, &stored.marked); err != nil {
		return storedLog{}, fmt.Errorf("read the document's stored updates: %w", err)
	}
	return stored, nil
}

var storedLogsStatement = `
	select rooms.place, logged.*
	from unnest($1::uuid[]) with ordinality as rooms(artifact_id, place)
	cross join lateral (` + strings.ReplaceAll(storedLogStatement, "$1", "rooms.artifact_id") + `) logged
	order by rooms.place`

var storedRowsStatement = `
	select rooms.place, d.update
	from unnest($1::uuid[], $2::bigint[]) with ordinality as rooms(artifact_id, through, place)
	join doc_updates d on d.artifact_id = rooms.artifact_id
		and d.version >= ` + historyFloorOf("rooms.artifact_id") + ` and d.version <= rooms.through
	order by rooms.place, d.version`

type storedReads struct {
	p     *PgVersioned
	rooms map[string]*storedRead
	slot  bool
}

type storedRead struct {
	stored storedLog
	rows   [][]byte
}

func (p *PgVersioned) readStoredTogether(ctx context.Context, rooms []string) (*storedReads, error) {
	pool, err := p.store.Pool.Rooms()
	if err != nil {
		return nil, err
	}
	reads := &storedReads{p: p}
	for {
		err := reads.read(ctx, pool, rooms)
		if !errors.Is(err, errNoFoldSlot) {
			if err != nil {
				reads.release()
				return nil, err
			}
			return reads, nil
		}
		if p.waitingForFoldSlot != nil {
			p.waitingForFoldSlot(rooms[0])
		}
		select {
		case p.foldSlots <- struct{}{}:
			reads.slot = true
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (r *storedReads) read(ctx context.Context, pool *pgxpool.Pool, rooms []string) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("begin a load of several documents: %w", err)
	}
	defer tx.Rollback(ctx)
	logs, err := tx.Query(ctx, storedLogsStatement, rooms)
	if err != nil {
		return fmt.Errorf("read the documents' stored updates: %w", err)
	}
	r.rooms = make(map[string]*storedRead, len(rooms))
	left := r.p.foldBuffer()
	var folded []string
	var through []int64
	for logs.Next() {
		var place int
		var stored storedLog
		if err := logs.Scan(&place, &stored.stamp.Version, &stored.stamp.Row, &stored.rows, &stored.bytes, &stored.marked); err != nil {
			logs.Close()
			return fmt.Errorf("read the documents' stored updates: %w", err)
		}
		room := rooms[place-1]
		switch {
		case stored.marked:
		case stored.stamp.Version == 0:
			r.rooms[room] = &storedRead{stored: stored}
		case stored.bytes <= left:
			left -= stored.bytes
			r.rooms[room] = &storedRead{stored: stored, rows: make([][]byte, 0, stored.rows)}
			folded, through = append(folded, room), append(through, stored.stamp.Version)
		}
	}
	logs.Close()
	if err := logs.Err(); err != nil {
		return fmt.Errorf("read the documents' stored updates: %w", err)
	}
	if len(folded) > 0 {
		if !r.slot {
			select {
			case r.p.foldSlots <- struct{}{}:
				r.slot = true
			default:
				return errNoFoldSlot
			}
		}
		rows, err := tx.Query(ctx, storedRowsStatement, folded, through)
		if err != nil {
			return fmt.Errorf("read document updates: %w", err)
		}
		for rows.Next() {
			var place int
			var update []byte
			if err := rows.Scan(&place, &update); err != nil {
				rows.Close()
				return fmt.Errorf("scan document update: %w", err)
			}
			read := r.rooms[folded[place-1]]
			read.rows = append(read.rows, update)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read document updates: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit a load of several documents: %w", err)
	}
	return nil
}

func (r *storedReads) holds(room string) bool {
	return r != nil && r.rooms[room] != nil
}

func (r *storedReads) release() {
	if r == nil {
		return
	}
	if r.slot {
		<-r.p.foldSlots
		r.slot = false
	}
	r.rooms = nil
}

type storedReadsKey struct{}

func withStoredReads(ctx context.Context, reads *storedReads) context.Context {
	return context.WithValue(ctx, storedReadsKey{}, reads)
}

func takeStoredRead(ctx context.Context, p *PgVersioned, room string) *storedRead {
	reads, _ := ctx.Value(storedReadsKey{}).(*storedReads)
	if reads == nil || reads.p != p {
		return nil
	}
	read := reads.rooms[room]
	delete(reads.rooms, room)
	return read
}

var errUnfoldable = errors.New("apply a stored document update")

type updateSource func(use func([]byte) error) error

func storedUpdates(ctx context.Context, q store.Queryer, room string, version persistence.Version, cuts *guardedCuts) updateSource {
	return func(use func([]byte) error) error {
		return eachUpdateThrough(ctx, q, room, version, cuts, use)
	}
}

func memoryUpdates(ctx context.Context, updates [][]byte) updateSource {
	return func(use func([]byte) error) error {
		for _, update := range updates {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := use(update); err != nil {
				return err
			}
		}
		return nil
	}
}

func fold(updates updateSource, maxPending int) (state []byte, readBack *crdt.Doc, misread error, err error) {
	var doc *crdt.Doc
	apply := func(update []byte) error {
		if doc == nil {
			doc = newCappedDocumentCopy(maxPending)
		}
		if err := decodeStoredState(doc, update); err != nil {
			return fmt.Errorf("%w: %w", errUnfoldable, err)
		}
		return nil
	}
	var first []byte
	seen := 0
	err = updates(func(update []byte) error {
		seen++
		switch seen {
		case 1:
			first = update
			return nil
		case 2:
			if err := apply(first); err != nil {
				return err
			}
			first = nil
		}
		return apply(update)
	})
	switch {
	case errors.Is(err, errUnfoldable):
		return nil, nil, err, nil
	case err != nil:
		return nil, nil, nil, err
	case seen <= 1:
		return first, nil, nil, nil
	}
	state = crdt.EncodeStateAsUpdateV1(doc, nil)
	made := doc.StateVector()
	if parks(doc) {
		parts := [][]byte{state}
		if err := updates(func(update []byte) error {
			rest, err := crdt.DiffUpdateV1(update, made)
			if err != nil {
				return fmt.Errorf("read parked document update: %w", err)
			}
			parts = append(parts, rest)
			return nil
		}); err != nil {
			return nil, nil, nil, err
		}
		if state, err = crdt.MergeUpdatesV1(parts...); err != nil {
			return nil, nil, nil, fmt.Errorf("keep parked document updates: %w", err)
		}
	}
	doc = nil
	readBack, misread = readsBackOtherwise(state, made, maxPending)
	return state, readBack, misread, nil
}

func readsBackOtherwise(state []byte, made crdt.StateVector, maxPending int) (*crdt.Doc, error) {
	doc := newCappedDocumentCopy(maxPending)
	if err := decodeStoredState(doc, state); err != nil {
		return nil, fmt.Errorf("decode the folded state: %w", err)
	}
	read := doc.StateVector()
	if maps.Equal(made, read) {
		return doc, nil
	}
	for client, clock := range made {
		if read[client] != clock {
			return nil, fmt.Errorf("client %d reads back at clock %d, the stored updates make %d", client, read[client], clock)
		}
	}
	for client, clock := range read {
		if made[client] != clock {
			return nil, fmt.Errorf("client %d reads back at clock %d, the stored updates make %d", client, clock, made[client])
		}
	}
	return doc, nil
}

// updatesThroughSQL selects the version and update of each stored row of the room $1 at or below
// the version $2, oldest first.
const updatesThroughSQL = `
		select version, update from doc_updates
		where artifact_id = $1 and version >= ` + historyFloor + ` and version <= $2
		order by version asc
	`

// eachUpdateThrough hands use each stored update of room through version, oldest first, as q reads
// it (eachStoredRow), with the guarded ranges of cuts cut out of it (guardedCuts.cut).
func eachUpdateThrough(ctx context.Context, q store.Queryer, room string, version persistence.Version, cuts *guardedCuts, use func([]byte) error) error {
	return eachStoredRow(ctx, q, room, version, func(rowVersion int64, update []byte) error {
		kept, err := cuts.cut(rowVersion, update)
		if err != nil {
			return err
		}
		return use(kept)
	})
}

// eachStoredRow hands use the version and bytes of each stored row of room through version, oldest
// first, as q reads them (updatesThroughSQL).
func eachStoredRow(ctx context.Context, q store.Queryer, room string, version persistence.Version, use func(int64, []byte) error) error {
	rows, err := q.Query(ctx, updatesThroughSQL, room, int64(version))
	if err != nil {
		return fmt.Errorf("read document updates: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var rowVersion int64
		var update []byte
		if err := rows.Scan(&rowVersion, &update); err != nil {
			return fmt.Errorf("scan document update: %w", err)
		}
		if err := use(rowVersion, update); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read document updates: %w", err)
	}
	return nil
}

// LoadedDocument is a room's document as of one stored state: Doc decoded from it, nil for a
// document with no stored update, and Stamp naming it.
type LoadedDocument struct {
	Doc   *crdt.Doc
	Stamp DocumentStamp
}

// LoadDocument is the room's document at its head, decoded once, and the stamp of the state it was
// decoded from, read as Load reads (loadStored): in one repeatable-read transaction on the rooms
// pool, folded once that transaction has ended (foldRead), and noted once it has read more than
// one row. Its document is the one Load's state decodes into (documentThrough), so a read of it
// shows what a room load would. A history that does not decode is ErrDocumentUnloadable.
func (p *PgVersioned) LoadDocument(ctx context.Context, room string) (LoadedDocument, error) {
	var doc *crdt.Doc
	stamp, err := p.loadStored(ctx, room, func(head persistence.Version, updates updateSource, cuts *guardedCuts) (err error) {
		doc, err = documentThrough(p.logger, room, head, updates, p.maxPendingItems)
		if err != nil || doc == nil {
			return err
		}
		guarded, err := cuts.guarded()
		if err != nil {
			return err
		}
		return restoreGuardedScratch(doc, guarded)
	})
	if err != nil {
		return LoadedDocument{}, err
	}
	return LoadedDocument{Doc: doc, Stamp: stamp}, nil
}
