package docs

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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

type guardedCuts struct {
	rows  map[int64]map[crdt.ClientID][]crdt.ClockRange
	parts map[int64][]byte
	uncut uncutRows
}

type uncutRows bool

const (
	refuseUncutRows uncutRows = false
	passUncutRows   uncutRows = true
)

func (c *guardedCuts) add(version int64, client int64, clock, length int64) {
	if c.rows == nil {
		c.rows = make(map[int64]map[crdt.ClientID][]crdt.ClockRange)
	}
	if c.rows[version] == nil {
		c.rows[version] = make(map[crdt.ClientID][]crdt.ClockRange)
	}
	addClockRange(c.rows[version], client, clock, length)
}

func addClockRange(ranges map[crdt.ClientID][]crdt.ClockRange, client, clock, length int64) {
	id := crdt.ClientID(uint64(client))
	ranges[id] = append(ranges[id], crdt.ClockRange{Clock: uint64(clock), Len: uint64(length)})
}

func refusedSuffix(clock uint64) []crdt.ClockRange {
	return []crdt.ClockRange{{Clock: clock, Len: yjsClockEnd - clock}}
}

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

const retainedGuardsSQL = `doc_guarded_ranges g
		cross join lateral (
			select version from doc_updates
			where artifact_id = g.artifact_id and version >= g.version
			order by version limit 1
		) retained`

