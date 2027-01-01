package docs

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode/utf16"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A person who types reaches the limit in the middle of a sentence. So an edit of at most
// maxTypedInsertBytes is saved until the text is typingHeadroomBytes past the limit.
const (
	maxHiddenInsertBytes = pmdoc.MaxDocumentBytes
	maxTypedInsertBytes  = 1 << 10
	typingHeadroomBytes  = 64 << 10
)

// A server of a build that cannot read a message's facts drops them when it splits the message's row,
// and the document then does not load. So this is off until no such server is left.
const recordNewMessageFacts = false

type messageSize struct{ growth, visible, hidden int64 }

type waitingMessage struct {
	version int64
	ranges  []guardedRange
	deletes []guardedRange
	held    []guardedRange
	size    *messageSize
	record  *messageRecord
	before  *waitingMessage
	// owed and owedDeletes can name more than is left. Read them through owes and owesDeletes.
	owed, owedDeletes []guardedRange
	answer            *owedAnswer
}

type guardedPart struct {
	update   []byte
	messages []waitingMessage
}

type messageAccounting struct {
	mu          sync.Mutex
	waiting     []*waitingMessage
	judged      *messageSize
	origin      any
	pageApplies *sync.Map
	checked     bool
	applied     []waitingMessage
	floor       int
	last        int
	content     int
	valid       bool
	known       bool
	growth      int64
	landing     *landingAccounting
	losses      landingLosses
	pending     *crdt.IDSet
	unmeasured  bool
	shrank      bool
	freed       bool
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
		r.messages.waiting = append(r.messages.waiting, &copy)
	}
}

func (r *roomRendering) settleArrival(note *commitNote, ranges, deletes []guardedRange) *messageRecord {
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
			r.messages.waiting = slices.DeleteFunc(r.messages.waiting, func(message *waitingMessage) bool { return message == arrival })
		}
		return nil
	}
	if arrival == nil {
		arrival = r.arrivedMessage(ranges, deletes, crdt.OwedPart{}, &size)
		r.messages.waiting = append(r.messages.waiting, arrival)
		if note != nil {
			note.arrival = arrival
		}
	}
	return arrival.record
}

