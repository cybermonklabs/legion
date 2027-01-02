package docs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type refusalDecision struct {
	items    []crdt.ID
	cause    error
	alone    bool
	versions []int64
	stored   map[crdt.ID]int64
	rest     []guardedRange
	waits    map[crdt.ID][]guardedRange
	applied  crdt.StateVector
	repeats  *repeatedEdit
	sender   *schemaAdmission
	follows  uint64
}

type repeatedEdit struct{ ranges, deletes []guardedRange }

func (e repeatedEdit) holds(other repeatedEdit) bool {
	_, ranges := rangesIn(e.ranges, other.ranges)
	_, deletes := rangesIn(e.deletes, other.deletes)
	return ranges && deletes
}

type editClock[E comparable] struct {
	clock uint64
	edit  E
}

func clockFrom(held []guardedRange, client crdt.ClientID, clock uint64) (uint64, bool) {
	at := firstReaching(held, guardedRange{client: client, clock: clock})
	if at == len(held) || held[at].client != client {
		return 0, false
	}
	return max(held[at].clock, clock), true
}

func itemsBesideWaiting(repeats repeatedEdit, holds crdt.StateVector, waiting []repeatedEdit) []crdt.ID {
	kept := make(crdt.StateVector, len(holds))
	maps.Copy(kept, holds)
	refusedFrom := func(client crdt.ClientID) uint64 {
		if clock, found := clockFrom(repeats.ranges, client, kept[client]); found {
			return clock
		}
		return math.MaxUint64
	}
	starts := make(map[crdt.ClientID][]editClock[int])
	var undecided []int
	for edit, other := range waiting {
		if !repeats.holds(other) {
			undecided = append(undecided, edit)
			continue
		}
		for _, span := range other.ranges {
			starts[span.client] = append(starts[span.client], editClock[int]{clock: span.clock, edit: edit})
		}
	}
	rise := func(client crdt.ClientID) {
		from, left := refusedFrom(client), starts[client]
		for len(left) > 0 && left[0].clock < from {
			undecided = append(undecided, left[0].edit)
			left = left[1:]
		}
		starts[client] = left
	}
	for client, of := range starts {
		slices.SortFunc(of, func(a, b editClock[int]) int { return cmp.Compare(a.clock, b.clock) })
		rise(client)
	}
	decided := make([]bool, len(waiting))
	for len(undecided) > 0 {
		edit := undecided[len(undecided)-1]
		undecided = undecided[:len(undecided)-1]
		if decided[edit] {
			continue
		}
		decided[edit] = true
		if !slices.ContainsFunc(waiting[edit].ranges, func(span guardedRange) bool { return span.clock+span.length > refusedFrom(span.client) }) {
			continue
		}
		for _, span := range waiting[edit].ranges {
			if end := span.clock + span.length; end > kept[span.client] {
				kept[span.client] = end
				rise(span.client)
			}
		}
	}
	return firstClocks(rangesFrom(repeats.ranges, kept))
}

func takesAPart(from map[crdt.ClientID]uint64, repeats, waiting repeatedEdit) bool {
	return anyRefused(from, waiting.ranges) && (!repeats.holds(waiting) || slices.ContainsFunc(waiting.ranges, func(span guardedRange) bool {
		clock, refused := from[span.client]
		return !refused || span.clock < clock
	}))
}

func fallenWith(from map[crdt.ClientID]uint64, edits [][]guardedRange, stands func(edit int) bool) (fallen []int) {
	falls := false
	for edit, ranges := range edits {
		falls = falls || anyRefused(from, ranges) && !stands(edit)
	}
	if !falls {
		return nil
	}
	ends := make(map[crdt.ClientID][]editClock[int])
	for edit, ranges := range edits {
		for _, span := range ranges {
			ends[span.client] = append(ends[span.client], editClock[int]{clock: span.clock + span.length, edit: edit})
		}
	}
	return fallenAmong(from, func(client crdt.ClientID) []editClock[int] { return ends[client] }, func(edit int) []guardedRange { return edits[edit] }, stands)
}

