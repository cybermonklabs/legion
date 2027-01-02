package docs

import (
	"context"
	"fmt"
	"slices"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const insertGuardedRangesStatement = `
	insert into doc_guarded_ranges (artifact_id, version, text_growth, visible_bytes, hidden_bytes, repeated_bytes, waiting_deletes, client, clock, length, owed, original)
	select $1::uuid, $2::bigint, ` + messageFactsSQL + `, client, clock, length, nullif(owed, false), nullif($15::bigint, $2::bigint)
	from unnest($11::bigint[], $12::bigint[], $13::bigint[], $14::boolean[]) as ranges(client, clock, length, owed)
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
	insert into doc_guarded_ranges (artifact_id, version, client, clock, length, text_growth, visible_bytes, hidden_bytes, repeated_bytes, waiting_deletes, original, owed)
	select r.artifact_id, r.version, r.client, lower(piece), upper(piece) - lower(piece), r.text_growth, r.visible_bytes, r.hidden_bytes, r.repeated_bytes, r.waiting_deletes, r.original, r.owed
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
		where g.artifact_id = $1::uuid and g.owed is not true
		group by retained.version
	)
	select moved.version, stored.update, moved.clients, moved.clocks, moved.lengths
	from moved
	join doc_updates stored on stored.artifact_id = $1::uuid and stored.version = moved.version
	order by moved.version`

func throughTheEnds(landed []guardedRange, messages []waitingMessage) []guardedRange {
	ids, marked := idsForRanges(landed), crdt.NewIDSet()
	for _, message := range messages {
		for _, span := range message.ranges {
			marked.Add(span.client, span.clock, span.length)
		}
	}
	for _, span := range guardedRangesOf(crdt.IntersectIDSets(ids, marked)) {
		ids.Add(span.client, 0, uint64(span.clock+span.length))
	}
	return guardedRangesOf(ids)
}

func landedGuardRewrites(ctx context.Context, q store.Queryer, room string, head int64, landed []guardedRange, partial []waitingMessage, continued, refused []guardedRange, direct bool) ([]writeStatement, error) {
	if len(landed) == 0 && len(partial) == 0 && len(continued) == 0 {
		return nil, nil
	}
	stored, err := readMarkersThrough(ctx, q, room, head)
	if err != nil {
		return nil, err
	}
	messages := stored.waiting(0)
	landed = throughTheEnds(landed, messages)
	var owed []guardedRange
	for _, message := range messages {
		owed = append(owed, message.owes()...)
	}
	if len(withoutRanges(continued, owed)) > 0 {
		return nil, fmt.Errorf("%w: room %s stores a later part of a message, and the rows no longer name it as its sender's", ErrRoomBehindHead, room)
	}
	facts, err := landedFactsWrites(room, messages, landed, partial, refused, direct)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(messages, func(message waitingMessage) bool { return len(partsWithin(landed, message.ranges)) > 0 }) {
		return facts, nil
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
		statements = append(statements, rowWithoutLanded(room, row.version, kept))
	}
	statements = append(statements, landedMarkersDelete(room, landed))
	return append(statements, facts...), nil
}

func repeatedGuardRewrites(ctx context.Context, q store.Queryer, room string, head int64, messages []waitingMessage, repeated []guardedRange) ([]writeStatement, error) {
	repeated = guardedRangesOf(idsForRanges(repeated))
	var partial []waitingMessage
	for _, stored := range messages {
		again := partsWithin(repeated, stored.ranges)
		if stored.size == nil || len(again) == 0 {
			continue
		}
		left := stored
		left.before, left.ranges, left.record = &stored, withoutRanges(stored.ranges, again), storedRecord(stored)
		partial = append(partial, left)
	}
	return landedGuardRewrites(ctx, q, room, head, repeated, partial, nil, nil, false)
}

func landedFactsWrites(room string, messages []waitingMessage, landed []guardedRange, partial []waitingMessage, refused []guardedRange, direct bool) ([]writeStatement, error) {
	first, last := make(map[int64]waitingMessage), make(map[int64]waitingMessage)
	for _, message := range partial {
		if len(refused) > 0 && message.before != nil {
			before := *message.before
			before.ranges = withoutRanges(before.ranges, partsWithin(refused, before.ranges))
			message.ranges = withoutRanges(message.ranges, partsWithin(refused, message.ranges))
			message.before = &before
		}
		version := message.record.version.Load()
		if _, seen := first[version]; !seen {
			first[version] = message
		}
		last[version] = message
	}
	named := make(map[int64]struct{}, len(messages))
	for _, stored := range messages {
		named[stored.version] = struct{}{}
	}
	for version, message := range first {
		if _, stored := named[version]; stored || version == 0 || message.before == nil || len(message.before.ranges) == 0 || !message.before.unfinished() {
			continue
		}
		return nil, fmt.Errorf("%w: room %s waits for a part of the message of document update %d, and no row names that message",
			ErrRoomBehindHead, room, version)
	}
	if len(refused) > 0 && slices.ContainsFunc(partial, func(message waitingMessage) bool {
		return message.before != nil && len(partsWithin(refused, partsWithin(landed, message.before.ranges))) > 0
	}) {
		return nil, fmt.Errorf("%w: room %s applied a part of a message that another process refused", ErrRoomBehindHead, room)
	}
	var statements []writeStatement
	for _, stored := range messages {
		message, read := last[stored.version]
		own := partsWithin(landed, slices.Concat(stored.ranges, stored.deletes, message.deletes))
		if len(own) == 0 && !read {
			continue
		}
		facts, changed, err := landedFacts(room, stored, own, first[stored.version].before, message, read, direct)
		if err != nil {
			return nil, err
		}
		if changed {
			statements = append(statements, facts.factsWrite(room, stored.version))
		}
	}
	return statements, nil
}

func landedFacts(room string, stored waitingMessage, landed []guardedRange, before *waitingMessage, message waitingMessage, read, direct bool) (facts waitingMessage, changed bool, err error) {
	if direct && !read && !rangesMeet(stored.ranges, landed) {
		before, message, read = &stored, stored, true
	}
	ahead := read && stored.reached(message) && !message.reached(stored)
	if stored.size == nil || !stored.awaits(landed) && (!read || ahead || message.sameFacts(stored)) {
		return stored, false, nil
	}
	left := waitingMessage{ranges: withoutRanges(stored.ranges, landed), deletes: message.deletes, size: message.size,
		owed: message.owed, owedDeletes: message.owedDeletes}
	if read && len(left.ranges) == 0 {
		return stored, false, nil
	}
	if before == nil || !before.sameFacts(stored) || message.size == nil || !message.sameFacts(left) || !message.reached(stored) {
		return stored, false, fmt.Errorf("%w: room %s stores clocks that the message of document update %d waits for, without that message's stored facts",
			ErrRoomBehindHead, room, stored.version)
	}
	message.held = heldDeletes(message.deletes, stored.held, landed)
	return message, true, nil
}

func (m waitingMessage) factsWrite(room string, version int64) writeStatement {
	return writeStatement{
		sql: `
				update doc_guarded_ranges
				set (text_growth, visible_bytes, hidden_bytes, repeated_bytes, waiting_deletes) = (select ` + messageFactsSQL + `)
				where artifact_id = $1::uuid and coalesce(original, version) = $2::bigint`,
		args: m.factsColumns(room, version),
		what: "store the size facts of a waiting document message",
	}
}

const rewriteRowStatement = `update doc_updates set update = $3 where artifact_id = $1 and version = $2`

func rowWithoutLanded(room string, version int64, kept []byte) writeStatement {
	return writeStatement{
		sql:  rewriteRowStatement,
		args: []any{room, version, kept},
		what: "move a landed guarded part out of its stored row",
	}
}

func landedMarkersDelete(room string, landed []guardedRange) writeStatement {
	clients, clocks, lengths := rangeColumns(landed)
	return writeStatement{
		sql:  deleteLandedRangesStatement,
		args: []any{room, clients, clocks, lengths},
		what: "delete the document update's landed markers",
	}
}

type storedArrival struct {
	waitingMessage
	row       []byte
	continues bool
}

func (m waitingMessage) markersWrite(room string, version int64) writeStatement {
	owes := m.owes()
	queued := withoutRanges(m.ranges, owes)
	clients, clocks, lengths := rangeColumns(slices.Concat(queued, owes))
	owed := make([]bool, len(clients))
	for index := range owes {
		owed[len(queued)+index] = true
	}
	return writeStatement{
		sql:  insertGuardedRangesStatement,
		args: append(m.factsColumns(room, version), clients, clocks, lengths, owed, m.version),
		what: "store the document update's guarded markers",
	}
}

func (a *storedArrival) land(room string, landed []guardedRange, partial []waitingMessage, direct bool) ([]writeStatement, error) {
	if len(a.ranges) == 0 {
		return nil, nil
	}
	var message waitingMessage
	at := slices.IndexFunc(partial, func(entry waitingMessage) bool { return a.record != nil && entry.record == a.record })
	if at >= 0 {
		message = partial[at]
	}
	facts, changed, err := a.waitingMessage, false, error(nil)
	if !a.continues {
		facts, changed, err = landedFacts(room, a.waitingMessage, landed, message.before, message, at >= 0, direct)
	}
	if err != nil {
		return nil, err
	}
	var statements []writeStatement
	if took := commonRanges(a.ranges, landed); len(took) > 0 {
		if queued := withoutRanges(took, a.owes()); len(queued) > 0 {
			if a.row, _, err = cutRanges(a.row, rangesForIDs(idsForRanges(queued))); err != nil {
				return nil, fmt.Errorf("move a landed guarded part out of document update %d: %w", a.version, err)
			}
			statements = append(statements, rowWithoutLanded(room, a.version, a.row))
		}
		statements = append(statements, landedMarkersDelete(room, took))
		a.ranges = withoutRanges(a.ranges, landed)
	}
	if changed {
		a.size, a.deletes, a.held = facts.size, facts.deletes, facts.held
		a.owed, a.owedDeletes = facts.owed, facts.owedDeletes
		statements = append(statements, facts.factsWrite(room, a.version))
	}
	return statements, nil
}

func markHeld(partial []waitingMessage, update []byte) error {
	if !slices.ContainsFunc(partial, func(message waitingMessage) bool { return len(message.deletes) > 0 }) {
		return nil
	}
	inserted, err := insertedRanges(update)
	if err != nil {
		return err
	}
	for index := range partial {
		partial[index].held = heldDeletes(partial[index].deletes, partial[index].held, inserted)
	}
	return nil
}
