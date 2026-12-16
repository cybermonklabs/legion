package mergebot

import "time"

// QueueEvent is one merge queue event of a pull request's timeline: an entry added or removed at
// GitHub's event time, and whether the App that writes the bot's queue entries made it.
type QueueEvent struct {
	Added bool
	At    time.Time
	ByApp bool
}

// QueueTimelineState answers none, added, removed or ambiguous for a pull request's queue events,
// in timeline order, from since onward, with the time of the App's add (with removal, of the App's
// removal).
// GitHub stamps events to the whole second, so an event in since's own second cannot be ordered
// against since: it counts as inside the window rather than leaving the answer ambiguous for good.
// With removal, the App's own adds before its one removal are accepted: the window opens before
// the dequeue intent, so it holds the bot's own enqueue of the entry that the dequeue removes.
func QueueTimelineState(events []QueueEvent, since time.Time, removal bool) (string, time.Time) {
	from := since.Truncate(time.Second)
	state := "none"
	var at time.Time
	for _, event := range events {
		if event.At.Before(from) {
			continue
		}
		if removal {
			if !event.ByApp || state == "removed" {
				return "ambiguous", time.Time{}
			}
			if !event.Added {
				state, at = "removed", event.At
			}
			continue
		}
		if event.Added {
			if state != "none" || !event.ByApp {
				return "ambiguous", time.Time{}
			}
			state, at = "added", event.At
		} else {
			if state != "added" {
				return "ambiguous", time.Time{}
			}
			state = "removed"
		}
	}
	return state, at
}
