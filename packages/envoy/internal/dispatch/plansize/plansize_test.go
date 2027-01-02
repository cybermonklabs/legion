package plansize

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"testing"
	"time"
)

func task(t testing.TB, id string, tokens int, needs ...string) Task {
	t.Helper()
	bytes := tokens * 15 / 4
	if tokens%4 != 0 || Tokens(bytes) != tokens {
		t.Fatalf("task %s: %d tokens is no whole number of bytes at 3.75 bytes a token", id, tokens)
	}
	return Task{ID: id, Bytes: bytes, Needs: needs}
}

func requireValidCut(t *testing.T, tasks []Task, size Size) {
	t.Helper()
	cut := size.Cut
	if cut == nil {
		return
	}
	side := map[string]bool{}
	tokens := map[string]int{}
	for _, id := range cut.A.Tasks {
		side[id] = true
	}
	for index, task := range tasks {
		tokens[task.ID] = size.Tasks[index].Tokens
	}
	sum := func(ids []string) int {
		total := 0
		for _, id := range ids {
			total += tokens[id]
		}
		return total
	}
	if len(cut.A.Tasks)+len(cut.B.Tasks) != len(tasks) || sum(cut.A.Tasks) != cut.A.Tokens || sum(cut.B.Tasks) != cut.B.Tokens {
		t.Fatalf("cut %+v does not split the %d tasks with their tokens", cut, len(tasks))
	}
	if 3*cut.A.Tokens < size.Tokens || 3*cut.A.Tokens > 2*size.Tokens {
		t.Fatalf("part A holds %d of %d tokens, outside one third to two thirds", cut.A.Tokens, size.Tokens)
	}
	needs := 0
	for _, e := range edgesOf(tasks) {
		from, to := tasks[e.from].ID, tasks[e.to].ID
		if side[to] && !side[from] {
			t.Fatalf("task %s of part A needs %s of part B", to, from)
		}
		if side[from] && !side[to] {
			needs++
		}
	}
	if needs != cut.Needs {
		t.Fatalf("cut %+v has %d needs across it, says %d", cut, needs, cut.Needs)
	}
}

func bruteForceNeeds(tasks []Task) (int, bool) {
	weights := make([]int, len(tasks))
	total := 0
	for index, task := range tasks {
		weights[index] = Tokens(task.Bytes)
		total += weights[index]
	}
	edges := edgesOf(tasks)
	best, found := 0, false
	for mask := 1; mask < 1<<len(tasks)-1; mask++ {
		weight := 0
		for index := range tasks {
			if mask&(1<<index) != 0 {
				weight += weights[index]
			}
		}
		if 3*weight < total || 3*weight > 2*total {
			continue
		}
		needs, closed := 0, true
		for _, e := range edges {
			inFrom, inTo := mask&(1<<e.from) != 0, mask&(1<<e.to) != 0
			closed = closed && (inFrom || !inTo)
			if inFrom && !inTo {
				needs++
			}
		}
		if closed && (!found || needs < best) {
			best, found = needs, true
		}
	}
	return best, found
}

func randomPlan(rng *rand.Rand, n, maxNeeds int, acyclic bool) []Task {
	tasks := make([]Task, n)
	for index := range tasks {
		tasks[index] = Task{ID: fmt.Sprintf("t%d", index), Bytes: 200 + rng.IntN(20000)}
		for range rng.IntN(maxNeeds + 1) {
			switch need := rng.IntN(n); {
			case !acyclic:
				tasks[index].Needs = append(tasks[index].Needs, tasks[need].ID)
			case index > 0:
				tasks[index].Needs = append(tasks[index].Needs, tasks[rng.IntN(index)].ID)
			}
		}
	}
	return tasks
}

func TestTokensIsBytesOverThreeAndThreeQuartersRounded(t *testing.T) {
	for _, row := range []struct{ bytes, tokens int }{
		{0, 0}, {1, 0}, {2, 1}, {4, 1}, {5, 1}, {6, 2}, {375, 100}, {3749, 1000}, {3751, 1000}, {3752, 1001},
	} {
		if got := Tokens(row.bytes); got != row.tokens {
			t.Errorf("Tokens(%d) = %d, want %d", row.bytes, got, row.tokens)
		}
	}
}

