package docs

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	maxOwedCells = 1 << 20
	maxOwedBytes = 64 << 20
)

const (
	owedRangeBytes    = 80
	owedDeletionBytes = 64
)

type owedCost struct{ cells, bytes int64 }

var owedPast = owedCost{cells: maxOwedCells + 1, bytes: maxOwedBytes + 1}

func owedCostOf(ranges, deletes int) owedCost {
	if ranges == 0 {
		return owedCost{}
	}
	if ranges < 0 || ranges > maxOwedCells || deletes < 0 || deletes > maxOwedCells {
		return owedPast
	}
	return owedCost{
		cells: 1 + int64(ranges) + int64(deletes),
		bytes: int64(ranges) * (owedRangeBytes + owedDeletionBytes*int64(deletes)),
	}
}

func (c owedCost) plus(other owedCost) owedCost {
	if !c.fits() || !other.fits() {
		return owedPast
	}
	return owedCost{cells: c.cells + other.cells, bytes: c.bytes + other.bytes}
}

func (c owedCost) fits() bool {
	return c.cells >= 0 && c.cells <= maxOwedCells && c.bytes >= 0 && c.bytes <= maxOwedBytes
}

func (c owedCost) charge() int64 { return 4*c.cells + c.bytes/32 }

func owedCostSQL(where string) string {
	return fmt.Sprintf(`
		select coalesce(sum(1 + o.ranges + o.deletes), 0)::bigint as cells,
			coalesce(sum(o.ranges * (%d + %d * o.deletes)), 0)::bigint as bytes
		from (
			select count(*) as ranges, max(coalesce(jsonb_array_length(waiting_deletes), 0)) as deletes
			from doc_guarded_ranges
			where artifact_id = $1::uuid and owed %s
			group by coalesce(original, version)
		) o`, owedRangeBytes, owedDeletionBytes, where)
}

var (
	errOwedBudget   = fmt.Errorf("the document has no space to know another part that its sender keeps: %w", crdt.ErrPendingCap)
	errOwedUnstored = fmt.Errorf("this server stores no part of a message whose rest its sender keeps: %w", crdt.ErrPendingCap)
)

func commonRanges(ranges, others []guardedRange) []guardedRange {
	return guardedRangesOf(crdt.IntersectIDSets(idsForRanges(ranges), idsForRanges(others)))
}

func rangesOf(clocks map[crdt.ClientID][]crdt.ClockRange) []guardedRange {
	ids := crdt.NewIDSet()
	for client, spans := range clocks {
		for _, span := range spans {
			ids.Add(client, span.Clock, span.Len)
		}
	}
	return guardedRangesOf(ids)
}

func (m waitingMessage) owes() []guardedRange {
	if len(m.owed) == 0 {
		return nil
	}
	return commonRanges(m.owed, m.ranges)
}

func (m waitingMessage) owesDeletes() []guardedRange {
	if len(m.owedDeletes) == 0 {
		return nil
	}
	return commonRanges(m.owedDeletes, m.deletes)
}

func (m waitingMessage) unfinished() bool { return len(m.owes()) > 0 || len(m.owesDeletes()) > 0 }

func (m waitingMessage) owedCost() owedCost {
	owes := m.owes()
	if len(owes) == 0 {
		return owedCost{}
	}
	deletes, _ := m.deletionStates()
	return owedCostOf(len(owes), len(deletes))
}

const (
	deletionWaits = 0
	deletionHeld  = 1
	deletionOwed  = 2
)

func (m waitingMessage) deletionStates() (deletes []guardedRange, states []int64) {
	owed := m.owesDeletes()
	held := withoutRanges(heldDeletes(m.deletes, m.held), owed)
	waits := withoutRanges(m.deletes, slices.Concat(held, owed))
	deletes = slices.Concat(waits, held, owed)
	states = make([]int64, len(deletes))
	for index := range held {
		states[len(waits)+index] = deletionHeld
	}
	for index := range owed {
		states[len(waits)+len(held)+index] = deletionOwed
	}
	return deletes, states
}

func (r *roomRendering) replayInStages(doc *crdt.Doc) {
	doc.SetStagedReplay(r.owedParts)
	doc.SetGuardedRetry(r.retryGuarded)
}

type owedAnswer struct {
	lists [4][]guardedRange
	part  crdt.OwedPart
}

