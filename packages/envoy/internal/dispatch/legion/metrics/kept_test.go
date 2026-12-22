package metrics

import (
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// productionTree is the shape of the largest tree of production INFRA on 2026-12-18, which the
// production read of dispatch://INFRA-4847/artifact/r9-facts-before-production-txt (v1) answered
// for INFRA-6366: 961 issues in its scope, of which 737 hold observations, 535,944 marks between
// them, 526,029 of them claim marks.
const (
	productionTreeIssues   = 961
	productionTreeObserved = 737
	productionTreeMarks    = 535944
	productionTreeClaims   = 526029
)

// keptTree is a population of issues issues of project, observed of which hold marks marks between
// them, claims of them claim marks spread over the six roles' claim fields and the rest phases,
// slots and waits, each issue with the keyed inputs a worked issue holds: four role events, six
// status marks, three handoffs, two runs, two plans and one ask turn. The marks are a second apart,
// as the intake writes changes, and the claim values the ones the daemon sends.
func keptTree(project string, issues, observed, marks, claims int, from time.Time) (*Population, []string) {
	population := &Population{Project: project, Issues: map[string]*Issue{}, phaseWork: map[string]struct{}{}}
	keys := make([]string, 0, issues)
	roles := []string{"architect", "planner", "implementer", "tester", "reviewer", "merger"}
	claimed := []string{`"working"`, `"idle"`, `"waiting"`}
	phases := []string{`"implementing"`, `"testing"`, `"reviewing"`, `"merging"`}
	at := from
	for index := range issues {
		key := fmt.Sprintf("%s-%d", project, index+1)
		issue := &Issue{Key: key, FirstRoleEvent: map[string]time.Time{}, Observed: map[string][]Mark{}}
		for _, role := range roles[:4] {
			issue.FirstRoleEvent[role] = at
		}
		for range 6 {
			issue.StatusMarks = append(issue.StatusMarks, Mark{At: at, Value: "in_progress"})
		}
		for version := range 3 {
			issue.Handoffs = append(issue.Handoffs, Handoff{Phase: "implement", Version: version + 1, At: at})
		}
		end := at.Add(time.Hour)
		issue.Runs = []StepRun{{Role: "deployer", Start: at, End: &end}, {Role: "deployer", Start: end}}
		issue.Plans = []RunPlan{{Made: at, Steps: []string{"implementer", "reviewer"}}, {Made: end, Steps: []string{"implementer", "tester", "reviewer"}}}
		population.askTurns = append(population.askTurns, askTurn{issue: key, by: key, span: Span{From: at, To: end}})
		population.Issues[key], population.Keys = issue, append(population.Keys, key)
		population.phaseWork[key] = struct{}{}
		keys = append(keys, key)
	}
	for mark := range marks {
		issue := population.Issues[keys[mark%observed]]
		at = at.Add(time.Second)
		var field, value string
		switch {
		case mark < claims:
			field, value = legion.ClaimFieldPrefix+roles[(mark/observed)%len(roles)], claimed[mark%len(claimed)]
		case mark%3 == 0:
			field, value = legion.FieldPhase, phases[mark%len(phases)]
		case mark%3 == 1:
			field, value = legion.FieldSlot, fmt.Sprint(mark%8)
		default:
			field, value = legion.FieldWaitingOn, fmt.Sprintf(`{"kind":"person","reason":"the owner's answer on ask %d"}`, mark)
		}
		issue.Observed[field] = append(issue.Observed[field], Mark{At: at, Value: value})
	}
	return population, keys
}

// heapInUse is the bytes of the heap that hold live objects, after a collection.
func heapInUse() uint64 {
	runtime.GC()
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats.HeapAlloc
}

// keptBytesPerRowAtMost is the most bytes one kept row may cost: what the consumer's budget of
// rows is multiplied by to state the memory the kept inputs may take (legionfacts' keptBudget).
const keptBytesPerRowAtMost = 96

// TestTheKeptInputsCostWhatTheBudgetSays (constraint 3, memory measured on the raw history the
// kept inputs hold): a Kept that keeps a cold computation of a tree of production's largest shape
// (productionTree: INFRA-6366's 961 issues, 535,944 marks, 98% of them claims), with each issue's
// keyed inputs beside them, holds that many rows, and the heap it holds once the population is gone
// costs at most keptBytesPerRowAtMost bytes a row. The test logs the measured bytes a row and the
// heap the consumer's budget of rows takes at that cost, which the pull request records.
//
//nolint:paralleltest // it reads the process's heap, which another test's allocations would move.
func TestTheKeptInputsCostWhatTheBudgetSays(t *testing.T) {
	from := time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)
	before := heapInUse()
	population, keys := keptTree("INFRA", productionTreeIssues, productionTreeObserved, productionTreeMarks, productionTreeClaims, from)
	kept := NewKept(10_000_000)
	kept.keep("INFRA", population, keptPlan{keyed: keys, observed: keys, phase: keys}, nil, 1, keys, keys)
	population, keys = nil, nil
	after := heapInUse()
	runtime.KeepAlive(population)

	if kept.Issues() != productionTreeIssues {
		t.Errorf("the kept inputs hold %d issues, want the tree's %d", kept.Issues(), productionTreeIssues)
	}
	keyedRows := productionTreeIssues * (1 + 4 + 6 + 3 + 2 + 2 + 1)
	if want := productionTreeIssues + productionTreeMarks + keyedRows; kept.Rows() != want {
		t.Errorf("the kept inputs hold %d rows, want the tree's %d issues, %d marks and %d keyed rows",
			kept.Rows(), productionTreeIssues, productionTreeMarks, keyedRows)
	}
	held := float64(after) - float64(before)
	perRow := held / float64(kept.Rows())
	t.Logf("kept %d issues, %d rows (%d issues, %d marks, %d keyed): heap %.1f MiB, %.1f bytes a row; at the consumer's budget of 4,000,000 rows that is %.0f MiB",
		kept.Issues(), kept.Rows(), productionTreeIssues, productionTreeMarks, keyedRows, held/(1<<20), perRow, perRow*4_000_000/(1<<20))
	if perRow > keptBytesPerRowAtMost {
		t.Errorf("a kept row costs %.1f bytes, over the %d the budget is stated at", perRow, keptBytesPerRowAtMost)
	}
	runtime.KeepAlive(kept)
}

