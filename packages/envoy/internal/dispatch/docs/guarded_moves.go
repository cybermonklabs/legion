package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A landing's guarded rows are moved after the landing commits. The landing's own row commits with
// every marker untouched, so the guarded copy and the landing row both hold the landed bytes until a
// batch moves them: a reader cuts the copy by its marker and judges it beside the landing row, and
// Yjs skips the struct it already holds. The move then runs in batches (moveLandedGuards), each a
// short transaction that rewrites a set of rows and drops those rows' markers together, so no
// transaction grows with the number of rows a page parked while its predecessor was missing.
//
// A move cuts a row only while the landed bytes stand in another row, the holder: the landing's
// row, or for a move a room's load starts, the row restatingRows found. Each batch reads the
// holder under the room's lock and checks it again where its xmin moved, so a prune that took the
// landing away, or a compaction that folded it, leaves the copies and their markers as they are; a
// later load cuts the copy again and lands it again.

// guardLanding is a stored row, holder, that holds ranges unguarded, and the ranges: what a move
// (moveLandedGuards) takes out of every other row a marker names.
type guardLanding struct {
	holder int64
	ranges []guardedRange
}

// guardMoveRows and guardMoveBytes bound one batch of a landing's move (moveLandedBatch) and of a
// refusal's rewrite (refusalBatch): the rows it rewrites, and the bytes those rows hold, past its
// first row, which a batch takes whatever its size. Measured cold as the branch's batch bounds are
// (TestALandingsMoveBatchStaysUnderItsBoundCold: shared buffers emptied before each batch, wall
// time plus each block read at 0.687 ms), a whole batch with its listing and reads came to 0.36 s
// for 256 one-character rows each on a heap page of its own (49 ms wall, 458 blocks), 0.35 s for
// rows of 6 KB, and 0.36 s for a fold row of over a megabyte that 256 markers name, under the
// 1.5 s the branch keeps a batch to, a third of the 5 s a transaction keeps.
const (
	guardMoveRows  = 256
	guardMoveBytes = 256 << 10
)

// guardMoveMarkers is the most markers one listing reads (landedMarkersStatement), one past
// guardMoveRows: a listing reads the size of each row its markers name, a page of the row's heap,
// so it reads no more of them than a batch can take, and a run of one marker a row still fills a
// batch. A row named by more markers is listed whole, alone, as the batch it is.
const guardMoveMarkers = guardMoveRows + 1

// landedMarkersStatement lists room $1's markers that overlap the landed ranges ($2, $3, $4) with
// versions in ($5, $6], in key order, at most $7 (null for all): each marker's key, the part of it
// that landed, and the row it names, the smallest stored row at or above its version, as
// readGuardedCuts resolves it, with that row's size, which octet_length reads from the value's
// header without fetching it. The markers are limited before any row is read, so a listing reads
// the rows of the markers it answers alone, however many markers the landing overlaps.
const landedMarkersStatement = `
	with landed as (
		select client, int8range(clock, clock + length, '[)') as span
		from unnest($2::bigint[], $3::bigint[], $4::bigint[]) as ranges(client, clock, length)
	), listed as materialized (
		select g.artifact_id, g.version, g.client, g.clock, int8range(g.clock, g.clock + g.length, '[)') * l.span as piece
		from doc_guarded_ranges g
		join landed l on l.client = g.client and int8range(g.clock, g.clock + g.length, '[)') && l.span
		where g.artifact_id = $1::uuid and g.version > $5 and g.version <= $6
		order by g.version, g.client, g.clock
		limit $7
	)
	select listed.version, listed.client, listed.clock, lower(listed.piece), upper(listed.piece) - lower(listed.piece), named.version, named.size
	from listed
	cross join lateral (
		select version, octet_length(update) as size from doc_updates
		where artifact_id = listed.artifact_id and version >= listed.version
			and version >= coalesce((select f.floor from doc_history_floors f where f.artifact_id = listed.artifact_id), 0)
		order by version limit 1
	) named
	order by listed.version, listed.client, listed.clock`

