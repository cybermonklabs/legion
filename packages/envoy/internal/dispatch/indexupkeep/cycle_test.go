package indexupkeep

import (
	"fmt"
	"testing"
	"time"
)

// cycleDue is when the cycles of these tests became due.
var cycleDue = time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC)

// graphs are a table's three HNSW indexes, sizes out of name order, and a btree index smaller than
// any of them.
func graphs(rebuilt ...string) []IndexState {
	indexes := []IndexState{
		{Name: "public.t_a", Method: MethodHNSW, Size: 300},
		{Name: "public.t_b", Method: MethodHNSW, Size: 100},
		{Name: "public.t_c", Method: MethodHNSW, Size: 200},
		{Name: "public.t_pkey", Method: "btree", Size: 10},
	}
	for i := range indexes {
		for _, name := range rebuilt {
			if indexes[i].Name == name {
				indexes[i].Rebuilt = true
			}
		}
	}
	return indexes
}

// dueTable is a table whose cycle became due at cycleDue.
func dueTable() TableState { return TableState{Name: "public.t", DueAt: cycleDue} }

// TestACycleRebuildsSmallestFirstThenCleansUp holds NextStatement to R9's order: each HNSW index of
// the table, one after another, smallest first (by name between equal sizes), and then, at once,
// the cleanup vacuum of the table. Each index is read from the catalog at each pass, so a graph
// added in mid-cycle is rebuilt before the cleanup. While a cleanup's start is recorded and its end
// not decided, nothing starts; with no cycle due, nothing starts either. A cycle whose graphs are
// all gone before its cleanup (retired or dropped) is all rebuilt, so it ends with its cleanup.
func TestACycleRebuildsSmallestFirstThenCleansUp(t *testing.T) {
	t.Parallel()
	now := cycleDue.Add(time.Hour)
	added := append(graphs("public.t_a", "public.t_b", "public.t_c"), IndexState{Name: "public.t_d", Method: MethodHNSW, Size: 500})
	tie := []IndexState{{Name: "public.t_y", Method: MethodHNSW, Size: 100}, {Name: "public.t_x", Method: MethodHNSW, Size: 100}}
	started := dueTable()
	started.CleanupStarted = true
	for _, row := range []struct {
		name      string
		table     TableState
		indexes   []IndexState
		statement Statement
		target    string
	}{
		{"nothing rebuilt", dueTable(), graphs(), StatementRebuild, "public.t_b"},
		{"the smallest rebuilt", dueTable(), graphs("public.t_b"), StatementRebuild, "public.t_c"},
		{"two rebuilt", dueTable(), graphs("public.t_b", "public.t_c"), StatementRebuild, "public.t_a"},
		{"every graph rebuilt", dueTable(), graphs("public.t_a", "public.t_b", "public.t_c"), StatementCleanup, "public.t"},
		{"a graph added in mid-cycle", dueTable(), added, StatementRebuild, "public.t_d"},
		{"two graphs of one size", dueTable(), tie, StatementRebuild, "public.t_x"},
		{"a cleanup started and undecided", started, graphs("public.t_a", "public.t_b", "public.t_c"), "", ""},
		{"no cycle due", TableState{Name: "public.t"}, graphs(), "", ""},
		{"every graph gone before the cleanup", dueTable(), nil, StatementCleanup, "public.t"},
	} {
		step := NextStatement(row.table, row.indexes, now, DefaultCycleDeadline)
		if step.Statement != row.statement || step.Target != row.target {
			t.Errorf("%s: NextStatement = %s %q, want %s %q", row.name, step.Statement, step.Target, row.statement, row.target)
		}
	}
}

