package indexupkeep

import (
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
		step := NextStatement(row.table, row.indexes)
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
		step := NextStatement(dueTable(), row.indexes)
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
	before := NextStatement(dueTable(), graphs("public.t_b", "public.t_c"))
	if !StaleCycle(last, false, now, window) || before.Target != "public.t_a" {
		t.Fatalf("the stale cycle's state: stale %t, next %q, want stale with public.t_a next", StaleCycle(last, false, now, window), before.Target)
	}
	restarted := NextStatement(dueTable(), graphs())
	if restarted.Statement != StatementRebuild || restarted.Target != "public.t_b" {
		t.Errorf("the restarted cycle's next statement = %s %q, want its first rebuild, public.t_b", restarted.Statement, restarted.Target)
	}
}

// TestACycleTakesEveryTurnFromHalfItsDeadline: a cycle takes every turn from the moment it has been
// due for half the cycle deadline, 10 h of the default 20 h, and not a nanosecond before; half of a
// lowered deadline counts the same way.
func TestACycleTakesEveryTurnFromHalfItsDeadline(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		due      time.Duration
		deadline time.Duration
		every    bool
	}{
		{"just due", 0, DefaultCycleDeadline, false},
		{"one nanosecond short of 10 h", 10*time.Hour - time.Nanosecond, DefaultCycleDeadline, false},
		{"10 h, half the default deadline", 10 * time.Hour, DefaultCycleDeadline, true},
		{"past the deadline", 21 * time.Hour, DefaultCycleDeadline, true},
		{"half of a lowered deadline", time.Second, 2 * time.Second, true},
	} {
		if got := CycleTakesEveryTurn(cycleDue, cycleDue.Add(row.due), row.deadline); got != row.every {
			t.Errorf("%s: CycleTakesEveryTurn = %t, want %t", row.name, got, row.every)
		}
	}
}

// TestAWantLeavesRoomOnlyWhereTheCycleCanStillFinish: a remainder is the sum of its statements'
// recorded seconds, and unknown while any of them has none, whatever the others hold; a want fits
// while the time left to the cycle's deadline covers the cycle's remainder and the want, the two
// equal included, and not a second less.
func TestAWantLeavesRoomOnlyWhereTheCycleCanStillFinish(t *testing.T) {
	t.Parallel()
	at := func(s float64) *float64 { return &s }
	for _, row := range []struct {
		name    string
		seconds []*float64
		sum     time.Duration
		known   bool
	}{
		{"each recorded", []*float64{at(2043.5), at(1532)}, 3575500 * time.Millisecond, true},
		{"nothing left", nil, 0, true},
		{"a cleanup unrecorded", []*float64{at(2043.5), nil}, 0, false},
		{"a rebuild unrecorded beside recorded ones", []*float64{nil, at(1), at(1)}, 0, false},
	} {
		if sum, known := Remainder(row.seconds...); sum != row.sum || known != row.known {
			t.Errorf("%s: Remainder = %s, %t, want %s, %t", row.name, sum, known, row.sum, row.known)
		}
	}
	now := cycleDue.Add(4 * time.Hour)
	for _, row := range []struct {
		name            string
		remaining, want time.Duration
		fits            bool
	}{
		{"room to spare", 10 * time.Hour, 3 * time.Hour, true},
		{"exactly the room", 13 * time.Hour, 3 * time.Hour, true},
		{"a second short", 13*time.Hour + time.Second, 3 * time.Hour, false},
		{"the remainder alone fills the room", 16 * time.Hour, 0, true},
		{"the remainder alone overflows", 17 * time.Hour, 0, false},
	} {
		if got := WantLeavesRoom(cycleDue, now, DefaultCycleDeadline, row.remaining, row.want); got != row.fits {
			t.Errorf("%s: WantLeavesRoom(16 h left, remaining %s, want %s) = %t, want %t", row.name, row.remaining, row.want, got, row.fits)
		}
	}
}

// TestTheCleanHorizonAndTheWantedRebuild: a table's clean horizon is the least horizon of its
// graphs, none while one graph has none or it has none; a want's next rebuild is its smallest graph
// whose horizon is not above the want's transaction ID, by name between equal sizes, and none once
// each horizon is above it, a horizon equal to it serving nothing.
func TestTheCleanHorizonAndTheWantedRebuild(t *testing.T) {
	t.Parallel()
	at := func(h uint64) *uint64 { return &h }
	for _, row := range []struct {
		name    string
		indexes []WantedIndex
		wanted  uint64
		horizon uint64
		clean   bool
		next    string
	}{
		{"no graph", nil, 10, 0, false, ""},
		{"no horizon yet", []WantedIndex{{"public.w_b", 200, nil}, {"public.w_a", 100, nil}}, 10, 0, false, "public.w_a"},
		{"one graph rebuilt", []WantedIndex{{"public.w_b", 200, nil}, {"public.w_a", 100, at(12)}}, 10, 0, false, "public.w_b"},
		{"each above the want", []WantedIndex{{"public.w_b", 200, at(15)}, {"public.w_a", 100, at(12)}}, 10, 12, true, ""},
		{"one equal to the want", []WantedIndex{{"public.w_b", 200, at(15)}, {"public.w_a", 100, at(10)}}, 10, 10, true, "public.w_a"},
		{"equal sizes by name", []WantedIndex{{"public.w_b", 100, nil}, {"public.w_a", 100, nil}}, 10, 0, false, "public.w_a"},
	} {
		horizon, clean := CleanHorizon(row.indexes)
		if horizon != row.horizon || clean != row.clean {
			t.Errorf("%s: CleanHorizon = %d, %t, want %d, %t", row.name, horizon, clean, row.horizon, row.clean)
		}
		if next := WantedRebuild(row.wanted, row.indexes); next != row.next {
			t.Errorf("%s: WantedRebuild(%d) = %q, want %q", row.name, row.wanted, next, row.next)
		}
	}
}
