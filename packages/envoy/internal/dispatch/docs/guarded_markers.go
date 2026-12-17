package docs

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"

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
			where artifact_id = g.artifact_id and version >= g.version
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
			where earlier.artifact_id = $1 and earlier.version >= g.version and earlier.version < stored.version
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

// deleteLandedRangesStatement subtracts the landed ranges, retaining any not-yet-landed part of
// a marker. Range subtraction also handles disjoint landings within one marker. Both append
// paths queue it with the landing's own row and the rewrites landedGuardRewrites makes.
const deleteLandedRangesStatement = `
	with landed as (
		select client, range_agg(int8range(clock, clock + length, '[)')) as spans
		from unnest($2::bigint[], $3::bigint[], $4::bigint[]) as ranges(client, clock, length)
		group by client
	), removed as (
		delete from doc_guarded_ranges g using landed l
		where g.artifact_id = $1::uuid and g.client = l.client
		  and int8range(g.clock, g.clock + g.length, '[)') && l.spans
		returning g.*
	)
	insert into doc_guarded_ranges (artifact_id, version, client, clock, length)
	select r.artifact_id, r.version, r.client, lower(piece), upper(piece) - lower(piece)
	from removed r join landed l on l.client = r.client
	cross join lateral unnest(int8multirange(int8range(r.clock, r.clock + r.length, '[)')) - l.spans) piece`

// landedGuardRowsStatement reads, for each marker a landing overlaps, the landed part of it and
// the smallest stored row at or above the marker's version, the row whose bytes hold that part.
const landedGuardRowsStatement = `
	with landed as (
		select client, int8range(clock, clock + length, '[)') as span
		from unnest($2::bigint[], $3::bigint[], $4::bigint[]) as ranges(client, clock, length)
	)
	select retained.version, retained.update, g.client, lower(piece.span), upper(piece.span) - lower(piece.span)
	from doc_guarded_ranges g
	join landed l on l.client = g.client and int8range(g.clock, g.clock + g.length, '[)') && l.span
	cross join lateral (select int8range(g.clock, g.clock + g.length, '[)') * l.span as span) piece
	cross join lateral (
		select version, update from doc_updates
		where artifact_id = g.artifact_id and version >= g.version
		order by version limit 1
	) retained
	where g.artifact_id = $1::uuid
	order by retained.version`

// landedGuardRewrites moves an accepted landing's bytes out of the rows that guarded them, in
// the transaction that stores the landing, under its durable room lock: the stored history then
// holds each landed struct once, in the landing's row. A reader of either build replays the
// guarded row as a skip, so the landing's own row is where the content changes, as its class
// says; the stored-order check would otherwise find the change one row early, when the
// predecessor's row drains the unmarked guarded copy. A rewrite changes the row's xmin, so a
// compaction that read the row first drops its write. The marker deletion follows the rewrites.
func landedGuardRewrites(ctx context.Context, q store.Queryer, room string, landed []guardedRange) ([]writeStatement, error) {
	if len(landed) == 0 {
		return nil, nil
	}
	clients, clocks, lengths := rangeColumns(landed)
	rows, err := q.Query(ctx, landedGuardRowsStatement, room, clients, clocks, lengths)
	if err != nil {
		return nil, fmt.Errorf("read the rows a guarded landing moves: %w", err)
	}
	type guardedRow struct {
		version int64
		update  []byte
		ranges  map[crdt.ClientID][]crdt.ClockRange
	}
	var moved []*guardedRow
	for rows.Next() {
		var version, client, clock, length int64
		var update []byte
		if err := rows.Scan(&version, &update, &client, &clock, &length); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read a row a guarded landing moves: %w", err)
		}
		if len(moved) == 0 || moved[len(moved)-1].version != version {
			moved = append(moved, &guardedRow{version: version, update: update, ranges: make(map[crdt.ClientID][]crdt.ClockRange)})
		}
		addClockRange(moved[len(moved)-1].ranges, client, clock, length)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the rows a guarded landing moves: %w", err)
	}
	statements := make([]writeStatement, 0, len(moved)+1)
	for _, row := range moved {
		kept, cut, err := cutRanges(row.update, row.ranges)
		if err != nil {
			return nil, fmt.Errorf("move a landed guarded part out of document update %d: %w", row.version, err)
		}
		if cut == nil {
			continue
		}
		statements = append(statements, writeStatement{
			sql:  `update doc_updates set update = $3 where artifact_id = $1 and version = $2`,
			args: []any{room, row.version, kept},
			what: "move a landed guarded part out of its stored row",
		})
	}
	statements = append(statements, writeStatement{
		sql:  deleteLandedRangesStatement,
		args: []any{room, clients, clocks, lengths},
		what: "delete the document update's landed markers",
	})
	return statements, nil
}

