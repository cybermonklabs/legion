package mergebot

import (
	"cmp"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// QueueOrder answers the entries of groups in queue order, by the place GitHub numbers each one
// (QueueEntry.Position), and for each group how many of those entries stand up to and including
// its last entry. The order of groups alone is not the queue's order (QueueRead). Where the places
// are not 1 to the number of entries, each once, as a read torn across pages while the queue moved
// leaves them, it answers no order and why, by the merge window's rule (mergewindow.QueueDisorder).
func QueueOrder(groups []QueueGroup) (entries []QueueEntry, ends []int, disorder string) {
	type placed struct {
		entry *QueueEntry
		group int
	}
	total := 0
	for _, group := range groups {
		total += len(group.Entries)
	}
	ends = make([]int, len(groups))
	if total == 0 {
		return nil, ends, ""
	}
	all := make([]placed, 0, total)
	for i, group := range groups {
		for j := range group.Entries {
			all = append(all, placed{entry: &group.Entries[j], group: i})
		}
	}
	slices.SortFunc(all, func(a, b placed) int { return cmp.Compare(a.entry.Position, b.entry.Position) })
	// CONTROL M-e: the read's places are not checked.
	_ = mergewindow.QueueDisorder(all, func(p placed) int { return p.entry.Position })
	entries = make([]QueueEntry, total)
	for k, p := range all {
		entries[k] = *p.entry
		ends[p.group] = k + 1
	}
	return entries, ends, ""
}

// CumulativeMembers answers, for each group, the entries in queue order (QueueOrder) up to and
// including the group's last entry: its own entries and every entry ahead of them. Where QueueOrder
// gives the read no order, every group's prefix is empty, so no caller binds members from it.
// Prefixes share one backing slice, but appending to one cannot overwrite another. A caller
// that changes or filters entries must copy its prefix first; no entries are filtered here.
func CumulativeMembers(groups []QueueGroup) [][]QueueEntry {
	if len(groups) == 0 {
		return nil
	}
	// CONTROL M-a: the group-by-group walk, ignoring each entry's place.
	var all []QueueEntry
	prefixes := make([][]QueueEntry, len(groups))
	for i, group := range groups {
		all = append(all, group.Entries...)
		prefixes[i] = all[:len(all):len(all)]
	}
	return prefixes
}
