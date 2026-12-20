package docs

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// guardedRange is a half-open Yjs client-clock range. Client ids retain all their bits when
// written to bigint, as doc_retired_clients does; clocks fit Yjs's safe-integer bound.
type guardedRange struct {
	client crdt.ClientID
	clock  uint64
	length uint64
}

func insertedRanges(update []byte) ([]guardedRange, error) {
	ids, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil {
		return nil, err
	}
	var ranges []guardedRange
	for _, client := range ids.Inserts.Clients() {
		for _, span := range ids.Inserts.Ranges(client) {
			ranges = append(ranges, guardedRange{client: client, clock: span.Clock, length: span.Len})
		}
	}
	return ranges, nil
}

func rangeColumns(ranges []guardedRange) (clients, clocks, lengths []int64) {
	clients, clocks, lengths = make([]int64, len(ranges)), make([]int64, len(ranges)), make([]int64, len(ranges))
	for index, span := range ranges {
		clients[index], clocks[index], lengths[index] = int64(uint64(span.client)), int64(span.clock), int64(span.length)
	}
	return
}

// guardedCuts resolves a marker to the smallest retained row at or above its recorded version,
// inside the snapshot that reads that row. Compaction deliberately does not use the cuts: its
// raw fold keeps the marked bytes, and the marker then resolves to the retained fold-point row.
type guardedCuts struct {
	rows  map[int64]map[crdt.ClientID][]crdt.ClockRange
	parts map[int64][]byte
	// moving are, by row, the guarded parts a later row of the snapshot holds unguarded, whose
	// landing's move has not run (pendingGuardMoves): split cuts them out and drops them. Only the
	// stored-order check sets it.
	moving map[int64]map[crdt.ClientID][]crdt.ClockRange
}

func (c *guardedCuts) add(version int64, client int64, clock, length int64) {
	if c.rows == nil {
		c.rows = make(map[int64]map[crdt.ClientID][]crdt.ClockRange)
	}
	if c.rows[version] == nil {
		c.rows[version] = make(map[crdt.ClientID][]crdt.ClockRange)
	}
	addClockRange(c.rows[version], client, clock, length)
}

// addClockRange adds the range a marker's bigint columns hold to ranges, under its client.
func addClockRange(ranges map[crdt.ClientID][]crdt.ClockRange, client, clock, length int64) {
	id := crdt.ClientID(uint64(client))
	ranges[id] = append(ranges[id], crdt.ClockRange{Clock: uint64(clock), Len: uint64(length)})
}

// refusedSuffix is the range of a refused client's clocks from clock to the end of the clock
// space, every struct of that client a refusal removes.
func refusedSuffix(clock uint64) []crdt.ClockRange {
	return []crdt.ClockRange{{Clock: clock, Len: yjsClockEnd - clock}}
}

// cutRanges is crdt.CutUpdateV1 of update by ranges, with cut nil when it holds no struct.
func cutRanges(update []byte, ranges map[crdt.ClientID][]crdt.ClockRange) (kept, cut []byte, err error) {
	kept, cut, err = crdt.CutUpdateV1(update, ranges)
	if err != nil {
		return nil, nil, err
	}
	if bytes.Equal(cut, emptyUpdateV1) {
		cut = nil
	}
	return kept, cut, nil
}

func readGuardedCuts(ctx context.Context, q store.Queryer, room string, through int64) (*guardedCuts, error) {
	rows, err := q.Query(ctx, `
		select retained.version, g.client, g.clock, g.length
		from doc_guarded_ranges g
		cross join lateral (
			select version from doc_updates
			where artifact_id = g.artifact_id and version >= `+historyFloorOf("g.artifact_id")+` and version >= g.version
			order by version limit 1
		) retained
		where g.artifact_id = $1 and g.version <= $2 and retained.version <= $2
	`, room, through)
	if err != nil {
		return nil, fmt.Errorf("read the document's guarded ranges: %w", err)
	}
	defer rows.Close()
	var cuts guardedCuts
	for rows.Next() {
		var version, client, clock, length int64
		if err := rows.Scan(&version, &client, &clock, &length); err != nil {
			return nil, fmt.Errorf("read the document's guarded ranges: %w", err)
		}
		cuts.add(version, client, clock, length)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the document's guarded ranges: %w", err)
	}
	return &cuts, nil
}

