package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestEachRunOfTheFirstPaintIsHeldToItsBudget: k8 holds every one of the first paint's eight runs
// to the budgets, so the runs fail when one run of one read is over its budget, whatever the median
// of the runs, which one slow run of eight leaves under it; and they fail when the file lacks a run,
// which a paint that ended before it recorded its reads leaves out, so the median and the maximum
// would be the passing runs' alone. Eight runs within every budget pass. The Delivery group's reads
// together over their 150 ms in one run print a RECORD line and no FAIL line at this slice
// (TestTheDeliveryGroupIsARecordAtThisSlice).
func TestEachRunOfTheFirstPaintIsHeldToItsBudget(t *testing.T) {
	read := func(name string, ms, budget float64, group string, groupBudget float64) measuredCase {
		return measuredCase{paintCase: paintCase{name: name, budgetMs: budget, group: group, groupBudgetMs: groupBudget, delivery: group != ""},
			own: []statement{{queryID: 1, query: "select 1", calls: 1, execMs: ms}}}
	}
	// judge records runs runs of the paint, each with the 28-day read's and the 84-day timeline's
	// database time times answers for it, into a runs file, and answers the FAIL and RECORD lines
	// the runs over it print when they ask for eight.
	judge := func(t *testing.T, runs int, times func(run int) (list28, timeline float64)) *report {
		path := filepath.Join(t.TempDir(), "paint-runs.jsonl")
		for run := 1; run <= runs; run++ {
			list28, timeline := times(run)
			measured := []measuredCase{
				read("list-84d-compare", 100, budget84Ms, "", 0),
				read("list-28d", list28, budget28Ms, "", 0),
				read("timeline-84d", timeline, 0, "timeline-84d-compare", budget84Ms),
				read("measures-compare-84d", 60, 0, "timeline-84d-compare", budget84Ms),
			}
			if err := recordRun(path, runOf(run, measured)); err != nil {
				t.Fatalf("record run %d: %v", run, err)
			}
		}
		recorded, err := readRuns(path)
		if err != nil {
			t.Fatalf("read the runs: %v", err)
		}
		judged := &report{prefix: "RESULT"}
		judgeRuns(judged, recorded, 8)
		return judged
	}
	steady := func(int) (float64, float64) { return 40, 70 }
	if judged := judge(t, 8, steady); len(judged.fails) != 0 || len(judged.records) != 0 {
		t.Errorf("eight runs within every budget printed the FAIL lines %q and the RECORD lines %q; want none", judged.fails, judged.records)
	}
	slowRead := func(run int) (float64, float64) {
		if run == 5 {
			return 72, 70
		}
		return 40, 70
	}
	if judged := judge(t, 8, slowRead); len(judged.fails) != 1 {
		t.Errorf("a 28-day read of 72 ms in run 5, against its 60 ms with a median of 40 ms, printed the FAIL lines %q; want 1", judged.fails)
	}
	slowGroup := func(run int) (float64, float64) {
		if run == 3 {
			return 40, 95
		}
		return 40, 70
	}
	if judged := judge(t, 8, slowGroup); len(judged.fails) != 0 || len(judged.records) != 1 ||
		!strings.Contains(judged.records[0], "k8 group=timeline-84d-compare is over its budget of 150 ms in 1 of 8 runs: run 3 (155.00 ms)") {
		t.Errorf("the 84-day timeline and its compare range's measures at 155 ms together in run 3, against their 150 ms, printed the FAIL lines %q and the RECORD lines %q; "+
			"want no FAIL line and one RECORD line naming the group", judged.fails, judged.records)
	}
	if judged := judge(t, 7, steady); len(judged.fails) != 1 {
		t.Errorf("a runs file of seven runs where eight were asked for printed the FAIL lines %q; want 1", judged.fails)
	}
}

