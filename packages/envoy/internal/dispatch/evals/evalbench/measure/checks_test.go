package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
)

// printed runs fn and answers what it printed on standard output. A test that calls it does not
// run in parallel: go test runs the package's tests that do not call t.Parallel one at a time, and
// those that do only once every one of those has run, so no other test runs beside it and the
// output is fn's alone.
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
		return staleRead{name: name, line: "k16 fallback case=" + name, dbMs: ms, budgetMs: budget, statements: 12, painted: painted, equal: equal}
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
// the table.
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
// (dispatch://INFRA-2916/comment/9453df11-fa88-4ddf-a284-3940ca9d12b1), as
// dispatch://INFRA-6238/comment/2ce75dbb-212c-4b4a-a238-3010911e9eb7 corrects it (INFRA-6238
// Verification v15 k3), a read made before a marked cut's first paint is folded, as a held write's
// read made before the merge of its cut's staged first paint is, is held to the budgets of a read
// after the fold. At the stated rate its database time is held to 150 ms for an 84-day read with a
// compare range and to 60 ms for the 28-day read, and its server time to the first paint's 400 ms;
// at ten times the stated rate its server time is held to the 400 ms, with its database time
// counted inside it, so a database time over 150 ms or 60 ms prints a RECORD line there and fails
// nothing. Each read over a bound is judged one FAIL line, or one RECORD line, which names the
// read, that it was made before the merge of its cut's staged first paint, its time, its bound and
// the node; a read within every bound is judged none, and one whose items differ from the read it
// is set beside fails at either rate. k16's pg_sleep(0.2) control, 200 ms more database time on a
// read, fails at the stated rate. Its RESULT line states the budgets.
func TestAReadBeforeAMarkedCutsFirstPaintIsHeldToTheBudgetsOfAReadAfterIt(t *testing.T) {
	before := func(name string, ms, budget, serverMs float64, equal bool) staleRead {
		return staleRead{check: "k16 held", name: name, line: "k16 held case=" + name, node: "node-7", against: name + "-ready",
			dbMs: ms, budgetMs: budget, serverMs: serverMs, serverBudgetMs: budgetServerMs, statements: 12, staged: true, equal: equal}
	}
	for _, row := range []struct {
		name string
		read staleRead
		// fails and tenTimes are the words of its one FAIL line at the stated rate and at ten times
		// it, and recorded those of its one RECORD line at ten times; none where nil.
		fails, tenTimes, recorded []string
	}{
		{"an 84-day read at 151 ms of database time", before("list-84d-compare-held", 151, budget84Ms, 120, true),
			[]string{"list-84d-compare-held", "before the merge of its cut's staged first paint", "151.00 ms", "150 ms", "node-7"}, nil,
			[]string{"list-84d-compare-held", "before the merge of its cut's staged first paint", "151.00 ms", "150 ms", "node-7"}},
		{"an 84-day read one window back at 151 ms of database time", before("list-84d-compare-repo-past-held", 151, budget84Ms, 120, true),
			[]string{"list-84d-compare-repo-past-held", "before the merge of its cut's staged first paint", "151.00 ms", "150 ms", "node-7"}, nil,
			[]string{"list-84d-compare-repo-past-held", "151.00 ms", "150 ms"}},
		{"a 28-day read at 61 ms of database time", before("list-28d-repo-held", 61, budget28Ms, 120, true),
			[]string{"list-28d-repo-held", "before the merge of its cut's staged first paint", "61.00 ms", "60 ms", "node-7"}, nil,
			[]string{"list-28d-repo-held", "61.00 ms", "60 ms"}},
		{"an 84-day read at 20 ms with 200 ms more database time, k16's pg_sleep(0.2) control", before("list-84d-compare-repo-held", 220, budget84Ms, 260, true),
			[]string{"list-84d-compare-repo-held", "before the merge of its cut's staged first paint", "220.00 ms", "150 ms", "node-7"}, nil,
			[]string{"list-84d-compare-repo-held", "220.00 ms", "150 ms"}},
		{"a 28-day read at 15 ms with 200 ms more database time, k16's pg_sleep(0.2) control", before("list-28d-held", 215, budget28Ms, 250, true),
			[]string{"list-28d-held", "before the merge of its cut's staged first paint", "215.00 ms", "60 ms", "node-7"}, nil,
			[]string{"list-28d-held", "215.00 ms", "60 ms"}},
		{"a read at 401 ms of server time", before("list-84d-compare-repo-held", 20, budget84Ms, 401, true),
			[]string{"list-84d-compare-repo-held", "before the merge of its cut's staged first paint", "401 ms", "400 ms", "node-7"},
			[]string{"list-84d-compare-repo-held", "before the merge of its cut's staged first paint", "401 ms", "400 ms", "node-7"}, nil},
		{"a read whose server time the server did not log", before("list-28d-held", 20, budget28Ms, -1, true),
			[]string{"list-28d-held", "before the merge of its cut's staged first paint", "-1 ms", "400 ms", "node-7"},
			[]string{"list-28d-held", "before the merge of its cut's staged first paint", "-1 ms", "400 ms", "node-7"}, nil},
		{"an 84-day read at 149 ms of database time and 399 ms of server time", before("list-84d-compare-held", 149, budget84Ms, 399, true), nil, nil, nil},
		{"a read whose items differ", before("list-28d-held", 10, budget28Ms, 50, false),
			[]string{"list-28d-held", "before the merge of its cut's staged first paint", "other items", "list-28d-held-ready"},
			[]string{"list-28d-held", "before the merge of its cut's staged first paint", "other items", "list-28d-held-ready"}, nil},
	} {
		for _, tenTimes := range []bool{false, true} {
			judged := &report{prefix: "RESULT", tenTimes: tenTimes}
			lines := printed(t, func() { judgeStaleReads(judged, false, []staleRead{row.read}) })
			want := fmt.Sprintf("RESULT k16 held case=%s budget_ms=%.0f server_budget_ms=%d\n", row.read.name, row.read.budgetMs, budgetServerMs)
			if !strings.Contains(lines, want) {
				t.Errorf("%s (ten times %t) printed %q; want its RESULT line with its budgets, %q", row.name, tenTimes, lines, want)
			}
			fails, recorded := row.fails, []string(nil)
			if tenTimes {
				fails, recorded = row.tenTimes, row.recorded
			}
			judgedOne(t, fmt.Sprintf("%s (ten times %t)", row.name, tenTimes), "judged", judged.fails, fails)
			judgedOne(t, fmt.Sprintf("%s (ten times %t)", row.name, tenTimes), "recorded", judged.records, recorded)
		}
	}
}

