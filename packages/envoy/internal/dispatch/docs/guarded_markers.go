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
	messages map[int64]map[int64]*waitingMessage
	parts    map[int64]guardedPart
}

func (c *guardedCuts) add(retained, version, client, clock, length int64, facts storedFacts) error {
	if c.rows == nil {
		c.rows = make(map[int64]map[crdt.ClientID][]crdt.ClockRange)
		c.messages = make(map[int64]map[int64]*waitingMessage)
	}
	if c.rows[retained] == nil {
		c.rows[retained] = make(map[crdt.ClientID][]crdt.ClockRange)
		c.messages[retained] = make(map[int64]*waitingMessage)
	}
	message := c.messages[retained][version]
	if message == nil {
		message = &waitingMessage{version: version, size: facts.size, deletes: facts.deletes, held: facts.held}
		c.messages[retained][version] = message
	} else if !sameSize(message.size, facts.size) || !slices.Equal(message.deletes, facts.deletes) || !slices.Equal(message.held, facts.held) {
		return fmt.Errorf("%w: the stored rows of the message of document update %d hold different size facts", ErrDocumentUnloadable, version)
	}
	addClockRange(c.rows[retained], client, clock, length)
	message.ranges = append(message.ranges, guardedRange{client: crdt.ClientID(uint64(client)), clock: uint64(clock), length: uint64(length)})
	return nil
}

const messageFactsSQL = `$3::bigint, $4::bigint, $5::bigint,
		(select jsonb_agg(jsonb_build_array(client, clock, length, held)) from unnest($6::bigint[], $7::bigint[], $8::bigint[], $9::bigint[]) as deletes(client, clock, length, held))`

func (m waitingMessage) factsColumns(room string, version int64) []any {
	var growth, visible, hidden *int64
	var waits, held []guardedRange
	if m.size != nil {
		size := *m.size
		growth, visible, hidden = &size.growth, &size.visible, &size.hidden
		waits, held = withoutRanges(m.deletes, m.held), heldDeletes(m.deletes, m.held)
	}
	clients, clocks, lengths := rangeColumns(slices.Concat(waits, held))
	marks := make([]int64, len(clients))
	for index := range held {
		marks[len(waits)+index] = 1
	}
	return []any{room, version, growth, visible, hidden, clients, clocks, lengths, marks}
}

type storedFacts struct {
	size          *messageSize
	deletes, held []guardedRange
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
		if clock < 0 || uint64(clock) >= yjsClockEnd || length <= 0 || uint64(length) > yjsClockEnd-uint64(clock) || held != 0 && held != 1 {
			return storedFacts{}, fmt.Errorf("%w: a waiting deletion of the message of document update %d is outside the clocks of a document: clock %d, length %d, held %d",
				ErrDocumentUnloadable, version, clock, length, held)
		}
		deletion := guardedRange{client: crdt.ClientID(uint64(*span[0])), clock: uint64(clock), length: uint64(length)}
		facts.deletes = append(facts.deletes, deletion)
		if held == 1 {
			facts.held = append(facts.held, deletion)
		}
	}
	return facts, nil
}

type messageRecord struct {
	marks   sync.Locker
	version atomic.Int64
	facts   atomic.Pointer[waitingMessage]
}

func storedRecord(message waitingMessage) *messageRecord {
	record := &messageRecord{marks: &sync.Mutex{}}
	record.version.Store(message.version)
	record.facts.Store(&message)
	return record
}

func (r *roomRendering) arrivedMessage(ranges, deletes []guardedRange, size *messageSize) *waitingMessage {
	if !r.recordsFacts {
		return arrivedMessage(ranges, nil, nil)
	}
	return arrivedMessage(ranges, deletes, size)
}