// dropLandedMarkersStatement takes the landed ranges ($2, $3, $4) out of room $1's markers whose
// keys $5, $6 and $7 list, keeping each marker's part that has not landed under its own key.
const dropLandedMarkersStatement = `
	with landed as (
		select client, range_agg(int8range(clock, clock + length, '[)')) as spans
		from unnest($2::bigint[], $3::bigint[], $4::bigint[]) as ranges(client, clock, length)
		group by client
	), removed as (
		delete from doc_guarded_ranges g
		using unnest($5::bigint[], $6::bigint[], $7::bigint[]) as named(version, client, clock)
		where g.artifact_id = $1::uuid and g.version = named.version and g.client = named.client and g.clock = named.clock
		returning g.*
	)
	insert into doc_guarded_ranges (artifact_id, version, client, clock, length)
	select r.artifact_id, r.version, r.client, lower(piece), upper(piece) - lower(piece)
	from removed r join landed l on l.client = r.client
	cross join lateral unnest(int8multirange(int8range(r.clock, r.clock + r.length, '[)')) - l.spans) piece`

// landedMarker is one marker a move lists (landedMarkersStatement): its key, the part of it that
// landed, and the row it names with that row's size.
type landedMarker struct {
	version, client, clock int64
	piece                  guardedRange
	row, size              int64
}

// guardMove is a move under way: its landing, the part of its ranges the holder held when it was
// last read, the holder's xmin then, and the version of the last marker a batch dropped.
type guardMove struct {
	landing guardLanding
	ranges  []guardedRange
	held    string
	after   int64
}

// moveLandedGuards moves landing's ranges out of the rows whose markers name them, a batch at a
// time (moveLandedBatch). Each batch holds the room's lock (withRoomLock: the in-process lock, then
// the advisory lock in tries of store.SessionLockTry, each its own implicit transaction), and gives
// it back before the next, so the room's other writers wait for one batch at most.
func (p *PgVersioned) moveLandedGuards(ctx context.Context, room string, landing guardLanding) error {
	move := &guardMove{landing: landing}
	for {
		if p.beforeGuardMoveBatch != nil {
			if err := p.beforeGuardMoveBatch(room); err != nil {
				return err
			}
		}
		more := false
		if err := p.withRoomLock(ctx, room, func(conn *pgxpool.Conn) error {
			var err error
			more, err = p.moveLandedBatch(ctx, conn, room, move)
			return err
		}); err != nil || !more {
			return err
		}
	}
}

// moveLandedBatch runs one batch of move through conn, which holds room's lock: every writer of the
// room's rows and markers holds it, so what the batch reads with no transaction open stays as read
// until its transaction commits. It reads the holder (holderHolds), lists the markers that overlap
// the ranges the holder holds past the last batch's, groups them by the row each names into at most
// guardMoveRows rows and guardMoveBytes bytes, reads those rows in one statement, and cuts the
// landed parts out of each row but the holder; then one transaction rewrites the rows a cut changed
// and drops those markers' landed parts, so a row and its markers change together. It answers
// whether another batch may find more.
func (p *PgVersioned) moveLandedBatch(ctx context.Context, conn *pgxpool.Conn, room string, move *guardMove) (bool, error) {
	if holds, err := move.holderHolds(ctx, conn, room); err != nil || !holds {
		return false, err
	}
	markers, err := listLandedMarkers(ctx, conn, room, move.ranges, move.after, 1<<62, guardMoveMarkers)
	if err != nil || len(markers) == 0 {
		return false, err
	}
	batch, err := landedBatch(ctx, conn, room, move, markers)
	if err != nil {
		return false, err
	}
	cuts := make(map[int64]map[crdt.ClientID][]crdt.ClockRange)
	var keyVersions, keyClients, keyClocks []int64
	for _, marker := range batch {
		keyVersions, keyClients, keyClocks = append(keyVersions, marker.version), append(keyClients, marker.client), append(keyClocks, marker.clock)
		if marker.row == move.landing.holder {
			// A fold that took the landing's row in names it: the fold holds the bytes, landed.
			continue
		}
		if cuts[marker.row] == nil {
			cuts[marker.row] = make(map[crdt.ClientID][]crdt.ClockRange)
		}
		client := marker.piece.client
		cuts[marker.row][client] = append(cuts[marker.row][client], crdt.ClockRange{Clock: marker.piece.clock, Len: marker.piece.length})
	}
	rewrites, err := cutLandedRows(ctx, conn, room, cuts)
	if err != nil {
		return false, err
	}
	clients, clocks, lengths := rangeColumns(move.ranges)
	writes := &pgx.Batch{}
	for _, row := range slices.Sorted(maps.Keys(rewrites)) {
		store.QueueExec(writes, "move a landed guarded part out of its stored row",
			`update doc_updates set update = $3 where artifact_id = $1 and version = $2`, room, row, rewrites[row])
	}
	store.QueueExec(writes, "drop a moved guarded part's markers", dropLandedMarkersStatement,
		room, clients, clocks, lengths, keyVersions, keyClients, keyClocks)
	tx, err := conn.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin moving a landed guarded part: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := tx.SendBatch(ctx, writes).Close(); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit moving a landed guarded part: %w", err)
	}
	move.after = batch[len(batch)-1].version
	return true, nil
}

