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
// start is recorded and its end not yet decided (cleanup_started_at), when its current cycle became
// due (cycle_due_at; zero, none is), whether that cycle has already passed its deadline
// (cycle_overran_at is set) and the count of cycles in a row that passed theirs (cycle_overruns).
type TableState struct {
	Name           string
	CleanupStarted bool
	DueAt          time.Time
	Overran        bool
	Overruns       int
}

// CycleStep is a pass's decision for one table's cycle.
type CycleStep struct {
	// Statement is the next statement of the cycle, or "" where none starts.
	Statement Statement
	// Target is the index a rebuild rebuilds, or the table a cleanup cleans.
	Target string
	// Failed is the cycle's first pass past its deadline: the pass logs the failure on the overdue
	// warning, with Overruns and Warning, and records it (cycle_overran_at), so it is logged once.
	Failed bool
	// Overruns is the count of cycles in a row past their deadline once this pass is recorded.
	Overruns int
	// Warning is the failure's warning (OverrunWarning) where Failed, and "" otherwise.
	Warning string
}

// NextStatement decides a table's cycle at a pass. Its next statement is R9's order: the smallest
// HNSW index the cycle has not rebuilt (by name between equal sizes), and once each is rebuilt, at
// once, the cleanup vacuum of the table. An index of any other access method is never rebuilt and
// never holds back the cleanup: R7 rebuilds no btree index, whose dead entries the cleanup removes.
// The indexes are read from the catalog at each pass, so a graph added in mid-cycle is rebuilt
// before the cleanup, and a cycle whose graphs are all gone before it has rebuilt each and is owed
// its cleanup. Nothing starts with no cycle due, nor while a cleanup's start is undecided.
//
// The first pass more than deadline after the cycle became due has Failed, with the count and the
// warning that failure takes. A failure changes nothing else: the running statement is not
// cancelled, and the cycle neither stops nor starts again, but runs on to its cleanup, so the next
// cycle starts from its first rebuild as every cycle does.
func NextStatement(table TableState, indexes []IndexState, now time.Time, deadline time.Duration) CycleStep {
	step := CycleStep{Overruns: table.Overruns}
	if table.DueAt.IsZero() {
		return step
	}
	if !table.Overran && Overdue(table.DueAt, now, deadline) {
		step.Failed, step.Overruns = true, table.Overruns+1
		step.Warning = OverrunWarning(step.Overruns)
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