func (r *roomRendering) dropRefused(items []crdt.ID) {
	from := refusedClocks(items)
	gone := refusedRanges(from)
	r.messages.mu.Lock()
	defer r.messages.mu.Unlock()
	r.messages.waiting = slices.DeleteFunc(r.messages.waiting, func(message *waitingMessage) bool {
		if anyRefused(from, message.ranges) {
			message.ranges = withoutRanges(message.ranges, gone)
		}
		return len(message.ranges) == 0
	})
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
	note.arrival = r.arrivedMessage(ranges, deleted, rest, &note.size)
	note.owing = note.arrival.unfinished()
	r.messages.waiting = append(r.messages.waiting, note.arrival)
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

type textLimitRefusal struct {
	text     int
	inserted insertedContent
}

// Error starts with the close reason. doc_refused_clients stores this text as the refusal's cause,
// and storedForSize tells a refusal for size from one of the schema by that first word.
func (r *textLimitRefusal) Error() string {
	return fmt.Sprintf("%s: the text was %d bytes, and the edit inserts %d bytes into it and %d that it does not show",
		contracts.DocumentTooLargeCloseReason, r.text, r.inserted.shown, r.inserted.hidden)
}

func storedForSize(cause string) bool {
	reason, _, _ := strings.Cut(cause, ":")
	return reason == contracts.DocumentTooLargeCloseReason
}

// textLimitRefusalIn is what a log names of err, whose own text lists each item of the edit.
func textLimitRefusalIn(err error) *textLimitRefusal {
	var refusal *textLimitRefusal
	if errors.As(err, &refusal) {
		return refusal
	}
	return nil
}

func refusalReason(admission *schemaAdmission, tooLarge bool) string {
	if tooLarge && admission != nil && admission.namesTooLarge {
		return contracts.DocumentTooLargeCloseReason
	}
	return contracts.DocumentUpdateRefusedCloseReason
}

func (r *roomRendering) refusedForSize(pairs [][2]uint64) bool {
	if r == nil {
		return false
	}
	return slices.ContainsFunc(pairs, func(pair [2]uint64) bool {
		_, refused := r.tooLarge.Load(crdt.ClientID(pair[0]))
		return refused
	})
}

func (r *roomRendering) noteRefusedForSize(clients []crdt.ClientID) {
	for _, client := range clients {
		r.tooLarge.Store(client, struct{}{})
	}
}

func pageUpdateCheck(membership func(any, *crdt.ApplyView) error, judge *roomRendering) func(any, *crdt.ApplyView) error {
	return func(origin any, view *crdt.ApplyView) error {
		judge.messages.origin = origin
		if !view.Drained() {
			judge.messages.checked, judge.messages.judged, judge.messages.landing = false, nil, nil
		}
		if err := membership(origin, view); err != nil {
			return err
		}
		if view.Drained() {
			return nil
		}
		return judge.judgeText(view, isGuardedLanding(origin))
	}
}

func textJudge(fragment *crdt.YXmlFragment) *roomRendering {
	return &roomRendering{fragment: fragment, paths: &renderPathCounts{}, recordsFacts: true}
}

func measuredTextJudge(doc *crdt.Doc, fragment *crdt.YXmlFragment) *roomRendering {
	doc.SetCommitFacts(true)
	judge := textJudge(fragment)
	judge.installDeleteOwners(doc)
	doc.View(judge.noteText)
	return judge
}

func (r *roomRendering) textBytes() int {
	if r.rendering != nil {
		return len(r.rendering.markdown)
	}
	if r.limit != nil {
		return max(r.limit.size, r.messages.floor)
	}
	return 0
}

func (r *roomRendering) judgeText(view *crdt.ApplyView, landing bool) error {
	r.messages.judged = nil
	r.messages.checked = true
	if landing {
		return r.judgeMessages(view)
	}
	r.messages.pending = nil
	if r.frameWillWait(view) {
		r.messages.pending = crdt.NewIDSet()
		view.EachPendingDelete(func(id crdt.ID, length uint64) bool {
			r.messages.pending.Add(id.Client, id.Clock, length)
			return true
		})
	}
	part, message, staged := r.framePart(r.messages.origin, view)
	var err error
	if message != nil {
		err = r.judgePart(view, message)
	} else {
		err = r.judgeArrival(view)
	}
	if err == nil && staged {
		err = r.fitsOwed(r.messages.origin, view, part, message)
	}
	if err != nil {
		r.messages.checked = false
	}
	return err
}

func (r *roomRendering) judgeArrival(view *crdt.ApplyView) error {
	before := r.textBytes()
	inserted, measured := r.countInserted(view)
	facts := &messageSize{visible: int64(inserted.shown), hidden: int64(inserted.hidden)}
	r.messages.judged = facts
	switch {
	case inserted.hidden > maxHiddenInsertBytes:
	case inserted.shown == 0,
		before+inserted.shown <= pmdoc.MaxDocumentBytes,
		before < pmdoc.MaxDocumentBytes+typingHeadroomBytes && inserted.shown <= maxTypedInsertBytes:
		return nil
	default:
		if measured == nil {
			share := together(r.measureInserted(view))
			measured = &share
		}
		facts.visible, facts.hidden = int64(measured.visible), int64(measured.hidden())
		if measured.hidden() <= maxHiddenInsertBytes &&
			(measured.visible == 0 ||
				before < pmdoc.MaxDocumentBytes+typingHeadroomBytes && measured.visible <= maxTypedInsertBytes ||
				r.textAfter(view, nil) <= max(pmdoc.MaxDocumentBytes, before)) {
			return nil
		}
	}
	r.messages.judged = nil
	r.messages.checked = false
	var items []crdt.ID
	view.EachInserted(func(item crdt.InsertedItem) bool {
		items = append(items, item.ID)
		return true
	})
	if len(items) == 0 {
		return nil
	}
	return &crdt.RefusedItemsError{Items: items, Cause: &textLimitRefusal{text: before, inserted: inserted}}
}

func (r *roomRendering) frameWillWait(view *crdt.ApplyView) bool {
	if r.instance == nil {
		return false
	}
	resyncs := &r.instance.resyncs
	resyncs.mu.Lock()
	defer resyncs.mu.Unlock()
	frame := resyncs.frames[r.messages.origin]
	if frame == nil {
		return false
	}
	for client, end := range frame.reach {
		if end > view.Clock(client) {
			return true
		}
	}
	return false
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

// rangesIn reports whether held, the ranges of a set in order (guardedRangesOf), has some of ranges and
// all of them. It allocates nothing, since a landing and an arrival ask it for every waiting message.
func rangesIn(held, ranges []guardedRange) (some, all bool) {
	all = true
	for _, span := range ranges {
		end := span.clock + span.length
		at := sort.Search(len(held), func(at int) bool {
			return held[at].client > span.client || held[at].client == span.client && held[at].clock+held[at].length > span.clock
		})
		meets := at < len(held) && held[at].client == span.client && held[at].clock < end
		some = some || meets
		all = all && meets && held[at].clock <= span.clock && end <= held[at].clock+held[at].length
	}
	return some, all
}

func insertedIDsOf(view *crdt.ApplyView) *crdt.IDSet {
	ids := crdt.NewIDSet()
	view.EachInserted(func(item crdt.InsertedItem) bool {
		ids.Add(item.ID.Client, item.ID.Clock, insertedLength(item))
		return true
	})
	return ids
}

// compareArrival orders messages by the versions of their first rows. A message that no row holds yet
// has version 0 and is the newest.
func compareArrival(a, b int64) int { return cmp.Compare(uint64(a-1), uint64(b-1)) }

// waitingInOrder is the messages that wait, oldest first. The caller holds the messages' lock.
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
		hidden := int64(0)
		for _, message := range messages {
			if message.size != nil {
				hidden = max(hidden, message.size.hidden)
			}
		}
		if r.textBytes()+measured.visible > pmdoc.MaxDocumentBytes || hidden+int64(measured.hidden()) > maxHiddenInsertBytes {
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
	return r.measureInsertedWithout(view, pending)
}

func (r *roomRendering) acceptLanding(messages []*waitingMessage, landing *insertedIDs) {
	r.messages.landing = &landingAccounting{messages: messages, shares: landing.clients}
}

type deletionMeasurement struct {
	growth int64
}

type beforeDeletion struct {
	text    *measuredText
	changed noteScratch
}

type arrivingDeletion struct{}

func (r *roomRendering) installDeleteOwners(doc *crdt.Doc) {
	doc.SetDeleteOwners(r.deleteOwners, r.beforeDeletion, r.afterDeletion)
}

func (r *roomRendering) deleteOwners(origin any) []crdt.DeleteOwner {
	switch origin.(type) {
	case *remoteUpdateOrigin, *restoredDeletion:
		return nil
	}
	r.messages.mu.Lock()
	defer r.messages.mu.Unlock()
	var deleting []*waitingMessage
	for _, message := range r.messages.waiting {
		if len(message.deletes) > 0 {
			deleting = append(deleting, message)
		}
	}
	slices.SortStableFunc(deleting, func(a, b *waitingMessage) int {
		return compareArrival(a.record.version.Load(), b.record.version.Load())
	})
	var owners []crdt.DeleteOwner
	for _, message := range deleting {
		owners = append(owners, crdt.DeleteOwner{ID: message, Ranges: rangesForIDs(idsForRanges(message.deletes))})
	}
	if r.messages.pageApplies != nil {
		if raw, listed := r.messages.pageApplies.Load(origin); listed {
			if update, bytes := raw.([]byte); bytes {
				content, err := crdt.ContentIDsFromUpdateV1(update)
				if err != nil {
					panic(err)
				}
				if !content.Deletes.IsEmpty() {
					owners = append(owners, crdt.DeleteOwner{ID: arrivingDeletion{}, Ranges: rangesForIDs(content.Deletes)})
				}
			}
		}
	}
	return owners
}

func (r *roomRendering) measuredBefore() *measuredText {
	if r.rendering == nil {
		return r.limit
	}
	m := &measuredText{size: len(r.rendering.markdown), rendering: r.rendering, blocks: make([]crdt.SharedType, len(r.blocks))}
	for index, block := range r.blocks {
		m.blocks[index] = block.node
	}
	return m
}

func (r *roomRendering) beforeDeletion(view *crdt.ApplyView, _ crdt.DeleteStep) any {
	var changed noteScratch
	inFragment := false
	view.EachStepItem(func(item crdt.DeletedItem) bool {
		if item.Parent == nil {
			return true
		}
		block, under := changed.topLevelBlock(r.fragment, item.Parent)
		if !under {
			return true
		}
		inFragment = true
		if block != nil {
			if changed.changed == nil {
				changed.changed = make(map[crdt.SharedType]struct{})
			}
			changed.changed[block] = struct{}{}
		}
		return true
	})
	if !inFragment {
		return beforeDeletion{}
	}
	before, read := r.measuredBefore().after(view, r.fragment, nil)
	r.paths.limitBlocks.Add(uint64(read))
	return beforeDeletion{text: before, changed: changed}
}

func (r *roomRendering) afterDeletion(view *crdt.ApplyView, step crdt.DeleteStep) any {
	before := step.Facts.(beforeDeletion)
	if before.text == nil {
		return deletionMeasurement{}
	}
	after, read := before.text.afterChanges(view, r.fragment, nil, &before.changed)
	r.paths.limitBlocks.Add(uint64(read))
	return deletionMeasurement{growth: int64(after.size - before.text.size)}
}

func (r *roomRendering) judgeMessage(view *crdt.ApplyView, ids *crdt.IDSet, messages []*waitingMessage) error {
	landing := r.measureLanding(view, messages)
	measured := together(landing.clients)
	size := messageSize{visible: int64(measured.visible), hidden: int64(measured.hidden())}
	text := int64(r.textBytes())
	prior := text
	for _, message := range messages {
		if message.size == nil {
			r.acceptLanding(messages, landing)
			return nil
		}
		prior -= message.size.growth
		size.visible += message.size.visible
		size.hidden += message.size.hidden
	}
	if size.hidden <= maxHiddenInsertBytes &&
		(size.visible == 0 || text+int64(measured.visible) <= pmdoc.MaxDocumentBytes ||
			size.visible <= maxTypedInsertBytes && prior < pmdoc.MaxDocumentBytes+typingHeadroomBytes ||
			int64(r.textAfter(view, landing.gone)-landing.withheld) <= max(pmdoc.MaxDocumentBytes, prior)) {
		r.acceptLanding(messages, landing)
		return nil
	}
	r.messages.checked = false
	var refused []crdt.ID
	for _, span := range guardedRangesOf(ids) {
		refused = append(refused, crdt.ID{Client: span.client, Clock: span.clock})
	}
	return &crdt.RefusedItemsError{Items: refused, Cause: &textLimitRefusal{
		text: int(text), inserted: insertedContent{shown: int(size.visible), hidden: int(size.hidden)},
	}}
}

func insertedLength(item crdt.InsertedItem) uint64 {
	if content, ok := item.Content.(crdt.Content); ok {
		return content.Len()
	}
	return uint64(max(1, len(item.Values)))
}

// The check runs before the apply commits, and a refusal must leave the room's rendering and
// block ids as they are. So this measures beside them and changes neither.
func (r *roomRendering) textAfter(view *crdt.ApplyView, gone map[crdt.SharedType]struct{}) int {
	r.paths.limitBlocks.Add(uint64(r.fragment.Len()))
	before := r.measuredBefore()
	after, _ := before.after(view, r.fragment, gone)
	if r.rendering == nil {
		return r.textBytes() + after.size - before.size
	}
	if len(after.broken) > 0 {
		deleted := 0
		var scratch noteScratch
		view.EachDeleted(func(item crdt.DeletedItem) bool {
			if !item.Inserted {
				deleted += r.shownItemBytes(&scratch, item.Parent, item.Key, item.Content, item.Type)
			}
			return true
		})
		return max(after.size, before.size+r.countShown(view)-deleted)
	}
	return after.size
}

func (r *roomRendering) noteText(view *crdt.ApplyView) {
	before, content, valid, known := r.messages.last, r.messages.content, r.messages.valid, r.messages.known
	measured := 0
	switch {
	case r.rendering != nil:
		r.limit = nil
	case r.limit == nil:
		r.limit, measured = measureText(view, r.fragment), r.fragment.Len()
	default:
		r.limit, measured = r.limit.after(view, r.fragment, nil)
	}
	renders := r.rendering != nil || len(r.limit.broken) == 0 && r.limit.rendering != nil
	after := 0
	if r.rendering != nil {
		after = len(r.rendering.markdown)
	} else {
		after = r.limit.size
	}
	inserted := 0
	if known && !(valid && renders) {
		inserted, r.messages.growth = r.committedBytes(view)
	}
	switch {
	case renders:
		r.messages.floor = 0
	case !known:
		r.messages.floor = after
	case valid:
		r.messages.floor = before + inserted
	default:
		r.messages.floor += inserted
	}
	if known {
		switch {
		case valid && renders:
			r.messages.growth = int64(after - before)
		case !valid:
			r.messages.growth = int64(after - content)
		default:
			r.messages.growth = max(r.messages.growth, int64(after-before))
		}
		r.noteMessages(view)
	}
	r.messages.last, r.messages.content = r.textBytes(), after
	r.messages.valid, r.messages.known = renders, true
	r.messages.checked, r.messages.landing = false, nil
	r.paths.limitBlocks.Add(uint64(measured))
}

func (r *roomRendering) committedBytes(view *crdt.ApplyView) (inserted int, growth int64) {
	var scratch noteScratch
	view.EachCommittedInsert(func(item crdt.CommittedInsert) bool {
		inserted += insertedBytes(item.InsertedItem)
		growth += int64(r.shownItemBytes(&scratch, item.Parent, item.Key, item.Content, item.Type))
		return true
	})
	view.EachCommittedDelete(func(item crdt.DeletedItem) bool {
		growth -= int64(r.shownItemBytes(&scratch, item.Parent, item.Key, item.Content, item.Type))
		return true
	})
	return inserted, growth
}

func (r *roomRendering) shownItemBytes(scratch *noteScratch, parent crdt.SharedType, key string, content any, kind crdt.SharedType) int {
	if parent == nil {
		return 0
	}
	if _, visible := scratch.topLevelBlock(r.fragment, parent); !visible {
		return 0
	}
	if kind != nil {
		return 1
	}
	if wrapped, ok := content.(crdt.Content); ok {
		if key == "" {
			return shownContentBytes(wrapped)
		}
		return 0
	}
	if element, ok := parent.(*crdt.YXmlElement); ok {
		return shownAttributeBytes(element.NodeName, key, content)
	}
	return 0
}

func utf16Bytes(text string, offset, length uint64) int {
	if offset == 0 && length >= uint64(len(text)) {
		return len(text)
	}
	clocks := utf16.Encode([]rune(text))
	start := min(offset, uint64(len(clocks)))
	end := min(start+length, uint64(len(clocks)))
	return len(string(utf16.Decode(clocks[start:end])))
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
	deleted := committedDeletionIDs(view)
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
	for _, message := range r.messages.waiting {
		// Each of very many messages can land in a commit of its own, so the ones that this commit does
		// not reach must cost next to nothing.
		if message != continued && !anyArrived(view, message.ranges) && !anyArrived(view, message.deletes) {
			continue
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
				size.visible += int64(share.visible)
				size.hidden += int64(share.hidden())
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
	r.messages.waiting = slices.DeleteFunc(r.messages.waiting, func(message *waitingMessage) bool {
		return len(message.ranges) == 0
	})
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

type measuredText struct {
	size      int
	rendering *layoutRendering
	blocks    []crdt.SharedType
	broken    map[crdt.SharedType]int
}

func (m *measuredText) sized() *measuredText {
	if m.rendering != nil {
		m.size = len(m.rendering.markdown)
	}
	for _, text := range m.broken {
		m.size += text
	}
	return m
}

func measureText(view *crdt.ApplyView, fragment *crdt.YXmlFragment) *measuredText {
	m := &measuredText{broken: make(map[crdt.SharedType]int)}
	var children []crdt.SharedType
	fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
		block, _ := child.(crdt.SharedType)
		children = append(children, block)
		return true
	})
	if tree, err := pmdoc.ReadInView(view, fragment); err == nil {
		if m.rendering = renderMeasured(tree); m.rendering != nil {
			m.blocks = children
			return m.sized()
		}
	}
	rendered := &pmdoc.Node{Type: "doc"}
	for _, block := range children {
		if tree := renderableBlock(view, block); tree != nil {
			m.blocks = append(m.blocks, block)
			rendered.Children = append(rendered.Children, tree)
		} else {
			m.broken[block] = brokenBytes(view, block)
		}
	}
	if len(m.blocks) > 0 {
		m.rendering = renderMeasured(rendered)
	}
	if m.rendering == nil {
		for _, block := range m.blocks {
			m.broken[block] = brokenBytes(view, block)
		}
		m.blocks = nil
	}
	return m.sized()
}

// after is m once the apply that view shows has changed the document, without the blocks in gone,
// and how many blocks it read.
func (m *measuredText) after(view *crdt.ApplyView, fragment *crdt.YXmlFragment, gone map[crdt.SharedType]struct{}) (*measuredText, int) {
	var scratch noteScratch
	if _, inFragment := scratch.noteChanged(view, fragment); !inFragment {
		return m, 0
	}
	return m.afterChanges(view, fragment, gone, &scratch)
}

func (m *measuredText) afterChanges(view *crdt.ApplyView, fragment *crdt.YXmlFragment, gone map[crdt.SharedType]struct{}, scratch *noteScratch) (*measuredText, int) {
	if m.rendering == nil {
		return measureText(view, fragment), fragment.Len()
	}
	place := make(map[crdt.SharedType]int, len(m.blocks))
	for index, block := range m.blocks {
		place[block] = index
	}
	next := &measuredText{broken: make(map[crdt.SharedType]int)}
	trees := make(map[crdt.SharedType]*pmdoc.Node)
	var runs []pmdoc.BlockRun
	taken, read := 0, 0
	takeThrough := func(end int) {
		if end > taken {
			runs = pmdoc.AppendBlockRun(runs, pmdoc.BlockDeleted, end-taken)
			taken = end
		}
	}
	fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
		block, _ := child.(crdt.SharedType)
		if _, absent := gone[block]; absent {
			return true
		}
		_, changed := scratch.changed[block]
		at, rendered := place[block]
		if text, broken := m.broken[block]; broken && !changed {
			next.broken[block] = text
			return true
		}
		if changed || !rendered {
			read++
			tree := renderableBlock(view, block)
			if tree == nil {
				next.broken[block] = brokenBytes(view, block)
				return true
			}
			trees[block] = tree
		}
		edit := pmdoc.BlockInserted
		if rendered && at >= taken {
			takeThrough(at)
			taken = at + 1
			edit = pmdoc.BlockKept
			if changed {
				edit = pmdoc.BlockChanged
			}
		}
		runs = pmdoc.AppendBlockRun(runs, edit, 1)
		next.blocks = append(next.blocks, block)
		return true
	})
	takeThrough(len(m.blocks))
	markdown, offsets, layout, spliced := m.rendering.layout.Splice(m.rendering.markdown, m.rendering.offsets, runs, func(index int) (*pmdoc.Node, error) {
		if index < 0 || index >= len(next.blocks) {
			return nil, pmdoc.ErrSchema
		}
		if tree := trees[next.blocks[index]]; tree != nil {
			return tree, nil
		}
		element, _ := next.blocks[index].(*crdt.YXmlElement)
		return pmdoc.ReadBlockForRenderingInView(view, element)
	})
	if !spliced {
		return measureText(view, fragment), fragment.Len()
	}
	next.rendering = layoutRenderingWith(markdown, offsets, layout)
	return next.sized(), read
}

func renderMeasured(tree *pmdoc.Node) *layoutRendering {
	markdown, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		return nil
	}
	return layoutRenderingWith(markdown, offsets, layout)
}

