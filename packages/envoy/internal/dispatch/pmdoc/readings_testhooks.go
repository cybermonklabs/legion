//go:build testhooks

package pmdoc

import "slices"

type readingEventKind uint8

const (
	readingEventPreparation readingEventKind = iota + 1
	readingEventStart
	readingEventPhase
	readingEventPart
	readingEventPreset
	readingEventCapped
)

type readingPhase string

const (
	readingPhaseStrict    readingPhase = "strict"
	readingPhaseFreeSetup readingPhase = "free-setup"
	readingPhaseEdited    readingPhase = "edited"
	readingPhaseLoose     readingPhase = "loose"
)

type readingEvent struct {
	kind         readingEventKind
	phase        readingPhase
	part         *readingPart
	strict       *readingSet
	reading      *readingSet
	complete     bool
	degraded     bool
	share, spent int
	count        int
}

type readingHooks struct {
	exhaustive     bool
	noShortcuts    bool
	noCertainPairs bool
	unrestricted   bool
	reverseParts   bool
	reversePooled  bool
	trace          func(*readings, readingEvent)
}

func (h *readingHooks) searchesWhole() bool { return h.exhaustive }

func (h *readingHooks) skipsShortcuts() bool { return h.noShortcuts }

func (h *readingHooks) skipsCertainPairs() bool { return h.noCertainPairs }

func (h *readingHooks) afterPartOrder(parts []*readingPart) []*readingPart {
	if h.reverseParts {
		slices.Reverse(parts)
	}
	return parts
}

func (h *readingHooks) afterPooledRow(row, rows int) int {
	if h.reversePooled {
		return rows - 1 - row
	}
	return row
}

func (r *readings) afterPreset(part *readingPart, preset []int) []int {
	if r.unrestricted {
		return nil
	}
	r.tracePreset(part, preset)
	return preset
}

func (r *readings) emit(event readingEvent) {
	if r.trace != nil {
		r.trace(r, event)
	}
}

func (r *readings) tracePreparation(complete bool, share, spent int) {
	r.emit(readingEvent{kind: readingEventPreparation, complete: complete, share: share, spent: spent})
}

func (r *readings) traceStart(part *readingPart, share int) {
	r.emit(readingEvent{kind: readingEventStart, part: part, share: share})
}

func (r *readings) traceStrict(part *readingPart, complete bool, share, spent int) {
	r.emit(readingEvent{kind: readingEventPhase, part: part, phase: readingPhaseStrict, complete: complete, share: share, spent: spent})
}

func (r *readings) traceFreeSetup(part *readingPart, complete bool, share, spent int) {
	r.emit(readingEvent{kind: readingEventPhase, part: part, phase: readingPhaseFreeSetup, complete: complete, share: share, spent: spent})
}

func (r *readings) traceEdited(part *readingPart, reading *readingSet, complete bool, share, spent int) {
	r.emit(readingEvent{kind: readingEventPhase, part: part, phase: readingPhaseEdited, complete: complete, share: share, spent: spent, reading: reading})
}

func (r *readings) traceLoose(part *readingPart, reading *readingSet, complete bool, share, spent int) {
	r.emit(readingEvent{kind: readingEventPhase, part: part, phase: readingPhaseLoose, complete: complete, share: share, spent: spent, reading: reading})
}

func (r *readings) tracePart(part *readingPart, strict *readingSet, degraded bool, share, spent int) {
	r.emit(readingEvent{kind: readingEventPart, part: part, strict: strict, degraded: degraded, share: share, spent: spent})
}

func (r *readings) tracePreset(part *readingPart, preset []int) {
	pairs := 0
	for _, y := range preset {
		if y >= 0 {
			pairs++
		}
	}
	r.emit(readingEvent{kind: readingEventPreset, part: part, count: pairs})
}

func (r *readings) traceCapped(part *readingPart, caps int) {
	r.emit(readingEvent{kind: readingEventCapped, part: part, count: caps})
}

type readingWalks struct {
	charged, visited, overdrawn int
}

type readingCounts struct {
	walks *readingWalks
}

func (c readingCounts) countCharged(units int) {
	if c.walks != nil {
		c.walks.charged += units
	}
}

func (c readingCounts) countVisited() {
	if c.walks != nil {
		c.walks.visited++
	}
}

func (w *readingWalk) visit() {
	if w.walks == nil {
		return
	}
	w.walks.visited++
	if w.owed > 0 {
		w.owed--
		return
	}
	w.walks.overdrawn++
}