func (m *waitingMessage) owedPart() crdt.OwedPart {
	lists := [4][]guardedRange{m.ranges, m.owed, m.deletes, m.owedDeletes}
	same := func(a, b []guardedRange) bool {
		return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
	}
	if m.answer == nil || !slices.EqualFunc(m.answer.lists[:], lists[:], same) {
		m.answer = &owedAnswer{lists: lists, part: crdt.OwedPart{
			Ranges:  rangesForIDs(idsForRanges(m.owes())),
			Deletes: rangesForIDs(idsForRanges(m.owesDeletes())),
		}}
	}
	return m.answer.part
}

func (r *roomRendering) owedParts(any) []crdt.OwedPart {
	r.messages.mu.Lock()
	defer r.messages.mu.Unlock()
	var unfinished []*waitingMessage
	for _, message := range r.messages.waiting {
		if part := message.owedPart(); len(part.Ranges)+len(part.Deletes) > 0 {
			unfinished = append(unfinished, message)
		}
	}
	slices.SortStableFunc(unfinished, func(a, b *waitingMessage) int {
		return compareArrival(a.record.version.Load(), b.record.version.Load())
	})
	parts := make([]crdt.OwedPart, len(unfinished))
	for index, message := range unfinished {
		parts[index] = message.owedPart()
		parts[index].ID = message
	}
	return parts
}

func (r *roomRendering) framePart(origin any, view *crdt.ApplyView) (part crdt.FramePart, message *waitingMessage, staged bool) {
	part, staged = view.FramePart()
	if !staged {
		return part, nil, false
	}
	if message, _ = part.ID.(*waitingMessage); message != nil || r.instance == nil {
		return part, message, true
	}
	resyncs := &r.instance.resyncs
	resyncs.mu.Lock()
	defer resyncs.mu.Unlock()
	if frame := resyncs.frames[origin]; frame != nil {
		message = frame.message
	}
	return part, message, true
}

func (r *roomRendering) judgePart(view *crdt.ApplyView, message *waitingMessage) error {
	ids := insertedIDsOf(view)
	if ids.IsEmpty() {
		return nil
	}
	r.messages.mu.Lock()
	defer r.messages.mu.Unlock()
	return r.judgeMessage(view, ids, []*waitingMessage{message})
}

func (r *roomRendering) fitsOwed(origin any, view *crdt.ApplyView, part crdt.FramePart, message *waitingMessage) error {
	if part.Ranges == 0 && part.Deletes == 0 {
		return nil
	}
	if message == nil && !r.recordsFacts {
		return errOwedUnstored
	}
	rest := view.FrameRest()
	var after waitingMessage
	if message != nil {
		r.messages.mu.Lock()
		after = *message
		r.messages.mu.Unlock()
	} else {
		content, listed, err := r.frameContent(origin)
		if err != nil {
			return err
		}
		if listed {
			after.deletes = guardedRangesOf(r.arrivingDeletes(view, content, rest, nil))
		}
	}
	after.owedDeletes = rangesOf(rest.Deletes)
	deletes, _ := after.deletionStates()
	total := owedCostOf(part.Ranges, len(deletes))
	r.messages.mu.Lock()
	for _, waiting := range r.messages.waiting {
		if waiting != message {
			total = total.plus(waiting.owedCost())
		}
	}
	r.messages.mu.Unlock()
	if total.fits() {
		return nil
	}
	if r.instance != nil {
		resyncs := &r.instance.resyncs
		resyncs.mu.Lock()
		if frame := resyncs.frames[origin]; frame != nil {
			frame.overBudget = true
		}
		resyncs.mu.Unlock()
	}
	return errOwedBudget
}

func (r *roomRendering) frameContent(origin any) (content crdt.ContentIDs, listed bool, err error) {
	update := r.frameUpdate(origin)
	if update == nil {
		return content, false, nil
	}
	content, err = crdt.ContentIDsFromUpdateV1(update)
	return content, err == nil, err
}

func (r *roomRendering) frameUpdate(origin any) []byte {
	if r.messages.pageApplies == nil {
		return nil
	}
	raw, _ := r.messages.pageApplies.Load(origin)
	update, _ := raw.([]byte)
	return update
}