func renderableBlock(view *crdt.ApplyView, block crdt.SharedType) *pmdoc.Node {
	element, ok := block.(*crdt.YXmlElement)
	if !ok {
		return nil
	}
	tree, err := pmdoc.ReadBlockForRenderingInView(view, element)
	if err != nil {
		return nil
	}
	if _, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{tree}}); err != nil {
		return nil
	}
	return tree
}

func brokenBytes(view *crdt.ApplyView, block crdt.SharedType) int {
	return measureBlock(view, block, nil) + len("\n\n")
}

type insertedContent struct {
	shown, hidden int
}

func (r *roomRendering) countInserted(view *crdt.ApplyView) (insertedContent, *insertedShare) {
	var reach resyncReach
	if r.instance != nil {
		resyncs := &r.instance.resyncs
		resyncs.mu.Lock()
		if frame := resyncs.frames[r.messages.origin]; frame != nil {
			reach = frame.reach
		}
		resyncs.mu.Unlock()
	}
	var ends crdt.StateVector
	if len(reach) > 0 {
		ends = make(crdt.StateVector, len(reach))
	}
	var inserted insertedContent
	all := 0
	view.EachInserted(func(item crdt.InsertedItem) bool {
		r.paths.limitItems.Add(1)
		all += insertedBytes(item)
		if ends != nil {
			ends[item.ID.Client] = max(ends[item.ID.Client], item.ID.Clock+insertedLength(item))
		}
		return true
	})
	inserted.shown = r.countShown(view)
	waiting := false
	if all > 0 {
		for client, end := range reach {
			if end > ends[client] {
				waiting = true
				break
			}
		}
	}
	if all > maxHiddenInsertBytes || waiting {
		measured := together(r.measureInserted(view))
		inserted.shown, inserted.hidden = measured.visible, measured.hidden()
		return inserted, &measured
	}
	return inserted, nil
}