// rowMarkersSQL is the JSON array of the [client, clock, length] triples of room $1's guarded
// ranges that name the doc_updates row aliased stored, null for none: each range whose smallest
// retained row at or above its version is that row, as readGuardedCuts resolves it. A reader of
// single rows selects it beside each row it reads, in the same statement (splitGuardedBlob).
const rowMarkersSQL = `(
		select jsonb_agg(array[g.client, g.clock, g.length])
		from doc_guarded_ranges g
		where g.artifact_id = $1 and g.version <= stored.version
		  and not exists (
			select 1 from doc_updates earlier
			where earlier.artifact_id = $1 and earlier.version >= ` + historyFloor + ` and earlier.version >= g.version and earlier.version < stored.version
		  )
	)`

// split is one row's kept and guarded bytes; guarded is nil when the row's markers name nothing.
func (c *guardedCuts) split(version int64, update []byte) (kept, guarded []byte, err error) {
	if c == nil || len(c.rows[version]) == 0 {
		return update, nil, nil
	}
	kept, guarded, err = cutRanges(update, c.rows[version])
	if err != nil {
		return nil, nil, fmt.Errorf("cut the guarded ranges from document update %d: %w", version, err)
	}
	if moving := c.moving[version]; guarded != nil && len(moving) > 0 {
		if guarded, _, err = cutRanges(guarded, moving); err != nil {
			return nil, nil, fmt.Errorf("drop the moving guarded ranges of document update %d: %w", version, err)
		}
	}
	return kept, guarded, nil
}

func (c *guardedCuts) cut(version int64, update []byte) ([]byte, error) {
	kept, guarded, err := c.split(version, update)
	if err != nil || guarded == nil {
		return kept, err
	}
	if c.parts == nil {
		c.parts = make(map[int64][]byte)
	}
	// A fold can replay its source. Retain each row's cut once, not once per replay.
	c.parts[version] = guarded
	return kept, nil
}

// cutRows is source, rows a fold's read took out of its transaction (foldRows.replay), with c's
// ranges cut out of each row it hands on (cut); versions names those rows' versions in the order
// source hands them. It is source itself where c is nil.
func (c *guardedCuts) cutRows(versions []int64, source updateSource) updateSource {
	if c == nil {
		return source
	}
	return func(use func([]byte) error) error {
		row := 0
		return source(func(update []byte) error {
			if row == len(versions) {
				return fmt.Errorf("cut the guarded ranges from a document's stored rows: row %d of %d read", row+1, len(versions))
			}
			kept, err := c.cut(versions[row], update)
			row++
			if err != nil {
				return err
			}
			return use(kept)
		})
	}
}

func (c *guardedCuts) guarded() ([]byte, error) {
	if c == nil || len(c.parts) == 0 {
		return nil, nil
	}
	parts := make([][]byte, 0, len(c.parts))
	for _, version := range slices.Sorted(maps.Keys(c.parts)) {
		parts = append(parts, c.parts[version])
	}
	return mergeUpdates(parts)
}

// guardedLoadResult keeps raw guarded bytes beside, not inside, a room's kept state. A cold
// admission judges them on a scratch document but passes the raw pair to the live room, whose
// OnRoomReady landing must be persisted after its observers exist.
type guardedLoadResult struct {
	persistence.LoadResult
	guarded []byte
}

type guardedLoadKey struct{}

// loadRoomHistory loads room with its guarded bytes beside the kept state. The context carries a
// sink of its own for those bytes, never a field of the result: whatever keeps that context after
// the load would otherwise keep the loaded history reachable with it, as a losing socket preload's
// must not be (TestALosingPreloadIsReleasedAtOnce). The sink is emptied once read.
func loadRoomHistory(ctx context.Context, store VersionedStore, room string) (guardedLoadResult, error) {
	sink := new([]byte)
	result, err := store.Load(context.WithValue(ctx, guardedLoadKey{}, sink), room)
	guarded := *sink
	*sink = nil
	return guardedLoadResult{LoadResult: result, guarded: guarded}, err
}

// stateWithGuarded is a read-only materialization, not a durable landing. Legacy, unmarked bytes
// are applied unjudged. Only the marked bytes enter the guarded queue and membership check.
func stateWithGuarded(state, guarded []byte, maxPending int) ([]byte, error) {
	if len(guarded) == 0 {
		return state, nil
	}
	doc := newCappedDocumentCopy(maxPending)
	defer doc.Destroy()
	if err := decodeStoredState(doc, state); err != nil {
		return nil, err
	}
	if err := restoreGuardedScratch(doc, guarded); err != nil {
		return nil, err
	}
	return crdt.EncodeStateAsUpdateV1(doc, nil), nil
}