// holderHolds reads move's holder through q and answers whether it holds any of the landing's
// ranges, keeping those it holds on move. It reads the holder's bytes, and decodes their ids, only
// where its xmin moved since the last read: an append, a refusal's rewrite or a compaction's write
// of that row, or a prune that took it and a later append at its version.
func (move *guardMove) holderHolds(ctx context.Context, q store.Queryer, room string) (bool, error) {
	var xmin string
	err := q.QueryRow(ctx, `select xmin::text from doc_updates where artifact_id = $1 and version >= `+historyFloor+` and version = $2`, room, move.landing.holder).Scan(&xmin)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the row a landed guarded part stands in: %w", err)
	}
	if xmin == move.held {
		return len(move.ranges) > 0, nil
	}
	var update []byte
	err = q.QueryRow(ctx, `select xmin::text, update from doc_updates where artifact_id = $1 and version >= `+historyFloor+` and version = $2`, room, move.landing.holder).Scan(&xmin, &update)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the row a landed guarded part stands in: %w", err)
	}
	ids, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil {
		return false, fmt.Errorf("read the ids of the row a landed guarded part stands in: %w", err)
	}
	move.ranges = guardedRangesOf(crdt.IntersectIDSets(rangeSet(move.landing.ranges), ids.Inserts))
	move.held = xmin
	return len(move.ranges) > 0, nil
}

// landedBatch is the batch moveLandedBatch moves of markers, a listing of at most guardMoveMarkers:
// whole runs of markers naming one row, rows taken in order while the batch stays within
// guardMoveRows rows and guardMoveBytes bytes, its first row whatever its size. A listing that
// read guardMoveMarkers can have stopped inside its last row's run, so that run waits for the next
// batch, or, where it is the first, is read whole: every marker that overlaps the ranges with a
// version past the last batch's, up to the row the first one names, names that row too.
func landedBatch(ctx context.Context, q store.Queryer, room string, move *guardMove, markers []landedMarker) ([]landedMarker, error) {
	full := len(markers) == guardMoveMarkers
	taken, rows, size := 0, 0, int64(0)
	for start := 0; start < len(markers); {
		end := start
		for end < len(markers) && markers[end].row == markers[start].row {
			end++
		}
		if end == len(markers) && full {
			if rows > 0 {
				break
			}
			whole, err := listLandedMarkers(ctx, q, room, move.ranges, move.after, markers[start].row, 0)
			if err != nil {
				return nil, err
			}
			return whole, nil
		}
		if rows > 0 && (rows == guardMoveRows || size+markers[start].size > guardMoveBytes) {
			break
		}
		rows, size, taken, start = rows+1, size+markers[start].size, end, end
	}
	return markers[:taken], nil
}