// countShown costs what the edit costs, so it runs on every edit. It counts too much where the
// inserted content is deleted again or is under an attribute, which measureInserted corrects.
func (r *roomRendering) countShown(view *crdt.ApplyView) int {
	shown := 0
	var scratch noteScratch
	seen := make(map[crdt.SharedType]bool)
	parents := view.ChangedTypes()
	for at := 0; at < len(parents); at++ {
		parent := parents[at]
		if seen[parent] {
			continue
		}
		seen[parent] = true
		if _, under := scratch.topLevelBlock(r.fragment, parent); !under {
			continue
		}
		for _, item := range view.Inserted(parent) {
			content, wrapped := item.Content.(crdt.Content)
			element, attribute := parent.(*crdt.YXmlElement)
			if arrivesDeleted(view, parent, item) {
				continue
			}
			switch {
			case item.Type != nil:
				shown++
				parents = append(parents, item.Type)
			case wrapped && item.Key == "":
				shown += shownContentBytes(content)
			case !wrapped && attribute:
				shown += shownAttributeBytes(element.NodeName, item.Key, item.Content)
			}
		}
	}
	return shown
}

// insertedShare is what one client inserted: the bytes a reader sees, the bytes of the content that
// puts them there, and the bytes of all of it. A bold run is its characters to a reader, and its
// characters and its whole mark as content.
type insertedShare struct {
	visible, shown, all int
}