// TestABtreeIndexIsNeverTheNextStatement holds NextStatement to R7's "rebuilds no btree index": an
// index of any access method but hnsw is never the next rebuild, however small and however long
// unrebuilt, and never holds back the cleanup, which btree indexes leave to the cleanup vacuum
// itself. A table whose cycle has only btree indexes left goes straight to its cleanup.
func TestABtreeIndexIsNeverTheNextStatement(t *testing.T) {
	t.Parallel()
	now := cycleDue.Add(time.Hour)
	others := []IndexState{
		{Name: "public.t_pkey", Method: "btree", Size: 1},
		{Name: "public.t_gist", Method: "gist", Size: 2},
		{Name: "public.t_unread", Size: 3},
	}
	for _, row := range []struct {
		name      string
		indexes   []IndexState
		statement Statement
		target    string
	}{
		{"graphs unrebuilt beside smaller btree indexes", graphs(), StatementRebuild, "public.t_b"},
		{"every graph rebuilt, the btree index not", graphs("public.t_a", "public.t_b", "public.t_c"), StatementCleanup, "public.t"},
		{"no graph, other access methods only", others, StatementCleanup, "public.t"},
	} {
		step := NextStatement(dueTable(), row.indexes, now, DefaultCycleDeadline)
		if step.Statement != row.statement || step.Target != row.target {
			t.Errorf("%s: NextStatement = %s %q, want %s %q", row.name, step.Statement, step.Target, row.statement, row.target)
		}
	}
}

// TestAStaleCycleStartsAgainFromItsFirstRebuild holds StaleCycle to R9's restart window: a cycle
// whose cleanup vacuum has not started within the window of its last rebuild is stale, at one
// nanosecond past the window and not at the window itself; a cycle whose cleanup has started is
// not, nor one with no rebuild yet. Its restart clears what the cycle rebuilt, so the next
// statement is its smallest graph again, as at the cycle's start.
func TestAStaleCycleStartsAgainFromItsFirstRebuild(t *testing.T) {
	t.Parallel()
	last := cycleDue.Add(3 * time.Hour)
	window := DefaultRestartWindow
	for _, row := range []struct {
		name           string
		lastRebuild    time.Time
		cleanupStarted bool
		now            time.Time
		stale          bool
	}{
		{"at the window", last, false, last.Add(window), false},
		{"one nanosecond past the window", last, false, last.Add(window + time.Nanosecond), true},
		{"a day past the window", last, false, last.Add(window + 24*time.Hour), true},
		{"past the window with the cleanup started", last, true, last.Add(window + time.Hour), false},
		{"no rebuild yet", time.Time{}, false, last.Add(window + time.Hour), false},
	} {
		if got := StaleCycle(row.lastRebuild, row.cleanupStarted, row.now, window); got != row.stale {
			t.Errorf("%s: StaleCycle = %t, want %t", row.name, got, row.stale)
		}
	}
	now := last.Add(window + time.Second)
	before := NextStatement(dueTable(), graphs("public.t_b", "public.t_c"), now, DefaultCycleDeadline)
	if !StaleCycle(last, false, now, window) || before.Target != "public.t_a" {
		t.Fatalf("the stale cycle's state: stale %t, next %q, want stale with public.t_a next", StaleCycle(last, false, now, window), before.Target)
	}
	restarted := NextStatement(dueTable(), graphs(), now, DefaultCycleDeadline)
	if restarted.Statement != StatementRebuild || restarted.Target != "public.t_b" {
		t.Errorf("the restarted cycle's next statement = %s %q, want its first rebuild, public.t_b", restarted.Statement, restarted.Target)
	}
}

