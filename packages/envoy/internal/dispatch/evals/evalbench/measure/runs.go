package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/legion/legionbench"
)

// The first paint's runs (k8): run.sh paints this head's first paint EVALBENCH_PAINT_RUNS times, 8
// by default, each as the first requests after a fresh start of the server, and each run's paint
// (`measure paint -run <n> -runs-file <file>`) appends its reads to the file, one line a run, once
// it has judged them. `measure runs` then reads the file and prints, for each read and each group
// of reads, its database time in every run with the median and the maximum of the runs, and fails
// a read or a group that is over its budget in any run, naming the runs; at ten times the stated
// run rate, where no check gates the database time, and for the Delivery group at this slice, that
// line is a RECORD line (report.overStated). The budget binds every run, not the median: k8 holds
// each of the runs to it. A file that does not hold each of the runs 1 to -runs once, or a run that
// lacks a read another run made, fails too, at any rate, since a run that ended before it recorded
// its reads would otherwise leave the median and the maximum to the runs that passed.
//
// Head mode's main arm (job.sh) paints the Delivery group as many times at main, the base, into a
// runs file of its own (mode base-delivery), and `measure compare` sets the two files side by side
// (judgeAgainstMain).

// paintRun is one run's reads as the runs file holds them.
type paintRun struct {
	Run   int         `json:"run"`
	Reads []paintRead `json:"reads"`
}

// paintRead is one read of a run: its database time, its own budget and its group's, none where
// zero, and whether it is a read of the Delivery group (paintCase.delivery).
type paintRead struct {
	Name          string  `json:"name"`
	DBMs          float64 `json:"db_ms"`
	BudgetMs      float64 `json:"budget_ms,omitempty"`
	Group         string  `json:"group,omitempty"`
	GroupBudgetMs float64 `json:"group_budget_ms,omitempty"`
	Delivery      bool    `json:"delivery,omitempty"`
}

// runOf is the run's reads as the runs file holds them: each measured read's own database time
// (dbMs of its own statements, the time judgePaint judges), its budgets and whether it is a read of
// the Delivery group.
func runOf(run int, measured []measuredCase) paintRun {
	line := paintRun{Run: run, Reads: make([]paintRead, len(measured))}
	for index, one := range measured {
		line.Reads[index] = paintRead{Name: one.name, DBMs: dbMs(one.own), BudgetMs: one.budgetMs, Group: one.group, GroupBudgetMs: one.groupBudgetMs,
			Delivery: one.delivery}
	}
	return line
}

// recordRun appends the run's line to path.
func recordRun(path string, run paintRun) error {
	encoded, err := json.Marshal(run)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := file.Write(append(encoded, '\n')); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

// readRuns is every run path holds, in the order they were appended.
func readRuns(path string) ([]paintRun, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read the runs file: %w", err)
	}
	defer file.Close()
	var runs []paintRun
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 16<<20)
	for scanner.Scan() {
		var run paintRun
		if err := json.Unmarshal(scanner.Bytes(), &run); err != nil {
			return nil, fmt.Errorf("read the runs file %s: line %d: %w", path, len(runs)+1, err)
		}
		runs = append(runs, run)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read the runs file %s: %w", path, err)
	}
	return runs, nil
}

// runSeries is one read's or one group's database time over the runs, in run order, and whether it
// is the Delivery group's (paintRead.Delivery).
type runSeries struct {
	name     string
	budgetMs float64
	delivery bool
	runs     []int
	values   []float64
}

// seriesOf is each read's and each group's database time over runs, in run order, a group's in a
// run being the sum of its reads' there.
func seriesOf(runs []paintRun) (reads, groups []*runSeries) {
	runs = slices.Clone(runs)
	slices.SortStableFunc(runs, func(a, b paintRun) int { return a.Run - b.Run })
	find := func(list *[]*runSeries, name string, budget float64, delivery bool) *runSeries {
		for _, one := range *list {
			if one.name == name {
				return one
			}
		}
		one := &runSeries{name: name, budgetMs: budget, delivery: delivery}
		*list = append(*list, one)
		return one
	}
	for _, run := range runs {
		sums := map[string]float64{}
		for _, read := range run.Reads {
			one := find(&reads, read.Name, read.BudgetMs, read.Delivery)
			one.runs, one.values = append(one.runs, run.Run), append(one.values, read.DBMs)
			if read.Group != "" {
				find(&groups, read.Group, read.GroupBudgetMs, read.Delivery)
				sums[read.Group] += read.DBMs
			}
		}
		for _, group := range groups {
			if sum, measured := sums[group.name]; measured {
				group.runs, group.values = append(group.runs, run.Run), append(group.values, sum)
			}
		}
	}
	return reads, groups
}

