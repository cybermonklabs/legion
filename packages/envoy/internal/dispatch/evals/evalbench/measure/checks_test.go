package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
)

// printed runs fn and answers what it printed on standard output. A test that calls it does not
// run in parallel: every other test of the package does (t.Parallel), and none of them runs while
// a test that does not is running, so the output is fn's alone.
func printed(t *testing.T, fn func()) string {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("open a pipe for standard output: %v", err)
	}
	out := make(chan []byte)
	go func() {
		read, _ := io.ReadAll(reader)
		out <- read
	}()
	stdout := os.Stdout
	os.Stdout = writer
	fn()
	os.Stdout = stdout
	if err := writer.Close(); err != nil {
		t.Fatalf("close the pipe of standard output: %v", err)
	}
	return string(<-out)
}

// TestAStaleCutsReadAfterItsFirstPaintIsHeldToTheBudget: a read of a stale cut made after its
// first paint is folded is held to the first paint's budget, 150 ms for an 84-day read with a
// compare range and 60 ms for the 28-day read, and fails over it, naming the read and its time; by
// the revised ruling (dispatch://INFRA-2916/comment/9453df11-fa88-4ddf-a284-3940ca9d12b1) a read
// made before the first paint is folded is held to the same budget; and a read whose items differ
// from the stored read's fails in both states. The information round judges no time.
func TestAStaleCutsReadAfterItsFirstPaintIsHeldToTheBudget(t *testing.T) {
	t.Parallel()
	read := func(name string, ms, budget float64, painted, equal bool) staleRead {
		return staleRead{name: name, line: "k16 fallback case=" + name, dbMs: ms, budgetMs: budget, painted: painted, equal: equal}
	}
	for _, row := range []struct {
		name  string
		read  staleRead
		info  bool
		fails []string
	}{
		{"an 84-day read after the first paint at 150.01 ms", read("list-84d-compare-repo-stale-ready", 150.01, budget84Ms, true, true), false,
			[]string{"list-84d-compare-repo-stale-ready", "150.01 ms"}},
		{"an 84-day read one window back after the first paint at 150.01 ms", read("list-84d-compare-repo-past-ready-all", 150.01, budget84Ms, true, true), false,
			[]string{"list-84d-compare-repo-past-ready-all", "150.01 ms"}},
		{"an 84-day read after the first paint at 149 ms", read("list-84d-compare-stale-all-ready", 149, budget84Ms, true, true), false, nil},
		{"a 28-day read after the first paint at 60.5 ms", read("list-28d-repo-stale-ready", 60.5, budget28Ms, true, true), false,
			[]string{"list-28d-repo-stale-ready", "60.50 ms"}},
		{"an 84-day read before the first paint at 900 ms", read("list-84d-compare-repo-stale-all", 900, budget84Ms, false, true), false,
			[]string{"list-84d-compare-repo-stale-all", "900.00 ms", "150 ms"}},
		{"a read before the first paint whose items differ", read("list-28d-repo-stale", 10, budget28Ms, false, false), false,
			[]string{"list-28d-repo-stale", "other items"}},
		{"a read after the first paint whose items differ", read("list-28d-repo-stale-ready", 10, budget28Ms, true, false), false,
			[]string{"list-28d-repo-stale-ready", "other items"}},
		{"a read after the first paint at 200 ms in the information round", read("list-84d-compare-repo-stale-ready", 200, budget84Ms, true, true), true, nil},
	} {
		judged := &report{prefix: "RESULT"}
		judgeStaleReads(judged, row.info, []staleRead{row.read})
		if row.fails == nil {
			if len(judged.fails) != 0 {
				t.Errorf("%s was judged %q; want no failure", row.name, judged.fails)
			}
			continue
		}
		if len(judged.fails) != 1 {
			t.Errorf("%s was judged %q; want one failure", row.name, judged.fails)
			continue
		}
		for _, word := range row.fails {
			if !strings.Contains(judged.fails[0], word) {
				t.Errorf("%s was judged %q, which does not name %q", row.name, judged.fails[0], word)
			}
		}
	}
}