func TestMeasureEstimatesEachTaskInOrderAndTheTotal(t *testing.T) {
	size := Measure([]Task{{ID: "t2", Bytes: 4650}, {ID: "t1", Bytes: 12412}, {ID: "t3", Bytes: 3300}})
	want := []TaskSize{{"t2", 1240}, {"t1", 3310}, {"t3", 880}}
	if !slices.Equal(size.Tasks, want) || size.Tokens != 5430 {
		t.Fatalf("Measure = %+v (total %d), want %+v (total 5430)", size.Tasks, size.Tokens, want)
	}
}

func TestTheCutOfAChainFallsBetweenItsHalves(t *testing.T) {
	tasks := []Task{task(t, "a", 40), task(t, "b", 40, "a"), task(t, "c", 40, "b"), task(t, "d", 40, "c")}
	size := Measure(tasks)
	requireValidCut(t, tasks, size)
	want := Cut{Needs: 1, Proved: true, A: Part{[]string{"a", "b"}, 80}, B: Part{[]string{"c", "d"}, 80}}
	if size.Cut == nil || size.Cut.Needs != want.Needs || !size.Cut.Proved ||
		!slices.Equal(size.Cut.A.Tasks, want.A.Tasks) || !slices.Equal(size.Cut.B.Tasks, want.B.Tasks) {
		t.Fatalf("cut of a chain = %+v, want %+v", size.Cut, want)
	}
}

func TestTheCutOfADiamondKeepsTheSharedNeedWithBothBranches(t *testing.T) {
	tasks := []Task{task(t, "a", 40), task(t, "b", 40, "a"), task(t, "c", 40, "a"), task(t, "d", 100, "b", "c")}
	size := Measure(tasks)
	requireValidCut(t, tasks, size)
	if size.Cut == nil || size.Cut.Needs != 2 || !slices.Equal(size.Cut.A.Tasks, []string{"a", "b", "c"}) || !slices.Equal(size.Cut.B.Tasks, []string{"d"}) {
		t.Fatalf("cut of a diamond = %+v, want a b c | d across 2 needs", size.Cut)
	}
}

func TestAPlanWithNoNeedsSplitsAcrossNone(t *testing.T) {
	tasks := []Task{task(t, "a", 40), task(t, "b", 60), task(t, "c", 100)}
	size := Measure(tasks)
	requireValidCut(t, tasks, size)
	if size.Cut == nil || size.Cut.Needs != 0 || !size.Cut.Proved || size.Cut.A.Tokens != 100 || size.Cut.B.Tokens != 100 {
		t.Fatalf("cut of a plan without needs = %+v, want two parts of 100 tokens across 0 needs", size.Cut)
	}
}

func TestAmongCutsWithTheFewestNeedsTheNearestHalvesWin(t *testing.T) {
	tasks := []Task{task(t, "a", 20), task(t, "b", 20, "a"), task(t, "c", 60, "b"), task(t, "d", 20, "c"), task(t, "e", 80, "d")}
	size := Measure(tasks)
	requireValidCut(t, tasks, size)
	if size.Cut == nil || size.Cut.Needs != 1 || size.Cut.A.Tokens != 100 {
		t.Fatalf("cut = %+v, want a b c (100 tokens) across 1 need rather than a b c d (120)", size.Cut)
	}
}

func TestNoCutWhereNoSplitThatHoldsItsNeedsIsBalanced(t *testing.T) {
	for _, row := range []struct {
		name  string
		tasks []Task
	}{
		{"b alone is a third, but it needs a", []Task{task(t, "a", 28), task(t, "b", 44, "a"), task(t, "c", 28, "b")}},
		{"one task holds more than two thirds", []Task{task(t, "a", 400), task(t, "b", 40), task(t, "c", 40)}},
		{"one task", []Task{task(t, "a", 40)}},
		{"no task", nil},
	} {
		if size := Measure(row.tasks); size.Cut != nil {
			t.Errorf("%s: cut = %+v, want none", row.name, size.Cut)
		}
	}
}