func (s insertedShare) hidden() int { return s.all - s.shown }

func together(clients map[crdt.ClientID]insertedShare) insertedShare {
	var total insertedShare
	for _, share := range clients {
		total.visible += share.visible
		total.shown += share.shown
		total.all += share.all
	}
	return total
}

type insertedIDs struct {
	content  *crdt.IDSet
	types    map[crdt.SharedType]crdt.ID
	clients  map[crdt.ClientID]insertedShare
	pending  *crdt.IDSet
	gone     map[crdt.SharedType]struct{}
	withheld int
}

func (e *insertedIDs) deletes(id crdt.ID) bool { return e.pending != nil && e.pending.HasID(id) }

func (e *insertedIDs) add(client crdt.ClientID, visible, shown int) {
	share := e.clients[client]
	share.visible += visible
	share.shown += shown
	e.clients[client] = share
}

// measureInserted reads the changed blocks from the document down, so content that arrives deleted
// or is no child of the text shows nothing. It costs the size of those blocks, so only an edit that
// may be refused pays for it.
func (r *roomRendering) measureInserted(view *crdt.ApplyView) map[crdt.ClientID]insertedShare {
	return r.measureInsertedWithout(view, nil).clients
}

func (r *roomRendering) measureInsertedWithout(view *crdt.ApplyView, pending *crdt.IDSet) *insertedIDs {
	edit := &insertedIDs{
		content: crdt.NewIDSet(),
		types:   make(map[crdt.SharedType]crdt.ID),
		clients: make(map[crdt.ClientID]insertedShare),
		pending: pending,
		gone:    make(map[crdt.SharedType]struct{}),
	}
	view.EachInserted(func(item crdt.InsertedItem) bool {
		share := edit.clients[item.ID.Client]
		share.all += insertedBytes(item)
		edit.clients[item.ID.Client] = share
		if item.Type != nil {
			edit.types[item.Type] = item.ID
		} else if content, wrapped := item.Content.(crdt.Content); wrapped {
			edit.content.Add(item.ID.Client, item.ID.Clock, content.Len())
		}
		return true
	})
	var scratch noteScratch
	scratch.noteChanged(view, r.fragment)
	for block := range edit.types {
		if block.Parent() == r.fragment {
			scratch.changed[block] = struct{}{}
		}
	}
	for block := range scratch.changed {
		if view.Deleted(block) {
			continue
		}
		if id, added := edit.types[block]; added && edit.deletes(id) {
			edit.gone[block] = struct{}{}
			continue
		}
		r.paths.limitBlocks.Add(1)
		measureBlock(view, block, edit)
	}
	return edit
}