// RefuseGuarded durably removes the refused clients' suffixes from every stored blob of room - its
// stored rows, its prune checkpoint and its snapshots - under the room's lock, the advisory lock
// their appends take, and returns the first refused clock of each client it refused first. Only a
// client's first refusal rewrites or reports it: a later one finds the client recorded and leaves
// the blobs as that refusal left them.
//
// It takes the room's lock before it opens any transaction (refusalRoomLock, whose waits are
// tries, each its own implicit transaction) and holds it to its commit. Every writer of these
// blobs, of their markers and of doc_refused_clients takes that lock, so what it reads under the
// lock stays as it read it until it commits, and it reads with no transaction open: the clients
// already recorded (unrefusedClients), then each blob in a statement of its own, cut once that
// statement has ended (refusedBlobRewrites). Its write transaction then records the clients,
// deletes and trims their markers and rewrites the blobs the cuts changed: no read of the history
// and no decode runs in it. A rewrite of a folded row changes its xmin, so a compaction that read
// the row before this drops its write.
func (p *PgVersioned) RefuseGuarded(ctx context.Context, room string, items []crdt.ID, cause error) ([]crdt.ID, error) {
	var won []crdt.ID
	err := p.refusalRoomLock(ctx, room, func(conn *pgxpool.Conn) error {
		from, err := unrefusedClients(ctx, conn, room, refusedClocks(items))
		if err != nil || len(from) == 0 {
			return err
		}
		ranges := make(map[crdt.ClientID][]crdt.ClockRange, len(from))
		for client, clock := range from {
			ranges[client] = refusedSuffix(clock)
		}
		writes, err := refusedBlobRewrites(ctx, conn, room, ranges)
		if err != nil {
			return err
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin refusing a guarded document part: %w", err)
		}
		defer tx.Rollback(ctx)
		if err := lockDocumentRoom(ctx, tx, room); err != nil {
			return err
		}
		for _, client := range slices.Sorted(maps.Keys(from)) {
			clock := from[client]
			result, err := tx.Exec(ctx, `
				insert into doc_refused_clients (artifact_id, client, from_clock, cause)
				values ($1, $2, $3, $4) on conflict do nothing
			`, room, int64(uint64(client)), int64(clock), fmt.Sprint(cause))
			if err != nil {
				return fmt.Errorf("record the document's refused client: %w", err)
			}
			if result.RowsAffected() == 0 {
				continue
			}
			won = append(won, crdt.ID{Client: client, Clock: clock})
			if _, err := tx.Exec(ctx, `
				delete from doc_guarded_ranges where artifact_id = $1 and client = $2 and clock >= $3
			`, room, int64(uint64(client)), int64(clock)); err != nil {
				return fmt.Errorf("delete refused document markers: %w", err)
			}
			if _, err := tx.Exec(ctx, `
				update doc_guarded_ranges set length = $3 - clock
				where artifact_id = $1 and client = $2 and clock < $3 and clock + length > $3
			`, room, int64(uint64(client)), int64(clock)); err != nil {
				return fmt.Errorf("trim a refused document marker: %w", err)
			}
		}
		for _, write := range writes {
			var err error
			switch write.kind {
			case "update":
				_, err = tx.Exec(ctx, `update doc_updates set update = $3 where artifact_id = $1 and version = $2`, room, write.version, write.kept)
			case "checkpoint":
				_, err = tx.Exec(ctx, `update doc_checkpoints set state = $2 where artifact_id = $1`, room, write.kept)
			case "snapshot":
				_, err = tx.Exec(ctx, `update doc_snapshots set state = $3 where artifact_id = $1 and name = $2`, room, write.name, write.kept)
			}
			if err != nil {
				return fmt.Errorf("rewrite a document blob without its refused part: %w", err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit refusing a guarded document part: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return won, nil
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

// unrefusedClients is from, each client's first refused clock, without the clients room records as
// refused already (doc_refused_clients), read through q.
func unrefusedClients(ctx context.Context, q store.Queryer, room string, from map[crdt.ClientID]uint64) (map[crdt.ClientID]uint64, error) {
	rows, err := q.Query(ctx, `select client from doc_refused_clients where artifact_id = $1`, room)
	if err != nil {
		return nil, fmt.Errorf("read the document's refused clients: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var client int64
		if err := rows.Scan(&client); err != nil {
			return nil, fmt.Errorf("read the document's refused clients: %w", err)
		}
		delete(from, crdt.ClientID(uint64(client)))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the document's refused clients: %w", err)
	}
	return from, nil
}

// refusedBlob is one stored blob of a document (refusedBlobRewrites): kind "update" is the
// doc_updates row of version, "checkpoint" the document's prune checkpoint, "snapshot" its
// doc_snapshots row of name; kept is the blob without the refused suffixes.
type refusedBlob struct {
	kind, name string
	version    int64
	kept       []byte
}

// refusedBlobRewrites reads each stored blob of room through q, which holds the room's lock, with
// no transaction open, and answers each blob ranges cut, without them. It lists the blobs first,
// reading none of their bytes, then reads each blob in a statement of its own and cuts it once that
// statement has ended, so no statement holds more than one blob or runs while one is decoded,
// however long the document's history.
func refusedBlobRewrites(ctx context.Context, q store.Queryer, room string, ranges map[crdt.ClientID][]crdt.ClockRange) ([]refusedBlob, error) {
	rows, err := q.Query(ctx, `
		select 'update', version, '' from doc_updates where artifact_id = $1
		union all select 'checkpoint', ceiling, '' from doc_checkpoints where artifact_id = $1
		union all select 'snapshot', version, name from doc_snapshots where artifact_id = $1
	`, room)
	if err != nil {
		return nil, fmt.Errorf("list document blobs to remove a refused part: %w", err)
	}
	var blobs []refusedBlob
	for rows.Next() {
		var blob refusedBlob
		if err := rows.Scan(&blob.kind, &blob.version, &blob.name); err != nil {
			rows.Close()
			return nil, fmt.Errorf("list document blobs to remove a refused part: %w", err)
		}
		blobs = append(blobs, blob)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list document blobs to remove a refused part: %w", err)
	}
	var writes []refusedBlob
	for _, blob := range blobs {
		var stored []byte
		var err error
		switch blob.kind {
		case "update":
			err = q.QueryRow(ctx, `select update from doc_updates where artifact_id = $1 and version = $2`, room, blob.version).Scan(&stored)
		case "checkpoint":
			err = q.QueryRow(ctx, `select state from doc_checkpoints where artifact_id = $1`, room).Scan(&stored)
		case "snapshot":
			err = q.QueryRow(ctx, `select state from doc_snapshots where artifact_id = $1 and name = $2`, room, blob.name).Scan(&stored)
		}
		if err != nil {
			return nil, fmt.Errorf("read a document blob to remove a refused part: %w", err)
		}
		if len(stored) == 0 {
			continue // A prune checkpoint can store no rolled-back state.
		}
		kept, cut, err := cutRanges(stored, ranges)
		if err != nil {
			return nil, fmt.Errorf("remove a refused part from a stored document blob: %w", err)
		}
		if cut != nil {
			blob.kept = kept
			writes = append(writes, blob)
		}
	}
	return writes, nil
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