func (r *roomRendering) arrivingDeletes(view *crdt.ApplyView, content crdt.ContentIDs, rest crdt.OwedPart, committed *crdt.IDSet) *crdt.IDSet {
	deletes := idsForRanges(waitingRanges(view, guardedRangesOf(content.Deletes)))
	add := func(ranges []guardedRange) {
		for _, span := range ranges {
			deletes.Add(span.client, span.clock, span.length)
		}
	}
	if r.messages.pending != nil {
		remaining := r.messages.pending
		if committed != nil {
			remaining = crdt.ExcludeIDSet(remaining, committed)
		}
		add(guardedRangesOf(crdt.IntersectIDSets(content.Deletes, remaining)))
	}
	add(rangesOf(rest.Deletes))
	return deletes
}

type decidedRefusal struct {
	error
	stored <-chan error
}

func (r *decidedRefusal) Unwrap() error { return r.error }

func (s *Service) refuseWholeMessage(room string, judge *roomRendering, check func(any, *crdt.ApplyView) error) func(any, *crdt.ApplyView) error {
	return func(origin any, view *crdt.ApplyView) error {
		err := check(origin, view)
		var refused *crdt.RefusedItemsError
		if err == nil || view.Drained() || !errors.As(err, &refused) {
			return err
		}
		_, message, _ := judge.framePart(origin, view)
		if message == nil {
			return err
		}
		judge.messages.mu.Lock()
		items := slices.Concat(refused.Items, firstClocks(message.ranges))
		judge.messages.mu.Unlock()
		stored := s.refuseMessages(room, judge, judge.refusedBy(refused.Items, message),
			refusalDecision{items: refused.Items, cause: refused, applied: clocksBefore(view), sender: judge.instance.senderOf(origin)})
		return &crdt.RefusedItemsError{Items: items, Cause: &decidedRefusal{error: refused.Cause, stored: stored}}
	}
}

func clocksBefore(view *crdt.ApplyView) crdt.StateVector {
	clocks := view.StateVector()
	view.EachInserted(func(item crdt.InsertedItem) bool {
		clocks[item.ID.Client] = min(clocks[item.ID.Client], item.ID.Clock)
		return true
	})
	return clocks
}

func (r *roomRendering) refusedBy(items []crdt.ID, message *waitingMessage) []*waitingMessage {
	r.messages.mu.Lock()
	defer r.messages.mu.Unlock()
	from := refusedClocks(items)
	waiting := slices.Clone(r.messages.waiting)
	var refused []*waitingMessage
	take := func(message *waitingMessage) {
		lowerRefusedClocks(from, firstClocks(message.ranges))
		refused = append(refused, message)
	}
	if message != nil {
		take(message)
		waiting = slices.DeleteFunc(waiting, func(other *waitingMessage) bool { return other == message })
	}
	for more := true; more; {
		more = false
		waiting = slices.DeleteFunc(waiting, func(other *waitingMessage) bool {
			if !anyRefused(from, other.ranges) {
				return false
			}
			held := guardedRangesOf(idsForRanges(other.ranges))
			if !other.unfinished() && slices.ContainsFunc(items, func(item crdt.ID) bool { return hasClock(held, item) }) {
				return false
			}
			take(other)
			more = true
			return true
		})
	}
	return refused
}

func (r *roomRendering) waitingRanges() [][]guardedRange {
	r.messages.mu.Lock()
	defer r.messages.mu.Unlock()
	waiting := make([][]guardedRange, len(r.messages.waiting))
	for index, message := range r.messages.waiting {
		waiting[index] = slices.Clone(message.ranges)
	}
	return waiting
}

func (s *Service) refuseMessages(room string, judge *roomRendering, messages []*waitingMessage, decision refusalDecision) <-chan error {
	var rest []crdt.ID
	judge.messages.mu.Lock()
	for _, message := range messages {
		rest = append(rest, firstClocks(message.ranges)...)
		if version := message.record.version.Load(); version != 0 {
			decision.versions = append(decision.versions, version)
		} else {
			decision.rest = append(decision.rest, message.ranges...)
		}
	}
	decision.stored, decision.waits = make(map[crdt.ID]int64), make(map[crdt.ID][]guardedRange)
	from := refusedClocks(decision.items)
	for _, message := range judge.messages.waiting {
		if !anyRefused(from, message.ranges) {
			continue
		}
		held, version, holds := guardedRangesOf(idsForRanges(message.ranges)), message.record.version.Load(), false
		for _, item := range decision.items {
			if !hasClock(held, item) {
				continue
			}
			holds = true
			if version != 0 {
				decision.stored[item] = version
			} else {
				decision.waits[item] = rangesAfter(message.ranges, item)
			}
		}
		if holds && decision.alone && !slices.Contains(messages, message) {
			message.record.standBeside(refusedRanges(from))
		}
	}
	judge.messages.mu.Unlock()
	write := judge.instance.beginRefusal(slices.Concat(decision.items, rest))
	judge.knowRefused(decision.items, decision.cause)
	pairs := refusedClientClocks(decision.items)
	judge.knowRefused(rest, &refusedSuffixError{pairs: pairs, tooLarge: judge.refusedForSize(pairs)})
	judge.dropRefused(slices.Concat(decision.items, rest))
	return s.storeRefusal(room, write, decision)
}

