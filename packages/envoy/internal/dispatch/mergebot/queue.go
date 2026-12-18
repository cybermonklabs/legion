package mergebot

import (
	"cmp"
	"slices"
)

// QueueOrder answers the entries of groups in queue order, by the place GitHub numbers each one
// (QueueEntry.Position), and for each group how many of those entries stand up to and including
// its last entry. The order of groups alone is not the queue's order (QueueRead). Entries with
// the same place keep the order of groups and entries; a group with no entries ends where the
// group before it ends.
func QueueOrder(groups []QueueGroup) ([]QueueEntry, []int) {
	type placed struct {
		entry *QueueEntry
		group int
	}
	total := 0
	for _, group := range groups {
		total += len(group.Entries)
	}
	ends := make([]int, len(groups))
	if total == 0 {
		return nil, ends
	}
	all := make([]placed, 0, total)
	for i, group := range groups {
		for j := range group.Entries {
			all = append(all, placed{entry: &group.Entries[j], group: i})
		}
	}
	slices.SortStableFunc(all, func(a, b placed) int { return cmp.Compare(a.entry.Position, b.entry.Position) })
	entries := make([]QueueEntry, total)
	for k, p := range all {
		entries[k] = *p.entry
		ends[p.group] = k + 1
	}
	for i := 1; i < len(groups); i++ {
		if len(groups[i].Entries) == 0 {
			ends[i] = ends[i-1]
		}
	}
	return entries, ends
}

// CumulativeMembers answers, for each group, the entries in queue order (QueueOrder) up to and
// including the group's last entry: its own entries and every entry ahead of them.
// Prefixes share one backing slice, but appending to one cannot overwrite another. A caller
// that changes or filters entries must copy its prefix first; no entries are filtered here.
func CumulativeMembers(groups []QueueGroup) [][]QueueEntry {
	if len(groups) == 0 {
		return nil
	}
	all, ends := QueueOrder(groups)
	prefixes := make([][]QueueEntry, len(groups))
	for i, end := range ends {
		prefixes[i] = all[:end:end]
	}
	return prefixes
}