func fallenAmong[E comparable](from map[crdt.ClientID]uint64, endsOf func(client crdt.ClientID) []editClock[E], rangesOf func(edit E) []guardedRange, stands func(edit E) bool) (fallen []E) {
	ends := make(map[crdt.ClientID][]editClock[E])
	decided := make(map[E]struct{})
	lowered := slices.Collect(maps.Keys(from))
	for len(lowered) > 0 {
		client := lowered[len(lowered)-1]
		lowered = lowered[:len(lowered)-1]
		left, read := ends[client]
		if !read {
			left = endsOf(client)
			slices.SortFunc(left, func(a, b editClock[E]) int { return cmp.Compare(b.clock, a.clock) })
		}
		for len(left) > 0 && left[0].clock > from[client] {
			edit := left[0].edit
			left = left[1:]
			if _, known := decided[edit]; known {
				continue
			}
			decided[edit] = struct{}{}
			if stands(edit) {
				continue
			}
			fallen = append(fallen, edit)
			for _, id := range firstClocks(rangesOf(edit)) {
				if before, refused := from[id.Client]; !refused || id.Clock < before {
					from[id.Client] = id.Clock
					lowered = append(lowered, id.Client)
				}
			}
		}
		ends[client] = left
	}
	return fallen
}

func inOrder(items []crdt.ID) []crdt.ID {
	return slices.SortedFunc(slices.Values(items), compareIDs)
}

func compareIDs(a, b crdt.ID) int {
	return cmp.Or(cmp.Compare(a.Client, b.Client), cmp.Compare(a.Clock, b.Clock))
}

func itemsWithin(ordered []crdt.ID, span guardedRange) []crdt.ID {
	start, _ := slices.BinarySearchFunc(ordered, crdt.ID{Client: span.client, Clock: span.clock}, compareIDs)
	end, _ := slices.BinarySearchFunc(ordered, crdt.ID{Client: span.client, Clock: span.clock + span.length}, compareIDs)
	return ordered[start:end]
}

func holdsAny(ordered []crdt.ID, ranges []guardedRange) bool {
	return slices.ContainsFunc(ranges, func(span guardedRange) bool { return len(itemsWithin(ordered, span)) > 0 })
}

func (d refusalDecision) refused(messages []waitingMessage, landed crdt.StateVector) (from map[crdt.ClientID]uint64, waiting []waitingMessage) {
	from = refusedClocks(firstClocks(rangesFrom(d.rest, landed)))
	held := make(map[int64][]guardedRange)
	for _, version := range d.stored {
		held[version] = nil
	}
	edits := make([][]guardedRange, len(messages))
	for index, message := range messages {
		edits[index] = rangesFrom(message.ranges, d.applied)
		if _, holds := held[message.version]; holds {
			held[message.version] = guardedRangesOf(idsForRanges(message.ranges))
		}
	}
	for _, item := range d.items {
		ranges, waits := d.waits[item]
		if waits {
			item.Clock = max(item.Clock, landed[item.Client])
		} else if version, stored := d.stored[item]; stored {
			ranges, waits = held[version], true
		}
		if waits {
			clock, left := clockFrom(ranges, item.Client, item.Clock)
			if !left {
				continue
			}
			item.Clock = clock
		}
		lowerRefusedClocks(from, []crdt.ID{item})
	}
	fell, given := make([]bool, len(messages)), slices.Sorted(slices.Values(d.versions))
	for index, message := range messages {
		if _, falls := slices.BinarySearch(given, message.version); falls {
			fell[index] = true
			lowerRefusedClocks(from, firstClocks(edits[index]))
			edits[index] = nil
		}
	}
	items := inOrder(d.items)
	for _, index := range fallenWith(from, edits, func(index int) bool {
		return d.alone && !messages[index].unfinished() && holdsAny(items, messages[index].ranges)
	}) {
		fell[index] = true
	}
	for index, message := range messages {
		if !fell[index] {
			waiting = append(waiting, message)
		}
	}
	return from, waiting
}