// measureBlock is the text that a block holds. It adds what of it edit inserted to edit's clients.
func measureBlock(view *crdt.ApplyView, block crdt.SharedType, edit *insertedIDs) int {
	text := 0
	pending := []crdt.SharedType{block}
	for len(pending) > 0 {
		last := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if edit != nil {
			if id, added := edit.types[last]; added {
				if edit.deletes(id) {
					edit.withheld += measureBlock(view, last, nil)
					continue
				}
				edit.add(id.Client, 1, 1)
			}
		}
		switch node := last.(type) {
		case *crdt.YXmlElement:
			text += measureAttributes(view, node, edit)
			node.EachChild(func(_ int, child crdt.XMLNode) bool {
				if shared, ok := child.(crdt.SharedType); ok {
					pending = append(pending, shared)
				}
				return true
			})
		case *crdt.YXmlText:
			text += measureRuns(node, edit)
		}
	}
	return text
}

func measureAttributes(view *crdt.ApplyView, node *crdt.YXmlElement, edit *insertedIDs) int {
	written := make(map[string]crdt.ClientID)
	if edit != nil {
		for _, item := range view.Inserted(node) {
			if item.Type == nil && item.Key != "" && !arrivesDeleted(view, node, item) && !edit.deletes(item.ID) {
				written[item.Key] = item.ID.Client
			}
		}
	}
	text := 0
	for key, value := range view.XMLAttributes(node) {
		size := shownAttributeBytes(node.NodeName, key, value)
		if size == 0 {
			continue
		}
		if held, ok := value.(string); ok {
			text += len(held)
		}
		if client, ok := written[key]; ok {
			edit.add(client, size, len(key)+jsonBytes(value))
		}
	}
	return text
}

