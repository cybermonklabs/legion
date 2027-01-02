package docs

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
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
	return guardedRangesOf(ids.Inserts), nil
}

func deletedRanges(update []byte) ([]guardedRange, error) {
	ids, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil {
		return nil, err
	}
	return guardedRangesOf(ids.Deletes), nil
}

func rangeColumns(ranges []guardedRange) (clients, clocks, lengths []int64) {
	clients, clocks, lengths = make([]int64, len(ranges)), make([]int64, len(ranges)), make([]int64, len(ranges))
	for index, span := range ranges {
		clients[index], clocks[index], lengths[index] = int64(uint64(span.client)), int64(span.clock), int64(span.length)
	}
	return
}

type guardedCuts struct {
	rows     map[int64]map[crdt.ClientID][]crdt.ClockRange
	messages map[int64]*waitingMessage
	holding  []*waitingMessage
	at       map[int64]map[int64]struct{}
	through  map[int64]int64
	parts    map[int64]guardedPart
	uncut    uncutRows
}

type uncutRows bool

const (
	refuseUncutRows uncutRows = false
	passUncutRows   uncutRows = true
)

type storedMarker struct {
	client, clock, length, version *int64
	size                           storedSize
	deletes                        []byte
	original                       *int64
	owed                           *bool
}

type storedSize struct{ growth, visible, hidden, repeated *int64 }

func (c *guardedCuts) add(retained int64, marker storedMarker) error {
	version, client, clock, length := *marker.version, *marker.client, *marker.clock, *marker.length
	original := version
	if marker.original != nil {
		original = *marker.original
	}
	owed := marker.owed != nil && *marker.owed
	facts, err := readStoredFacts(original, marker.size, marker.deletes)
	if err != nil {
		return err
	}
	if facts.size == nil && (owed || original != version) {
		return fmt.Errorf("%w: the message of document update %d has a part with its sender and no size facts", ErrDocumentUnloadable, original)
	}
	if c.rows == nil {
		c.rows = make(map[int64]map[crdt.ClientID][]crdt.ClockRange)
		c.messages = make(map[int64]*waitingMessage)
		c.at = make(map[int64]map[int64]struct{})
		c.through = make(map[int64]int64)
	}
	message := c.messages[original]
	if message == nil {
		message = &waitingMessage{version: original, size: facts.size, deletes: facts.deletes, held: facts.held, owedDeletes: facts.owed}
		c.messages[original] = message
		if len(message.held) > 0 {
			c.holding = append(c.holding, message)
		}
	} else if !sameSize(message.size, facts.size) || !slices.Equal(message.deletes, facts.deletes) || !slices.Equal(message.held, facts.held) || !slices.Equal(message.owedDeletes, facts.owed) {
		return fmt.Errorf("%w: the stored rows of the message of document update %d hold different size facts", ErrDocumentUnloadable, original)
	}
	if c.at[retained] == nil {
		c.at[retained] = make(map[int64]struct{})
	}
	c.at[retained][original] = struct{}{}
	c.through[original] = max(c.through[original], rowsThrough(retained, version, original, owed || len(facts.owed) > 0))
	span := guardedRange{client: crdt.ClientID(uint64(client)), clock: uint64(clock), length: uint64(length)}
	message.ranges = append(message.ranges, span)
	if owed {
		message.owed = append(message.owed, span)
		return nil
	}
	if c.rows[retained] == nil {
		c.rows[retained] = make(map[crdt.ClientID][]crdt.ClockRange)
	}
	addClockRange(c.rows[retained], client, clock, length)
	return nil
}

const messageFactsSQL = `$3::bigint, $4::bigint, $5::bigint, $6::bigint,
		(select jsonb_agg(jsonb_build_array(client, clock, length, held)) from unnest($7::bigint[], $8::bigint[], $9::bigint[], $10::bigint[]) as deletes(client, clock, length, held))`

func (m waitingMessage) factsColumns(room string, version int64) []any {
	var stored storedSize
	var deletes []guardedRange
	states := []int64{}
	if m.size != nil {
		size := *m.size
		stored = storedSize{growth: &size.growth, visible: &size.visible, hidden: &size.hidden, repeated: &size.repeated}
		deletes, states = m.deletionStates()
	}
	clients, clocks, lengths := rangeColumns(deletes)
	return []any{room, version, stored.growth, stored.visible, stored.hidden, stored.repeated, clients, clocks, lengths, states}
}

