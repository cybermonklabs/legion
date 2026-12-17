package mergebot_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// EntryRemovalOf names the event after the entry's own add, the one add stamped from its enqueuedAt
// to two seconds after, ordering events of one second so adds and removals alternate whatever order
// GitHub lists them in.
func TestEntryRemovalOfNamesTheEventAfterTheEntrysOwnAdd(t *testing.T) {
	at := func(s int) time.Time { return time.Date(2026, 12, 17, 18, 0, s, 0, time.UTC) }
	add := func(s int, actor string) mergebot.QueueEvent {
		return mergebot.QueueEvent{Added: true, At: at(s), Actor: actor, ByApp: actor == "app"}
	}
	removal := func(s int, actor, reason string) mergebot.QueueEvent {
		return mergebot.QueueEvent{At: at(s), Actor: actor, ByApp: actor == "app", Reason: reason}
	}
	removedBy := func(s int, actor, reason string) mergebot.EntryRemoval {
		return mergebot.EntryRemoval{State: "removed", ByApp: actor == "app", Event: mergebot.RemovalEvent{At: at(s), Actor: actor, Reason: reason}}
	}
	unattributed := mergebot.EntryRemoval{State: "unattributed"}
	for _, tc := range []struct {
		name   string
		events []mergebot.QueueEvent
		want   mergebot.EntryRemoval
	}{
		{"the add alone", []mergebot.QueueEvent{add(10, "app")}, mergebot.EntryRemoval{State: "none"}},
		{"removal and re-add in one second, removal listed first", []mergebot.QueueEvent{add(10, "app"), removal(20, "alice", "MANUAL"), add(20, "alice")}, removedBy(20, "alice", "MANUAL")},
		{"removal and re-add in one second, re-add listed first", []mergebot.QueueEvent{add(10, "app"), add(20, "alice"), removal(20, "alice", "MANUAL")}, removedBy(20, "alice", "MANUAL")},
		{"a merge in the add's second, listed first", []mergebot.QueueEvent{removal(10, "", "MERGED"), add(10, "app")}, removedBy(10, "", "MERGED")},
		{"a merge after the add", []mergebot.QueueEvent{add(10, "app"), removal(90, "", "MERGED")}, removedBy(90, "", "MERGED")},
		{"an earlier entry's removal before the add", []mergebot.QueueEvent{add(4, "alice"), removal(8, "app", "MANUAL"), add(10, "app"), removal(30, "app", "MANUAL")}, removedBy(30, "app", "MANUAL")},
		{"a later removal is never the entry's", []mergebot.QueueEvent{add(10, "app"), removal(20, "alice", "MANUAL"), add(21, "alice"), removal(25, "bob", "MANUAL")}, removedBy(20, "alice", "MANUAL")},
		{"the add one second late", []mergebot.QueueEvent{add(11, "app"), removal(20, "app", "MANUAL")}, removedBy(20, "app", "MANUAL")},
		{"two adds in reach", []mergebot.QueueEvent{add(10, "app"), removal(11, "alice", "MANUAL"), add(12, "alice")}, unattributed},
		{"no add in reach", []mergebot.QueueEvent{add(7, "app"), removal(20, "app", "MANUAL")}, unattributed},
		{"an add next", []mergebot.QueueEvent{add(10, "app"), add(30, "alice")}, unattributed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := mergebot.EntryRemovalOf(tc.events, at(10)); got != tc.want {
				t.Fatalf("EntryRemovalOf = %+v, want %+v", got, tc.want)
			}
		})
	}
}