// TestAReadThroughTheRowIndexAloneIsToldFromOneThatReadsAnother: k2 holds the window, items and
// compare reads to eval_readings_row alone. A plan that reads eval_readings through that index, by
// an index scan or a bitmap of it, passes; one that also reads the table through another index, a
// bitmap that or-s it with another, or a sequential scan fails, as does a plan that does not scan
// the table, where the old rule passed any plan that named the index somewhere and scanned no
// table whole.
func TestAReadThroughTheRowIndexAloneIsToldFromOneThatReadsAnother(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		plan  string
		alone bool
	}{
		{"Limit\n  ->  Index Scan using eval_readings_row on eval_readings  (cost=0.56..8.58 rows=1 width=300)", true},
		{"Bitmap Heap Scan on eval_readings\n  Recheck Cond: (eval_id = 'INFRA/a'::text)\n  ->  Bitmap Index Scan on eval_readings_row\n        Index Cond: (eval_id = 'INFRA/a'::text)", true},
		{"Nested Loop\n  ->  Index Scan using eval_readings_row on eval_readings r\n  ->  Index Scan using eval_readings_pkey on eval_readings s", false},
		{"Bitmap Heap Scan on eval_readings\n  ->  BitmapOr\n        ->  Bitmap Index Scan on eval_readings_row\n        ->  Bitmap Index Scan on eval_readings_replaces", false},
		{"Seq Scan on eval_readings\n  Filter: (eval_id = 'INFRA/a'::text)", false},
		{"Index Scan using eval_readings_row on eval_readings_archive", false},
		{"", false},
	} {
		if alone := readsOnlyThrough(row.plan, "eval_readings", "eval_readings_row"); alone != row.alone {
			t.Errorf("the plan\n%s\nreads eval_readings through eval_readings_row alone: %t; want %t", row.plan, alone, row.alone)
		}
	}
}