// deliveryRuns records runs runs of cases into a runs file, each read's database time in a run what
// times answers for its name there, and answers them as the file holds them.
func deliveryRuns(t *testing.T, cases []paintCase, runs int, times func(run int, name string) float64) []paintRun {
	t.Helper()
	path := filepath.Join(t.TempDir(), "paint-runs.jsonl")
	for run := 1; run <= runs; run++ {
		measured := make([]measuredCase, len(cases))
		for index, one := range cases {
			measured[index] = measuredCase{paintCase: one, own: []statement{{queryID: 1, query: "select 1", calls: 1, execMs: times(run, one.name)}}}
		}
		if err := recordRun(path, runOf(run, measured)); err != nil {
			t.Fatalf("record run %d: %v", run, err)
		}
	}
	recorded, err := readRuns(path)
	if err != nil {
		t.Fatalf("read the runs: %v", err)
	}
	return recorded
}

// TestTheHeadsDeliveryMedianIsJudgedBesideMainsLargest: k3 judges the Delivery group at this slice
// beside main at the merge base, on the same node (INFRA-6238 Verification v13 k3): for each
// Delivery read and for the group's sum, the head's median database time over its eight runs fails
// where it is above the largest of main's eight runs, and passes at or below it. The line prints
// both arms' eight times, the head's median, main's largest, the base and the node, and judges no
// read of the evals' first paint. A read main did not make, a run one arm lacks, and a head with
// no Delivery read fail, since a median or a largest of fewer runs would judge the runs that passed.
// Each case is judged on its own: a read within main's largest passes beside one above it.
func TestTheHeadsDeliveryMedianIsJudgedBesideMainsLargest(t *testing.T) {
	today := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	const base, node = "9b6bc9ae34c614d2da0c54b70e2df278677da4fd", "gk3-node-1"
	// The head's eight runs: the evals' first paint (headCases) at 20 ms a read, the 84-day timeline
	// at 101 to 108 ms (median 104.50), its compare range's measures at 50 ms (the group's sum 151
	// to 158, median 154.50) and the 28-day timeline at 51 to 58 ms (median 54.50).
	head := deliveryRuns(t, headCases("INFRA", today, 1), 8, func(run int, name string) float64 {
		switch name {
		case "timeline-84d":
			return 100 + float64(run)
		case "measures-compare-84d":
			return 50
		case "timeline-28d":
			return 50 + float64(run)
		}
		return 20
	})
	// ofMain is runs runs of main's Delivery group (mainCases), each read at the time times answers
	// in every run.
	ofMain := func(runs int, times map[string]float64) []paintRun {
		return deliveryRuns(t, mainCases(today), runs, func(_ int, name string) float64 { return times[name] })
	}
	at := map[string]float64{"timeline-84d": 104.5, "measures-compare-84d": 50, "timeline-28d": 54.5}
	judged := &report{prefix: "RESULT"}
	lines := printed(t, func() { judgeAgainstMain(judged, head, ofMain(8, at), 8, base, node) })
	if len(judged.fails) != 0 {
		t.Errorf("a head whose every Delivery median equals main's largest was judged %q; want no failure", judged.fails)
	}
	for _, want := range []string{
		"RESULT k3 delivery case=timeline-84d head_runs=8 head_db_ms=[101.00 102.00 103.00 104.00 105.00 106.00 107.00 108.00] main_runs=8 " +
			"main_db_ms=[104.50 104.50 104.50 104.50 104.50 104.50 104.50 104.50] head_median_db_ms=104.50 main_max_db_ms=104.50 base=" + base + " node=" + node + "\n",
		"RESULT k3 delivery case=measures-compare-84d head_runs=8 ",
		"RESULT k3 delivery case=timeline-28d head_runs=8 head_db_ms=[51.00 52.00 53.00 54.00 55.00 56.00 57.00 58.00] main_runs=8 " +
			"main_db_ms=[54.50 54.50 54.50 54.50 54.50 54.50 54.50 54.50] head_median_db_ms=54.50 main_max_db_ms=54.50 base=" + base + " node=" + node + "\n",
		"RESULT k3 delivery group=timeline-84d-compare head_runs=8 head_db_ms=[151.00 152.00 153.00 154.00 155.00 156.00 157.00 158.00] main_runs=8 " +
			"main_db_ms=[154.50 154.50 154.50 154.50 154.50 154.50 154.50 154.50] head_median_db_ms=154.50 main_max_db_ms=154.50 base=" + base + " node=" + node + "\n",
	} {
		if !strings.Contains(lines, want) {
			t.Errorf("the comparison printed %q; want the line %q", lines, want)
		}
	}
	if strings.Contains(lines, "list-") || strings.Contains(lines, "view-evals") {
		t.Errorf("the comparison printed %q; want no read of the evals' first paint, which k8's bounds judge", lines)
	}

	// fails judges the head beside main's runs and answers the FAIL lines.
	fails := func(atMain []paintRun) []string {
		judged := &report{prefix: "RESULT"}
		printed(t, func() { judgeAgainstMain(judged, head, atMain, 8, base, node) })
		return judged.fails
	}
	below := map[string]float64{"timeline-84d": 104.5, "measures-compare-84d": 50, "timeline-28d": 54.49}
	if got := fails(ofMain(8, below)); len(got) != 1 || !strings.Contains(got[0], "case=timeline-28d: the head's median database time, 54.50 ms, is above the largest of main's runs, 54.49 ms") ||
		!strings.Contains(got[0], base) || !strings.Contains(got[0], node) {
		t.Errorf("a 28-day timeline whose head median of 54.50 ms is above main's largest of 54.49 ms was judged %q; want one failure naming the read, both times, the base and the node", got)
	}
	// main's runs alternate: the 84-day timeline at 108 and 90 ms, its measures at 40 and 60 ms,
	// so each read's largest is at or above the head's median and the group's largest, 150 ms, is
	// below the head's median of 154.50.
	alternating := deliveryRuns(t, mainCases(today), 8, func(run int, name string) float64 {
		odd := run%2 == 1
		switch {
		case name == "timeline-84d" && odd:
			return 108
		case name == "timeline-84d":
			return 90
		case name == "measures-compare-84d" && odd:
			return 40
		case name == "measures-compare-84d":
			return 60
		}
		return 54.5
	})
	if got := fails(alternating); len(got) != 1 || !strings.Contains(got[0], "group=timeline-84d-compare: the head's median database time, 154.50 ms, is above the largest of main's runs, 150.00 ms") {
		t.Errorf("a group whose head median of 154.50 ms is above main's largest sum of 150 ms, each read within main's largest, was judged %q; want one failure naming the group", got)
	}
	without := ofMain(8, at)
	for index := range without {
		without[index].Reads = slices.DeleteFunc(without[index].Reads, func(read paintRead) bool { return read.Name == "timeline-28d" })
	}
	if got := fails(without); len(got) != 1 || !strings.Contains(got[0], "case=timeline-28d: main at the base "+base+" measured no such read") {
		t.Errorf("main's runs with no 28-day timeline were judged %q; want one failure naming the read main did not make", got)
	}
	if got := fails(ofMain(7, at)); len(got) != 4 || !strings.Contains(got[0], "measured in 8 runs at the head and 7 at main, not 8 at each") {
		t.Errorf("seven runs of main where eight were asked for were judged %q; want a failure for each Delivery read and the group", got)
	}
	judged = &report{prefix: "RESULT"}
	printed(t, func() { judgeAgainstMain(judged, nil, ofMain(8, at), 8, base, node) })
	nothing := func(line string) bool {
		return strings.Contains(line, "the head's runs hold no read of the Delivery group")
	}
	if !slices.ContainsFunc(judged.fails, nothing) {
		t.Errorf("a head with no Delivery read was judged %q; want a failure saying nothing was judged beside main", judged.fails)
	}
}
