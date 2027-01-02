package docs

import (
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
	repeats  []guardedRange
	sender   *schemaAdmission
}

func itemsBesideWaiting(repeats []guardedRange, holds crdt.StateVector, waiting [][]guardedRange) []crdt.ID {
	kept := make(crdt.StateVector, len(holds))
	maps.Copy(kept, holds)
	for {
		items, split := firstClocks(rangesFrom(repeats, kept)), false
		from := refusedClocks(items)
		for _, ranges := range waiting {
			if !takesAPart(from, repeats, ranges) {
				continue
			}
			for _, span := range ranges {
				kept[span.client] = max(kept[span.client], span.clock+span.length)
			}
			split = true
		}
		if !split {
			return items
		}
	}
}

func takesAPart(from map[crdt.ClientID]uint64, repeats, waiting []guardedRange) bool {
	return anyRefused(from, waiting) && len(withoutRanges(waiting, commonRanges(repeats, refusedRanges(from)))) > 0
}

func (d refusalDecision) refused(messages []waitingMessage, landed crdt.StateVector) map[crdt.ClientID]uint64 {
	from := refusedClocks(firstClocks(rangesFrom(d.rest, landed)))
	for _, item := range d.items {
		left := []crdt.ID{item}
		if waits, open := d.waits[item]; open {
			left = firstClocks(rangesFrom(waits, landed))
		} else if version, stored := d.stored[item]; stored {
			left = nil
			for _, message := range messages {
				if message.version == version {
					left = firstClocks(rangesAfter(message.ranges, item))
				}
			}
		}
		lowerRefusedClocks(from, left)
	}
	for more := true; more; {
		more = false
		messages = slices.DeleteFunc(messages, func(message waitingMessage) bool {
			left := rangesFrom(message.ranges, d.applied)
			if !slices.Contains(d.versions, message.version) {
				if !anyRefused(from, left) {
					return false
				}
				if ids := idsForRanges(message.ranges); d.alone && !message.unfinished() && slices.ContainsFunc(d.items, ids.HasID) {
					return false
				}
			}
			lowerRefusedClocks(from, firstClocks(left))
			more = true
			return true
		})
	}
	return from
}

func rangesAfter(ranges []guardedRange, item crdt.ID) []guardedRange {
	own := slices.DeleteFunc(slices.Clone(ranges), func(span guardedRange) bool { return span.client != item.Client })
	return rangesFrom(own, crdt.StateVector{item.Client: item.Clock})
}

func storedEdits(ctx context.Context, q store.Queryer, room string) (*crdt.IDSet, error) {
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
	held := crdt.NewIDSet()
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
		held = crdt.MergeIDSets(held, content.Inserts)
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
	if err := checkSocketProjectAccess(ctx, tx, room, nil, []BrowserUpdate{{admission: decision.sender}}); err != nil {
		return storedRefusal{}, err
	}
	_, known, err := readRefusedSuffixes(ctx, tx, room)
	if err != nil {
		return storedRefusal{}, err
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
	older := slices.Clone(waiting)
	from := decision.refused(waiting, landedClocks(held))
	if decision.repeats != nil {
		for _, message := range older {
			if takesAPart(from, decision.repeats, rangesFrom(message.ranges, decision.applied)) {
				return storedRefusal{}, fmt.Errorf("%w: room %s refuses a message that repeats a part of document update %d, which waits and which the room has not read",
					ErrRoomBehindHead, room, message.version)
			}
		}
	}
	var won []crdt.ID
	for _, client := range slices.Sorted(maps.Keys(from)) {
		clock, why := max(from[client], heldClock(held, client)), withThem
		if _, listed := direct[client]; listed {
			why = cause
		}
		result, err := tx.Exec(ctx, `
			insert into doc_refused_clients as known (artifact_id, client, from_clock, cause)
			values ($1, $2, $3, $4)
			on conflict (artifact_id, client) do update set from_clock = excluded.from_clock
			where known.from_clock > excluded.from_clock
		`, room, int64(uint64(client)), int64(clock), why)
		if err != nil {
			return storedRefusal{}, fmt.Errorf("record the document's refused client: %w", err)
		}
		if result.RowsAffected() > 0 {
			won = append(won, crdt.ID{Client: client, Clock: clock})
		}
	}
	if len(won) > 0 {
		var repeated []guardedRange
		for _, id := range won {
			if end := heldClock(held, id.Client); end > 0 && end == id.Clock {
				repeated = append(repeated, guardedRange{client: id.Client, length: end})
			}
		}
		separate, err := repeatedGuardRewrites(ctx, tx, room, math.MaxInt64, waiting, repeated)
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
			if _, err := tx.Exec(ctx, `
				delete from doc_guarded_ranges where artifact_id = $1 and client = $2 and clock >= $3
			`, room, int64(uint64(id.Client)), int64(id.Clock)); err != nil {
				return storedRefusal{}, fmt.Errorf("delete refused document markers: %w", err)
			}
			if _, err := tx.Exec(ctx, `
				update doc_guarded_ranges set length = $3 - clock
				where artifact_id = $1 and client = $2 and clock < $3 and clock + length > $3
			`, room, int64(uint64(id.Client)), int64(id.Clock)); err != nil {
				return storedRefusal{}, fmt.Errorf("trim a refused document marker: %w", err)
			}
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
	for client, clock := range from {
		ranges = append(ranges, guardedRange{client: client, clock: clock, length: yjsClockEnd - clock})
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
