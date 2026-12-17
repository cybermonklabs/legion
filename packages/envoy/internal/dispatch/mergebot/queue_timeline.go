package mergebot

import (
	"slices"
	"time"
)

// QueueEvent is one merge-queue event of a pull request's timeline: an add or a removal at
// GitHub's event time, whether the App that writes the bot's entries made it, and, for a removal,
// GitHub's reason and the actor's login ("" where the timeline names none).
type QueueEvent struct {
	Added  bool
	At     time.Time
	ByApp  bool
	Reason string
	Actor  string
}

// EntryRemoval is who removed one queue entry, as the pull request's timeline names it.
type EntryRemoval struct {
	// State is "removed" (Event is the removal), "none" (the entry's add and nothing after it yet),
	// or "unattributed" (the timeline names no one event as the entry's removal).
	State string
	Event RemovalEvent
	// ByApp is that the App that writes the bot's entries made the removal.
	ByApp bool
}

// entryAnchorReach is how long after an entry's enqueuedAt its add may be stamped: GitHub stamps
// both to the whole second, and the add is the same second or the one after.
const entryAnchorReach = 2 * time.Second

// EntryRemovalOf names the removal of the entry GitHub enqueued at enqueuedAt from a pull
// request's queue events, listed whole from the first. GitHub documents no order for events of
// one second and lists them in either order, so the events are ordered by time and, within one
// second, so that adds and removals alternate from the queue state before that second. The anchor
// is the one add stamped from enqueuedAt to entryAnchorReach after it; the event after the anchor
// is the entry's removal. No anchor, two anchors, or an add after the anchor is unattributed; an
// anchor with nothing after it is "none".
func EntryRemovalOf(events []QueueEvent, enqueuedAt time.Time) EntryRemoval {
	ordered := orderQueueEvents(events)
	from := enqueuedAt.Truncate(time.Second)
	until := from.Add(entryAnchorReach)
	anchor := -1
	for i, event := range ordered {
		at := event.At.Truncate(time.Second)
		if !event.Added || at.Before(from) || at.After(until) {
			continue
		}
		if anchor >= 0 {
			return EntryRemoval{State: "unattributed"}
		}
		anchor = i
	}
	switch {
	case anchor < 0:
		return EntryRemoval{State: "unattributed"}
	case anchor == len(ordered)-1:
		return EntryRemoval{State: "none"}
	case ordered[anchor+1].Added:
		return EntryRemoval{State: "unattributed"}
	}
	next := ordered[anchor+1]
	return EntryRemoval{State: "removed", Event: RemovalEvent{Reason: next.Reason, At: next.At, Actor: next.Actor}, ByApp: next.ByApp}
}

// orderQueueEvents orders events by their whole second and, within one second, alternates adds
// and removals starting from the queue state the earlier seconds leave (none queued before the
// first event); events of one kind beyond the alternation keep their listed order at the end.
func orderQueueEvents(events []QueueEvent) []QueueEvent {
	sorted := slices.Clone(events)
	slices.SortStableFunc(sorted, func(a, b QueueEvent) int {
		return a.At.Truncate(time.Second).Compare(b.At.Truncate(time.Second))
	})
	ordered := make([]QueueEvent, 0, len(sorted))
	queued := false
	for start := 0; start < len(sorted); {
		end := start + 1
		second := sorted[start].At.Truncate(time.Second)
		for end < len(sorted) && sorted[end].At.Truncate(time.Second).Equal(second) {
			end++
		}
		var adds, removals []QueueEvent
		for _, event := range sorted[start:end] {
			if event.Added {
				adds = append(adds, event)
			} else {
				removals = append(removals, event)
			}
		}
		for len(adds) > 0 || len(removals) > 0 {
			if (queued && len(removals) > 0) || len(adds) == 0 {
				ordered, removals, queued = append(ordered, removals[0]), removals[1:], false
			} else {
				ordered, adds, queued = append(ordered, adds[0]), adds[1:], true
			}
		}
		start = end
	}
	return ordered
}