type waitingMark struct {
	client         crdt.ClientID
	visible, shown int
}

// A mark shows only around text. So a mark counts once text follows it, and its end counts where
// the mark did.
func measureRuns(node *crdt.YXmlText, edit *insertedIDs) int {
	text := 0
	waiting := make(map[string]waitingMark)
	around := make(map[string]bool)
	node.EachTextItem(func(item crdt.TextItem) bool {
		if item.Deleted {
			return true
		}
		inserted := edit != nil && edit.content.HasID(item.ID)
		if inserted && edit.pending != nil {
			withheld := 0
			whole := false
			if value, ok := item.Content.(*crdt.ContentString); ok {
				ids := crdt.NewIDSet()
				ids.Add(item.ID.Client, item.ID.Clock, item.Content.Len())
				for _, span := range crdt.IntersectIDSets(ids, edit.pending).Ranges(item.ID.Client) {
					withheld += utf16Bytes(value.Str, span.Clock-item.ID.Clock, span.Len)
				}
				whole = withheld == len(value.Str)
			} else if edit.deletes(item.ID) {
				withheld, whole = shownContentBytes(item.Content), true
			}
			edit.withheld += withheld
			if whole {
				return true
			}
			if withheld > 0 {
				edit.add(item.ID.Client, -withheld, -withheld)
			}
		}
		if format, ok := item.Content.(*crdt.ContentFormat); ok {
			if format.Val == nil && inserted && around[format.Key] {
				edit.add(item.ID.Client, 0, len(format.Key)+jsonBytes(nil))
			}
			delete(waiting, format.Key)
			delete(around, format.Key)
			if visible := shownMarkBytes(format.Key, format.Val); format.Val != nil && visible > 0 {
				mark := waitingMark{}
				if inserted {
					mark = waitingMark{client: item.ID.Client, visible: visible,
						shown: len(format.Key) + jsonBytes(format.Val) - unshownFieldBytes(format.Key, format.Val)}
				}
				waiting[format.Key] = mark
			}
			return true
		}
		size := shownContentBytes(item.Content)
		if size == 0 {
			return true
		}
		text += size
		if inserted {
			edit.add(item.ID.Client, size, size)
		}
		for key, mark := range waiting {
			if mark.shown > 0 {
				edit.add(mark.client, mark.visible, mark.shown)
			}
			around[key] = true
			delete(waiting, key)
		}
		return true
	})
	return text
}

