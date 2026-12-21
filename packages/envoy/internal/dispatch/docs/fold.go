package docs

// The fold and decode of a room's stored history: the read of its rows a load and a compaction
// share (foldRead), which takes them out of its transaction - into memory, or past foldBufferBytes
// into a spool (updateSpool) - and folds them once that transaction has ended; the state the rows
// make (stateThrough); the document that state decodes into (documentThrough, LoadDocument); the
// fold itself (fold, readsBackOtherwise); and whether a document holds anything it cannot place
// (parks, parksOrGuards).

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

// parks reports whether doc holds anything it cannot place: an item whose origin or predecessor
// has not arrived, or a delete of an item it does not hold. A document that parks nothing holds
// whole every update applied to it.
func parks(doc *crdt.Doc) bool {
	parked := doc.PendingStats()
	return parked.Items > 0 || parked.DeleteRanges > 0
}

// parksOrGuards reports whether doc parks anything (parks) or holds a guarded struct, one a judged
// apply parked that only a guarded landing can place.
func parksOrGuards(doc *crdt.Doc) bool {
	pending := doc.PendingStats()
	return pending.Items > 0 || pending.DeleteRanges > 0 || pending.Guarded > 0
}

// stateThrough returns the state the room's stored updates through version, which updates replays,
// make, as one V1 update. It applies the updates one at a time, oldest first, to one document that
// collects garbage, and encodes that document, so a deleted item keeps its id and length but none
// of its content, and what it holds at once is that document and the one update being applied,
// however much the stored updates inserted and later deleted. Nothing reads deleted content back
// from the store: every document built from it - a room ygo's server loads, a read, a fork, a
// validation - is a crdt.New, which collects an item's content in the transaction that deletes it,
// the transaction that applies a load included.
//
// A document parks an update whose dependencies have not arrived, and a delete of an item it does
// not hold. ygo's encoding of the document carries both (upstream since v1.51.0), and when the
// document parked anything stateThrough also merges in each stored update's structs past the
// document's state vector and every stored update's deletes, as it did while ygo's encoding
// carried neither; a room that loads the state parks them again.
//
// The state is kept only when it reads back as the document that made it: decoded into a fresh
// document, it must make the same state vector. That catches a re-encoding that renumbers or drops
// a client's clocks, as a decoder that integrated the items after a skipped clock range would, at
// lower clocks; ygo parks them (upstream since v1.51.0, reearth/ygo#257). It does not catch a
// re-encoding that keeps every clock and moves text, such as a lost right origin:
// TestACompactedDocumentKeepsItsOrderThroughLaterUpdates guards that on each ygo bump. A state that
// reads back otherwise, or a log the fold's document cannot apply (one parking more than its
// pending queue, maxPending, holds), is not used: stateThrough returns the same stored updates
// merged whole, as they were stored (mergedThrough), and a compaction, which calls fold itself,
// leaves them as stored. The merge of a log the fold cannot apply is what a load of it decodes and
// refuses (ErrDocumentUnloadable), which offers its rebuild; a log ygo will not even merge is that
// same state.
//
// A log of one update is returned as stored: a compaction leaves the rows it folds as one update
// holding their state, and a document's first update deletes nothing an earlier one inserted.
// The warning of a log served merged goes to logger, its store's (logTo).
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

// documentThrough is the document stateThrough's state decodes into, decoded once: the document
// the fold's read-back check decoded when the state reads back, and otherwise - a log of one
// update, which the fold returns as stored, or a log that does not fold, which is served merged -
// the state decoded into a document with the store's pending queue, maxPending, as a room decodes
// it. A state that does not decode is ErrDocumentUnloadable; a log holding no update is no
// document. The warning of a log served merged goes to logger, its store's (logTo).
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

// mergedThrough is the stored updates updates replays merged whole, as they were stored.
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
		// A history ygo will not merge does not decode either: it refuses a clock or a client its
		// state encodings cannot carry wherever it reads one, so every read of this document meets
		// the refusal. That is a history that does not load, the state a rebuild repairs, not a
		// fault of the server this read can retry past.
		return nil, fmt.Errorf("%w: merge document updates: %w", ErrDocumentUnloadable, err)
	}
	return merged, nil
}