func arrivedMessage(ranges, deletes []guardedRange, size *messageSize) *waitingMessage {
	message := &waitingMessage{ranges: slices.Clone(ranges), deletes: slices.Clone(deletes)}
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
	return len(withoutRanges(m.ranges, other.ranges)) == 0 && len(withoutRanges(m.deletes, other.deletes)) == 0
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
			waiting.ranges = withoutRanges(waiting.ranges, taken)
			return len(waiting.ranges) == 0
		}
		stored, known := origin.stored[at], *waiting.record.facts.Load()
		switch {
		case rangesMeet(stored.deletes, taken):
			origin.behind = true
		case known.sameFacts(stored), known.reached(stored) && !stored.reached(known):
		case stored.reached(*waiting):
			waiting.ranges, waiting.deletes, waiting.held, waiting.size = stored.ranges, stored.deletes, stored.held, stored.size
			waiting.record.facts.Store(&stored)
		default:
			origin.behind = true
		}
		return false
	})
}

func unreadByRoom(ctx context.Context, q store.Queryer, room string, cursor *roomCursor, head int64, message waitingMessage) error {
	if cursor == nil {
		return nil
	}
	through, above := cursor.held()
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
		select retained.version, g.version, g.client, g.clock, g.length, g.text_growth, g.visible_bytes, g.hidden_bytes, g.waiting_deletes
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
		var retained, version, client, clock, length int64
		var growth, visible, hidden *int64
		var column []byte
		if err := rows.Scan(&retained, &version, &client, &clock, &length, &growth, &visible, &hidden, &column); err != nil {
			return nil, fmt.Errorf("read the document's guarded ranges: %w", err)
		}
		facts, err := readStoredFacts(version, growth, visible, hidden, column)
		if err != nil {
			return nil, err
		}
		if err := cuts.add(retained, version, client, clock, length, facts); err != nil {
			return nil, err
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the document's guarded ranges: %w", err)
	}
	return &cuts, nil
}

const guardedMarkerSQL = `jsonb_build_array(g.client, g.clock, g.length, g.version, g.text_growth, g.visible_bytes, g.hidden_bytes, g.waiting_deletes) order by g.version, g.client, g.clock`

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
	if len(c.rows[version]) == 0 {
		return update, guardedPart{}, nil
	}
	kept, guarded.update, err = cutRanges(update, c.rows[version])
	if err != nil {
		return nil, guardedPart{}, fmt.Errorf("cut the guarded ranges from document update %d: %w", version, err)
	}
	guarded.messages = c.waiting(version)
	return kept, guarded, nil
}

