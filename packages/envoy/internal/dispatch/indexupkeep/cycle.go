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

// CycleStep is a pass's decision for one table's cycle.
type CycleStep struct {
	// Statement is the next statement of the cycle, or "" where none starts.
	Statement Statement
	// Target is the index a rebuild rebuilds, or the table a cleanup cleans.
	Target string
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