// judgedOne fails t unless lines, what a read was judged or recorded, is one line naming each of
// words, or none where words is nil.
func judgedOne(t *testing.T, read, how string, lines, words []string) {
	t.Helper()
	if words == nil {
		if len(lines) != 0 {
			t.Errorf("%s was %s %q; want none", read, how, lines)
		}
		return
	}
	if len(lines) != 1 {
		t.Errorf("%s was %s %q; want one line", read, how, lines)
		return
	}
	for _, word := range words {
		if !strings.Contains(lines[0], word) {
			t.Errorf("%s was %s %q, which does not name %q", read, how, lines[0], word)
		}
	}
}

// TestAtTenTimesAReadOfAMarkedCutHoldsItsServerTimeWithItsDatabaseTimeInside: at ten times the
// stated rate a read of a marked cut's first paint, made before the fold or after it, holds the
// first paint's 0.4 s of server time, with its database time counted inside it, and no bound of
// its own on its database time (INFRA-6238 Verification v15 k3). So t2's fallback read with every
// eval marked, at 166.51 ms of database time and 334 ms of server time, passes there, its database
// time printed on a RECORD line beside the 150 ms the stated rate holds it to, and the same read
// at 401 ms of server time fails; at the stated rate the same read fails on its 150 ms.
func TestAtTenTimesAReadOfAMarkedCutHoldsItsServerTimeWithItsDatabaseTimeInside(t *testing.T) {
	t.Parallel()
	read := func(serverMs float64, painted bool) staleRead {
		name := "list-84d-compare-stale-all"
		if painted {
			name += "-ready"
		}
		return staleRead{check: "k16 fallback", name: name, node: "node-2", against: "the read of the stored figures with no mark",
			line: "k16 fallback case=" + name + " marked_evals=all", dbMs: 166.51, budgetMs: budget84Ms,
			serverMs: serverMs, serverBudgetMs: budgetServerMs, statements: 12, painted: painted, equal: true}
	}
	for _, painted := range []bool{false, true} {
		when := "a read made before the fold"
		if painted {
			when = "a read made after the fold"
		}
		judged := &report{prefix: "RESULT", tenTimes: true}
		judgeStaleReads(judged, false, []staleRead{read(334, painted)})
		judgedOne(t, when+" at ten times, at 166.51 ms of database time and 334 ms of server time", "judged", judged.fails, nil)
		judgedOne(t, when+" at ten times, at 166.51 ms of database time and 334 ms of server time", "recorded", judged.records,
			[]string{"166.51 ms of database time", "150 ms at the stated run rate", "node-2"})

		judged = &report{prefix: "RESULT", tenTimes: true}
		judgeStaleReads(judged, false, []staleRead{read(401, painted)})
		judgedOne(t, when+" at ten times, at 401 ms of server time", "judged", judged.fails, []string{"401 ms of server time", "400 ms", "node-2"})

		judged = &report{prefix: "RESULT"}
		judgeStaleReads(judged, false, []staleRead{read(334, painted)})
		judgedOne(t, when+" at the stated rate, at 166.51 ms of database time", "judged", judged.fails, []string{"166.51 ms of database time", "150 ms", "node-2"})
		judgedOne(t, when+" at the stated rate, at 166.51 ms of database time", "recorded", judged.records, nil)
	}
}