// listLandedMarkers runs landedMarkersStatement through q for ranges, the markers with versions in
// (after, through], at most limit, or all for a limit of 0.
func listLandedMarkers(ctx context.Context, q store.Queryer, room string, ranges []guardedRange, after, through int64, limit int) ([]landedMarker, error) {
	clients, clocks, lengths := rangeColumns(ranges)
	var bound *int
	if limit > 0 {
		bound = &limit
	}
	rows, err := q.Query(ctx, landedMarkersStatement, room, clients, clocks, lengths, after, through, bound)
	if err != nil {
		return nil, fmt.Errorf("list the markers of a landed guarded part: %w", err)
	}
	defer rows.Close()
	var markers []landedMarker
	for rows.Next() {
		var marker landedMarker
		var clock, length int64
		if err := rows.Scan(&marker.version, &marker.client, &marker.clock, &clock, &length, &marker.row, &marker.size); err != nil {
			return nil, fmt.Errorf("list the markers of a landed guarded part: %w", err)
		}
		marker.piece = guardedRange{client: crdt.ClientID(uint64(marker.client)), clock: uint64(clock), length: uint64(length)}
		markers = append(markers, marker)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the markers of a landed guarded part: %w", err)
	}
	return markers, nil
}

// cutLandedRows reads the rows cuts names through q in one statement, and once it has ended cuts
// each row's ranges out of it: the rows a cut changed, by version, without those ranges. A row
// that holds none of them is left as it is.
func cutLandedRows(ctx context.Context, q store.Queryer, room string, cuts map[int64]map[crdt.ClientID][]crdt.ClockRange) (map[int64][]byte, error) {
	if len(cuts) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `select version, update from doc_updates where artifact_id = $1 and version >= `+historyFloor+` and version = any($2)`, room, slices.Collect(maps.Keys(cuts)))
	if err != nil {
		return nil, fmt.Errorf("read the rows a landed guarded part moves out of: %w", err)
	}
	stored := make(map[int64][]byte, len(cuts))
	for rows.Next() {
		var version int64
		var update []byte
		if err := rows.Scan(&version, &update); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read the rows a landed guarded part moves out of: %w", err)
		}
		stored[version] = update
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the rows a landed guarded part moves out of: %w", err)
	}
	rewrites := make(map[int64][]byte, len(stored))
	for version, update := range stored {
		kept, cut, err := cutRanges(update, cuts[version])
		if err != nil {
			return nil, fmt.Errorf("move a landed guarded part out of document update %d: %w", version, err)
		}
		if cut != nil {
			rewrites[version] = kept
		}
	}
	return rewrites, nil
}

// restatingRows finds, for held, the parts of room's guarded rows that a load found its kept state
// already holds (heldGuardedRanges), the rows that hold them unguarded: each stored row past the
// first row their markers name, read one at a time with no transaction and no lock open, holds
// the parts of held its ids hold that its own markers do not name. It answers one landing per
// such row, in version order, stopping once every part has a row; a part no row holds is left out,
// and its markers stay. A move checks each row again under the room's lock (holderHolds). The
// markers are listed a page of guardMoveMarkers at a time (heldMarkers), so no statement reads more
// of the rows they name than a batch of a move does.
func (p *PgVersioned) restatingRows(ctx context.Context, room string, held []guardedRange) ([]guardLanding, error) {
	markers, err := heldMarkers(ctx, p.pool(), room, held)
	if err != nil || len(markers) == 0 {
		return nil, err
	}
	marked := make(map[int64]*crdt.IDSet)
	first := markers[0].row
	for _, marker := range markers {
		if marked[marker.row] == nil {
			marked[marker.row] = crdt.NewIDSet()
		}
		marked[marker.row].Add(marker.piece.client, marker.piece.clock, marker.piece.length)
		first = min(first, marker.row)
	}
	left := rangeSet(held)
	var landings []guardLanding
	for after := first; !left.IsEmpty(); {
		var version int64
		var update []byte
		err := p.pool().QueryRow(ctx, `
			select version, update from doc_updates where artifact_id = $1 and version >= `+historyFloor+` and version > $2 order by version limit 1
		`, room, after).Scan(&version, &update)
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read a row that may hold a landed guarded part: %w", err)
		}
		after = version
		ids, err := crdt.ContentIDsFromUpdateV1(update)
		if err != nil {
			return nil, fmt.Errorf("read the ids of document update %d: %w", version, err)
		}
		holds := crdt.IntersectIDSets(left, crdt.ExcludeIDSet(ids.Inserts, marked[version]))
		if holds.IsEmpty() {
			continue
		}
		landings = append(landings, guardLanding{holder: version, ranges: guardedRangesOf(holds)})
		left = crdt.ExcludeIDSet(left, holds)
	}
	return landings, nil
}