func (d *refusalDecision) noteWaiting(waiting, fallen []*waitingMessage) {
	d.stored, d.waits = make(map[crdt.ID]int64), make(map[crdt.ID][]guardedRange)
	falls := make(map[*waitingMessage]struct{}, len(fallen))
	for _, message := range fallen {
		falls[message] = struct{}{}
	}
	items, from := inOrder(d.items), refusedClocks(d.items)
	for _, message := range waiting {
		if !holdsAny(items, message.ranges) {
			continue
		}
		version, held := message.record.version.Load(), guardedRangesOf(idsForRanges(message.ranges))
		for _, span := range held {
			for _, item := range itemsWithin(items, span) {
				if version != 0 {
					d.stored[item] = version
				} else {
					d.waits[item] = held
				}
			}
		}
		if _, fell := falls[message]; d.alone && !fell {
			message.record.standBeside(from, held)
		}
	}
}

func storedEdits(ctx context.Context, q store.Queryer, room string) (*crdt.IDSet, error) {
	cuts, err := readGuardedCuts(ctx, q, room, math.MaxInt64)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `
		select stored.version, stored.update
		from doc_updates stored
		where stored.artifact_id = $1
		  and stored.version <= coalesce((select ceiling from doc_checkpoints where artifact_id = $1), stored.version)
	`, room)
	if err != nil {
		return nil, fmt.Errorf("read the edits that the document holds: %w", err)
	}
	defer rows.Close()
	held := crdt.NewIDSet()
	for rows.Next() {
		var version int64
		var update []byte
		if err := rows.Scan(&version, &update); err != nil {
			return nil, fmt.Errorf("read the edits that the document holds: %w", err)
		}
		kept, _, err := cuts.split(version, update)
		if err != nil {
			return nil, fmt.Errorf("read the edits that the document holds: %w", err)
		}
		content, err := crdt.ContentIDsFromUpdateV1(kept)
		if err != nil {
			return nil, fmt.Errorf("read the edits that the document holds: %w", err)
		}
		for _, span := range guardedRangesOf(content.Inserts) {
			held.Add(span.client, span.clock, span.length)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the edits that the document holds: %w", err)
	}
	return held, nil
}

func landedClocks(held *crdt.IDSet) crdt.StateVector {
	landed := make(crdt.StateVector)
	for _, span := range guardedRangesOf(held) {
		landed[span.client] = max(landed[span.client], span.clock+span.length)
	}
	return landed
}

func heldClock(held *crdt.IDSet, client crdt.ClientID) uint64 {
	if spans := held.Ranges(client); len(spans) > 0 && spans[0].Clock == 0 {
		return spans[0].Len
	}
	return 0
}

func rangesFrom(ranges []guardedRange, clocks crdt.StateVector) []guardedRange {
	var left []guardedRange
	for _, span := range ranges {
		start := max(span.clock, clocks[span.client])
		if end := span.clock + span.length; start < end {
			left = append(left, guardedRange{client: span.client, clock: start, length: end - start})
		}
	}
	return left
}

func storedCause(cause error) error {
	if size := textLimitRefusalIn(cause); size != nil {
		return size
	}
	var again *refusedSuffixError
	if errors.As(cause, &again) {
		return again
	}
	return cause
}

type storedRefusal struct {
	won      []crdt.ID
	refused  []crdt.ID
	tooLarge []crdt.ClientID
}

