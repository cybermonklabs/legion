package docs

import "github.com/reearth/ygo/crdt"

const maxWaitingDeletions = 8192

type waitingDeletions struct {
	reach  resyncReach
	ranges int
	waited int
}

func (d waitingDeletions) fit(waited int) bool { return waited+d.ranges <= maxWaitingDeletions }

func waitingDeletionsOf(live *crdt.Doc, ids crdt.ContentIDs) (waits waitingDeletions) {
	if ids.Deletes.IsEmpty() {
		return waits
	}
	others := guardedRangesOf(crdt.ExcludeIDSet(ids.Deletes, ids.Inserts))
	live.View(func(view *crdt.ApplyView) {
		for _, span := range waitingRanges(view, others) {
			waits.reach = waits.reach.with(span.client, span.clock+span.length)
			waits.ranges++
		}
	})
	if waits.ranges == 0 {
		return waits
	}
	if waited := live.PendingStats().DeleteRanges; !waits.fit(waited) {
		waits.waited = waited
	}
	return waits
}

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

func (instance *roomInstance) withinDeletionLimit(apply func() error) error {
	if instance != nil {
		instance.deletionLimit.RLock()
		defer instance.deletionLimit.RUnlock()
	}
	return apply()
}

func (s *Service) applyPastDeletionLimit(live *crdt.Doc, update []byte, origin any) error {
	if instance := s.instanceOf(live); instance != nil {
		instance.deletionLimit.Lock()
		defer instance.deletionLimit.Unlock()
	}
	live.SetMaxPendingDeleteRanges(0)
	defer live.SetMaxPendingDeleteRanges(s.srv.MaxPendingDeleteRanges)
	return crdt.ApplyUpdateV1(live, update, origin)
}
