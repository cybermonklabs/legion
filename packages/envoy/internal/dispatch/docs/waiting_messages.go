package docs

import (
	"cmp"
	"slices"
	"sort"
	"sync"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type messageSize struct{ growth, visible, hidden, repeated int64 }

type waitingMessage struct {
	version           int64
	ranges            []guardedRange
	deletes           []guardedRange
	held              []guardedRange
	size              *messageSize
	record            *messageRecord
	before            *waitingMessage
	owed, owedDeletes []guardedRange
	answer            *owedAnswer
}

type guardedPart struct {
	updates  [][]byte
	messages []waitingMessage
}

type messageAccounting struct {
	mu           sync.Mutex
	waiting      []*waitingMessage
	indexed      *waitingIndex
	judged       *messageSize
	shown        int
	uncovered    uncoveredText
	origin       any
	pageApplies  *sync.Map
	checked      bool
	applied      []waitingMessage
	floor        int
	last         int
	content      int
	valid        bool
	known        bool
	growth       int64
	landing      *landingAccounting
	losses       landingLosses
	pending      *crdt.IDSet
	unmeasured   bool
	stepMeasured int
	shrank       bool
	freed        bool
}

type landingAccounting struct {
	messages []*waitingMessage
	shares   map[crdt.ClientID]insertedShare
}

func (r *roomRendering) awaitMessages(messages []waitingMessage) {
	r.messages.mu.Lock()
	defer r.messages.mu.Unlock()
	for _, message := range messages {
		if message.version != 0 && slices.ContainsFunc(r.messages.waiting, func(known *waitingMessage) bool {
			return known.record.version.Load() == message.version
		}) {
			continue
		}
		copy := message
		copy.record = storedRecord(message)
		copy.ranges = slices.Clone(message.ranges)
		copy.deletes = slices.Clone(message.deletes)
		if message.size != nil {
			size := *message.size
			copy.size = &size
		}
		r.messages.add(&copy)
	}
}

func (r *roomRendering) settleArrival(note *commitNote, guarded []byte, ranges, deletes []guardedRange) *messageRecord {
	r.messages.mu.Lock()
	defer r.messages.mu.Unlock()
	var arrival *waitingMessage
	var size messageSize
	if note != nil {
		if note.continued != nil {
			return note.continued.record
		}
		arrival, size = note.arrival, note.size
	}
	if len(ranges) == 0 {
		if note != nil && note.owing {
			return arrival.record
		}
		if arrival != nil {
			r.messages.remove([]*waitingMessage{arrival})
		}
		return nil
	}
	if arrival == nil {
		if r.recordsFacts {
			size.awaitMarks(newMarksIn(guarded, ranges, &differentMarks{}))
		}
		arrival = r.arrivedMessage(ranges, deletes, crdt.OwedPart{}, &size)
		r.messages.add(arrival)
		if note != nil {
			note.arrival = arrival
		}
	}
	return arrival.record
}

func (r *roomRendering) dropRefused(items []crdt.ID) {
	from := refusedClocks(items)
	r.messages.mu.Lock()
	defer r.messages.mu.Unlock()
	var gone []*waitingMessage
	for _, message := range r.messages.ofAny(from) {
		if anyRefused(from, message.ranges) {
			message.ranges = rangesBefore(from, message.ranges)
		}
		if len(message.ranges) == 0 {
			gone = append(gone, message)
		}
	}
	r.messages.remove(gone)
}

func (r *roomRendering) registerArrival(origin any, note *commitNote, view *crdt.ApplyView) {
	if r.messages.pageApplies == nil || r.instance == nil || isGuardedLanding(origin) {
		return
	}
	part, continued, staged := r.framePart(origin, view)
	if staged {
		note.staged, note.guarded = true, rangesOf(part.Guarded)
		if continued != nil {
			note.continued, note.owing = continued, true
			return
		}
	}
	resyncs := &r.instance.resyncs
	resyncs.mu.Lock()
	frame := resyncs.frames[origin]
	waiting := frame != nil && frame.past
	resyncs.mu.Unlock()
	if !waiting {
		return
	}
	content, listed, err := r.frameContent(origin)
	if err != nil || !listed {
		return
	}
	ranges := waitingRanges(view, guardedRangesOf(content.Inserts))
	var rest crdt.OwedPart
	if staged {
		rest = view.FrameRest()
		ranges = slices.Concat(note.guarded, rangesOf(rest.Ranges))
	}
	deletes := r.arrivingDeletes(view, content, rest, committedDeletionIDs(view))
	r.messages.mu.Lock()
	defer r.messages.mu.Unlock()
	ranges, deleted := guardedRangesOf(idsForRanges(ranges)), guardedRangesOf(deletes)
	var knownRanges, knownDeletes []guardedRange
	for _, known := range r.messages.waiting {
		if some, _ := rangesIn(ranges, known.ranges); some {
			knownRanges = append(knownRanges, known.ranges...)
		}
		if some, _ := rangesIn(deleted, known.deletes); some {
			knownDeletes = append(knownDeletes, known.deletes...)
		}
	}
	ranges, deleted = withoutRanges(ranges, knownRanges), withoutRanges(deleted, knownDeletes)
	if len(ranges) == 0 {
		return
	}
	size := note.size
	if r.recordsFacts {
		size.awaitMarks(newMarksIn(r.frameUpdate(origin), ranges, committedMarks(view)))
	}
	note.arrival = r.arrivedMessage(ranges, deleted, rest, &size)
	note.owing = note.arrival.unfinished()
	r.messages.add(note.arrival)
	if staged {
		resyncs.mu.Lock()
		frame.message = note.arrival
		resyncs.mu.Unlock()
	}
}

func anyArrived(view *crdt.ApplyView, ranges []guardedRange) bool {
	return slices.ContainsFunc(ranges, func(span guardedRange) bool { return view.Clock(span.client) > span.clock })
}

func waitingRanges(view *crdt.ApplyView, ranges []guardedRange) []guardedRange {
	var waiting []guardedRange
	for _, span := range ranges {
		start := max(span.clock, view.Clock(span.client))
		if end := span.clock + span.length; start < end {
			waiting = append(waiting, guardedRange{client: span.client, clock: start, length: end - start})
		}
	}
	return waiting
}

func (r *roomRendering) takePartial() []waitingMessage {
	r.messages.mu.Lock()
	defer r.messages.mu.Unlock()
	partial := r.messages.applied
	r.messages.applied = nil
	return partial
}

func rangesForIDs(ids *crdt.IDSet) map[crdt.ClientID][]crdt.ClockRange {
	ranges := make(map[crdt.ClientID][]crdt.ClockRange)
	for _, client := range ids.Clients() {
		for _, span := range ids.Ranges(client) {
			ranges[client] = append(ranges[client], crdt.ClockRange{Clock: span.Clock, Len: span.Len})
		}
	}
	return ranges
}

func idsForRanges(ranges []guardedRange) *crdt.IDSet {
	ids := crdt.NewIDSet()
	for _, span := range ranges {
		ids.Add(span.client, span.clock, span.length)
	}
	return ids
}

func guardedRangesOf(ids *crdt.IDSet) []guardedRange {
	var ranges []guardedRange
	for _, client := range ids.Clients() {
		for _, span := range ids.Ranges(client) {
			ranges = append(ranges, guardedRange{client: client, clock: span.Clock, length: span.Len})
		}
	}
	return ranges
}

func firstReaching(held []guardedRange, span guardedRange) int {
	return sort.Search(len(held), func(at int) bool {
		return held[at].client > span.client || held[at].client == span.client && held[at].clock+held[at].length > span.clock
	})
}

func partsIn(held []guardedRange, span guardedRange) []guardedRange {
	var parts []guardedRange
	end := span.clock + span.length
	for at := firstReaching(held, span); at < len(held) && held[at].client == span.client && held[at].clock < end; at++ {
		clock := max(held[at].clock, span.clock)
		parts = append(parts, guardedRange{client: span.client, clock: clock, length: min(held[at].clock+held[at].length, end) - clock})
	}
	return parts
}

func partsWithin(held, ranges []guardedRange) []guardedRange {
	var parts []guardedRange
	for _, span := range ranges {
		parts = append(parts, partsIn(held, span)...)
	}
	return parts
}

func rangesIn(held, ranges []guardedRange) (some, all bool) {
	all = true
	for _, span := range ranges {
		end := span.clock + span.length
		at := firstReaching(held, span)
		meets := at < len(held) && held[at].client == span.client && held[at].clock < end
		some = some || meets
		all = all && meets && held[at].clock <= span.clock && end <= held[at].clock+held[at].length
	}
	return some, all
}

func hasClock(held []guardedRange, id crdt.ID) bool {
	some, _ := rangesIn(held, []guardedRange{{client: id.Client, clock: id.Clock, length: 1}})
	return some
}

func insertedIDsOf(view *crdt.ApplyView) *crdt.IDSet {
	ids := crdt.NewIDSet()
	view.EachInserted(func(item crdt.InsertedItem) bool {
		ids.Add(item.ID.Client, item.ID.Clock, insertedLength(item))
		return true
	})
	return ids
}

func compareArrival(a, b int64) int { return cmp.Compare(uint64(a-1), uint64(b-1)) }

func (r *roomRendering) waitingInOrder() []*waitingMessage {
	waiting := slices.Clone(r.messages.waiting)
	for _, message := range waiting {
		message.version = message.record.version.Load()
	}
	slices.SortStableFunc(waiting, func(a, b *waitingMessage) int { return compareArrival(a.version, b.version) })
	return waiting
}

func (r *roomRendering) judgeMessages(view *crdt.ApplyView) error {
	ids := insertedIDsOf(view)
	r.messages.mu.Lock()
	defer r.messages.mu.Unlock()
	if landing, _ := r.messages.origin.(*crdt.GuardedLanding); landing != nil && landing.Message != nil {
		if message, ok := landing.Message.ID.(*waitingMessage); ok {
			return r.judgeMessage(view, ids, []*waitingMessage{message})
		}
	}
	waiting, inserted := r.waitingInOrder(), guardedRangesOf(ids)
	var messages []*waitingMessage
	partial, owned := false, crdt.NewIDSet()
	for _, message := range waiting {
		some, all := rangesIn(inserted, message.ranges)
		if !some {
			continue
		}
		messages = append(messages, message)
		partial = partial || !all
		for _, span := range message.ranges {
			owned.Add(span.client, span.clock, span.length)
		}
	}
	edits := len(messages)
	if !crdt.ExcludeIDSet(ids, owned).IsEmpty() {
		edits++
	}
	switch {
	case edits > 1 && partial:
		return holdMessages(waiting)
	case edits > 1:
		landing := r.measureLanding(view, messages)
		measured := together(landing.clients)
		most := messageSize{hidden: int64(landing.different.bytes)}
		for _, message := range messages {
			if message.size != nil {
				most.hidden, most.repeated = max(most.hidden, message.size.hidden), max(most.repeated, message.size.repeated)
			}
		}
		uncovered := &r.messages.uncovered
		if uncovered.unread || r.textBytes()+measured.visible+uncovered.total() > pmdoc.MaxDocumentBytes || most.with(measured).overflows() {
			return holdMessages(waiting)
		}
		r.acceptLanding(messages, landing)
		return nil
	case len(messages) == 1:
		if r.judgeMessage(view, ids, messages) != nil {
			return holdMessages(waiting)
		}
		return nil
	}
	return r.judgeMessage(view, ids, nil)
}

func holdMessages(waiting []*waitingMessage) error {
	return &crdt.HeldMessagesError{Messages: guardedMessages(waiting)}
}

func guardedMessages(waiting []*waitingMessage) []crdt.GuardedMessage {
	groups := make([]crdt.GuardedMessage, 0, len(waiting))
	for _, message := range waiting {
		if queued := withoutRanges(message.ranges, message.owes()); len(queued) > 0 {
			groups = append(groups, crdt.GuardedMessage{ID: message, Ranges: rangesForIDs(idsForRanges(queued))})
		}
	}
	return groups
}

func (r *roomRendering) measureLanding(view *crdt.ApplyView, messages []*waitingMessage) *insertedIDs {
	pending := crdt.NewIDSet()
	view.EachPendingDelete(func(id crdt.ID, length uint64) bool {
		pending.Add(id.Client, id.Clock, length)
		return true
	})
	if !pending.IsEmpty() {
		var others []guardedRange
		for _, waiting := range r.messages.waiting {
			if len(waiting.deletes) > 0 && !slices.Contains(messages, waiting) {
				others = append(others, waiting.deletes...)
			}
		}
		pending = crdt.ExcludeIDSet(pending, idsForRanges(others))
	}
	landing := r.insertedItems(view, guardedRangesOf(pending))
	r.measureBlocks(view, landing)
	return landing
}

func (r *roomRendering) acceptLanding(messages []*waitingMessage, landing *insertedIDs) {
	r.messages.landing = &landingAccounting{messages: messages, shares: landing.clients}
}

func (r *roomRendering) noteMessages(view *crdt.ApplyView) {
	r.messages.applied = nil
	if restored, ok := r.messages.origin.(*restoredDeletion); ok {
		r.creditRestored(restored, view)
		return
	}
	if _, remote := r.messages.origin.(*remoteUpdateOrigin); remote {
		return
	}
	r.messages.mu.Lock()
	defer r.messages.mu.Unlock()
	var landed []*waitingMessage
	var share insertedShare
	if landing := r.messages.landing; landing != nil {
		landed, share = landing.messages, together(landing.shares)
	}
	unowned := int64(0)
	credits := make(map[*waitingMessage]int64)
	view.EachDeleteStep(func(step crdt.DeleteStep) bool {
		measurement, measured := step.Facts.(deletionMeasurement)
		if !measured {
			r.messages.unmeasured = true
			return false
		}
		if owner, owned := step.Owner.(*waitingMessage); owned {
			credits[owner] += measurement.growth
		} else if step.Owner == nil {
			unowned += measurement.growth
		}
		return true
	})
	if r.messages.unmeasured {
		return
	}
	for owner, credit := range credits {
		if !slices.Contains(landed, owner) {
			r.messages.growth -= credit
		}
	}
	r.messages.growth -= unowned
	_, continued, _ := r.framePart(r.messages.origin, view)
	var rest crdt.OwedPart
	if continued != nil {
		rest = view.FrameRest()
	}
	var deleted *crdt.IDSet
	for _, message := range r.messages.waiting {
		if message != continued && !anyArrived(view, message.ranges) && !anyArrived(view, message.deletes) {
			continue
		}
		if deleted == nil {
			deleted = committedDeletionIDs(view)
		}
		ranges := waitingRanges(view, message.ranges)
		deletes := guardedRangesOf(crdt.ExcludeIDSet(idsForRanges(message.deletes), deleted))
		targetArrived := len(withoutRanges(message.deletes, waitingRanges(view, message.deletes))) > 0
		after := *message
		after.ranges, after.deletes = ranges, deletes
		if message == continued {
			after.owed, after.owedDeletes = rangesOf(rest.Ranges), rangesOf(rest.Deletes)
		}
		if message.reached(after) && !targetArrived {
			continue
		}
		r.messages.noteFreed(*message, after)
		before := *message
		if message.size != nil {
			size := *message.size
			if slices.Contains(landed, message) {
				size.growth += r.messages.growth
				size = size.with(share)
			} else {
				size.growth += credits[message]
			}
			message.size = &size
		}
		message.ranges, message.deletes = ranges, deletes
		message.owed, message.owedDeletes = after.owed, after.owedDeletes
		entry := *message
		entry.before = &before
		r.messages.applied = append(r.messages.applied, entry)
	}
	var whole []*waitingMessage
	for _, message := range r.messages.waiting {
		if len(message.ranges) == 0 {
			whole = append(whole, message)
		}
	}
	r.messages.remove(whole)
}

func committedDeletionIDs(view *crdt.ApplyView) *crdt.IDSet {
	deleted := crdt.NewIDSet()
	view.EachDeleteStep(func(step crdt.DeleteStep) bool {
		for client, spans := range step.Ranges {
			for _, span := range spans {
				deleted.Add(client, span.Clock, span.Len)
			}
		}
		return true
	})
	view.EachCommittedDelete(func(item crdt.DeletedItem) bool {
		deleted.Add(item.ID.Client, item.ID.Clock, item.Len)
		return true
	})
	return deleted
}