// AppendGuardedUpdate stores newly guarded page structs and their markers in one transaction.
// The append reads refusals only after acquiring the same durable room lock as RefuseGuarded.
func (p *PgVersioned) AppendGuardedUpdate(ctx context.Context, room string, update []byte) (persistence.Version, error) {
	ranges, err := insertedRanges(update)
	if err != nil {
		return 0, err
	}
	return p.appendUpdates(ctx, room, []BrowserUpdate{{Update: update, guarded: ranges}}, false)
}

// cutRefusedGuards runs under the append's durable room lock, in a statement after that lock's
// acquisition. A refusal that committed first can therefore never be undone by a held append.
func cutRefusedGuards(ctx context.Context, q store.Queryer, room string, updates []BrowserUpdate) ([]BrowserUpdate, error) {
	if !slices.ContainsFunc(updates, func(update BrowserUpdate) bool { return len(update.guarded) > 0 }) {
		return updates, nil
	}
	rows, err := q.Query(ctx, `select client, from_clock from doc_refused_clients where artifact_id = $1`, room)
	if err != nil {
		return nil, fmt.Errorf("read the document's refused clients under its lock: %w", err)
	}
	refused := make(map[crdt.ClientID][]crdt.ClockRange)
	for rows.Next() {
		var client, from int64
		if err := rows.Scan(&client, &from); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read the document's refused clients: %w", err)
		}
		refused[crdt.ClientID(uint64(client))] = refusedSuffix(uint64(from))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the document's refused clients: %w", err)
	}
	if len(refused) == 0 {
		return updates, nil
	}
	kept := make([]BrowserUpdate, 0, len(updates))
	for _, update := range updates {
		if len(update.guarded) > 0 {
			update.Update, _, err = crdt.CutUpdateV1(update.Update, refused)
			if err != nil {
				return nil, fmt.Errorf("cut a refused part before storing a guarded update: %w", err)
			}
			update.guarded, err = insertedRanges(update.Update)
			if err != nil {
				return nil, err
			}
			if len(update.guarded) == 0 {
				continue
			}
		}
		kept = append(kept, update)
	}
	return kept, nil
}

// yjsClockEnd is the exclusive end of the clock space ygo's decoder accepts (2^53).
const yjsClockEnd uint64 = 1 << 53

const insertGuardedRangesStatement = `
	insert into doc_guarded_ranges (artifact_id, version, client, clock, length)
	select $1::uuid, $2::bigint, client, clock, length
	from unnest($3::bigint[], $4::bigint[], $5::bigint[]) as ranges(client, clock, length)
	on conflict do nothing`

// RefuseGuarded durably removes the refused clients' suffixes from every stored blob of room - its
// stored rows, its prune checkpoint and its snapshots - and returns the first refused clock of each
// client it refused first. Only a client's first refusal reports it.
//
// It records the clients first, in a transaction of their inserts alone (refuseClients), and
// leaves every blob and marker as it stands: a reader goes on cutting a refused part out by its
// marker and judging it, which refuses it again. It then rewrites the blobs in batches
// (refusalBatch), each holding the room's lock and dropping, in the transaction that rewrites its
// rows, the markers of those rows, so a row's bytes and its markers change together and no
// transaction grows with the document's history. A refusal of a client recorded already whose
// markers past its clock still stand finishes the rewrite an earlier one began and did not end.
// A rewrite of a folded row changes its xmin, so a compaction that read the row before drops its
// write.
func (p *PgVersioned) RefuseGuarded(ctx context.Context, room string, items []crdt.ID, cause error) ([]crdt.ID, error) {
	won, refused, err := p.refuseClients(ctx, room, items, cause)
	if err != nil || len(refused) == 0 {
		return won, err
	}
	walk := &refusalWalk{refused: refused}
	for more := true; more; {
		if p.beforeGuardMoveBatch != nil {
			if err := p.beforeGuardMoveBatch(room); err != nil {
				return won, err
			}
		}
		if err := p.refusalRoomLock(ctx, room, func(conn *pgxpool.Conn) error {
			var err error
			more, err = refusalBatch(ctx, conn, room, walk)
			return err
		}); err != nil {
			return won, err
		}
	}
	return won, nil
}