// judgeRuns prints each read's and each group's database time over runs, with the median and the
// maximum, and fails one over its budget in any run (judgeSeries), a file that does not hold each of
// the runs 1 to want once, and a read or a group missing from a run.
func judgeRuns(r *report, runs []paintRun, want int) {
	counts := map[int]int{}
	for _, run := range runs {
		counts[run.Run]++
	}
	held := slices.Sorted(maps.Keys(counts))
	complete := len(runs) == want
	for number := 1; number <= want; number++ {
		complete = complete && counts[number] == 1
	}
	if !complete {
		r.fail("k8 the runs file holds %d runs, numbered %v, not each of the runs 1 to %d once", len(runs), held, want)
	}
	reads, groups := seriesOf(runs)
	for _, one := range reads {
		judgeSeries(r, "case", one, len(runs))
	}
	for _, one := range groups {
		judgeSeries(r, "group", one, len(runs))
	}
}

// judgeSeries prints one read's or group's line over the runs and fails it where it lacks a run, or
// where a run is over its budget, which k8 states at the stated run rate (report.overStated, which
// prints a RECORD line instead for the Delivery group and at ten times that rate).
func judgeSeries(r *report, kind string, one *runSeries, runs int) {
	budget := "none"
	if one.budgetMs > 0 {
		budget = fmt.Sprintf("%.0f", one.budgetMs)
	}
	r.result("k8 %s=%s runs=%d db_ms=%s median_db_ms=%.2f max_db_ms=%.2f budget_ms=%s", kind, one.name, len(one.values),
		formatMs(one.values), legionbench.Median(one.values), slices.Max(one.values), budget)
	if len(one.values) != runs {
		r.fail("k8 %s=%s was measured in runs %v alone, of %d", kind, one.name, one.runs, runs)
	}
	if one.budgetMs <= 0 {
		return
	}
	var over []string
	for index, value := range one.values {
		if value > one.budgetMs {
			over = append(over, fmt.Sprintf("%d (%.2f ms)", one.runs[index], value))
		}
	}
	if len(over) > 0 {
		r.overStated(one.delivery, "k8 %s=%s is over its budget of %.0f ms in %d of %d runs: run %s", kind, one.name, one.budgetMs, len(over), len(one.values),
			strings.Join(over, ", run "))
	}
}

// judgeAgainstMain is k3's judgement of the Delivery group at this slice (INFRA-6238 Verification
// v13 k3), which times main's GET /api/v1/delivery/timeline and /api/v1/delivery/measures reads that
// Slice 9 (#3976) replaces: head is the head's runs, and main the main arm's (job.sh), the same
// reads made of main at the base, the merge base, as many times, each as the first requests after
// a fresh start of main's server, on the same node, over the same fixture. For each read of the
// Delivery group (paintRead.Delivery) and for the group's sum it prints both arms' database time in
// every run, the head's median and main's largest, the base and the node, whose machine type the
// launcher records beside the log (job.yaml), and it fails the read where the head's median is
// above main's largest. A read one arm made and the other did not, one measured in other than want
// runs at either arm, and a head with no Delivery read fail too, since a median or a largest of
// fewer runs, or of none, would judge the runs that passed.
func judgeAgainstMain(r *report, head, main []paintRun, want int, base, node string) {
	headReads, headGroups := seriesOf(head)
	mainReads, mainGroups := seriesOf(main)
	judged := 0
	for _, kind := range []struct {
		name       string
		head, main []*runSeries
	}{{"case", headReads, mainReads}, {"group", headGroups, mainGroups}} {
		atMain := map[string]*runSeries{}
		for _, one := range kind.main {
			if one.delivery {
				atMain[one.name] = one
			}
		}
		for _, one := range kind.head {
			if !one.delivery {
				continue
			}
			judged++
			other, measured := atMain[one.name]
			delete(atMain, one.name)
			if !measured {
				r.fail("k3 delivery %s=%s: main at the base %s measured no such read, so the head's is judged beside nothing, on node %s", kind.name, one.name, base, node)
				continue
			}
			headMedian, mainMax := legionbench.Median(one.values), slices.Max(other.values)
			r.result("k3 delivery %s=%s head_runs=%d head_db_ms=%s main_runs=%d main_db_ms=%s head_median_db_ms=%.2f main_max_db_ms=%.2f base=%s node=%s",
				kind.name, one.name, len(one.values), formatMs(one.values), len(other.values), formatMs(other.values), headMedian, mainMax, base, node)
			if len(one.values) != want || len(other.values) != want {
				r.fail("k3 delivery %s=%s was measured in %d runs at the head and %d at main, not %d at each", kind.name, one.name, len(one.values), len(other.values), want)
			}
			if headMedian > mainMax {
				r.fail("k3 delivery %s=%s: the head's median database time, %.2f ms, is above the largest of main's runs, %.2f ms, main at the base %s, on node %s",
					kind.name, one.name, headMedian, mainMax, base, node)
			}
		}
		for _, name := range slices.Sorted(maps.Keys(atMain)) {
			r.fail("k3 delivery %s=%s was measured at main, the base %s, and not at the head, on node %s", kind.name, name, base, node)
		}
	}
	if judged == 0 {
		r.fail("k3 delivery: the head's runs hold no read of the Delivery group, so none was judged beside main at the base %s", base)
	}
}