type storedFacts struct {
	size                *messageSize
	deletes, held, owed []guardedRange
}

func readStoredFacts(version int64, size storedSize, column []byte) (storedFacts, error) {
	var spans [][]*int64
	if len(column) > 0 {
		if err := json.Unmarshal(column, &spans); err != nil {
			return storedFacts{}, fmt.Errorf("%w: decode the waiting deletions of the message of document update %d: %w", ErrDocumentUnloadable, version, err)
		}
	}
	if size == (storedSize{}) && spans == nil {
		return storedFacts{}, nil
	}
	if size.growth == nil || size.visible == nil || size.hidden == nil || size.repeated == nil {
		return storedFacts{}, fmt.Errorf("%w: the message of document update %d is stored with a part of its size facts", ErrDocumentUnloadable, version)
	}
	facts := storedFacts{size: &messageSize{growth: *size.growth, visible: *size.visible, hidden: *size.hidden, repeated: *size.repeated}}
	for _, span := range spans {
		if len(span) != 4 || slices.ContainsFunc(span, func(value *int64) bool { return value == nil }) {
			return storedFacts{}, fmt.Errorf("%w: a waiting deletion of the message of document update %d is not four numbers", ErrDocumentUnloadable, version)
		}
		clock, length, held := *span[1], *span[2], *span[3]
		if clock < 0 || uint64(clock) >= yjsClockEnd || length <= 0 || uint64(length) > yjsClockEnd-uint64(clock) || held < deletionWaits || held > deletionOwed {
			return storedFacts{}, fmt.Errorf("%w: a waiting deletion of the message of document update %d is outside the clocks of a document: clock %d, length %d, held %d",
				ErrDocumentUnloadable, version, clock, length, held)
		}
		deletion := guardedRange{client: crdt.ClientID(uint64(*span[0])), clock: uint64(clock), length: uint64(length)}
		facts.deletes = append(facts.deletes, deletion)
		switch held {
		case deletionHeld:
			facts.held = append(facts.held, deletion)
		case deletionOwed:
			facts.owed = append(facts.owed, deletion)
		}
	}
	return facts, nil
}

type messageRecord struct {
	marks   sync.Locker
	version atomic.Int64
	facts   atomic.Pointer[waitingMessage]
	beside  atomic.Pointer[map[crdt.ClientID]uint64]
}

func (m *messageRecord) standBeside(refused map[crdt.ClientID]uint64, ranges []guardedRange) {
	beside := make(map[crdt.ClientID]uint64)
	if known := m.beside.Load(); known != nil {
		maps.Copy(beside, *known)
	}
	for _, own := range ranges {
		if clock, found := refused[own.client]; found {
			lowerRefusedClocks(beside, []crdt.ID{{Client: own.client, Clock: clock}})
		}
	}
	m.beside.Store(&beside)
}

func (m *messageRecord) refusedWhole(from map[crdt.ClientID]uint64, ranges []guardedRange) bool {
	if m == nil {
		return false
	}
	if beside := m.beside.Load(); beside != nil {
		ranges = rangesBefore(*beside, ranges)
	}
	return anyRefused(from, ranges)
}

func storedRecord(message waitingMessage) *messageRecord {
	record := &messageRecord{marks: &sync.Mutex{}}
	record.version.Store(message.version)
	record.facts.Store(&message)
	return record
}

func (r *roomRendering) arrivedMessage(ranges, deletes []guardedRange, rest crdt.OwedPart, size *messageSize) *waitingMessage {
	if !r.recordsFacts {
		return arrivedMessage(ranges, nil, nil)
	}
	return arrivedPart(ranges, deletes, rest, size)
}

func arrivedMessage(ranges, deletes []guardedRange, size *messageSize) *waitingMessage {
	return arrivedPart(ranges, deletes, crdt.OwedPart{}, size)
}

