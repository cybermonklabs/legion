package indexupkeep

import "time"

// MethodHNSW is pgvector's access method, pg_am.amname of the indexes a cycle rebuilds.
const MethodHNSW = "hnsw"

// IndexState is one valid index of a named table that the retired-index list does not name, as a
// pass reads it: its access method (pg_am.amname), its size, and whether the table's current cycle
// has rebuilt it (index_upkeep_tables.rebuilt).
type IndexState struct {
	Name    string
	Method  string
	Size    int64
	Rebuilt bool
}

// TableState is a named table's row of index_upkeep_tables as a pass reads it: whether a cleanup's
// start is recorded and its end not yet decided (cleanup_started_at), and when its current cycle
// became due (cycle_due_at; zero, none is).
type TableState struct {
	Name           string
	CleanupStarted bool
	DueAt          time.Time
}

// CycleStep is a pass's decision for one table's cycle or want.
type CycleStep struct {
	// Statement is the next statement of the cycle, or "" where none starts.
	Statement Statement
	// Target is the index a rebuild rebuilds, or the table a cleanup cleans.
	Target string
	// WantedXID is the transaction ID of the want a rebuild serves, 0 for a cycle's statement.
	WantedXID uint64
}

// NextStatement decides a table's cycle at a pass. Its next statement is R9's order: the smallest
// HNSW index the cycle has not rebuilt (by name between equal sizes), and once each is rebuilt, at
// once, the cleanup vacuum of the table. An index of any other access method is never rebuilt and
// never holds back the cleanup: R7 rebuilds no btree index, whose dead entries the cleanup removes.
// The indexes are read from the catalog at each pass, so a graph added in mid-cycle is rebuilt
// before the cleanup, and a cycle whose graphs are all gone before it has rebuilt each and is owed
// its cleanup. Nothing starts with no cycle due, nor while a cleanup's start is undecided. It reads
// no clock: a cycle past its deadline is decided as any other, so it runs on to its cleanup, and the
// next cycle starts from its first rebuild as every cycle does.
func NextStatement(table TableState, indexes []IndexState) CycleStep {
	var step CycleStep
	if table.DueAt.IsZero() {
		return step
	}
	if table.CleanupStarted {
		return step
	}
	var next *IndexState
	for i := range indexes {
		index := &indexes[i]
		if index.Method != MethodHNSW || index.Rebuilt {
			continue
		}
		if next == nil || index.Size < next.Size || index.Size == next.Size && index.Name < next.Name {
			next = index
		}
	}
	if next != nil {
		step.Statement, step.Target = StatementRebuild, next.Name
	} else {
		step.Statement, step.Target = StatementCleanup, table.Name
	}
	return step
}

// StaleCycle reports R9's restart: a cycle whose cleanup vacuum has not started within window of
// its last rebuild starts again from its first rebuild, because the dead elements the cleanup must
// repair grow with that time. A cycle with no rebuild yet has nothing to start again.
func StaleCycle(lastRebuild time.Time, cleanupStarted bool, now time.Time, window time.Duration) bool {
	return !cleanupStarted && !lastRebuild.IsZero() && now.Sub(lastRebuild) > window
}

// CycleTakesEveryTurn reports whether a cycle due since dueAt has been due for half the cycle
// deadline: it then takes every turn, and wants wait until it completes. Before that, a wanted
// rebuild and the cycle's next rebuild take turns. Half the deadline is the upper bound of the cut;
// WantLeavesRoom can cut earlier.
func CycleTakesEveryTurn(dueAt, now time.Time, deadline time.Duration) bool {
	return now.Sub(dueAt) >= deadline/2
}

// UnrecordedRebuild and UnrecordedCleanup are what a rebuild and a cleanup with no recorded run count
// as, from runs on a copy of a 1,707,929-row partition graph with 8 CPUs: a REINDEX INDEX
// CONCURRENTLY at 44 GB and 4 workers took 2,043 to 2,095 s, and the cleanup after one partition's
// share of 150k changes a day took 1,532 s. Once a statement of the record has run, its own
// duration replaces them.
const (
	UnrecordedRebuild = 2100 * time.Second
	UnrecordedCleanup = 1550 * time.Second
)

// Expected is a statement's expected duration: its last recorded duration in seconds, or unrecorded
// where none is recorded.
func Expected(seconds *float64, unrecorded time.Duration) time.Duration {
	if seconds == nil {
		return unrecorded
	}
	return time.Duration(*seconds * float64(time.Second))
}

// WantLeavesRoom reports whether a wanted rebuild expected to take want can start without pushing a
// cycle due since dueAt past its deadline: dueAt + deadline − now ≥ remaining + want, where
// remaining is the cycle's expected time left, its rebuilds still to do and its cleanup.
func WantLeavesRoom(dueAt, now time.Time, deadline, remaining, want time.Duration) bool {
	return dueAt.Add(deadline).Sub(now) >= remaining+want
}

// WantedIndex is one valid HNSW index of a wanted table that the retired-index list does not name,
// as a pass reads it: its size, and the horizon the record keeps for it at its present OID and file
// node, nil where the record keeps none or keeps one for another OID or file node.
type WantedIndex struct {
	Name    string
	Size    int64
	Horizon *uint64
}

// CleanHorizon is a table's clean horizon: the least horizon of its indexes, ok false where one of
// them has none or it has none. Each want whose transaction ID is below it is served: each index was
// rebuilt after that transaction ended.
func CleanHorizon(indexes []WantedIndex) (horizon uint64, ok bool) {
	for i, index := range indexes {
		if index.Horizon == nil {
			return 0, false
		}
		if i == 0 || *index.Horizon < horizon {
			horizon = *index.Horizon
		}
	}
	return horizon, len(indexes) > 0
}

// WantedRebuild is the rebuild a want of transaction wanted calls for: the smallest index (by name
// between equal sizes) whose horizon is not above wanted, "" where none is. A rebuild serves the
// want only when the horizon it reads is above wanted, which holds only once that transaction, and
// each transaction with a lower ID, has ended.
func WantedRebuild(wanted uint64, indexes []WantedIndex) string {
	var chosen *WantedIndex
	for i := range indexes {
		index := &indexes[i]
		if index.Horizon != nil && *index.Horizon > wanted {
			continue
		}
		if chosen == nil || index.Size < chosen.Size || index.Size == chosen.Size && index.Name < chosen.Name {
			chosen = index
		}
	}
	if chosen == nil {
		return ""
	}
	return chosen.Name
}
