package mergebot

// CumulativeMembers answers each group's entries and every entry ahead of it in queue order.
// Prefixes share one backing slice, but appending to one cannot overwrite another. A caller
// that changes or filters entries must copy its prefix first; no entries are filtered here.
func CumulativeMembers(groups []QueueGroup) [][]QueueEntry {
	if len(groups) == 0 {
		return nil
	}
	total := 0
	for _, group := range groups {
		total += len(group.Entries)
	}
	var all []QueueEntry
	if total != 0 {
		all = make([]QueueEntry, 0, total)
	}
	prefixes := make([][]QueueEntry, len(groups))
	for i, group := range groups {
		all = append(all, group.Entries...)
		prefixes[i] = all[:len(all):len(all)]
	}
	return prefixes
}