func arrivedPart(ranges, deletes []guardedRange, rest crdt.OwedPart, size *messageSize) *waitingMessage {
	message := &waitingMessage{ranges: slices.Clone(ranges), deletes: slices.Clone(deletes),
		owed: rangesOf(rest.Ranges), owedDeletes: rangesOf(rest.Deletes)}
	if size != nil {
		arrived := *size
		message.size = &arrived
	}
	message.record = storedRecord(*message)
	return message
}

func (m *messageRecord) atAppend() waitingMessage {
	m.marks.Lock()
	defer m.marks.Unlock()
	return *m.facts.Load()
}

func heldDeletes(deletes []guardedRange, stored ...[]guardedRange) []guardedRange {
	return guardedRangesOf(crdt.IntersectIDSets(idsForRanges(deletes), idsForRanges(slices.Concat(stored...))))
}

func deletionsUpdate(ranges []guardedRange) []byte {
	ids := idsForRanges(ranges)
	return encoding.EncodeBytes(func(enc *encoding.Encoder) {
		enc.WriteVarUint(0)
		clients := ids.Clients()
		enc.WriteVarUint(uint64(len(clients)))
		for _, client := range clients {
			spans := ids.Ranges(client)
			enc.WriteVarUint(uint64(client))
			enc.WriteVarUint(uint64(len(spans)))
			for _, span := range spans {
				enc.WriteVarUint(span.Clock)
				enc.WriteVarUint(span.Len)
			}
		}
	})
}

func withoutDeletions(update []byte, gone []guardedRange) ([]byte, error) {
	ids, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil {
		return nil, err
	}
	deletes := guardedRangesOf(ids.Deletes)
	if !rangesMeet(deletes, gone) {
		return update, nil
	}
	every := make(map[crdt.ClientID][]crdt.ClockRange)
	for _, client := range ids.Inserts.Clients() {
		every[client] = refusedSuffix(0)
	}
	_, structs, err := crdt.CutUpdateV1(update, every)
	if err != nil {
		return nil, err
	}
	return mergeUpdates([][]byte{structs, deletionsUpdate(withoutRanges(deletes, gone))})
}

type restoredDeletion struct{ version int64 }

func restoreHeldDeletions(doc *crdt.Doc, messages []waitingMessage) error {
	for _, message := range messages {
		if len(message.held) == 0 {
			continue
		}
		if err := crdt.ApplyUpdateV1(doc, deletionsUpdate(message.held), &restoredDeletion{version: message.version}); err != nil {
			return fmt.Errorf("apply the deletions the message of document update %d still owes: %w", message.version, err)
		}
	}
	return nil
}

func (r *roomRendering) creditRestored(restored *restoredDeletion, view *crdt.ApplyView) {
	r.messages.applied = nil
	gone := crdt.NewIDSet()
	view.EachCommittedDelete(func(item crdt.DeletedItem) bool {
		gone.Add(item.ID.Client, item.ID.Clock, item.Len)
		return true
	})
	deleted := guardedRangesOf(gone)
	r.messages.mu.Lock()
	defer r.messages.mu.Unlock()
	for _, message := range r.messages.waiting {
		if message.record.version.Load() != restored.version || message.size == nil || !rangesMeet(message.deletes, deleted) {
			continue
		}
		before, size := *message, *message.size
		size.growth += r.messages.growth
		message.size, message.deletes = &size, withoutRanges(message.deletes, deleted)
		entry := *message
		entry.before = &before
		r.messages.applied = append(r.messages.applied, entry)
	}
}

func withoutRanges(ranges, gone []guardedRange) []guardedRange {
	return guardedRangesOf(crdt.ExcludeIDSet(idsForRanges(ranges), idsForRanges(gone)))
}

func rangesMeet(ranges, others []guardedRange) bool {
	return !crdt.IntersectIDSets(idsForRanges(ranges), idsForRanges(others)).IsEmpty()
}

func (m waitingMessage) awaits(taken []guardedRange) bool {
	return rangesMeet(m.ranges, taken) || rangesMeet(m.deletes, taken)
}

func (m waitingMessage) reached(other waitingMessage) bool {
	return len(withoutRanges(m.ranges, other.ranges)) == 0 && len(withoutRanges(m.deletes, other.deletes)) == 0 &&
		len(withoutRanges(m.owes(), other.owes())) == 0 && len(withoutRanges(m.owesDeletes(), other.owesDeletes())) == 0
}

