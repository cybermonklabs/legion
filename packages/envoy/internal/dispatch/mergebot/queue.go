package mergebot

import (
	"cmp"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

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
	if disorder = mergewindow.QueueDisorder(all, func(p placed) int { return p.entry.Position }); disorder != "" {
		return nil, nil, disorder
	}
	entries = make([]QueueEntry, total)
	for k, p := range all {
		entries[k] = *p.entry
		ends[p.group] = k + 1
	}
	return entries, ends, ""
}

func CumulativeMembers(groups []QueueGroup) [][]QueueEntry {
	if len(groups) == 0 {
		return nil
	}
	prefixes := make([][]QueueEntry, len(groups))
	all, ends, disorder := QueueOrder(groups)
	if disorder != "" {
		return prefixes
	}
	for i, end := range ends {
		prefixes[i] = all[:end:end]
	}
	return prefixes
}