// refuseClients records, under room's lock, each client of items that room has not refused yet,
// at its first refused clock, in one transaction of those inserts and nothing else, which reads
// none of the document's history. It answers the clients it recorded first (won) and every client
// whose blobs this refusal rewrites, at its first refused clock: those, and each client of items
// room recorded already that still has a marker past its clock (recordedRefusals).
func (p *PgVersioned) refuseClients(ctx context.Context, room string, items []crdt.ID, cause error) ([]crdt.ID, map[crdt.ClientID]uint64, error) {
	var won []crdt.ID
	refused := make(map[crdt.ClientID]uint64)
	err := p.refusalRoomLock(ctx, room, func(conn *pgxpool.Conn) error {
		recorded, err := recordedRefusals(ctx, conn, room)
		if err != nil {
			return err
		}
		from := refusedClocks(items)
		for client := range from {
			if refusal, found := recorded[client]; found {
				delete(from, client)
				if refusal.unfinished {
					refused[client] = refusal.from
				}
			}
		}
		if len(from) == 0 {
			return nil
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin refusing a guarded document part: %w", err)
		}
		defer tx.Rollback(ctx)
		if err := lockDocumentRoom(ctx, tx, room); err != nil {
			return err
		}
		var first []crdt.ID
		for _, client := range slices.Sorted(maps.Keys(from)) {
			clock := from[client]
			result, err := tx.Exec(ctx, `
				insert into doc_refused_clients (artifact_id, client, from_clock, cause)
				values ($1, $2, $3, $4) on conflict do nothing
			`, room, int64(uint64(client)), int64(clock), fmt.Sprint(cause))
			if err != nil {
				return fmt.Errorf("record the document's refused client: %w", err)
			}
			if result.RowsAffected() > 0 {
				first = append(first, crdt.ID{Client: client, Clock: clock})
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit refusing a guarded document part: %w", err)
		}
		won = first
		for _, id := range first {
			refused[id.Client] = id.Clock
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return won, refused, nil
}

// refusalRoomLock runs fn holding a connection of the shared pool and room's advisory lock at
// session level, waited for as lockRoom waits for it, in tries of at most store.SessionLockTry
// (store.WaitForSessionLock) before fn opens any transaction, and given back as lockRoom gives it
// back (freeRoomLock). Unlike every other writer of the room it does not queue on the room's
// in-process lock (holdRoom) first: the guarded append whose part it refuses can be this process's
// own, holding that lock while it waits for the advisory lock (appendRoomTx), and a refusal the
// advisory lock grants first is one that append reads once it holds the lock (cutRefusedGuards), so
// it stores nothing of the refused client
// (TestAnInflightGuardedAppendReadsARefusalOnlyAfterTheRoomLock).
func (p *PgVersioned) refusalRoomLock(ctx context.Context, room string, fn func(*pgxpool.Conn) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	conn, err := p.pool().Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire document connection: %w", err)
	}
	ctx, releaseMark := poolguard.HoldsConnection(ctx)
	defer func() {
		releaseMark()
		conn.Release()
	}()
	key := store.RoomKey(room)
	if held, err := store.WaitForSessionLock(ctx, conn, key.Session, key.Unlock, key.Args...); err != nil {
		if held {
			freeRoomLock(p.logger, conn, room)
		}
		return fmt.Errorf("lock document room: %w", err)
	}
	defer freeRoomLock(p.logger, conn, room)
	return fn(conn)
}

// recordedRefusal is a client a document records as refused (doc_refused_clients): its first
// refused clock, and whether a marker of its clocks past that one still stands, which only a
// refusal whose rewrite did not end leaves (refusalBatch drops them with the rows they name).
type recordedRefusal struct {
	from       uint64
	unfinished bool
}

// recordedRefusals reads through q the clients room records as refused (recordedRefusal).
func recordedRefusals(ctx context.Context, q store.Queryer, room string) (map[crdt.ClientID]recordedRefusal, error) {
	rows, err := q.Query(ctx, `
		select r.client, r.from_clock, exists (
			select 1 from doc_guarded_ranges g
			where g.artifact_id = r.artifact_id and g.client = r.client and g.clock + g.length > r.from_clock
		)
		from doc_refused_clients r where r.artifact_id = $1
	`, room)
	if err != nil {
		return nil, fmt.Errorf("read the document's refused clients: %w", err)
	}
	defer rows.Close()
	recorded := make(map[crdt.ClientID]recordedRefusal)
	for rows.Next() {
		var client, from int64
		var unfinished bool
		if err := rows.Scan(&client, &from, &unfinished); err != nil {
			return nil, fmt.Errorf("read the document's refused clients: %w", err)
		}
		recorded[crdt.ClientID(uint64(client))] = recordedRefusal{from: uint64(from), unfinished: unfinished}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the document's refused clients: %w", err)
	}
	return recorded, nil
}

// refusalWalk is a refusal's rewrite under way (refusalBatch): the clients refused, each at its
// first refused clock, and how far it has come: the prune checkpoint and the snapshots first,
// the snapshots past the one named name (nil before the checkpoint), then the stored rows past
// version.
type refusalWalk struct {
	refused map[crdt.ClientID]uint64
	rows    bool
	name    *string
	version int64
}

// refusedBlob is one stored blob of a document a refusal walks: kind "update" is the doc_updates
// row of version, "checkpoint" the document's prune checkpoint, "snapshot" its doc_snapshots row
// of name; size is its length.
type refusedBlob struct {
	kind, name    string
	version, size int64
}

// dropRefusedMarkersStatement drops room $1's markers of the refused clients ($2, each at its
// first refused clock in $3) at or past those clocks, and trims each that begins before its clock
// to end there, among the markers with versions in ($4, $5].
const dropRefusedMarkersStatement = `
	with refused as (
		select client, from_clock from unnest($2::bigint[], $3::bigint[]) as refused(client, from_clock)
	), dropped as (
		delete from doc_guarded_ranges g using refused r
		where g.artifact_id = $1::uuid and g.version > $4 and g.version <= $5
		  and g.client = r.client and g.clock >= r.from_clock
	)
	update doc_guarded_ranges g set length = r.from_clock - g.clock
	from refused r
	where g.artifact_id = $1::uuid and g.version > $4 and g.version <= $5
	  and g.client = r.client and g.clock < r.from_clock and g.clock + g.length > r.from_clock`

// refusalBatch runs one batch of walk through conn, which holds room's lock (refusalRoomLock):
// every writer of the room's blobs and markers holds it, so what the batch reads with no
// transaction open stays as read until its transaction commits. It lists the blobs past the walk's
// place, reading none of their bytes, up to guardMoveRows blobs and guardMoveBytes bytes, its first
// whatever its size (refusalBlobs); reads each in a statement of its own and cuts it once that
// statement has ended; then one transaction rewrites the blobs a cut changed and, for a batch of
// rows, drops or trims the refused clients' markers whose versions fall between the last batch's
// last row and this one's, the markers that name its rows. The checkpoint and the snapshots go
// first, so a snapshot holding a refused part is rewritten before any marker that cuts it out on
// restore (RestoreSnapshot) goes; the batch past the last row drops the markers past every row. It
// answers whether a batch follows.
func refusalBatch(ctx context.Context, conn *pgxpool.Conn, room string, walk *refusalWalk) (bool, error) {
	blobs, err := walk.refusalBlobs(ctx, conn, room)
	if err != nil {
		return false, err
	}
	ranges := make(map[crdt.ClientID][]crdt.ClockRange, len(walk.refused))
	for client, clock := range walk.refused {
		ranges[client] = refusedSuffix(clock)
	}
	writes := &pgx.Batch{}
	for _, blob := range blobs {
		var stored []byte
		var err error
		switch blob.kind {
		case "update":
			err = conn.QueryRow(ctx, `select update from doc_updates where artifact_id = $1 and version >= `+historyFloor+` and version = $2`, room, blob.version).Scan(&stored)
		case "checkpoint":
			err = conn.QueryRow(ctx, `select state from doc_checkpoints where artifact_id = $1`, room).Scan(&stored)
		case "snapshot":
			err = conn.QueryRow(ctx, `select state from doc_snapshots where artifact_id = $1 and name = $2`, room, blob.name).Scan(&stored)
		}
		if err != nil {
			return false, fmt.Errorf("read a document blob to remove a refused part: %w", err)
		}
		if len(stored) == 0 {
			continue // A prune checkpoint can store no rolled-back state.
		}
		kept, cut, err := cutRanges(stored, ranges)
		if err != nil {
			return false, fmt.Errorf("remove a refused part from a stored document blob: %w", err)
		}
		if cut == nil {
			continue
		}
		const what = "rewrite a document blob without its refused part"
		switch blob.kind {
		case "update":
			store.QueueExec(writes, what, `update doc_updates set update = $3 where artifact_id = $1 and version = $2`, room, blob.version, kept)
		case "checkpoint":
			store.QueueExec(writes, what, `update doc_checkpoints set state = $2 where artifact_id = $1`, room, kept)
		case "snapshot":
			store.QueueExec(writes, what, `update doc_snapshots set state = $3 where artifact_id = $1 and name = $2`, room, blob.name, kept)
		}
	}
	more := len(blobs) > 0
	if walk.rows {
		through := int64(1 << 62)
		if more {
			through = blobs[len(blobs)-1].version
		}
		clients, clocks := make([]int64, 0, len(walk.refused)), make([]int64, 0, len(walk.refused))
		for client, clock := range walk.refused {
			clients, clocks = append(clients, int64(uint64(client))), append(clocks, int64(clock))
		}
		store.QueueExec(writes, "drop the markers of a refused document part", dropRefusedMarkersStatement,
			room, clients, clocks, walk.version, through)
	}
	if writes.Len() > 0 {
		tx, err := conn.Begin(ctx)
		if err != nil {
			return false, fmt.Errorf("begin removing a refused document part: %w", err)
		}
		defer tx.Rollback(ctx)
		if err := tx.SendBatch(ctx, writes).Close(); err != nil {
			return false, err
		}
		if err := tx.Commit(ctx); err != nil {
			return false, fmt.Errorf("commit removing a refused document part: %w", err)
		}
	}
	if !more {
		return false, nil
	}
	last := blobs[len(blobs)-1]
	if walk.rows {
		walk.version = last.version
	} else {
		walk.name = &last.name
	}
	return true, nil
}

// refusalBlobs lists through q the next batch of room's blobs past walk's place, with their sizes
// and none of their bytes: the checkpoint and the snapshots by name, and once none is left, the
// stored rows in version order, setting walk's rows. A batch holds at most guardMoveRows blobs
// and guardMoveBytes bytes, past its first, which it holds whatever its size; none is left once it
// answers no blob.
func (walk *refusalWalk) refusalBlobs(ctx context.Context, q store.Queryer, room string) ([]refusedBlob, error) {
	if !walk.rows {
		blobs, err := listRefusalBlobs(ctx, q, `
			select 'checkpoint', ceiling, '', coalesce(octet_length(state), 0) from doc_checkpoints
			where artifact_id = $1 and $2::text is null
			union all
			select 'snapshot', version, name, octet_length(state) from doc_snapshots
			where artifact_id = $1 and name > coalesce($2, '')
			order by 1, 3
		`, room, walk.name)
		if err != nil || len(blobs) > 0 {
			return blobs, err
		}
		walk.rows = true
	}
	return listRefusalBlobs(ctx, q, `
		select 'update', version, '', octet_length(update) from doc_updates
		where artifact_id = $1 and version >= `+historyFloor+` and version > $2 order by version limit $3
	`, room, walk.version, guardMoveRows)
}

// listRefusalBlobs runs a listing of blobs through q, and answers its first rows while they stay
// within guardMoveRows blobs and guardMoveBytes bytes, its first whatever its size.
func listRefusalBlobs(ctx context.Context, q store.Queryer, sql string, args ...any) ([]refusedBlob, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("list document blobs to remove a refused part: %w", err)
	}
	defer rows.Close()
	var blobs []refusedBlob
	var size int64
	for rows.Next() {
		var blob refusedBlob
		if err := rows.Scan(&blob.kind, &blob.version, &blob.name, &blob.size); err != nil {
			return nil, fmt.Errorf("list document blobs to remove a refused part: %w", err)
		}
		if len(blobs) > 0 && (len(blobs) == guardMoveRows || size+blob.size > guardMoveBytes) {
			break
		}
		blobs, size = append(blobs, blob), size+blob.size
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list document blobs to remove a refused part: %w", err)
	}
	return blobs, nil
}

func refusedClocks(items []crdt.ID) map[crdt.ClientID]uint64 {
	clocks := make(map[crdt.ClientID]uint64)
	lowerRefusedClocks(clocks, items)
	return clocks
}

// lowerRefusedClocks lowers each client's clock in into to the smallest clock of items it holds,
// adding a client items name that into lacks.
func lowerRefusedClocks(into map[crdt.ClientID]uint64, items []crdt.ID) {
	for _, id := range items {
		if before, found := into[id.Client]; !found || id.Clock < before {
			into[id.Client] = id.Clock
		}
	}
}
