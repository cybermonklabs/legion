package docs

import "github.com/reearth/ygo/crdt"

// maxWaitingDeletions is how many deletions pages can leave waiting in an open document for text that it
// lacks. A document that loads them merged with their text applies them with no bound on what the cuts
// write, and this many take about a second.
const maxWaitingDeletions = 8192

// waitingDeletions is what a page's frame deletes and the document lacks.
type waitingDeletions struct {
	reach  resyncReach
	ranges int
	// waited is how many deletions waited in the document at a time when these had no room beside them,
	// and else 0.
	waited int
}

func (d waitingDeletions) fit(waited int) bool { return waited+d.ranges <= maxWaitingDeletions }

func waitingDeletionsOf(live *crdt.Doc, ids crdt.ContentIDs) (waits waitingDeletions) {
	if ids.Deletes.IsEmpty() {
		return waits
	}
	clocks := live.StateVector()
	for _, span := range guardedRangesOf(crdt.ExcludeIDSet(ids.Deletes, ids.Inserts)) {
		if end := span.clock + span.length; end > clocks[span.client] {
			waits.reach = waits.reach.with(span.client, end)
			waits.ranges++
		}
	}
	if waits.ranges == 0 {
		return waits
	}
	if waited := live.PendingStats().DeleteRanges; !waits.fit(waited) {
		waits.waited = waited
	}
	return waits
}

// askForDeletions has each page whose deletions found no room send them again once fewer wait than did
// then, or once the document has all the text that they delete.
func (instance *roomInstance) askForDeletions(live *crdt.Doc) {
	clocks, waited := live.StateVector(), live.PendingStats().DeleteRanges
	r := &instance.resyncs
	var ready []any
	r.mu.Lock()
	for origin, blocked := range r.blocked {
		if deletions := blocked.deletions; deletions.ranges > 0 && (waited < deletions.waited || !deletions.reach.pastStore(clocks)) {
			delete(r.blocked, origin)
			ready = append(ready, origin)
		}
	}
	r.updateActiveLocked()
	r.mu.Unlock()
	for _, origin := range ready {
		r.resyncPeer(origin)
	}
}

// applyPastDeletionLimit applies an update of the stored history. Another process can have taken more
// waiting deletions from its pages than this one still has room for.
func (s *Service) applyPastDeletionLimit(live *crdt.Doc, update []byte, origin any) error {
	live.SetMaxPendingDeleteRanges(0)
	defer live.SetMaxPendingDeleteRanges(s.srv.MaxPendingDeleteRanges)
	return crdt.ApplyUpdateV1(live, update, origin)
}