func shownContentBytes(content crdt.Content) int {
	switch content := content.(type) {
	case *crdt.ContentString:
		return len(content.Str)
	case *crdt.ContentFormat:
		return shownMarkBytes(content.Key, content.Val)
	case *crdt.ContentEmbed:
		text, _ := content.Val.(string)
		return len(text)
	}
	return 0
}

var shownMarks = map[string][]string{
	"link": {"href", "title"}, "strong": nil, "emphasis": nil, "strike_through": nil, "inlineCode": nil,
}

var shownAttributes = map[string][]string{
	"code_block":          {"language"},
	"image":               {"src", "alt", "title"},
	"html":                {"value"},
	"footnote_definition": {"label"},
	"footnote_reference":  {"label"},
}

// y-prosemirror writes a mark that overlaps another of its type as the type, "--" and a digest.
func markType(mark string) string {
	typ, _, _ := strings.Cut(mark, "--")
	return typ
}

func shownMarkBytes(mark string, value any) int {
	typ := markType(mark)
	fields, shown := shownMarks[typ]
	if !shown {
		return 0
	}
	size := len(typ)
	held, _ := value.(map[string]any)
	for _, field := range fields {
		if text, ok := held[field].(string); ok {
			size += len(text)
		}
	}
	return size
}

func unshownFieldBytes(mark string, value any) int {
	size := 0
	held, _ := value.(map[string]any)
	for field, content := range held {
		if _, text := content.(string); !text || !slices.Contains(shownMarks[markType(mark)], field) {
			size += len(field) + jsonBytes(content)
		}
	}
	return size
}

func shownAttributeBytes(node, key string, value any) int {
	if declared, typed := pmdoc.BlockTypeAttributes(node); typed {
		_, known := declared.Lookup(key)
		server := slices.Contains(pmdoc.ServerAttributes(node), key) && !slices.Contains(pmdoc.ServerAttributesInMarkdown(node), key)
		if key != pmdoc.BlockIDAttr && !known || server {
			return 0
		}
		return len(key) + jsonBytes(value)
	}
	text, ok := value.(string)
	if !ok || !slices.Contains(shownAttributes[node], key) {
		return 0
	}
	return len(text)
}

func insertedBytes(item crdt.InsertedItem) int {
	size := len(item.Key)
	switch content := item.Content.(type) {
	case *crdt.ContentDeleted:
		return 0
	case *crdt.ContentString:
		return size + len(content.Str)
	case *crdt.ContentFormat:
		return size + len(content.Key) + jsonBytes(content.Val)
	case *crdt.ContentEmbed:
		if text, ok := content.Val.(string); ok {
			return size + len(text)
		}
		return size + jsonBytes(content.Val)
	case *crdt.ContentBinary:
		return size + len(content.Data)
	case *crdt.ContentAny:
		return size + jsonValuesBytes(content.Vals)
	case *crdt.ContentJSON:
		return size + jsonValuesBytes(content.Vals)
	}
	if _, wrapped := item.Content.(crdt.Content); wrapped || item.Type != nil {
		return size + 1
	}
	if len(item.Values) == 0 {
		return size + jsonBytes(item.Content)
	}
	return size + jsonValuesBytes(item.Values)
}

func jsonValuesBytes(values []any) int {
	size := 0
	for _, value := range values {
		size += jsonBytes(value)
	}
	return size
}

type byteCount int

func (c *byteCount) Write(written []byte) (int, error) {
	*c += byteCount(len(written))
	return len(written), nil
}

// jsonBytes walks a list or an object itself, because one value that JSON cannot write, such as
// NaN, fails the encoding of everything around it.
func jsonBytes(value any) int {
	switch value := value.(type) {
	case []any:
		size := len("[]") + max(0, len(value)-1)
		for _, item := range value {
			size += jsonBytes(item)
		}
		return size
	case map[string]any:
		size := len("{}") + max(0, len(value)-1)
		for key, item := range value {
			size += jsonBytes(key) + len(":") + jsonBytes(item)
		}
		return size
	}
	var size byteCount
	encoder := json.NewEncoder(&size)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return max(1, len(fmt.Sprint(value)))
	}
	return int(size) - len("\n")
}