// heldMarkers lists through q every marker of room that overlaps held, a page of
// guardMoveMarkers at a time in key order. A full page can stop inside its last version's markers,
// so they open the next page, or, where every marker of the page is that version's, that version's
// markers are listed whole.
func heldMarkers(ctx context.Context, q store.Queryer, room string, held []guardedRange) ([]landedMarker, error) {
	var markers []landedMarker
	for after := int64(0); ; {
		page, err := listLandedMarkers(ctx, q, room, held, after, 1<<62, guardMoveMarkers)
		if err != nil {
			return nil, err
		}
		if len(page) < guardMoveMarkers {
			return append(markers, page...), nil
		}
		last := page[len(page)-1].version
		whole := page
		for len(whole) > 0 && whole[len(whole)-1].version == last {
			whole = whole[:len(whole)-1]
		}
		if len(whole) == 0 {
			if whole, err = listLandedMarkers(ctx, q, room, held, after, last, 0); err != nil {
				return nil, err
			}
		}
		markers = append(markers, whole...)
		after = whole[len(whole)-1].version
	}
}

// heldGuardedRanges is the part of guarded, the bytes a room's load cut out by their markers,
// that doc, the room's kept state, already holds: each client's clocks below its state vector,
// which only an unguarded row holding them, a landing's, can have put there.
func heldGuardedRanges(doc *crdt.Doc, guarded []byte) ([]guardedRange, error) {
	ranges, err := insertedRanges(guarded)
	if err != nil {
		return nil, err
	}
	clocks := doc.StateVector()
	var held []guardedRange
	for _, span := range ranges {
		if end := min(span.clock+span.length, clocks[span.client]); end > span.clock {
			held = append(held, guardedRange{client: span.client, clock: span.clock, length: end - span.clock})
		}
	}
	return held, nil
}

// rangeSet is ranges as an IDSet.
func rangeSet(ranges []guardedRange) *crdt.IDSet {
	set := crdt.NewIDSet()
	for _, span := range ranges {
		set.Add(span.client, span.clock, span.length)
	}
	return set
}

// guardedRangesOf is set's ranges, by client in order.
func guardedRangesOf(set *crdt.IDSet) []guardedRange {
	var ranges []guardedRange
	for _, client := range set.Clients() {
		for _, span := range set.Ranges(client) {
			ranges = append(ranges, guardedRange{client: client, clock: span.Clock, length: span.Len})
		}
	}
	return ranges
}

// landings is each update f stored whose commit landed guarded parts (classifyDrained), with the
// version it was stored at, the row that holds them.
func (f *RoomFlush) landings() []guardLanding {
	var landings []guardLanding
	for index, class := range f.classes {
		if len(class.landed) > 0 {
			landings = append(landings, guardLanding{holder: int64(f.versions[index]), ranges: class.landed})
		}
	}
	return landings
}