// TestAServedReadThatMeetsAMarkTheBootLeftIsJudgedByTheSameBounds: the boot folds the first paint
// of every marked cut, those its rename pass marks naming every eval among them, but gives up after
// cmd/dispatch's firstPaintBootTimeout and serves anyway, so a served read can meet a mark the
// boot left. That read holds the bounds of any read before a first paint (INFRA-6238 Verification
// v15 k3): only a read made before Serve is not timed. The fallback's read under its mark naming
// every eval, made before the fold, stands for it: at the stated rate g1's 170.64 ms of database
// time fails its 150 ms; at ten times the stated rate it passes within 0.4 s of server time, its
// database time a RECORD line, and fails over it.
func TestAServedReadThatMeetsAMarkTheBootLeftIsJudgedByTheSameBounds(t *testing.T) {
	t.Parallel()
	bootLeft := func(dbMs, serverMs float64) staleRead {
		return staleRead{check: "k16 fallback", name: "list-84d-compare-stale-all", node: "node-1", against: "the read of the stored figures with no mark",
			line: "k16 fallback case=list-84d-compare-stale-all marked_evals=all", dbMs: dbMs, budgetMs: budget84Ms,
			serverMs: serverMs, serverBudgetMs: budgetServerMs, statements: 12, equal: true}
	}
	for _, row := range []struct {
		name            string
		tenTimes        bool
		read            staleRead
		fails, recorded []string
	}{
		{"at the stated rate, at 170.64 ms of database time", false, bootLeft(170.64, 334),
			[]string{"list-84d-compare-stale-all", "before its cut's first paint was folded", "170.64 ms", "150 ms", "node-1"}, nil},
		{"at the stated rate, within every bound", false, bootLeft(120, 300), nil, nil},
		{"at ten times the stated rate, at 170.64 ms of database time and 334 ms of server time", true, bootLeft(170.64, 334), nil,
			[]string{"list-84d-compare-stale-all", "before its cut's first paint was folded", "170.64 ms", "150 ms"}},
		{"at ten times the stated rate, at 410 ms of server time", true, bootLeft(120, 410),
			[]string{"list-84d-compare-stale-all", "before its cut's first paint was folded", "410 ms", "400 ms", "node-1"}, nil},
	} {
		judged := &report{prefix: "RESULT", tenTimes: row.tenTimes}
		judgeStaleReads(judged, false, []staleRead{row.read})
		judgedOne(t, "a served read that meets the boot's mark of every eval "+row.name, "judged", judged.fails, row.fails)
		judgedOne(t, "a served read that meets the boot's mark of every eval "+row.name, "recorded", judged.records, row.recorded)
	}
}