func sameSize(a, b *messageSize) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func (m waitingMessage) sameFacts(other waitingMessage) bool {
	return sameSize(m.size, other.size) && m.reached(other) && other.reached(m)
}

func (r *roomRendering) refreshMessages(origin *remoteUpdateOrigin) {
	origin.refreshed = true
	r.messages.mu.Lock()
	defer r.messages.mu.Unlock()
	if len(r.messages.waiting) == 0 {
		return
	}
	taken, err := insertedRanges(origin.batch)
	if err != nil {
		origin.behind = true
		return
	}
	r.messages.waiting = slices.DeleteFunc(r.messages.waiting, func(waiting *waitingMessage) bool {
		version := waiting.record.version.Load()
		at := slices.IndexFunc(origin.stored, func(stored waitingMessage) bool { return stored.version == version })
		if at < 0 {
			unread := version == 0 || version > origin.head
			origin.behind = origin.behind || unread && waiting.awaits(taken)
			after := *waiting
			after.ranges = withoutRanges(waiting.ranges, taken)
			r.messages.noteFreed(*waiting, after)
			waiting.ranges = after.ranges
			return len(waiting.ranges) == 0
		}
		stored, known := origin.stored[at], *waiting.record.facts.Load()
		switch {
		case rangesMeet(stored.deletes, taken):
			origin.behind = true
		case known.sameFacts(stored), known.reached(stored) && !stored.reached(known):
		case stored.reached(*waiting):
			r.messages.noteFreed(*waiting, stored)
			waiting.ranges, waiting.deletes, waiting.held, waiting.size = stored.ranges, stored.deletes, stored.held, stored.size
			waiting.owed, waiting.owedDeletes = stored.owed, stored.owedDeletes
			waiting.record.facts.Store(&stored)
		default:
			origin.behind = true
		}
		return false
	})
}