func (p *PgVersioned) refuseDecided(ctx context.Context, room string, decision refusalDecision) (storedRefusal, error) {
	tx, err := p.pool().Begin(ctx)
	if err != nil {
		return storedRefusal{}, fmt.Errorf("begin refusing a guarded document part: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := lockDocumentRoom(ctx, tx, room); err != nil {
		return storedRefusal{}, err
	}
	if err := decision.sender.checkProject(ctx, tx, room, roomCursorFrom(ctx)); err != nil {
		return storedRefusal{}, err
	}
	refused, known, err := readRefusedSuffixes(ctx, tx, room)
	if err != nil {
		return storedRefusal{}, err
	}
	var earlier *refusedSuffixError
	if errors.As(decision.cause, &earlier) && !earlier.storedIn(refused) {
		return storedRefusal{}, fmt.Errorf("%w: room %s refuses an edit for the refusal of %v, which the document does not hold", ErrRoomBehindHead, room, earlier.pairs)
	}
	stored, err := readMarkersThrough(ctx, tx, room, math.MaxInt64)
	if err != nil {
		return storedRefusal{}, err
	}
	direct, cause := refusedClocks(decision.items), fmt.Sprint(storedCause(decision.cause))
	tooLarge := storedForSize(cause) || slices.ContainsFunc(known, func(client crdt.ClientID) bool {
		_, listed := direct[client]
		return listed
	})
	withThem := fmt.Sprint(&refusedSuffixError{pairs: refusedClientClocks(decision.items), tooLarge: tooLarge})
	waiting := stored.waiting(0)
	held, err := storedEdits(ctx, tx, room)
	if err != nil {
		return storedRefusal{}, err
	}
	from, left := decision.refused(waiting, landedClocks(held))
	if decision.repeats != nil {
		for _, message := range waiting {
			if takesAPart(from, *decision.repeats, repeatedEdit{ranges: rangesFrom(message.ranges, decision.applied), deletes: message.deletes}) {
				return storedRefusal{}, fmt.Errorf("%w: room %s refuses a message that repeats a part of document update %d, which waits and which the room has not read",
					ErrRoomBehindHead, room, message.version)
			}
		}
	}
	refusing := make([]crdt.ID, 0, len(from))
	for client, clock := range from {
		refusing = append(refusing, crdt.ID{Client: client, Clock: max(clock, heldClock(held, client))})
	}
	won, err := recordRefused(ctx, tx, room, refusing, direct, cause, withThem)
	if err != nil {
		return storedRefusal{}, err
	}
	if len(won) > 0 {
		var repeated []guardedRange
		for _, id := range won {
			if end := heldClock(held, id.Client); end > 0 && end == id.Clock {
				repeated = append(repeated, guardedRange{client: id.Client, length: end})
			}
		}
		separate, err := repeatedGuardRewrites(ctx, tx, room, math.MaxInt64, left, repeated)
		if err != nil {
			return storedRefusal{}, err
		}
		for _, statement := range separate {
			if err := statement.exec(ctx, tx); err != nil {
				return storedRefusal{}, err
			}
		}
		ranges := make(map[crdt.ClientID][]crdt.ClockRange, len(won))
		for _, id := range won {
			ranges[id.Client] = refusedSuffix(id.Clock)
		}
		clients, clocks := clientsAndClocks(won)
		if _, err := tx.Exec(ctx, `
			delete from doc_guarded_ranges g using unnest($2::bigint[], $3::bigint[]) as refused(client, clock)
			where g.artifact_id = $1 and g.client = refused.client and g.clock >= refused.clock
		`, room, clients, clocks); err != nil {
			return storedRefusal{}, fmt.Errorf("delete refused document markers: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			update doc_guarded_ranges g set length = refused.clock - g.clock
			from unnest($2::bigint[], $3::bigint[]) as refused(client, clock)
			where g.artifact_id = $1 and g.client = refused.client and g.clock < refused.clock and g.clock + g.length > refused.clock
		`, room, clients, clocks); err != nil {
			return storedRefusal{}, fmt.Errorf("trim a refused document marker: %w", err)
		}
		rows, err := tx.Query(ctx, `
			select 'update', version, '', update from doc_updates where artifact_id = $1
			union all select 'checkpoint', ceiling, '', state from doc_checkpoints where artifact_id = $1
			union all select 'snapshot', version, name, state from doc_snapshots where artifact_id = $1
		`, room)
		if err != nil {
			return storedRefusal{}, fmt.Errorf("read document blobs to remove a refused part: %w", err)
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
				return storedRefusal{}, fmt.Errorf("read a document blob to remove a refused part: %w", err)
			}
			if len(update) == 0 {
				continue
			}
			kept, cut, err := cutRanges(update, ranges)
			if err != nil {
				rows.Close()
				return storedRefusal{}, fmt.Errorf("remove a refused part from a stored document blob: %w", err)
			}
			if cut != nil {
				write.kept = kept
				writes = append(writes, write)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return storedRefusal{}, fmt.Errorf("read document blobs to remove a refused part: %w", err)
		}
		for _, write := range writes {
			var err error
			switch write.kind {
			case "update":
				_, err = tx.Exec(ctx, rewriteRowStatement, room, write.version, write.kept)
			case "checkpoint":
				_, err = tx.Exec(ctx, `update doc_checkpoints set state = $2 where artifact_id = $1`, room, write.kept)
			case "snapshot":
				_, err = tx.Exec(ctx, `update doc_snapshots set state = $3 where artifact_id = $1 and name = $2`, room, write.name, write.kept)
			}
			if err != nil {
				return storedRefusal{}, fmt.Errorf("rewrite a document blob without its refused part: %w", err)
			}
		}
	}
	refusal := storedRefusal{won: won}
	lowerRefusedClocks(from, decision.items)
	if refusal.refused, refusal.tooLarge, err = storedRefusals(ctx, tx, room, from); err != nil {
		return storedRefusal{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return storedRefusal{}, fmt.Errorf("commit refusing a guarded document part: %w", err)
	}
	return refusal, nil
}

func clientsAndClocks(ids []crdt.ID) (clients, clocks []int64) {
	for _, id := range ids {
		clients, clocks = append(clients, int64(uint64(id.Client))), append(clocks, int64(id.Clock))
	}
	return clients, clocks
}

func recordRefused(ctx context.Context, q store.Queryer, room string, refusing []crdt.ID, direct map[crdt.ClientID]uint64, cause, withThem string) (won []crdt.ID, err error) {
	clients, clocks := clientsAndClocks(refusing)
	listed := make([]bool, len(refusing))
	for index, id := range refusing {
		_, listed[index] = direct[id.Client]
	}
	rows, err := q.Query(ctx, `
		insert into doc_refused_clients as known (artifact_id, client, from_clock, cause)
		select $1, client, clock, case when listed then $5 else $6 end
		from unnest($2::bigint[], $3::bigint[], $4::boolean[]) as refused(client, clock, listed)
		on conflict (artifact_id, client) do update set from_clock = excluded.from_clock
		where known.from_clock > excluded.from_clock
		returning client, from_clock
	`, room, clients, clocks, listed, cause, withThem)
	if err != nil {
		return nil, fmt.Errorf("record the document's refused clients: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var client, clock int64
		if err := rows.Scan(&client, &clock); err != nil {
			return nil, fmt.Errorf("record the document's refused clients: %w", err)
		}
		won = append(won, crdt.ID{Client: crdt.ClientID(uint64(client)), Clock: uint64(clock)})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("record the document's refused clients: %w", err)
	}
	slices.SortFunc(won, func(a, b crdt.ID) int { return cmp.Compare(a.Client, b.Client) })
	return won, nil
}

func storedRefusals(ctx context.Context, q store.Queryer, room string, from map[crdt.ClientID]uint64) (refused []crdt.ID, tooLarge []crdt.ClientID, err error) {
	clients := make([]int64, 0, len(from))
	for _, client := range slices.Sorted(maps.Keys(from)) {
		clients = append(clients, int64(uint64(client)))
	}
	rows, err := q.Query(ctx, `
		select client, from_clock, cause from doc_refused_clients
		where artifact_id = $1 and client = any($2::bigint[])
		order by client
	`, room, clients)
	if err != nil {
		return nil, nil, fmt.Errorf("read the document's refused clients: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var client, clock int64
		var cause string
		if err := rows.Scan(&client, &clock, &cause); err != nil {
			return nil, nil, fmt.Errorf("read the document's refused clients: %w", err)
		}
		refused = append(refused, crdt.ID{Client: crdt.ClientID(uint64(client)), Clock: uint64(clock)})
		if storedForSize(cause) {
			tooLarge = append(tooLarge, crdt.ClientID(uint64(client)))
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the document's refused clients: %w", err)
	}
	return refused, tooLarge, nil
}

func refusedRanges(from map[crdt.ClientID]uint64) []guardedRange {
	ranges := make([]guardedRange, 0, len(from))
	for _, client := range slices.Sorted(maps.Keys(from)) {
		ranges = append(ranges, guardedRange{client: client, clock: from[client], length: yjsClockEnd - from[client]})
	}
	return ranges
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