// TestAMarkedCutsReadThatCountedNoStatementOfItsOwnFails: a read of a marked cut's first paint
// whose every statement the attribution set in the background counts no statement of its own, and
// its 0 ms of database time measures nothing. So it fails once, naming its check, the read and the
// node, at the stated rate and at ten times it, whether the fallback made it before its cut's
// first paint was folded (-stale) or after (-ready), or a held write made it before the merge of
// its cut's staged first paint (-held) or after (-held-ready). The same read with its own
// statements counted, within every bound, is judged and recorded nothing at either rate, and the
// information round judges neither.
func TestAMarkedCutsReadThatCountedNoStatementOfItsOwnFails(t *testing.T) {
	t.Parallel()
	for _, kind := range []struct {
		name, check     string
		staged, painted bool
	}{
		{"list-84d-compare-repo-stale", "k16 fallback", false, false},
		{"list-84d-compare-repo-stale-ready", "k16 fallback", false, true},
		{"list-84d-compare-repo-held", "k16 held", true, false},
		{"list-84d-compare-repo-held-ready", "k16 held", true, true},
	} {
		for _, statements := range []int{0, 12} {
			dbMs := 0.0
			var fails []string
			if statements == 0 {
				fails = []string{kind.check, kind.name, "node-3"}
			} else {
				dbMs = 20
			}
			read := staleRead{check: kind.check, name: kind.name, line: kind.check + " case=" + kind.name, node: "node-3", against: kind.name + "'s pair",
				dbMs: dbMs, budgetMs: budget84Ms, serverMs: 120, serverBudgetMs: budgetServerMs, statements: statements,
				staged: kind.staged, painted: kind.painted, equal: true}
			for _, tenTimes := range []bool{false, true} {
				what := fmt.Sprintf("%s with %d statements of its own (ten times %t)", kind.name, statements, tenTimes)
				judged := &report{prefix: "RESULT", tenTimes: tenTimes}
				judgeStaleReads(judged, false, []staleRead{read})
				judgedOne(t, what, "judged", judged.fails, fails)
				judgedOne(t, what, "recorded", judged.records, nil)
			}
			informed := &report{prefix: "INFO"}
			judgeStaleReads(informed, true, []staleRead{read})
			judgedOne(t, fmt.Sprintf("%s with %d statements of its own in the information round", kind.name, statements), "judged", informed.fails, nil)
		}
	}
}