// moveLandedLater moves each of landings out of the rows that guarded it (moveLandedGuards), once
// the transaction that stored it has committed and its writer holds no lock (appendRoomTx,
// commitConsuming).
func (s *Service) moveLandedLater(room string, landings []guardLanding) {
	if len(landings) == 0 {
		return
	}
	s.moveGuardsLater(room, func(ctx context.Context, p *PgVersioned) ([]guardLanding, error) {
		return landings, nil
	})
}

// moveHeldGuardsLater moves held, the guarded parts a room's load found its kept state holds
// (heldGuardedRanges), out of their guarded rows, the rows that hold them found first
// (restatingRows): a move a landing's writer did not finish, its process ended or its batch
// failed, is finished here.
func (s *Service) moveHeldGuardsLater(room string, held []guardedRange) {
	s.moveGuardsLater(room, func(ctx context.Context, p *PgVersioned) ([]guardLanding, error) {
		return p.restatingRows(ctx, room, held)
	})
}

// guardMoversAtOnce is how many movers run at once in a process (moveGuardsLater). A mover holds a
// connection of the shared pool and a room's lock for one batch at a time, and a landing is rare,
// so two keep a burst of landings in many rooms from holding more of the pool than two writers do.
const guardMoversAtOnce = 2

// guardMoveFind answers the landings a move takes out of their guarded rows, through p.
type guardMoveFind func(ctx context.Context, p *PgVersioned) ([]guardLanding, error)

// moveGuardsLater queues the moves of the landings find answers for room, outside every lock of
// the room, counted in guardMoves, which Shutdown joins before the store goes. A room has one mover
// at most: a move asked while the room's moves are queued or running joins them, and runs after
// them on the same mover. A room waits for a mover while guardMoversAtOnce run (runGuardMoves). A
// move that does not finish leaves its copies and markers for the room's next load
// (moveHeldGuardsLater), and readers judge them meanwhile beside the rows that hold them.
func (s *Service) moveGuardsLater(room string, find guardMoveFind) {
	s.guardMovesMu.Lock()
	defer s.guardMovesMu.Unlock()
	if finds, pending := s.roomMoves[room]; pending {
		s.roomMoves[room] = append(finds, find)
		return
	}
	if !s.admit(&s.guardMoves) {
		return
	}
	if s.roomMoves == nil {
		s.roomMoves = make(map[string][]guardMoveFind)
	}
	s.roomMoves[room] = []guardMoveFind{find}
	s.moveQueue = append(s.moveQueue, room)
	if s.movers < guardMoversAtOnce {
		s.movers++
		go s.runGuardMoves()
	}
}

// runGuardMoves is one mover: it takes the rooms waiting for one in the order they came and runs
// each room's moves to the last, those that joined them included, before the next room's.
func (s *Service) runGuardMoves() {
	for {
		s.guardMovesMu.Lock()
		if len(s.moveQueue) == 0 {
			s.movers--
			s.guardMovesMu.Unlock()
			return
		}
		room := s.moveQueue[0]
		s.moveQueue = s.moveQueue[1:]
		s.guardMovesMu.Unlock()
		s.runRoomGuardMoves(room)
		s.guardMoves.Done()
	}
}

// runRoomGuardMoves runs room's moves, those that join them while they run included, and gives
// room up once none is left.
func (s *Service) runRoomGuardMoves(room string) {
	ctx := context.Background()
	p := s.persistence.pgVersioned()
	for {
		s.guardMovesMu.Lock()
		finds := s.roomMoves[room]
		if len(finds) == 0 {
			delete(s.roomMoves, room)
			s.guardMovesMu.Unlock()
			return
		}
		s.roomMoves[room] = nil
		s.guardMovesMu.Unlock()
		for _, find := range finds {
			landings, err := find(ctx, p)
			for index := 0; err == nil && index < len(landings); index++ {
				err = p.moveLandedGuards(ctx, room, landings[index])
			}
			if err != nil {
				s.log().Warn("dispatch: a landed guarded part stays in its guarded rows until the room's next load", "room", room, "error", LoggedFault(err))
			}
		}
	}
}
