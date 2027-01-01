package docs

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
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

// guardedCuts is a document's stored markers. rows is what waits in each stored row, messages every
// message by the version of its first row, and at the messages that a stored row has markers of.
type guardedCuts struct {
	rows     map[int64]map[crdt.ClientID][]crdt.ClockRange
	messages map[int64]*waitingMessage
	at       map[int64]map[int64]struct{}
	through  map[int64]int64
	parts    map[int64]guardedPart
}

// storedMarker is one row of doc_guarded_ranges, in the order that markerColumns reads it.
type storedMarker struct {
	client, clock, length, version *int64
	growth, visible, hidden        *int64
	deletes                        []byte
	original                       *int64
	owed                           *bool
}

func (c *guardedCuts) add(retained int64, marker storedMarker) error {
	version, client, clock, length := *marker.version, *marker.client, *marker.clock, *marker.length
	original := version
	if marker.original != nil {
		original = *marker.original
	}
	owed := marker.owed != nil && *marker.owed
	facts, err := readStoredFacts(original, marker.growth, marker.visible, marker.hidden, marker.deletes)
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

const messageFactsSQL = `$3::bigint, $4::bigint, $5::bigint,
		(select jsonb_agg(jsonb_build_array(client, clock, length, held)) from unnest($6::bigint[], $7::bigint[], $8::bigint[], $9::bigint[]) as deletes(client, clock, length, held))`

func (m waitingMessage) factsColumns(room string, version int64) []any {
	var growth, visible, hidden *int64
	var deletes []guardedRange
	states := []int64{}
	if m.size != nil {
		size := *m.size
		growth, visible, hidden = &size.growth, &size.visible, &size.hidden
		deletes, states = m.deletionStates()
	}
	clients, clocks, lengths := rangeColumns(deletes)
	return []any{room, version, growth, visible, hidden, clients, clocks, lengths, states}
}

type storedFacts struct {
	size                *messageSize
	deletes, held, owed []guardedRange
}

// A message has all its facts or none. No facts means no size check when it lands, so facts that
// are incomplete or invalid must fail the read.
func readStoredFacts(version int64, growth, visible, hidden *int64, column []byte) (storedFacts, error) {
	var spans [][]*int64
	if len(column) > 0 {
		if err := json.Unmarshal(column, &spans); err != nil {
			return storedFacts{}, fmt.Errorf("%w: decode the waiting deletions of the message of document update %d: %w", ErrDocumentUnloadable, version, err)
		}
	}
	if growth == nil && visible == nil && hidden == nil && spans == nil {
		return storedFacts{}, nil
	}
	if growth == nil || visible == nil || hidden == nil {
		return storedFacts{}, fmt.Errorf("%w: the message of document update %d is stored with a part of its size facts", ErrDocumentUnloadable, version)
	}
	facts := storedFacts{size: &messageSize{growth: *growth, visible: *visible, hidden: *hidden}}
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
	// beside is the clocks that the room refused of this message alone, with the rest standing. Any
	// other refused clock refuses the whole message.
	beside atomic.Pointer[[]guardedRange]
}

func (m *messageRecord) standBeside(refused []guardedRange) {
	if known := m.beside.Load(); known != nil {
		refused = slices.Concat(*known, refused)
	}
	m.beside.Store(&refused)
}

// refusedWhole is whether the refusals of from refuse the whole message, of which ranges wait.
func (m *messageRecord) refusedWhole(from map[crdt.ClientID]uint64, ranges []guardedRange) bool {
	if m == nil {
		return false
	}
	if beside := m.beside.Load(); beside != nil {
		ranges = withoutRanges(ranges, *beside)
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

// restoredDeletion is the origin of the commit that applies the deletions one message still owed
// when its document was stored. The commit holds nothing else, so its growth is that message's.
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

func readGuardedCuts(ctx context.Context, q store.Queryer, room string, through int64) (*guardedCuts, error) {
	return queryGuardedCuts(ctx, q, `
		select retained.version, `+markerColumns+`
		from doc_guarded_ranges g
		cross join lateral (
			select version from doc_updates
			where artifact_id = g.artifact_id and version >= g.version
			order by version limit 1
		) retained
		where g.artifact_id = $1 and g.version <= $2 and retained.version <= $2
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
		if err := rows.Scan(&retained, &marker.client, &marker.clock, &marker.length, &marker.version, &marker.growth, &marker.visible,
			&marker.hidden, &marker.deletes, &marker.original, &marker.owed); err != nil {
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

const markerColumns = `g.client, g.clock, g.length, g.version, g.text_growth, g.visible_bytes, g.hidden_bytes, g.waiting_deletes, g.original, g.owed`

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
	kept, guarded.update, err = cutRanges(update, c.rows[version])
	if err != nil {
		return nil, guardedPart{}, fmt.Errorf("cut the guarded ranges from document update %d: %w", version, err)
	}
	return kept, guarded, nil
}

// A page's waiting deletions are stored in the row of its waiting part or in an earlier one, and a
// compaction can move both to a later row. So each row through the message's own can hold them.
func (c *guardedCuts) withoutHeld(version int64, update []byte) ([]byte, error) {
	var held []guardedRange
	for original, message := range c.messages {
		if version <= c.through[original] {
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
	return len(g.update) > 0 || slices.ContainsFunc(g.messages, func(message waitingMessage) bool { return len(message.held) > 0 })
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

func (c *guardedCuts) waiting(retained int64) []waitingMessage {
	messages := make([]waitingMessage, 0, len(c.at[retained]))
	for _, original := range slices.Sorted(maps.Keys(c.at[retained])) {
		message := *c.messages[original]
		// A message has a row for each part that was stored, and the parts can touch.
		message.ranges = guardedRangesOf(idsForRanges(message.ranges))
		messages = append(messages, message)
	}
	return messages
}

func (c *guardedCuts) cut(version int64, update []byte) ([]byte, error) {
	kept, guarded, err := c.split(version, update)
	if err != nil || len(guarded.update) == 0 && len(guarded.messages) == 0 {
		return kept, err
	}
	if c.parts == nil {
		c.parts = make(map[int64]guardedPart)
	}
	c.parts[version] = guarded
	return kept, nil
}

func (c *guardedCuts) guarded() (guardedPart, error) {
	if c == nil || len(c.parts) == 0 {
		return guardedPart{}, nil
	}
	parts := make([]guardedPart, 0, len(c.parts))
	for _, version := range slices.Sorted(maps.Keys(c.parts)) {
		parts = append(parts, c.parts[version])
	}
	return mergeGuardedParts(parts)
}

func mergeGuardedParts(parts []guardedPart) (guardedPart, error) {
	var merged guardedPart
	updates := make([][]byte, 0, len(parts))
	for _, part := range parts {
		if len(part.update) > 0 {
			updates = append(updates, part.update)
		}
		for _, message := range part.messages {
			at := slices.IndexFunc(merged.messages, func(known waitingMessage) bool { return known.version == message.version })
			if at < 0 {
				merged.messages = append(merged.messages, message)
				continue
			}
			known := &merged.messages[at]
			known.ranges = guardedRangesOf(idsForRanges(slices.Concat(known.ranges, message.ranges)))
			known.owed = slices.Concat(known.owed, message.owed)
		}
	}
	slices.SortFunc(merged.messages, func(a, b waitingMessage) int {
		return cmp.Compare(a.version, b.version)
	})
	var err error
	if len(updates) > 0 {
		merged.update, err = mergeUpdates(updates)
	}
	return merged, err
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

func stateWithGuarded(state []byte, guarded guardedPart, maxPending int) ([]byte, error) {
	if !guarded.restores() {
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

// The append reads refusals only after acquiring the same durable room lock as refuseDecided. It
// answers, beside the version, the refused suffixes that read found the update holds a struct of,
// each client with the first clock of its refused suffix, sorted by client, which the append cut
// out (cutRefusedGuards): a version of 0 with suffixes is an update the cut left nothing of. The
// caller learns from them the refusals another process committed, which no message tells this one.
func (p *PgVersioned) AppendGuardedUpdate(ctx context.Context, room string, update []byte, message *messageRecord) (persistence.Version, [][2]uint64, error) {
	ranges, err := insertedRanges(update)
	if err != nil {
		return 0, nil, err
	}
	var cut [][2]uint64
	version, err := p.appendUpdates(ctx, room, []BrowserUpdate{{Update: update, guarded: ranges, message: message, refusedCut: &cut}}, false)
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
	rows, err := q.Query(ctx, `select client, from_clock from doc_refused_clients where artifact_id = $1`, room)
	if err != nil {
		return nil, fmt.Errorf("read the document's refused clients under its lock: %w", err)
	}
	from := make(map[crdt.ClientID]uint64)
	for rows.Next() {
		var client, clock int64
		if err := rows.Scan(&client, &clock); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read the document's refused clients: %w", err)
		}
		from[crdt.ClientID(uint64(client))] = uint64(clock)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the document's refused clients: %w", err)
	}
	if len(from) == 0 {
		return updates, nil
	}
	suffixes := refusedRanges(from)
	kept := make([]BrowserUpdate, 0, len(updates))
	for _, update := range updates {
		waits := update.waits()
		if len(waits) > 0 || len(update.partial) > 0 {
			update.refused = suffixes
		}
		if len(waits) > 0 {
			cut := refusedSuffixesIn(from, waits)
			if update.message.refusedWhole(from, waits) {
				// Stored without its refused part, the rest would land after a reload.
				update.refused = slices.Concat(suffixes, waits)
			}
			if update.refusedCut != nil {
				*update.refusedCut = cut
			}
		}
		if len(update.guarded) > 0 {
			refused := crdt.IntersectIDSets(idsForRanges(update.guarded), idsForRanges(update.refused))
			update.Update, _, err = cutRanges(update.Update, rangesForIDs(refused))
			if err != nil {
				return nil, fmt.Errorf("cut a refused part before storing a guarded update: %w", err)
			}
			update.guarded = withoutRanges(update.guarded, update.refused)
			// A flush pairs its updates with its queued classes by their places, so one of those
			// keeps its place and stores an empty row.
			if update.instance == nil {
				// A cut leaves a gap for what it took, so an update with nothing left is not empty.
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

const insertGuardedRangesStatement = `
	insert into doc_guarded_ranges (artifact_id, version, text_growth, visible_bytes, hidden_bytes, waiting_deletes, client, clock, length, owed, original)
	select $1::uuid, $2::bigint, ` + messageFactsSQL + `, client, clock, length, nullif(owed, false), nullif($14::bigint, $2::bigint)
	from unnest($10::bigint[], $11::bigint[], $12::bigint[], $13::boolean[]) as ranges(client, clock, length, owed)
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
	insert into doc_guarded_ranges (artifact_id, version, client, clock, length, text_growth, visible_bytes, hidden_bytes, waiting_deletes, original, owed)
	select r.artifact_id, r.version, r.client, lower(piece), upper(piece) - lower(piece), r.text_growth, r.visible_bytes, r.hidden_bytes, r.waiting_deletes, r.original, r.owed
	from removed r join landed l on l.client = r.client
	cross join lateral unnest(int8multirange(int8range(r.clock, r.clock + r.length, '[)')) - l.spans) piece`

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
	where g.artifact_id = $1::uuid and g.owed is not true
	order by retained.version`

func landedGuardRewrites(ctx context.Context, q store.Queryer, room string, head int64, landed []guardedRange, partial []waitingMessage, continued, refused []guardedRange, direct bool) ([]writeStatement, error) {
	if len(landed) == 0 && len(partial) == 0 && len(continued) == 0 {
		return nil, nil
	}
	stored, err := queryGuardedCuts(ctx, q, `
		select 0::bigint, `+markerColumns+`
		from doc_guarded_ranges g where g.artifact_id = $1::uuid and g.version <= $2
	`, room, head)
	if err != nil {
		return nil, err
	}
	messages := stored.waiting(0)
	for _, message := range messages {
		continued = withoutRanges(continued, message.owes())
	}
	if len(continued) > 0 {
		return nil, fmt.Errorf("%w: room %s stores a later part of a message, and the rows no longer name it as its sender's", ErrRoomBehindHead, room)
	}
	facts, err := landedFactsWrites(room, messages, landed, partial, refused, direct)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(messages, func(message waitingMessage) bool { return rangesMeet(message.ranges, landed) }) {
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
		statements = append(statements, rowWithoutLanded(room, row.version, kept))
	}
	statements = append(statements, landedMarkersDelete(room, landed))
	return append(statements, facts...), nil
}

func landedFactsWrites(room string, messages []waitingMessage, landed []guardedRange, partial []waitingMessage, refused []guardedRange, direct bool) ([]writeStatement, error) {
	first, last := make(map[int64]waitingMessage), make(map[int64]waitingMessage)
	for _, message := range partial {
		if len(refused) > 0 && message.before != nil {
			before := *message.before
			before.ranges, message.ranges = withoutRanges(before.ranges, refused), withoutRanges(message.ranges, refused)
			message.before = &before
		}
		version := message.record.version.Load()
		if _, seen := first[version]; !seen {
			first[version] = message
		}
		last[version] = message
	}
	for version, message := range first {
		if version == 0 || message.before == nil || len(message.before.ranges) == 0 || !message.before.unfinished() ||
			slices.ContainsFunc(messages, func(stored waitingMessage) bool { return stored.version == version }) {
			continue
		}
		return nil, fmt.Errorf("%w: room %s waits for a part of the message of document update %d, and no row names that message",
			ErrRoomBehindHead, room, version)
	}
	if len(refused) > 0 && rangesMeet(landed, refused) && slices.ContainsFunc(partial, func(message waitingMessage) bool {
		return message.before != nil && rangesMeet(commonRanges(message.before.ranges, landed), refused)
	}) {
		return nil, fmt.Errorf("%w: room %s applied a part of a message that another process refused", ErrRoomBehindHead, room)
	}
	var statements []writeStatement
	for _, stored := range messages {
		message, read := last[stored.version]
		facts, changed, err := landedFacts(room, stored, landed, first[stored.version].before, message, read, direct)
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
		// What the write brings stands until the room or a load applies the message's deletion and credits it.
		before, message, read = &stored, stored, true
	}
	// Another process can have stored what this room lands, and more of the message.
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
				set (text_growth, visible_bytes, hidden_bytes, waiting_deletes) = (select ` + messageFactsSQL + `)
				where artifact_id = $1::uuid and coalesce(original, version) = $2::bigint`,
		args: m.factsColumns(room, version),
		what: "store the size facts of a waiting document message",
	}
}

func rowWithoutLanded(room string, version int64, kept []byte) writeStatement {
	return writeStatement{
		sql:  `update doc_updates set update = $3 where artifact_id = $1 and version = $2`,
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

// storedArrival is a waiting message whose row the open transaction writes. A ledger holds its
// writes until the commit, so no read of that transaction finds the row or its markers.
type storedArrival struct {
	waitingMessage
	row []byte
	// continues marks the row of a later part. The facts are with the message's first row.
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

// refusalDecision is one decision of a room. The database holds all that it refuses or nothing of it.
type refusalDecision struct {
	// items is what the check refused, for cause. Where alone is set, the rest of a complete message
	// stands beside its own refused items.
	items []crdt.ID
	cause error
	alone bool
	// versions names the stored messages that the room refuses whole, and stored the one that each of
	// items waits in. Of those the markers say what is left: another process can have landed a part.
	versions []int64
	stored   map[crdt.ID]int64
	// rest is what waits of the messages refused whole that no row holds, and waits the same of the
	// message of one of items. A room that is behind can wait for what the rows hold as landed.
	rest  []guardedRange
	waits map[crdt.ID][]guardedRange
	// applied is the room's clocks at the decision. What it had applied of a message stays.
	applied crdt.StateVector
}

// refused is the first refused clock of each client, once each of the stored messages that needs a
// refused clock is refused whole. landed is the clocks that the rows hold outside of the markers.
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

// rangesAfter is the part of ranges that item's client holds at item's clock or later.
func rangesAfter(ranges []guardedRange, item crdt.ID) []guardedRange {
	own := slices.DeleteFunc(slices.Clone(ranges), func(span guardedRange) bool { return span.client != item.Client })
	return rangesFrom(own, crdt.StateVector{item.Client: item.Clock})
}

func landedClocks(ctx context.Context, q store.Queryer, room string, waiting []waitingMessage) (crdt.StateVector, error) {
	marked := crdt.NewIDSet()
	for _, message := range waiting {
		for _, span := range message.ranges {
			marked.Add(span.client, span.clock, span.length)
		}
	}
	rows, err := q.Query(ctx, `
		select update from doc_updates where artifact_id = $1
		union all select state from doc_checkpoints where artifact_id = $1
	`, room)
	if err != nil {
		return nil, fmt.Errorf("read the clocks that the document holds: %w", err)
	}
	defer rows.Close()
	landed := make(crdt.StateVector)
	for rows.Next() {
		var update []byte
		if err := rows.Scan(&update); err != nil {
			return nil, fmt.Errorf("read the clocks that the document holds: %w", err)
		}
		if len(update) == 0 {
			continue
		}
		content, err := crdt.ContentIDsFromUpdateV1(update)
		if err != nil {
			return nil, fmt.Errorf("read the clocks that the document holds: %w", err)
		}
		for _, span := range guardedRangesOf(crdt.ExcludeIDSet(content.Inserts, marked)) {
			landed[span.client] = max(landed[span.client], span.clock+span.length)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the clocks that the document holds: %w", err)
	}
	return landed, nil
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

// storedCause is what doc_refused_clients keeps of cause. Its first word tells a refusal for size.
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
	// won is the clients that this call refused, or refused from an earlier clock.
	won []crdt.ID
	// refused is what doc_refused_clients now holds of each client of the decision, and tooLarge the
	// ones among them that it holds for size.
	refused  []crdt.ID
	tooLarge []crdt.ClientID
}

// refuseDecided stores decision in one transaction, under the same advisory lock as the appends. With
// the markers of a refused client goes the only record that the rest of its message needs it, so the
// other clients of the message are refused here too. A client keeps the cause of its first refusal.
// Rewriting a folded row changes xmin, invalidating any compaction that read it before this.
func (p *PgVersioned) refuseDecided(ctx context.Context, room string, decision refusalDecision) (storedRefusal, error) {
	tx, err := p.pool().Begin(ctx)
	if err != nil {
		return storedRefusal{}, fmt.Errorf("begin refusing a guarded document part: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := lockDocumentRoom(ctx, tx, room); err != nil {
		return storedRefusal{}, err
	}
	_, known, err := readRefusedSuffixes(ctx, tx, room)
	if err != nil {
		return storedRefusal{}, err
	}
	stored, err := queryGuardedCuts(ctx, tx, `
		select 0::bigint, `+markerColumns+`
		from doc_guarded_ranges g where g.artifact_id = $1::uuid
	`, room)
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
	var landed crdt.StateVector
	if len(decision.rest) > 0 || len(decision.waits) > 0 {
		if landed, err = landedClocks(ctx, tx, room, waiting); err != nil {
			return storedRefusal{}, err
		}
	}
	from := decision.refused(waiting, landed)
	var won []crdt.ID
	for _, client := range slices.Sorted(maps.Keys(from)) {
		clock, why := from[client], withThem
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
				_, err = tx.Exec(ctx, `update doc_updates set update = $3 where artifact_id = $1 and version = $2`, room, write.version, write.kept)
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