// TestTheOpenP0ReadIsARecordAtThisSlice: k13's open-P0 read, the unowned-P0 list that k13 held to
// issues_open_p0 alone, prints as a RECORD line after its plan and fails nothing at this slice
// (INFRA-6238 Verification v14 k3), in this head's arm and in head mode's main arm, whatever its
// plan shows. g1's plan of main's read since #5854, which seeds from issues_open_p0 and
// issues_done_p0 and descends the issue tree by a hash join over a sequential scan of issues, is
// recorded with what it shows, in both arms; so is a plan through issues_open_p0 alone.
func TestTheOpenP0ReadIsARecordAtThisSlice(t *testing.T) {
	descent := `Sort  (cost=27811.67..27811.67 rows=1 width=68) (actual time=9.201..9.207 rows=20.00 loops=1)
  Sort Key: p0.number
  CTE p0
    ->  Recursive Union  (cost=0.14..27694.53 rows=4685 width=250) (actual time=0.020..8.745 rows=687.00 loops=1)
          ->  Append  (cost=0.14..711.73 rows=655 width=200) (actual time=0.018..1.038 rows=655.00 loops=1)
                ->  Index Scan using issues_open_p0 on issues c  (cost=0.14..132.88 rows=175 width=250) (actual time=0.018..0.403 rows=210.00 loops=1)
                ->  Index Scan using issues_done_p0 on issues c_1  (cost=0.27..575.58 rows=480 width=250) (actual time=0.016..0.580 rows=445.00 loops=1)
          ->  Hash Join  (cost=2502.98..2693.60 rows=403 width=250) (actual time=3.619..3.705 rows=16.00 loops=2)
                Hash Cond: (d.key = c_2.parent_key)
                ->  WorkTable Scan on p0 d  (cost=0.00..147.38 rows=2183 width=36) (actual time=0.001..0.051 rows=343.50 loops=2)
                ->  Hash  (cost=2478.63..2478.63 rows=1948 width=256) (actual time=7.200..7.201 rows=683.00 loops=1)
                      ->  Seq Scan on issues c_2  (cost=0.00..2478.63 rows=1948 width=256) (actual time=0.012..6.818 rows=1948.00 loops=1)
                            Filter: (priority IS NULL)
  ->  CTE Scan on p0  (cost=0.00..117.12 rows=1 width=68) (actual time=0.040..9.187 rows=20.00 loops=1)
        Filter: ((claimed_by IS NULL) AND (route IS NULL) AND (status <> 'done'::text) AND (project_key = 'INFRA'::text))`
	openAlone := `Sort  (cost=8.17..8.18 rows=1 width=68)
  Sort Key: number
  ->  Index Scan using issues_open_p0 on issues  (cost=0.14..8.16 rows=1 width=68)
        Filter: ((claimed_by IS NULL) AND (route IS NULL) AND (project_key = 'INFRA'::text))`
	for _, row := range []struct {
		name, tag, plan string
		count           int
		want            string
	}{
		{"this head's plan of the descent, which reads issues by a sequential scan", " run=1", descent, 20,
			"RECORD run=1 k13 unowned_p0 project=INFRA count=20 uses_issues_open_p0=true uses_issues_done_p0=true seq_scan_of_issues=true\n"},
		{"the main arm's plan of the descent", " arm=main run=1", descent, 20,
			"RECORD arm=main run=1 k13 unowned_p0 project=INFRA count=20 uses_issues_open_p0=true uses_issues_done_p0=true seq_scan_of_issues=true\n"},
		{"a plan through issues_open_p0 alone", " run=1", openAlone, 3,
			"RECORD run=1 k13 unowned_p0 project=INFRA count=3 uses_issues_open_p0=true uses_issues_done_p0=false seq_scan_of_issues=false\n"},
	} {
		judged := &report{prefix: "RESULT", tag: row.tag}
		lines := printed(t, func() { recordOpenP0(judged, "INFRA", row.count, row.plan) })
		if lines != row.want || len(judged.fails) != 0 || len(judged.records) != 1 {
			t.Errorf("%s printed %q, judged %q and recorded %q; want the one line %q and no failure", row.name, lines, judged.fails, judged.records, row.want)
		}
	}
}

// TestAHeldWritesPhaseThatTimedTooFewReadsFails: the held-writes phase of k16 times the reads of
// each cut a write marks while the merge of its staged first paints is held. A phase that timed
// fewer than four such reads in all, or none of one of its writes, measured too little of that
// window to gate it, and fails; one that timed four, one of each write at least, passes.
func TestAHeldWritesPhaseThatTimedTooFewReadsFails(t *testing.T) {
	t.Parallel()
	writes := []string{"move-away", "move-back", "settings-save"}
	for _, row := range []struct {
		name  string
		timed map[string]int
		fails []string
	}{
		{"no read made while a merge was held", map[string]int{}, []string{"0 reads", "fewer than 4", "move-away", "move-back", "settings-save"}},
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
