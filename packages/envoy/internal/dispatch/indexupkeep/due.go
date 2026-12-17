package indexupkeep

import "fmt"

// Baseline is an index's row of index_upkeep: its size, its population (the planner's estimate of
// the rows its predicate matches; 0 means none yet) and its table's n_tup_upd and n_tup_del at its
// last rebuild or first sight, and whether its table's vacuum_index_cleanup was already off when
// the server first read it.
type Baseline struct {
	Size       int64
	Population float64
	Upd, Del   int64
	DueNow     bool
}

// Current is the same index and its table read at this pass, and whether the table is a partition
// of public.meaning_vectors (pg_inherits).
type Current struct {
	Size       int64
	Population float64
	Upd, Del   int64
	Partition  bool
}

// The first word of each reason Due gives.
const (
	// DueOptionOff is an index whose table's option was already off at first sight: nothing has
	// repaired it.
	DueOptionOff = "option_off"
	// DueSize is an index past twice its baseline size scaled by its population.
	DueSize = "size"
	// DueCountersReset is a partition's index whose counters fell below the baseline, so its
	// updates and deletes cannot be counted.
	DueCountersReset = "counters_reset"
	// DuePartitionWrites is a partition's index whose updates and deletes reached 10% of its
	// population.
	DuePartitionWrites = "partition_writes"
	// DueRebase is a zero baseline population replaced by the first positive estimate, with no
	// rebuild.
	DueRebase = "rebase"
)

// Due judges an index by R7's starting policy. It is due at once where its baseline carries
// DueNow. It is due when its size passes twice its baseline size multiplied by its population now
// over its population at the baseline, a population of zero now counting as one; a zero baseline
// population is no baseline, so the size rule waits, and rebase says to replace it, with this
// reading's size, by the first positive estimate, which is itself no reason to rebuild: an empty
// index's size scaled by a new population would make it due at once. An index of a meaning_vectors
// partition is also due when the partition's updates and deletes since the baseline reach 10% of
// its population now, or cannot be counted because a counter fell below the baseline. Inserts move
// neither counter. Due reads no count of the table's rows: rows outside the predicate do not grow
// the graph. The reason is the first rule that held, as DueSize and the rest name it, followed by
// what it judged.
func Due(b Baseline, c Current) (due, rebase bool, reason string) {
	rebase = b.Population <= 0 && c.Population > 0
	population := max(c.Population, 1)
	switch {
	case b.DueNow:
		return true, rebase, DueOptionOff
	case b.Population > 0 && float64(c.Size) > 2*float64(b.Size)*population/b.Population:
		return true, rebase, fmt.Sprintf("%s: size_bytes=%d baseline_size_bytes=%d population=%g baseline_population=%g",
			DueSize, c.Size, b.Size, c.Population, b.Population)
	case c.Partition && (c.Upd < b.Upd || c.Del < b.Del):
		return true, rebase, fmt.Sprintf("%s: n_tup_upd=%d baseline_n_tup_upd=%d n_tup_del=%d baseline_n_tup_del=%d",
			DueCountersReset, c.Upd, b.Upd, c.Del, b.Del)
	case c.Partition && 10*float64(c.Upd-b.Upd+c.Del-b.Del) >= population:
		return true, rebase, fmt.Sprintf("%s: updates=%d deletes=%d population=%g", DuePartitionWrites, c.Upd-b.Upd, c.Del-b.Del, c.Population)
	case rebase:
		return false, true, fmt.Sprintf("%s: size_bytes=%d population=%g", DueRebase, c.Size, c.Population)
	}
	return false, false, ""
}