// foldBufferBytes is the most stored update bytes a fold reads into memory (foldRead): a load or a
// compaction whose rows total at most this reads them into memory, and one past it writes them to a
// spool as its transaction reads them (spoolUpdates) and folds them from there, one row at a time.
// Either way it folds once that transaction has ended, holding no connection. A fold holds its
// document beside the rows either way, so this bounds what reading the rows first adds to it.
const foldBufferBytes = 32 << 20

// foldsAtOnce is how many folds (foldRead) run at once in a process, across its room loads, cold
// reads and compactions (PgVersioned.foldSlots): each holds up to foldBufferBytes of rows in
// memory, or a spool of them, beside its fold's document and the read-back's, so a process holds at
// most foldsAtOnce × foldBufferBytes of rows in memory and folds at most foldsAtOnce documents at
// once. It is the rooms pool's size (store.RoomsPoolSize): a load used to fold inside its
// transaction on that pool, whose connections bounded how many folds ran at once, and a fold that
// has ended its transaction holds no connection to bound it.
const foldsAtOnce = store.RoomsPoolSize

// foldLog is what a fold's read (foldRead) names inside its transaction: the version the rows to
// fold run through, zero for nothing to fold, how many rows there are at or below it and how many
// bytes they total, and the guarded ranges of those rows.
type foldLog struct {
	through persistence.Version
	rows    int
	bytes   int64
	// cuts are the guarded ranges of the rows at or below through in this snapshot
	// (readGuardedCuts), nil for a read that names none. The replay cuts them out of the rows it
	// hands use, once the transaction has ended (guardedCuts.cutRows).
	cuts *guardedCuts
	// compactionRows is the compaction manifest of this snapshot, when the read is a
	// compaction. It stays local to readFoldRows until that read has a slot and commits.
	compactionRows []foldedRow
}

// foldRead extracts the rows read names in one repeatable-read, read-only transaction.
// It commits that read transaction before use folds, decodes or checks those rows.
// read names the rows (foldLog). With nothing to fold, it commits without calling use.
// use receives only the metadata for the snapshot whose rows it folds.
// An unsuccessful read drops its metadata before waiting for a slot. Rows
// within foldBuffer are read into memory. Rows past it are written to a spool as the transaction
// reads them (spoolUpdates), use reads them back from it one row at a time, and the spool is
// removed once use returns or foldRead fails, ctx's end included. Either source replays the rows
// of the one snapshot as often as use asks (updateSource), with the snapshot's guarded ranges cut
// out of them (foldLog.cuts): the cut decodes a marked row, so it too runs once the transaction has
// ended.
//
// A fold holds one of the process's foldSlots from before it reads its rows until use returns, so
// at most foldsAtOnce hold their rows and fold them at once. Inside the transaction it takes only
// a free slot. When none is free it ends the transaction, having read no row and dropped its
// foldLog, waits for a slot within ctx holding no connection, and then runs read again in a
// transaction of its own, whose snapshot is the one it folds. A log read names nothing of takes no
// slot, so a room with nothing to fold waits for no fold. The wait cannot close a cycle: no
// transaction waits for a slot, and a holder of a slot waits for nothing but a connection of pool,
// which every transaction gives back.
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

// foldBuffer is the most stored update bytes foldRead reads into memory: foldBufferBytes, or the
// lower bound a test set (foldBufferLimit).
func (p *PgVersioned) foldBuffer() int64 {
	if p.foldBufferLimit != 0 {
		return p.foldBufferLimit
	}
	return foldBufferBytes
}

// storedLog is what a load's first statement reads (readStoredLog): the stamp of the state at the
// head, the count and bytes of the rows at or below it, and marked, whether a guarded marker of a
// row at or below the head stands, so a load with none reads no markers (readGuardedCuts).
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

// storedLogsStatement is storedLogStatement for each room of $1, by its place in $1.
var storedLogsStatement = `
	select rooms.place, logged.*
	from unnest($1::uuid[]) with ordinality as rooms(artifact_id, place)
	cross join lateral (` + strings.ReplaceAll(storedLogStatement, "$1", "rooms.artifact_id") + `) logged
	order by rooms.place`

// storedRowsStatement reads the rows of each room of $1 at or below the version at its place in
// $2, as updatesThroughSQL reads one room's: by the room's place in $1, then oldest first.
var storedRowsStatement = `
	select rooms.place, d.update
	from unnest($1::uuid[], $2::bigint[]) with ordinality as rooms(artifact_id, through, place)
	join doc_updates d on d.artifact_id = rooms.artifact_id
		and d.version >= ` + historyFloorOf("rooms.artifact_id") + ` and d.version <= rooms.through
	order by rooms.place, d.version`