func TestANeedOnItselfOrOnNoTaskOfThePlanIsNoEdge(t *testing.T) {
	plain := []Task{task(t, "a", 40), task(t, "b", 40), task(t, "c", 40), task(t, "d", 40)}
	odd := []Task{task(t, "a", 40, "a"), task(t, "b", 40, "x", "b"), task(t, "c", 40, ""), task(t, "d", 40, "OTHER-1")}
	if edges := edgesOf(odd); len(edges) != 0 {
		t.Fatalf("edges of needs on themselves and on no task = %v, want none", edges)
	}
	want, got := Measure(plain), Measure(odd)
	requireValidCut(t, odd, got)
	if got.Cut == nil || got.Cut.Needs != 0 || !slices.Equal(got.Cut.A.Tasks, want.Cut.A.Tasks) {
		t.Fatalf("cut with odd needs = %+v, want the cut without them, %+v", got.Cut, want.Cut)
	}
}

func TestARepeatedNeedIsOneEdge(t *testing.T) {
	tasks := []Task{task(t, "a", 40), task(t, "b", 40, "a", "a")}
	if size := Measure(tasks); size.Cut == nil || size.Cut.Needs != 1 {
		t.Fatalf("cut = %+v, want 1 need across", size.Cut)
	}
}

func TestACycleOfNeedsStaysOnOneSide(t *testing.T) {
	tasks := []Task{task(t, "a", 40, "b"), task(t, "b", 40, "a"), task(t, "c", 80)}
	size := Measure(tasks)
	requireValidCut(t, tasks, size)
	if size.Cut == nil || size.Cut.Needs != 0 || size.Cut.A.Tokens != 80 {
		t.Fatalf("cut = %+v, want a b | c across 0 needs", size.Cut)
	}
	if size := Measure([]Task{task(t, "a", 40, "b"), task(t, "b", 40, "a"), task(t, "c", 20)}); size.Cut != nil {
		t.Fatalf("cut = %+v, want none: a alone would be balanced, but it needs b, which needs a", size.Cut)
	}
}

func TestTheCutOfSmallPlansIsTheSmallestAnExhaustiveSearchFinds(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for trial := range 600 {
		tasks := randomPlan(rng, 2+rng.IntN(11), 1+rng.IntN(3), trial%3 != 0)
		size := Measure(tasks)
		requireValidCut(t, tasks, size)
		want, found := bruteForceNeeds(tasks)
		switch {
		case found != (size.Cut != nil):
			t.Fatalf("trial %d: cut = %+v, want found=%v", trial, size.Cut, found)
		case found && (size.Cut.Needs != want || !size.Cut.Proved):
			t.Fatalf("trial %d: cut = %+v, want %d needs, proved", trial, size.Cut, want)
		}
	}
}

func TestTheCutOfALargePlanHoldsItsNeeds(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	for _, n := range []int{21, 60, 200} {
		tasks := randomPlan(rng, n, 3, true)
		size := Measure(tasks)
		if size.Cut == nil {
			t.Fatalf("%d tasks: no cut", n)
		}
		requireValidCut(t, tasks, size)
	}
}

func TestALargePlanFindsACutThatOnlyATaskWithItsNeedsMakes(t *testing.T) {
	tasks := []Task{{ID: "D", Bytes: 4500}}
	for i := range 26 {
		tasks = append(tasks, Task{ID: fmt.Sprintf("f%d", i), Bytes: 188})
	}
	tasks = append(tasks,
		Task{ID: "P", Bytes: 150},
		Task{ID: "H", Bytes: 33750, Needs: []string{"P"}},
		Task{ID: "K", Bytes: 12975, Needs: []string{"H"}},
	)
	size := Measure(tasks)
	requireValidCut(t, tasks, size)
	if size.Cut == nil || size.Cut.Needs != 1 || !slices.Equal(size.Cut.A.Tasks, []string{"P", "H"}) {
		t.Fatalf("cut = %+v, want A = P H across one need: no prefix of the order is balanced", size.Cut)
	}
}