type landingLosses struct {
	landing  *crdt.GuardedLanding
	messages map[*waitingMessage]*refusedSuffixError
}

func landingMessage(landing *crdt.GuardedLanding) *waitingMessage {
	if landing.Message == nil {
		return nil
	}
	message, _ := landing.Message.ID.(*waitingMessage)
	return message
}

func (r *roomRendering) noteLosses(landing *crdt.GuardedLanding, err error) {
	var refused *crdt.RefusedItemsError
	if !errors.As(err, &refused) {
		return
	}
	items := refused.Items
	if message := landingMessage(landing); message != nil {
		r.messages.mu.Lock()
		items = slices.Concat(items, firstClocks(message.ranges))
		r.messages.mu.Unlock()
	}
	pairs := refusedClientClocks(items)
	cause := &refusedSuffixError{pairs: pairs, tooLarge: storedForSize(fmt.Sprint(storedCause(err))) || r.refusedForSize(pairs)}
	lost := r.refusedBy(items, nil)
	if r.messages.losses.landing != landing {
		r.messages.losses = landingLosses{landing: landing, messages: make(map[*waitingMessage]*refusedSuffixError)}
	}
	for _, other := range lost {
		if _, known := r.messages.losses.messages[other]; !known {
			r.messages.losses.messages[other] = cause
		}
	}
}

func firstClocks(ranges []guardedRange) []crdt.ID {
	ids := make([]crdt.ID, len(ranges))
	for index, span := range ranges {
		ids[index] = crdt.ID{Client: span.client, Clock: span.clock}
	}
	return ids
}

type retriedFrame struct {
	admission *schemaAdmission
	progress  uint64
	text      int
}

func (r *roomRendering) retryGuarded(origin any, progress uint64) bool {
	if r.instance == nil {
		return false
	}
	text := r.textBytes()
	resyncs := &r.instance.resyncs
	resyncs.mu.Lock()
	defer resyncs.mu.Unlock()
	frame := resyncs.frames[origin]
	if frame == nil {
		return false
	}
	if last, tried := resyncs.retried[origin]; tried && last.progress == progress && text >= last.text {
		return false
	}
	if resyncs.retried == nil {
		resyncs.retried = make(map[any]retriedFrame)
	}
	resyncs.retried[origin] = retriedFrame{admission: frame.admission, progress: progress, text: text}
	return true
}

type blockedFrame struct {
	admission  *schemaAdmission
	reach      resyncReach
	overBudget bool
	deletions  waitingDeletions
}

func frameRefusal(err error) error {
	var partial *crdt.PartialApplyError
	if !errors.As(err, &partial) {
		return err
	}
	if errors.Is(partial.Err, crdt.ErrApplyCheckDrain) {
		return nil
	}
	return partial.Err
}

func frameBlocked(err error) bool {
	var refused *crdt.RefusedItemsError
	if errors.As(frameRefusal(err), &refused) {
		return false
	}
	var partial *crdt.PartialApplyError
	return errors.As(err, &partial) || errors.Is(err, crdt.ErrPendingCap)
}