func readGuardedCuts(ctx context.Context, q store.Queryer, room string, through int64) (*guardedCuts, error) {
	rows, err := q.Query(ctx, `
		select retained.version, g.client, g.clock, g.length
		from `+retainedGuardsSQL+`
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

const rowMarkersSQL = `(
		select jsonb_agg(array[g.client, g.clock, g.length])
		from doc_guarded_ranges g
		where g.artifact_id = $1 and g.version <= stored.version
		  and not exists (
			select 1 from doc_updates earlier
			where earlier.artifact_id = $1 and earlier.version >= g.version and earlier.version < stored.version
		  )
	)`

func (c *guardedCuts) split(version int64, update []byte) (kept, guarded []byte, err error) {
	if c == nil || len(c.rows[version]) == 0 {
		return update, nil, nil
	}
	kept, guarded, err = cutRanges(update, c.rows[version])
	if err != nil {
		return nil, nil, fmt.Errorf("%w: cut the guarded ranges from document update %d: %w", ErrDocumentUnloadable, version, err)
	}
	return kept, guarded, nil
}

func (c *guardedCuts) cut(version int64, update []byte) ([]byte, error) {
	kept, guarded, err := c.split(version, update)
	if err != nil && c.uncut == passUncutRows {
		return update, nil
	}
	if err != nil || guarded == nil {
		return kept, err
	}
	if c.parts == nil {
		c.parts = make(map[int64][]byte)
	}
	c.parts[version] = guarded
	return kept, nil
}

func (c *guardedCuts) guarded(ctx context.Context) ([]byte, error) {
	if c == nil || len(c.parts) == 0 {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	parts := make([][]byte, 0, len(c.parts))
	for _, version := range slices.Sorted(maps.Keys(c.parts)) {
		parts = append(parts, c.parts[version])
	}
	merged, err := mergeUpdates(parts)
	if err != nil {
		return nil, fmt.Errorf("%w: merge its guarded parts: %w", ErrDocumentUnloadable, err)
	}
	return merged, nil
}

func (c *guardedCuts) keep(ctx context.Context, state []byte, holds crdt.StateVector) (kept []byte, landed []guardedRange, err error) {
	waiting, err := c.guarded(ctx)
	if err != nil {
		return nil, nil, err
	}
	if len(waiting) > 0 {
		rest, err := crdt.DiffUpdateV1(waiting, holds)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: take what the document holds from its guarded parts: %w", ErrDocumentUnloadable, err)
		}
		if state, err = mergeUpdates([][]byte{state, rest}); err != nil {
			return nil, nil, fmt.Errorf("%w: keep the document's guarded parts: %w", ErrDocumentUnloadable, err)
		}
		if _, _, err := cutRanges(state, c.rangesPast(holds)); err != nil {
			return nil, nil, fmt.Errorf("%w: read the document back with its guarded parts: %w", ErrDocumentUnloadable, err)
		}
	}
	ends := make(map[crdt.ClientID]uint64)
	for _, ranges := range c.rows {
		for client := range ranges {
			if holds[client] > 0 {
				ends[client] = holds[client]
			}
		}
	}
	return state, rangesUpTo(ends), nil
}

func (c *guardedCuts) rangesPast(holds crdt.StateVector) map[crdt.ClientID][]crdt.ClockRange {
	past := make(map[crdt.ClientID][]crdt.ClockRange)
	for _, ranges := range c.rows {
		for client, spans := range ranges {
			for _, span := range spans {
				if end := span.Clock + span.Len; end > holds[client] {
					start := max(span.Clock, holds[client])
					past[client] = append(past[client], crdt.ClockRange{Clock: start, Len: end - start})
				}
			}
		}
	}
	return past
}

func (c *guardedCuts) restore(ctx context.Context, doc *crdt.Doc) error {
	guarded, err := c.guarded(ctx)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return joinGuardedPart(doc, guarded)
}

func joinGuardedPart(doc *crdt.Doc, guarded []byte) error {
	if err := restoreGuardedScratch(doc, guarded); err != nil {
		return fmt.Errorf("%w: restore its guarded part: %w", ErrDocumentUnloadable, err)
	}
	return nil
}

type guardedLoadResult struct {
	StoredLoad
	guarded []byte
}

type guardedLoadKey struct{}

func loadRoomHistory(ctx context.Context, store VersionedStore, room string) (guardedLoadResult, error) {
	sink := new([]byte)
	result, err := store.LoadRoom(context.WithValue(ctx, guardedLoadKey{}, sink), room)
	guarded := *sink
	*sink = nil
	return guardedLoadResult{StoredLoad: result, guarded: guarded}, err
}

func stateWithGuarded(ctx context.Context, state, guarded []byte, maxPending int) ([]byte, error) {
	if len(guarded) == 0 {
		return state, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	doc := newCappedDocumentCopy(maxPending)
	defer doc.Destroy()
	if err := decodeStoredState(doc, state); err != nil {
		return nil, fmt.Errorf("%w: decode the state its guarded part joins: %w", ErrDocumentUnloadable, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := joinGuardedPart(doc, guarded); err != nil {
		return nil, err
	}
	return crdt.EncodeStateAsUpdateV1(doc, nil), nil
}

// The append reads refusals only after acquiring the same durable room lock as RefuseGuarded. It
// answers, beside the version, the refused suffixes that read found the update holds a struct of,
// each client with the first clock of its refused suffix, sorted by client, which the append cut
// out (cutRefusedGuards): a version of 0 with suffixes is an update the cut left nothing of. The
// caller learns from them the refusals another process committed, which no message tells this one.
func (p *PgVersioned) AppendGuardedUpdate(ctx context.Context, room string, update []byte) (persistence.Version, [][2]uint64, error) {
	ranges, err := insertedRanges(update)
	if err != nil {
		return 0, nil, err
	}
	var cut [][2]uint64
	guarded := unplacedUpdate(ctx, update)
	guarded.guarded, guarded.refusedCut = ranges, &cut
	version, err := p.appendUpdates(ctx, room, []BrowserUpdate{guarded}, false)
	return version, cut, err
}

func cutRefusedGuards(ctx context.Context, q store.Queryer, room string, updates []BrowserUpdate) ([]BrowserUpdate, error) {
	if !slices.ContainsFunc(updates, func(update BrowserUpdate) bool { return len(update.guarded) > 0 }) {
		return updates, nil
	}
	rows, err := q.Query(ctx, `select client, from_clock from doc_refused_clients where artifact_id = $1`, room)
	if err != nil {
		return nil, fmt.Errorf("read the document's refused clients under its lock: %w", err)
	}
	refused := make(map[crdt.ClientID][]crdt.ClockRange)
	from := make(map[crdt.ClientID]uint64)
	for rows.Next() {
		var client, clock int64
		if err := rows.Scan(&client, &clock); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read the document's refused clients: %w", err)
		}
		id := crdt.ClientID(uint64(client))
		refused[id] = refusedSuffix(uint64(clock))
		from[id] = uint64(clock)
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
			if update.refusedCut != nil {
				*update.refusedCut = refusedSuffixesIn(from, update.guarded)
			}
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

const yjsClockEnd uint64 = 1 << 53

const insertGuardedRangesStatement = `
	insert into doc_guarded_ranges (artifact_id, version, client, clock, length)
	select $1::uuid, $2::bigint, client, clock, length
	from unnest($3::bigint[], $4::bigint[], $5::bigint[]) as ranges(client, clock, length)
	on conflict do nothing`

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

const landedGuardRowsStatement = `
	with landed as (
		select client, int8range(clock, clock + length, '[)') as span
		from unnest($2::bigint[], $3::bigint[], $4::bigint[]) as ranges(client, clock, length)
	), moved as (
		select retained.version,
			array_agg(g.client order by g.client, piece.span) as clients,
			array_agg(lower(piece.span) order by g.client, piece.span) as clocks,
			array_agg(upper(piece.span) - lower(piece.span) order by g.client, piece.span) as lengths
		from doc_guarded_ranges g
		join landed l on l.client = g.client and int8range(g.clock, g.clock + g.length, '[)') && l.span
		cross join lateral (select int8range(g.clock, g.clock + g.length, '[)') * l.span as span) piece
		cross join lateral (
			select version from doc_updates
			where artifact_id = g.artifact_id and version >= g.version
			order by version limit 1
		) retained
		where g.artifact_id = $1::uuid
		group by retained.version
	)
	select moved.version, stored.update, moved.clients, moved.clocks, moved.lengths
	from moved
	join doc_updates stored on stored.artifact_id = $1::uuid and stored.version = moved.version
	order by moved.version`

func throughTheEnds(landed []guardedRange) []guardedRange {
	ends := make(map[crdt.ClientID]uint64)
	for _, span := range landed {
		ends[span.client] = max(ends[span.client], span.clock+span.length)
	}
	return rangesUpTo(ends)
}

func rangesUpTo(ends map[crdt.ClientID]uint64) []guardedRange {
	ranges := make([]guardedRange, 0, len(ends))
	for client, end := range ends {
		ranges = append(ranges, guardedRange{client: client, length: end})
	}
	return ranges
}

func landedGuardRewrites(ctx context.Context, q store.Queryer, room string, landed []guardedRange) ([]writeStatement, error) {
	if len(landed) == 0 {
		return nil, nil
	}
	landed = throughTheEnds(landed)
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
	var moved []guardedRow
	for rows.Next() {
		row := guardedRow{ranges: make(map[crdt.ClientID][]crdt.ClockRange)}
		if err := rows.Scan(&row.version, &row.update, &clients, &clocks, &lengths); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read a row a guarded landing moves: %w", err)
		}
		for index, client := range clients {
			addClockRange(row.ranges, client, clocks[index], lengths[index])
		}
		moved = append(moved, row)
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
	return append(statements, landedMarksDelete(room, landed)), nil
}

func landedMarksDelete(room string, landed []guardedRange) writeStatement {
	clients, clocks, lengths := rangeColumns(landed)
	return writeStatement{
		sql:  deleteLandedRangesStatement,
		args: []any{room, clients, clocks, lengths},
		what: "delete the document update's landed markers",
	}
}

// same advisory lock as their appends. Only a client's first inserter rewrites or reports it (won).
// Rewriting a folded row changes xmin, invalidating any compaction that read it before this. It
// also answers, for every client of items, the suffix doc_refused_clients holds for it once this
// call has inserted, whether this call or an earlier one won it: the refusal a room of this
// process applies to that client's later frames (refuseGuardedLater). No clock of items moves it into
// what the stored document holds (heldClocks), and what a refused part repeats of that leaves its row
// with its marker.
func (p *PgVersioned) RefuseGuarded(ctx context.Context, room string, items []crdt.ID, cause error) (won, refused []crdt.ID, err error) {
	tx, err := p.pool().Begin(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("begin refusing a guarded document part: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := lockDocumentRoom(ctx, tx, room); err != nil {
		return nil, nil, err
	}
	from := refusedClocks(items)
	held, err := heldClocks(ctx, tx, room, from)
	if err != nil {
		return nil, nil, err
	}
	for _, client := range slices.Sorted(maps.Keys(from)) {
		clock := max(from[client], held[client])
		result, err := tx.Exec(ctx, `
			insert into doc_refused_clients (artifact_id, client, from_clock, cause)
			values ($1, $2, $3, $4) on conflict do nothing
		`, room, int64(uint64(client)), int64(clock), fmt.Sprint(cause))
		if err != nil {
			return nil, nil, fmt.Errorf("record the document's refused client: %w", err)
		}
		if result.RowsAffected() > 0 {
			won = append(won, crdt.ID{Client: client, Clock: clock})
		}
	}
	if len(won) > 0 {
		var repeated []guardedRange
		for _, id := range won {
			if end := held[id.Client]; end > 0 && end == id.Clock {
				repeated = append(repeated, guardedRange{client: id.Client, length: end})
			}
		}
		separate, err := landedGuardRewrites(ctx, tx, room, repeated)
		if err != nil {
			return nil, nil, err
		}
		for _, statement := range separate {
			if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", statement.what, err)
			}
		}
		ranges := make(map[crdt.ClientID][]crdt.ClockRange, len(won))
		for _, id := range won {
			ranges[id.Client] = refusedSuffix(id.Clock)
			if _, err := tx.Exec(ctx, `
				delete from doc_guarded_ranges where artifact_id = $1 and client = $2 and clock >= $3
			`, room, int64(uint64(id.Client)), int64(id.Clock)); err != nil {
				return nil, nil, fmt.Errorf("delete refused document markers: %w", err)
			}
			if _, err := tx.Exec(ctx, `
				update doc_guarded_ranges set length = $3 - clock
				where artifact_id = $1 and client = $2 and clock < $3 and clock + length > $3
			`, room, int64(uint64(id.Client)), int64(id.Clock)); err != nil {
				return nil, nil, fmt.Errorf("trim a refused document marker: %w", err)
			}
		}
		rows, err := tx.Query(ctx, `
			select 'update', version, '', update from doc_updates where artifact_id = $1
			union all select 'checkpoint', ceiling, '', state from doc_checkpoints where artifact_id = $1
			union all select 'snapshot', version, name, state from doc_snapshots where artifact_id = $1
		`, room)
		if err != nil {
			return nil, nil, fmt.Errorf("read document blobs to remove a refused part: %w", err)
		}
		type rewrite struct {
			kind, name string
			version    int64
			kept       []byte
		}
		var writes []rewrite
		for rows.Next() {
			var write rewrite
			var update []byte
			if err := rows.Scan(&write.kind, &write.version, &write.name, &update); err != nil {
				rows.Close()
				return nil, nil, fmt.Errorf("read a document blob to remove a refused part: %w", err)
			}
			if len(update) == 0 {
				continue
			}
			kept, cut, err := cutRanges(update, ranges)
			if err != nil {
				rows.Close()
				return nil, nil, fmt.Errorf("remove a refused part from a stored document blob: %w", err)
			}
			if cut != nil {
				write.kept = kept
				writes = append(writes, write)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, nil, fmt.Errorf("read document blobs to remove a refused part: %w", err)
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
				return nil, nil, fmt.Errorf("rewrite a document blob without its refused part: %w", err)
			}
		}
	}
	if refused, err = storedRefusals(ctx, tx, room, from); err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, fmt.Errorf("commit refusing a guarded document part: %w", err)
	}
	return won, refused, nil
}

func heldClocks(ctx context.Context, q store.Queryer, room string, refused map[crdt.ClientID]uint64) (map[crdt.ClientID]uint64, error) {
	rows, err := q.Query(ctx, `
		select stored.update, `+rowMarkersSQL+`
		from doc_updates stored
		where stored.artifact_id = $1
		  and stored.version <= coalesce((select ceiling from doc_checkpoints where artifact_id = $1), stored.version)
	`, room)
	if err != nil {
		return nil, fmt.Errorf("read the edits that the document holds: %w", err)
	}
	defer rows.Close()
	stored := crdt.NewIDSet()
	for rows.Next() {
		var update, markers []byte
		if err := rows.Scan(&update, &markers); err != nil {
			return nil, fmt.Errorf("read the edits that the document holds: %w", err)
		}
		kept, _, err := splitGuardedBlob(update, markers)
		if err != nil {
			return nil, fmt.Errorf("read the edits that the document holds: %w", err)
		}
		content, err := crdt.ContentIDsFromUpdateV1(kept)
		if err != nil {
			return nil, fmt.Errorf("read the edits that the document holds: %w", err)
		}
		for _, client := range content.Inserts.Clients() {
			if _, asked := refused[client]; !asked {
				continue
			}
			for _, span := range content.Inserts.Ranges(client) {
				stored.Add(client, span.Clock, span.Len)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the edits that the document holds: %w", err)
	}
	held := make(map[crdt.ClientID]uint64)
	for client := range refused {
		if spans := stored.Ranges(client); len(spans) > 0 && spans[0].Clock == 0 {
			held[client] = spans[0].Len
		}
	}
	return held, nil
}

func storedRefusals(ctx context.Context, q store.Queryer, room string, from map[crdt.ClientID]uint64) ([]crdt.ID, error) {
	clients := make([]int64, 0, len(from))
	for _, client := range slices.Sorted(maps.Keys(from)) {
		clients = append(clients, int64(uint64(client)))
	}
	rows, err := q.Query(ctx, `
		select client, from_clock from doc_refused_clients
		where artifact_id = $1 and client = any($2::bigint[])
		order by client
	`, room, clients)
	if err != nil {
		return nil, fmt.Errorf("read the document's refused clients: %w", err)
	}
	defer rows.Close()
	var refused []crdt.ID
	for rows.Next() {
		var client, clock int64
		if err := rows.Scan(&client, &clock); err != nil {
			return nil, fmt.Errorf("read the document's refused clients: %w", err)
		}
		refused = append(refused, crdt.ID{Client: crdt.ClientID(uint64(client)), Clock: uint64(clock)})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the document's refused clients: %w", err)
	}
	return refused, nil
}

func refusedClocks(items []crdt.ID) map[crdt.ClientID]uint64 {
	clocks := make(map[crdt.ClientID]uint64)
	lowerRefusedClocks(clocks, items)
	return clocks
}

func lowerRefusedClocks(into map[crdt.ClientID]uint64, items []crdt.ID) {
	for _, id := range items {
		if before, found := into[id.Client]; !found || id.Clock < before {
			into[id.Client] = id.Clock
		}
	}
}