// A page's waiting deletions are stored before its waiting part, in a row of their own, and a
// compaction can move both to a later row. So each row through the message's own can hold them.
func (c *guardedCuts) withoutHeld(version int64, update []byte) ([]byte, error) {
	var held []guardedRange
	for retained, messages := range c.messages {
		for original, message := range messages {
			if version <= max(retained, original) {
				held = append(held, message.held...)
			}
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
	messages := make([]waitingMessage, 0, len(c.messages[retained]))
	for _, original := range slices.Sorted(maps.Keys(c.messages[retained])) {
		messages = append(messages, *c.messages[retained][original])
	}
	return messages
}

func (c *guardedCuts) cut(version int64, update []byte) ([]byte, error) {
	kept, guarded, err := c.split(version, update)
	if err != nil || len(guarded.update) == 0 {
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
			merged.messages = append(merged.messages, part.messages...)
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
	guardedLoad
}

type guardedLoad struct {
	guarded guardedPart
	stored  int64
}

type guardedLoadKey struct{}

func loadRoomHistory(ctx context.Context, store VersionedStore, room string) (guardedLoadResult, error) {
	sink := &guardedLoad{}
	result, err := store.LoadRoom(context.WithValue(ctx, guardedLoadKey{}, sink), room)
	read := *sink
	*sink = guardedLoad{}
	return guardedLoadResult{StoredLoad: result, guardedLoad: read}, err
}

func stateWithGuarded(state []byte, guarded guardedPart, maxPending int) ([]byte, error) {
	if len(guarded.update) == 0 {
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

// The append reads refusals only after acquiring the same durable room lock as RefuseGuarded. It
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
	var suffixes []guardedRange
	for client, clock := range from {
		suffixes = append(suffixes, guardedRange{client: client, clock: clock, length: yjsClockEnd - clock})
	}
	kept := make([]BrowserUpdate, 0, len(updates))
	for _, update := range updates {
		if len(update.guarded) > 0 {
			update.refused = suffixes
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
	insert into doc_guarded_ranges (artifact_id, version, text_growth, visible_bytes, hidden_bytes, waiting_deletes, client, clock, length)
	select $1::uuid, $2::bigint, ` + messageFactsSQL + `, client, clock, length
	from unnest($10::bigint[], $11::bigint[], $12::bigint[]) as ranges(client, clock, length)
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
	insert into doc_guarded_ranges (artifact_id, version, client, clock, length, text_growth, visible_bytes, hidden_bytes, waiting_deletes)
	select r.artifact_id, r.version, r.client, lower(piece), upper(piece) - lower(piece), r.text_growth, r.visible_bytes, r.hidden_bytes, r.waiting_deletes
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
	where g.artifact_id = $1::uuid
	order by retained.version`

func landedGuardRewrites(ctx context.Context, q store.Queryer, room string, head int64, landed []guardedRange, partial []waitingMessage) ([]writeStatement, error) {
	if len(landed) == 0 && len(partial) == 0 {
		return nil, nil
	}
	stored, err := queryGuardedCuts(ctx, q, `
		select 0::bigint, version, client, clock, length, text_growth, visible_bytes, hidden_bytes, waiting_deletes
		from doc_guarded_ranges where artifact_id = $1::uuid and version <= $2
	`, room, head)
	if err != nil {
		return nil, err
	}
	messages := stored.waiting(0)
	facts, err := landedFactsWrites(room, messages, landed, partial)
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
	return append(statements, facts...), nil
}

func landedFactsWrites(room string, messages []waitingMessage, landed []guardedRange, partial []waitingMessage) ([]writeStatement, error) {
	first, last := make(map[int64]waitingMessage), make(map[int64]waitingMessage)
	for _, message := range partial {
		version := message.record.version.Load()
		if _, seen := first[version]; !seen {
			first[version] = message
		}
		last[version] = message
	}
	var statements []writeStatement
	for _, stored := range messages {
		message, read := last[stored.version]
		if stored.size == nil || !stored.awaits(landed) && (!read || message.sameFacts(stored)) {
			continue
		}
		left := waitingMessage{ranges: withoutRanges(stored.ranges, landed), deletes: message.deletes, size: message.size}
		if read && len(left.ranges) == 0 {
			continue
		}
		before := first[stored.version].before
		if before == nil || !before.sameFacts(stored) || message.size == nil || !message.sameFacts(left) || !message.reached(stored) {
			return nil, fmt.Errorf("%w: room %s stores clocks that the message of document update %d waits for, without that message's stored facts",
				ErrRoomBehindHead, room, stored.version)
		}
		message.held = heldDeletes(message.deletes, stored.held, landed)
		statements = append(statements, writeStatement{
			sql: `
				update doc_guarded_ranges
				set (text_growth, visible_bytes, hidden_bytes, waiting_deletes) = (select ` + messageFactsSQL + `)
				where artifact_id = $1::uuid and version = $2::bigint`,
			args: message.factsColumns(room, stored.version),
			what: "store the size facts of a waiting document message",
		})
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

// same advisory lock as their appends. Only a client's first inserter rewrites or reports it (won).
// Rewriting a folded row changes xmin, invalidating any compaction that read it before this. It
// also answers, for every client of items, the suffix doc_refused_clients holds for it once this
// call has inserted, whether this call or an earlier one won it: the refusal a room of this
// process applies to that client's later frames (refuseGuardedLater).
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
	for _, client := range slices.Sorted(maps.Keys(from)) {
		clock := from[client]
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