func (instance *roomInstance) awaitProgress(live *crdt.Doc, origin any, err error) (asked bool) {
	if instance == nil {
		return false
	}
	waited := live.PendingStats().DeleteRanges
	r := &instance.resyncs
	r.mu.Lock()
	frame, listed := r.frames[origin]
	if !listed {
		r.mu.Unlock()
		return false
	}
	delete(r.frames, origin)
	asked = frame.shrank || frame.refused || frame.overBudget && frame.freed ||
		frame.decided && errors.Is(frameRefusal(err), crdt.ErrStagedReads)
	if !asked {
		if r.blocked == nil {
			r.blocked = make(map[any]*blockedFrame)
		}
		deletions := frame.deletions
		if deletions.waited == 0 && !deletions.fit(waited) {
			deletions.waited = waited
		}
		r.blocked[origin] = &blockedFrame{admission: frame.admission, reach: frame.reach, overBudget: frame.overBudget, deletions: deletions}
	}
	r.updateActiveLocked()
	r.mu.Unlock()
	if asked {
		r.resyncPeer(origin)
	} else if frame.deletions.ranges > 0 {
		instance.askForDeletions(live)
	}
	return asked
}

func (instance *roomInstance) progressed(shrank, freed bool) {
	if instance == nil || !shrank && !freed {
		return
	}
	r := &instance.resyncs
	if !r.active.Load() {
		return
	}
	var free []any
	r.mu.Lock()
	for _, frame := range r.frames {
		frame.shrank, frame.freed = frame.shrank || shrank, frame.freed || freed
	}
	for origin, blocked := range r.blocked {
		if shrank || blocked.overBudget {
			delete(r.blocked, origin)
			free = append(free, origin)
		}
	}
	r.updateActiveLocked()
	r.mu.Unlock()
	for _, origin := range free {
		go r.resyncPeer(origin)
	}
}

func (r *roomRendering) reportProgress() {
	shrank, freed := r.messages.shrank, r.messages.freed
	r.messages.shrank, r.messages.freed = false, false
	r.instance.progressed(shrank, freed)
}

func (a *messageAccounting) noteFreed(before, after waitingMessage) {
	owed, left := before.owes(), after.owes()
	a.freed = a.freed || len(withoutRanges(owed, left)) > 0
	a.shrank = a.shrank || len(withoutRanges(withoutRanges(before.ranges, owed), after.ranges)) > 0
}

func fitsStoredOwed(ctx context.Context, q store.Queryer, room string, through int64, arrivals []*storedArrival, partial []waitingMessage) error {
	var total owedCost
	changed := []int64{}
	grows := false
	for _, arrival := range arrivals {
		cost := arrival.owedCost()
		grows = grows || cost.cells > 0
		total = total.plus(cost)
	}
	last := make(map[int64]waitingMessage)
	for _, message := range partial {
		if version := message.record.version.Load(); version != 0 && message.before != nil && message.before.unfinished() {
			grows = grows || len(message.owes()) > len(message.before.owes())
			last[version] = message
		}
	}
	for version, message := range last {
		total = total.plus(message.owedCost())
		changed = append(changed, version)
	}
	if !grows {
		return nil
	}
	var stored owedCost
	if err := q.QueryRow(ctx, owedCostSQL(`and version <= $2 and coalesce(original, version) <> all($3::bigint[])`), room, through, changed).
		Scan(&stored.cells, &stored.bytes); err != nil {
		return fmt.Errorf("read what the document stores of the parts that senders keep: %w", err)
	}
	if total.plus(stored).fits() {
		return nil
	}
	return fmt.Errorf("%w: room %s stores no more of the parts that senders keep", ErrRoomBehindHead, room)
}

func continuedBy(room string, version int64, update BrowserUpdate, arrivals []*storedArrival) ([]writeStatement, *storedArrival, error) {
	moved := withoutRanges(update.guarded, update.refused)
	if len(moved) == 0 {
		return nil, nil, nil
	}
	message := waitingMessage{version: update.message.version.Load()}
	for _, entry := range update.partial {
		if entry.record == update.message {
			original := message.version
			message = entry
			message.version = original
		}
	}
	for _, arrival := range arrivals {
		if arrival.record == update.message {
			message = arrival.waitingMessage
		}
	}
	if message.version == 0 || message.size == nil {
		return nil, nil, fmt.Errorf("%w: room %s stores a later part of a message whose first part no row holds", ErrRoomBehindHead, room)
	}
	message.ranges = moved
	message.owed = nil
	return []writeStatement{landedMarkersDelete(room, moved), message.markersWrite(room, version)},
		&storedArrival{waitingMessage: waitingMessage{version: version, ranges: moved}, row: update.Update, continues: true}, nil
}

func rowsThrough(retained, version, original int64, owed bool) int64 {
	if owed || original != version {
		return math.MaxInt64
	}
	return max(retained, version)
}