// TestKeptForgetsTheIssuesUsedLongestAgo (constraint 3, eviction): a Kept over its budget forgets
// whole issues, those its computations used longest ago first, down to nine tenths of its budget,
// and never an issue of the computation that took it over while an older one is left: three trees
// of 110 rows each (10 issues, 90 marks and 10 keyed rows) are kept in turn under a budget of 250
// rows, so the third computation forgets the first tree and keeps the second and the third; a
// computation of the second then makes it the newest, and a fourth tree forgets the third, not the
// second. Each tree not held whole is read cold, every issue of it its plan holds no longer, the
// next time a computation's scope holds it.
func TestKeptForgetsTheIssuesUsedLongestAgo(t *testing.T) {
	t.Parallel()
	from := time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)
	kept := NewKept(250)
	trees := map[string][]string{}
	keepTree := func(project string, marks int) {
		population, keys := keptTree(project, 10, 10, marks, marks, from)
		for _, key := range keys {
			issue := population.Issues[key]
			issue.FirstRoleEvent, issue.StatusMarks, issue.Handoffs, issue.Runs, issue.Plans = map[string]time.Time{}, nil, nil, nil, nil
		}
		population.askTurns = nil
		trees[project] = keys
		plan := kept.plan(project, keys, keys)
		kept.keep(project, population, plan, nil, 1, keys, keys)
	}
	held := func(project string) bool {
		plan := kept.plan(project, trees[project], nil)
		return len(plan.observed) == 0
	}
	keepTree("A", 90)
	keepTree("B", 90)
	keepTree("C", 90)
	if held("A") || !held("B") || !held("C") {
		t.Errorf("after three trees over a budget of 250, A held %t, B %t, C %t; want only the two newest held", held("A"), held("B"), held("C"))
	}
	if kept.Rows() > 250 {
		t.Errorf("the kept inputs hold %d rows over the budget of 250", kept.Rows())
	}
	// A computation of B uses it again; the fourth tree then forgets C, used longer ago.
	population, keys := keptTree("B", 10, 10, 0, 0, from)
	kept.keep("B", population, kept.plan("B", keys, keys), nil, 1, keys, keys)
	keepTree("D", 90)
	if !held("B") || held("C") || !held("D") {
		t.Errorf("after B was used again and D kept, B held %t, C %t, D %t; want B and D", held("B"), held("C"), held("D"))
	}
	if kept.Rows() > 250 {
		t.Errorf("the kept inputs hold %d rows over the budget of 250", kept.Rows())
	}
}