func unreadByRoom(ctx context.Context, q store.Queryer, room string, flush *RoomFlush, head int64, message waitingMessage) error {
	cursor := roomCursorFrom(ctx)
	if flush != nil {
		cursor = flush.cursor
	}
	if cursor == nil {
		return nil
	}
	through, above := cursor.held()
	if flush != nil {
		through = foldAppended(through, flush.appended(nil))
	}
	if through >= head {
		return nil
	}
	cuts, err := readGuardedCuts(ctx, q, room, head)
	if err != nil {
		return err
	}
	rows, err := q.Query(ctx, `select version, update from doc_updates where artifact_id = $1 and version > $2 order by version`, room, through)
	if err != nil {
		return fmt.Errorf("read the document updates a room has not read: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var version int64
		var update []byte
		if err := rows.Scan(&version, &update); err != nil {
			return fmt.Errorf("read a document update a room has not read: %w", err)
		}
		if _, own := slices.BinarySearch(above, version); own {
			continue
		}
		if update, err = cuts.cut(version, update); err != nil {
			return err
		}
		taken, err := insertedRanges(update)
		if err != nil {
			return fmt.Errorf("read the clocks of document update %d: %w", version, err)
		}
		if message.awaits(taken) {
			return fmt.Errorf("%w: document update %d stores clocks that a message of room %s waits for, and the room has not read it",
				ErrRoomBehindHead, version, room)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the document updates a room has not read: %w", err)
	}
	return nil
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
	return queryGuardedCuts(ctx, q, `
		select retained.version, `+markerColumns+`
		from `+retainedGuardsSQL+`
		where g.artifact_id = $1 and g.version <= $2 and retained.version <= $2
	`, room, through)
}

func readMarkersThrough(ctx context.Context, q store.Queryer, room string, through int64) (*guardedCuts, error) {
	return queryGuardedCuts(ctx, q, `
		select 0::bigint, `+markerColumns+`
		from doc_guarded_ranges g where g.artifact_id = $1::uuid and g.version <= $2
	`, room, through)
}

func queryGuardedCuts(ctx context.Context, q store.Queryer, statement string, args ...any) (*guardedCuts, error) {
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("read the document's guarded ranges: %w", err)
	}
	defer rows.Close()
	var cuts guardedCuts
	for rows.Next() {
		var retained int64
		var marker storedMarker
		if err := rows.Scan(&retained, &marker.client, &marker.clock, &marker.length, &marker.version, &marker.size.growth, &marker.size.visible,
			&marker.size.hidden, &marker.size.repeated, &marker.deletes, &marker.original, &marker.owed); err != nil {
			return nil, fmt.Errorf("read the document's guarded ranges: %w", err)
		}
		if err := cuts.add(retained, marker); err != nil {
			return nil, err
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the document's guarded ranges: %w", err)
	}
	return &cuts, nil
}

const markerColumns = `g.client, g.clock, g.length, g.version, g.text_growth, g.visible_bytes, g.hidden_bytes, g.repeated_bytes, g.waiting_deletes, g.original, g.owed`

const guardedMarkerSQL = `jsonb_build_array(` + markerColumns + `) order by g.version, g.client, g.clock`

const rowMarkersSQL = `(
		select jsonb_agg(` + guardedMarkerSQL + `)
		from doc_guarded_ranges g
		where g.artifact_id = $1 and g.version <= stored.version
		  and not exists (
			select 1 from doc_updates earlier
			where earlier.artifact_id = $1 and earlier.version >= g.version and earlier.version < stored.version
		  )
	)`

func (c *guardedCuts) split(version int64, update []byte) (kept []byte, guarded guardedPart, err error) {
	if c == nil {
		return update, guardedPart{}, nil
	}
	if update, err = c.withoutHeld(version, update); err != nil {
		return nil, guardedPart{}, err
	}
	kept, guarded.messages = update, c.waiting(version)
	if len(c.rows[version]) == 0 {
		return kept, guarded, nil
	}
	kept, cut, err := cutRanges(update, c.rows[version])
	if err != nil {
		return nil, guardedPart{}, fmt.Errorf("%w: cut the guarded ranges from document update %d: %w", ErrDocumentUnloadable, version, err)
	}
	if len(cut) > 0 {
		guarded.updates = [][]byte{cut}
	}
	return kept, guarded, nil
}

func (c *guardedCuts) withoutHeld(version int64, update []byte) ([]byte, error) {
	var held []guardedRange
	for _, message := range c.holding {
		if version <= c.through[message.version] {
			held = append(held, message.held...)
		}
	}
	if len(held) == 0 {
		return update, nil
	}
	kept, err := withoutDeletions(update, held)
	if err != nil {
		return nil, fmt.Errorf("take the deletions that waiting messages still owe out of document update %d: %w", version, err)
	}
	return kept, nil
}

func (g guardedPart) restores() bool {
	return len(g.updates) > 0 || slices.ContainsFunc(g.messages, func(message waitingMessage) bool { return len(message.held) > 0 })
}

func (g guardedPart) size() (bytes int) {
	for _, update := range g.updates {
		bytes += len(update)
	}
	return bytes
}

func (g guardedPart) heldDeletions() [][]byte {
	var held []guardedRange
	for _, message := range g.messages {
		held = append(held, message.held...)
	}
	if len(held) == 0 {
		return nil
	}
	return [][]byte{deletionsUpdate(held)}
}

func (g guardedPart) ranges() []guardedRange {
	var ranges []guardedRange
	for _, message := range g.messages {
		ranges = append(ranges, message.ranges...)
	}
	return ranges
}

func clockRangesOf(ranges []guardedRange) map[crdt.ClientID][]crdt.ClockRange {
	clocks := make(map[crdt.ClientID][]crdt.ClockRange)
	for _, span := range ranges {
		clocks[span.client] = append(clocks[span.client], crdt.ClockRange{Clock: span.clock, Len: span.length})
	}
	return clocks
}

func (c *guardedCuts) waiting(retained int64) []waitingMessage {
	messages := make([]waitingMessage, 0, len(c.at[retained]))
	for _, original := range slices.Sorted(maps.Keys(c.at[retained])) {
		message := *c.messages[original]
		message.ranges = guardedRangesOf(idsForRanges(message.ranges))
		messages = append(messages, message)
	}
	return messages
}

func (c *guardedCuts) cut(version int64, update []byte) ([]byte, error) {
	kept, guarded, err := c.split(version, update)
	if err != nil && c.uncut == passUncutRows {
		return update, nil
	}
	if err != nil || len(guarded.updates) == 0 && len(guarded.messages) == 0 {
		return kept, err
	}
	if c.parts == nil {
		c.parts = make(map[int64]guardedPart)
	}
	c.parts[version] = guarded
	return kept, nil
}

func (c *guardedCuts) guarded(ctx context.Context) (guardedPart, error) {
	if c == nil || len(c.parts) == 0 {
		return guardedPart{}, nil
	}
	if err := ctx.Err(); err != nil {
		return guardedPart{}, err
	}
	parts := make([]guardedPart, 0, len(c.parts))
	for _, version := range slices.Sorted(maps.Keys(c.parts)) {
		parts = append(parts, c.parts[version])
	}
	merged, err := mergeGuardedParts(parts)
	if err != nil {
		return guardedPart{}, fmt.Errorf("%w: merge its guarded parts: %w", ErrDocumentUnloadable, err)
	}
	return merged, nil
}

func mergeGuardedParts(parts []guardedPart) (guardedPart, error) {
	var merged guardedPart
	updates := make([][]byte, 0, len(parts))
	for _, part := range parts {
		updates = append(updates, part.updates...)
		for _, message := range part.messages {
			at := slices.IndexFunc(merged.messages, func(known waitingMessage) bool { return known.version == message.version })
			if at < 0 {
				merged.messages = append(merged.messages, message)
				continue
			}
			known := &merged.messages[at]
			known.ranges = guardedRangesOf(idsForRanges(slices.Concat(known.ranges, message.ranges)))
			known.owed = guardedRangesOf(idsForRanges(slices.Concat(known.owed, message.owed)))
		}
	}
	slices.SortFunc(merged.messages, func(a, b waitingMessage) int {
		return cmp.Compare(a.version, b.version)
	})
	var err error
	merged.updates, err = joinSmallUpdates(updates)
	return merged, err
}

const (
	smallestStructBytes = 2
	maxJoinedBytes      = maxUpdateItems / parkedEncodeStructsPerItem * smallestStructBytes
)

func joinSmallUpdates(updates [][]byte) ([][]byte, error) {
	var joined [][]byte
	for start := 0; start < len(updates); {
		end, size := start+1, len(updates[start])
		for end < len(updates) && size+len(updates[end]) <= maxJoinedBytes {
			size += len(updates[end])
			end++
		}
		update, err := mergeUpdates(updates[start:end])
		if err != nil {
			return nil, err
		}
		joined, start = append(joined, update), end
	}
	return joined, nil
}

var guardedRestore = originOfAGuardedRestore()

func originOfAGuardedRestore() (origin any) {
	doc := crdt.New()
	defer doc.Destroy()
	doc.OnAfterTransaction(func(txn *crdt.Transaction) { origin = txn.Origin })
	if err := doc.ApplyGuardedUpdateV1(emptyUpdateV1); err != nil {
		panic(err)
	}
	return origin
}

func applyGuardedUpdates(doc *crdt.Doc, updates [][]byte) (err error) {
	restore := func() {
		for err == nil && len(updates) > 0 {
			update := updates[0]
			updates = updates[1:]
			if refused := doc.ApplyGuardedUpdateV1(update); refused != nil {
				err = refused
			}
		}
	}
	inObserver := false
	defer doc.OnAfterTransaction(func(txn *crdt.Transaction) {
		if txn.Origin == guardedRestore && !inObserver {
			inObserver = true
			restore()
		}
	})()
	restore()
	return err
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

func joinGuardedPart(doc *crdt.Doc, guarded guardedPart) error {
	if err := restoreGuardedScratch(doc, guarded); err != nil {
		return fmt.Errorf("%w: restore its guarded part: %w", ErrDocumentUnloadable, err)
	}
	return nil
}

type guardedLoadResult struct {
	StoredLoad
	guarded guardedPart
}

type guardedLoadKey struct{}

func loadRoomHistory(ctx context.Context, store VersionedStore, room string) (guardedLoadResult, error) {
	sink := new(guardedPart)
	result, err := store.LoadRoom(context.WithValue(ctx, guardedLoadKey{}, sink), room)
	guarded := *sink
	*sink = guardedPart{}
	return guardedLoadResult{StoredLoad: result, guarded: guarded}, err
}

func stateWithGuarded(ctx context.Context, state []byte, guarded guardedPart, maxPending int) ([]byte, error) {
	if !guarded.restores() {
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

// The append reads refusals only after acquiring the same durable room lock as refuseDecided. It
// answers, beside the version, the refused suffixes that read found the update holds a struct of,
// each client with the first clock of its refused suffix, sorted by client, which the append cut
// out (cutRefusedGuards): a version of 0 with suffixes is an update the cut left nothing of. The
// caller learns from them the refusals another process committed, which no message tells this one.
func (p *PgVersioned) AppendGuardedUpdate(ctx context.Context, room string, update BrowserUpdate) (persistence.Version, [][2]uint64, error) {
	ranges, err := insertedRanges(update.Update)
	if err != nil {
		return 0, nil, err
	}
	var cut [][2]uint64
	update.guarded, update.refusedCut = ranges, &cut
	version, err := p.appendUpdates(ctx, room, []BrowserUpdate{update}, false)
	return version, cut, err
}

func cutRefusedGuards(ctx context.Context, q store.Queryer, room string, updates []BrowserUpdate) ([]BrowserUpdate, error) {
	guards := false
	for _, update := range updates {
		waits := len(update.waits()) > 0
		guards = guards || waits || len(update.partial) > 0
		if waits && update.refusedCut != nil {
			*update.refusedCut = nil
		}
	}
	if !guards {
		return updates, nil
	}
	from, _, err := readRefusedSuffixes(ctx, q, room)
	if err != nil || len(from) == 0 {
		return updates, err
	}
	return cutRefusedFrom(from, updates)
}

func refusedAmong(from map[crdt.ClientID]uint64, updates []BrowserUpdate) []guardedRange {
	among := make(map[crdt.ClientID]uint64)
	add := func(ranges []guardedRange) {
		for _, span := range ranges {
			if clock, refused := from[span.client]; refused {
				among[span.client] = clock
			}
		}
	}
	for _, update := range updates {
		add(update.waits())
		if update.message != nil {
			add(update.message.atAppend().ranges)
		}
		for _, message := range update.partial {
			add(message.ranges)
			if message.before != nil {
				add(message.before.ranges)
			}
		}
	}
	return refusedRanges(among)
}

func cutRefusedFrom(from map[crdt.ClientID]uint64, updates []BrowserUpdate) ([]BrowserUpdate, error) {
	suffixes := refusedAmong(from, updates)
	kept := make([]BrowserUpdate, 0, len(updates))
	for _, update := range updates {
		waits := update.waits()
		if len(waits) > 0 || len(update.partial) > 0 {
			update.refused = suffixes
		}
		if len(waits) > 0 {
			cut := refusedSuffixesIn(from, waits)
			if update.message.refusedWhole(from, waits) {
				update.refused = guardedRangesOf(idsForRanges(slices.Concat(suffixes, waits)))
			}
			if update.refusedCut != nil {
				*update.refusedCut = cut
			}
		}
		if len(update.guarded) > 0 {
			refused := partsWithin(update.refused, update.guarded)
			cut, _, err := cutRanges(update.Update, rangesForIDs(idsForRanges(refused)))
			if err != nil {
				return nil, fmt.Errorf("cut a refused part before storing a guarded update: %w", err)
			}
<<<<<<< bb9bc8015e06faf673a0c607e5e37a3c997bdb25
			update.guarded = withoutRanges(update.guarded, update.refused)
			if len(update.guarded) == 0 && update.Credit == update.guardedCredit {
				update.Credit = nil
			}
=======
			update.Update, update.guarded = cut, withoutRanges(update.guarded, refused)
>>>>>>> b92005825c3e16dfa9b2c0d634d1a82d3caab944
			if update.instance == nil {
				content, err := crdt.ContentIDsFromUpdateV1(update.Update)
				if err != nil {
					return nil, fmt.Errorf("read what the cut left of a guarded update: %w", err)
				}
				if content.Inserts.IsEmpty() && content.Deletes.IsEmpty() {
					continue
				}
			}
		}
		kept = append(kept, update)
	}
	return kept, nil
}

const yjsClockEnd uint64 = 1 << 53