// TestAReadBeforeAMarkedCutsFirstPaintIsHeldToTheBudgetsOfAReadAfterIt: by the revised ruling
// (dispatch://INFRA-2916/comment/9453df11-fa88-4ddf-a284-3940ca9d12b1) a read made before a marked
// cut's first paint is folded is held to the budgets of a read after the fold: its database time
// to 150 ms for an 84-day read with a compare range and to 60 ms for the 28-day read, and its
// server time to the first paint's 400 ms, at the stated rate and at ten times it. Each read over
// a bound is judged one FAIL line, which names the read, that it was made before the fold, its
// time, its bound and the node; a read within every bound is judged none, and one whose items
// differ from the read it is set beside fails. Its RESULT line states the budgets, where it once
// stated none.
func TestAReadBeforeAMarkedCutsFirstPaintIsHeldToTheBudgetsOfAReadAfterIt(t *testing.T) {
	before := func(name string, ms, budget, serverMs float64, equal bool) staleRead {
		return staleRead{check: "k16 held", name: name, line: "k16 held case=" + name, node: "node-7", against: name + "-ready",
			dbMs: ms, budgetMs: budget, serverMs: serverMs, serverBudgetMs: budgetServerMs, equal: equal}
	}
	for _, row := range []struct {
		name  string
		read  staleRead
		fails []string
	}{
		{"an 84-day read at 151 ms of database time", before("list-84d-compare-held", 151, budget84Ms, 120, true),
			[]string{"list-84d-compare-held", "before its cut's first paint was folded", "151.00 ms", "150 ms", "node-7"}},
		{"an 84-day read one window back at 151 ms of database time", before("list-84d-compare-repo-past-held", 151, budget84Ms, 120, true),
			[]string{"list-84d-compare-repo-past-held", "before its cut's first paint was folded", "151.00 ms", "150 ms", "node-7"}},
		{"a 28-day read at 61 ms of database time", before("list-28d-repo-held", 61, budget28Ms, 120, true),
			[]string{"list-28d-repo-held", "before its cut's first paint was folded", "61.00 ms", "60 ms", "node-7"}},
		{"a read at 401 ms of server time", before("list-84d-compare-repo-held", 20, budget84Ms, 401, true),
			[]string{"list-84d-compare-repo-held", "before its cut's first paint was folded", "401 ms", "400 ms", "node-7"}},
		{"a read whose server time the server did not log", before("list-28d-held", 20, budget28Ms, -1, true),
			[]string{"list-28d-held", "before its cut's first paint was folded", "-1 ms", "400 ms", "node-7"}},
		{"an 84-day read at 149 ms of database time and 399 ms of server time", before("list-84d-compare-held", 149, budget84Ms, 399, true), nil},
		{"a read whose items differ", before("list-28d-held", 10, budget28Ms, 50, false),
			[]string{"list-28d-held", "before its cut's first paint was folded", "other items", "list-28d-held-ready"}},
	} {
		for _, tenTimes := range []bool{false, true} {
			judged := &report{prefix: "RESULT", tenTimes: tenTimes}
			lines := printed(t, func() { judgeStaleReads(judged, false, []staleRead{row.read}) })
			want := fmt.Sprintf("RESULT k16 held case=%s budget_ms=%.0f server_budget_ms=%d\n", row.read.name, row.read.budgetMs, budgetServerMs)
			if !strings.Contains(lines, want) {
				t.Errorf("%s (ten times %t) printed %q; want its RESULT line with its budgets, %q", row.name, tenTimes, lines, want)
			}
			if len(judged.records) != 0 {
				t.Errorf("%s (ten times %t) was recorded %q; want no record, since the ruling gates it at both rates", row.name, tenTimes, judged.records)
			}
			if row.fails == nil {
				if len(judged.fails) != 0 {
					t.Errorf("%s (ten times %t) was judged %q; want no failure", row.name, tenTimes, judged.fails)
				}
				continue
			}
			if len(judged.fails) != 1 {
				t.Errorf("%s (ten times %t) was judged %q; want one failure", row.name, tenTimes, judged.fails)
				continue
			}
			for _, word := range row.fails {
				if !strings.Contains(judged.fails[0], word) {
					t.Errorf("%s (ten times %t) was judged %q, which does not name %q", row.name, tenTimes, judged.fails[0], word)
				}
			}
		}
	}
}

// TestAHeldWritesPhaseThatTimedTooFewReadsFails: the held-writes phase of k16 times the reads of
// each cut a write marks while the fold of its first paints is held. A phase that timed fewer than
// four such reads in all, or none of one of its writes, measured too little of that window to gate
// it, and fails; one that timed four, one of each write at least, passes.
func TestAHeldWritesPhaseThatTimedTooFewReadsFails(t *testing.T) {
	t.Parallel()
	writes := []string{"move-away", "move-back", "settings-save"}
	for _, row := range []struct {
		name  string
		timed map[string]int
		fails []string
	}{
		{"no read made while a fold was held", map[string]int{}, []string{"0 reads", "fewer than 4", "move-away", "move-back", "settings-save"}},
		{"three reads", map[string]int{"move-away": 1, "move-back": 1, "settings-save": 1}, []string{"3 reads", "fewer than 4"}},
		{"four reads, none of the settings save", map[string]int{"move-away": 2, "move-back": 2}, []string{"settings-save"}},
		{"four reads", map[string]int{"move-away": 2, "move-back": 1, "settings-save": 1}, nil},
	} {
		judged := &report{prefix: "RESULT"}
		judgeHeldWrites(judged, writes, row.timed)
		if row.fails == nil {
			if len(judged.fails) != 0 {
				t.Errorf("a phase with %s was judged %q; want no failure", row.name, judged.fails)
			}
			continue
		}
		joined := strings.Join(judged.fails, "\n")
		for _, word := range row.fails {
			if !strings.Contains(joined, word) {
				t.Errorf("a phase with %s was judged %q, which does not name %q", row.name, judged.fails, word)
			}
		}
	}
}