func TestTheSearchOfALargePlanWithManyNeedsStopsWithinItsSteps(t *testing.T) {
	tasks := []Task{{ID: "D", Bytes: 36000}}
	for i := range 26 {
		tasks = append(tasks, Task{ID: fmt.Sprintf("f%d", i), Bytes: 1500})
	}
	tasks = append(tasks, Task{ID: "P", Bytes: 1200}, Task{ID: "H", Bytes: 270000, Needs: []string{"P"}})
	for i := range 171 {
		needs := []string{"H"}
		for j := 1; j <= 10 && j <= i; j++ {
			needs = append(needs, fmt.Sprintf("s%d", i-j))
		}
		tasks = append(tasks, Task{ID: fmt.Sprintf("s%d", i), Bytes: 600, Needs: needs})
	}
	start := time.Now()
	size := Measure(tasks)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Measure of %d tasks took %v, want the step bound to stop it within tens of milliseconds", len(tasks), elapsed)
	}
	requireValidCut(t, tasks, size)
	if size.Cut == nil {
		t.Fatalf("no cut, want one: P with H holds a third of the tokens")
	}
}

func TestAPlanOfMoreThanCutTasksTasksGetsItsEstimatesAndNoCut(t *testing.T) {
	chain := func(n int) []Task {
		tasks := []Task{{ID: "t0", Bytes: 600}}
		for i := 1; i < n; i++ {
			tasks = append(tasks, Task{ID: fmt.Sprintf("t%d", i), Bytes: 600, Needs: []string{fmt.Sprintf("t%d", i-1)}})
		}
		return tasks
	}
	if size := Measure(chain(CutTasks)); size.Cut == nil {
		t.Fatalf("a chain of %d tasks got no cut, want one", CutTasks)
	}
	size := Measure(chain(CutTasks + 1))
	if size.Cut != nil || len(size.Tasks) != CutTasks+1 || size.Tokens != (CutTasks+1)*Tokens(600) {
		t.Fatalf("a chain of %d tasks = %d estimates, %d tokens, a cut: %v; want every estimate, the total and no cut",
			CutTasks+1, len(size.Tasks), size.Tokens, size.Cut != nil)
	}
}

type referenceCut struct {
	IssueKey       string `json:"issue_key"`
	Tasks          []Task `json:"tasks"`
	NTasks         int    `json:"n_tasks"`
	MinCutDirected *int   `json:"min_cut_directed"`
	Method         string `json:"method"`
	ExactCut       *int   `json:"exact_cut"`
}

func TestTheCutsOfRealPlansMatchTheReferenceSearch(t *testing.T) {
	raw, err := os.ReadFile("testdata/cuts.json")
	if err != nil {
		t.Fatal(err)
	}
	var plans []referenceCut
	if err := json.Unmarshal(raw, &plans); err != nil {
		t.Fatal(err)
	}
	for _, plan := range plans {
		size := Measure(plan.Tasks)
		requireValidCut(t, plan.Tasks, size)
		got := func() *int {
			if size.Cut == nil {
				return nil
			}
			return &size.Cut.Needs
		}()
		switch {
		case len(plan.Tasks) != plan.NTasks:
			t.Errorf("%s: %d tasks, want %d", plan.IssueKey, len(plan.Tasks), plan.NTasks)
		case plan.Method == "exhaustive" && (got == nil) != (plan.MinCutDirected == nil):
			t.Errorf("%s: cut %+v, reference %v", plan.IssueKey, size.Cut, plan.MinCutDirected)
		case plan.Method == "exhaustive" && got != nil && (*got != *plan.MinCutDirected || !size.Cut.Proved):
			t.Errorf("%s: %d needs (proved %v), reference %d", plan.IssueKey, *got, size.Cut.Proved, *plan.MinCutDirected)
		case plan.Method != "exhaustive" && (got == nil || *got != *plan.ExactCut || *got > *plan.MinCutDirected):
			t.Errorf("%s: cut %+v, want %d needs, the integer program's answer, at most the reference bound %d", plan.IssueKey, size.Cut, *plan.ExactCut, *plan.MinCutDirected)
		}
	}
}

func BenchmarkMeasureTwoHundredTasks(b *testing.B) {
	tasks := randomPlan(rand.New(rand.NewPCG(5, 6)), 200, 3, true)
	for b.Loop() {
		Measure(tasks)
	}
}