// deadlineRows are the cycle deadline's rows: one second before the deadline nothing fails; one
// second past it the cycle fails, is counted and warns, and its next statement is the one it would
// have had anyway; at a later pass, its failure recorded, it neither fails nor warns again; and a
// running cleanup, which starts nothing new either side of the deadline, is not cancelled.
func deadlineRows() []struct {
	name    string
	table   TableState
	indexes []IndexState
	now     time.Time
	want    CycleStep
} {
	before, past := cycleDue.Add(DefaultCycleDeadline-time.Second), cycleDue.Add(DefaultCycleDeadline+time.Second)
	recorded := dueTable()
	recorded.Overran, recorded.Overruns = true, 1
	running := dueTable()
	running.CleanupStarted = true
	allRebuilt := graphs("public.t_a", "public.t_b", "public.t_c")
	return []struct {
		name    string
		table   TableState
		indexes []IndexState
		now     time.Time
		want    CycleStep
	}{
		{"mid-cycle, one second before the deadline", dueTable(), graphs("public.t_b"), before,
			CycleStep{Statement: StatementRebuild, Target: "public.t_c"}},
		{"mid-cycle, one second past the deadline", dueTable(), graphs("public.t_b"), past,
			CycleStep{Statement: StatementRebuild, Target: "public.t_c", Failed: true, Overruns: 1, Warning: WarningPassedDeadline}},
		{"mid-cycle, its failure already recorded", recorded, graphs("public.t_b"), past.Add(time.Hour),
			CycleStep{Statement: StatementRebuild, Target: "public.t_c", Overruns: 1}},
		{"every graph rebuilt, one second past the deadline", dueTable(), allRebuilt, past,
			CycleStep{Statement: StatementCleanup, Target: "public.t", Failed: true, Overruns: 1, Warning: WarningPassedDeadline}},
		{"its cleanup running, one second before the deadline", running, allRebuilt, before, CycleStep{}},
		{"its cleanup running, one second past the deadline", running, allRebuilt, past,
			CycleStep{Failed: true, Overruns: 1, Warning: WarningPassedDeadline}},
	}
}

// deadlineProblems is each deadline row decide answers wrongly.
func deadlineProblems(decide func(TableState, []IndexState, time.Time, time.Duration) CycleStep) []string {
	var problems []string
	for _, row := range deadlineRows() {
		if got := decide(row.table, row.indexes, row.now, DefaultCycleDeadline); got != row.want {
			problems = append(problems, fmt.Sprintf("%s: %+v, want %+v", row.name, got, row.want))
		}
	}
	return problems
}

// TestACyclePastItsDeadlineFailsOnceAndRunsOn holds NextStatement to the cycle's deadline, 20 hours
// from the time the cycle became due by default: at the first pass past it the cycle has failed,
// which the pass logs and warns of once and counts, and the cycle runs on: neither the running
// statement is cancelled nor the cycle stopped or restarted, so it runs to its cleanup and the
// next cycle starts from its first rebuild as every cycle does. Two controls, each a decision
// that acts on the failure, fail the rows: one that stops the cycle at its deadline, and one that
// restarts it from its first rebuild there.
func TestACyclePastItsDeadlineFailsOnceAndRunsOn(t *testing.T) {
	t.Parallel()
	if DefaultCycleDeadline != 20*time.Hour {
		t.Fatalf("DefaultCycleDeadline = %s, want 20h", DefaultCycleDeadline)
	}
	for _, problem := range deadlineProblems(NextStatement) {
		t.Error(problem)
	}
	stops := func(table TableState, indexes []IndexState, now time.Time, deadline time.Duration) CycleStep {
		step := NextStatement(table, indexes, now, deadline)
		if step.Failed {
			step.Statement, step.Target = "", ""
		}
		return step
	}
	restarts := func(table TableState, indexes []IndexState, now time.Time, deadline time.Duration) CycleStep {
		if step := NextStatement(table, indexes, now, deadline); !step.Failed {
			return step
		}
		cleared := make([]IndexState, len(indexes))
		for i, index := range indexes {
			cleared[i] = index
			cleared[i].Rebuilt = false
		}
		return NextStatement(table, cleared, now, deadline)
	}
	for name, control := range map[string]func(TableState, []IndexState, time.Time, time.Duration) CycleStep{
		"stops the cycle at its deadline":                 stops,
		"restarts the cycle from its first rebuild there": restarts,
	} {
		if len(deadlineProblems(control)) == 0 {
			t.Errorf("control: a decision that %s passes every deadline row", name)
		}
	}
}