// storedReads is what several rooms' loads read in one snapshot (readStoredTogether): each room's
// storedLog and, for a room with rows to fold, its rows. A load of one of those rooms under a
// context that carries it (withStoredReads) folds that read in place of a read of its own
// (loadStored), once. It holds one of the store's fold slots from before it reads the rows until
// release, so its rooms' folds, made one after another, count as one fold in the slots' bound
// (foldsAtOnce), and the rows it holds total at most foldBuffer. Only the goroutine that made it
// uses it.
type storedReads struct {
	p     *PgVersioned
	rooms map[string]*storedRead
	slot  bool
}

// storedRead is one room's part of a storedReads: its log and the rows at or below its head.
type storedRead struct {
	stored storedLog
	rows   [][]byte
}

// readStoredTogether reads the stored logs of rooms in one repeatable-read read-only transaction
// on the rooms pool (storedLogsStatement), and in the same transaction the rows of every room with
// rows to fold whose bytes still fit the fold buffer beside the rooms before it, in one statement
// (storedRowsStatement): BEGIN, two statements and COMMIT, however many rooms there are. A room
// with a guarded marker at or below its head, whose rows would be cut by its markers, and a room
// whose rows do not fit are left out, for a load of their own. It takes a fold slot as foldRead
// does: a free one inside the transaction, and where none is free it ends the transaction having
// read no row, waits for one holding no connection and reads again.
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

// read is one transaction of readStoredTogether, which answers errNoFoldSlot, having rolled back,
// where it has rows to read and neither holds a fold slot nor finds one free.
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

// holds says whether r holds room's read, which a load of room under it folds (withStoredReads).
func (r *storedReads) holds(room string) bool {
	return r != nil && r.rooms[room] != nil
}

// release gives back r's fold slot and the reads no load took.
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

// withStoredReads is ctx carrying reads for the loads made with it (loadStored).
func withStoredReads(ctx context.Context, reads *storedReads) context.Context {
	return context.WithValue(ctx, storedReadsKey{}, reads)
}

// takeStoredRead is the read of room that the storedReads ctx carries holds for p, which it gives
// up, or nil for none.
func takeStoredRead(ctx context.Context, p *PgVersioned, room string) *storedRead {
	reads, _ := ctx.Value(storedReadsKey{}).(*storedReads)
	if reads == nil || reads.p != p {
		return nil
	}
	read := reads.rooms[room]
	delete(reads.rooms, room)
	return read
}

// errUnfoldable marks a stored update the fold's document could not apply.
var errUnfoldable = errors.New("apply a stored document update")

// updateSource hands use each update of a stored log, oldest first, every time it is called: the
// fold reads the log a second time when its document parked anything. It replays the rows a
// transaction reads (storedUpdates), rows already read into memory (memoryUpdates) or rows written
// to a spool (updateSpool.replay), so a load and a compaction fold one way whichever holds the
// rows.
type updateSource func(use func([]byte) error) error

// storedUpdates replays the room's stored updates through version, reading them one row at a time
// through q, the transaction or connection the caller is inside (eachUpdateThrough).
func storedUpdates(ctx context.Context, q store.Queryer, room string, version persistence.Version, cuts *guardedCuts) updateSource {
	return func(use func([]byte) error) error {
		return eachUpdateThrough(ctx, q, room, version, cuts, use)
	}
}

// memoryUpdates replays updates, a log's rows already read, holding no connection. It stops with
// ctx's error before any update once ctx has ended, so a cold read's bound (coldReadTimeout) and
// Shutdown's deadline end a fold of rows in memory as they end one that streams them.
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

// fold is the state the updates make, the document its read-back check decoded that state into,
// readBack, nil unless the state reads back, or misread naming why the updates do not fold into a
// state that reads back as them - an update the fold's document could not apply within its pending
// queue of maxPending items, or a state that reads back otherwise. A log of one update is returned
// as stored, with no document. The fold holds one document at once: its own, until it has encoded
// the state, then the read-back's.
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

// readsBackOtherwise decodes state into a fresh document of maxPending pending items and names how
// that document's state vector differs from made, the state vector of the document that encoded
// it. When it does not differ it returns the document, the state decoded as a room decodes it, and
// a nil error.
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
