package workflowstore

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func seedWaits(t *testing.T, pool *store.Pool, blockers map[string][]string) {
	t.Helper()
	for issue, targets := range blockers {
		if _, err := pool.Exec(t.Context(), `
			insert into issue_links (issue_key, kind, target_key) select $1, 'blocked_by', unnest($2::text[])
		`, issue, targets); err != nil {
			t.Fatalf("block %s by %v: %v", issue, targets, err)
		}
	}
}

func seedOpenIssues(t *testing.T, pool *store.Pool, first, last int) {
	t.Helper()
	var issues []seededIssue
	for number := first; number <= last; number++ {
		issues = append(issues, seededIssue{fmt.Sprintf("LEG-%d", number), "todo", nil})
	}
	seedIssues(t, pool, "LEG", issues...)
}

func needOfIssue(issue string) TaskNeed {
	return TaskNeed{Reference: "dispatch://" + issue, Issue: issue}
}

func needOfTask(issue, task string) TaskNeed {
	return TaskNeed{Reference: "dispatch://" + issue + "/tasks/default/" + task, Issue: issue, TaskKey: "default/" + task}
}

func milestonePath(nodes []DependencyNode) string {
	milestones := map[DependencyMilestone]string{
		IssueStart: "start", IssueClose: "close", IssueDelivery: "delivery", TaskResult: "result", TaskDelivery: "delivery",
	}
	steps := make([]string, len(nodes))
	for i, node := range nodes {
		name := node.Issue
		if node.TaskKey != "" {
			name += "/" + strings.TrimPrefix(node.TaskKey, "default/")
		}
		steps[i] = name + " " + milestones[node.Milestone]
	}
	return strings.Join(steps, " → ")
}

func TestAWalkFindsEachPathAndRing(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	seedOpenIssues(t, pool, 1, 79)
	blockers := map[string][]string{
		"LEG-1": {"LEG-2", "LEG-3"}, "LEG-2": {"LEG-4"}, "LEG-3": {"LEG-5"}, "LEG-4": {"LEG-6"}, "LEG-5": {"LEG-6"},
		"LEG-11": {"LEG-15"}, "LEG-12": {"LEG-15"}, "LEG-14": {"LEG-15"},
		"LEG-20": {"LEG-21"}, "LEG-21": {"LEG-22"}, "LEG-24": {"LEG-25"},
		"LEG-27": {"LEG-28"}, "LEG-28": {"LEG-27"},
		"LEG-34": {"LEG-30"}, "LEG-79": {"LEG-40"},
	}
	for number := 41; number < 79; number++ {
		blockers[fmt.Sprintf("LEG-%d", number)] = []string{fmt.Sprintf("LEG-%d", number+1)}
	}
	seedWaits(t, pool, blockers)
	work := PlanTask{ID: "work", Role: "implementer"}
	other := PlanTask{ID: "other", Role: "implementer"}
	check := needingTask("check", "", needOfIssue("LEG-12"), needOfTask("LEG-11", "work"))
	check.Role = "reviewer"
	for issue, tasks := range map[string][]PlanTask{
		"LEG-10": {
			needingTask("work", "", needOfTask("LEG-11", "work"), needOfIssue("LEG-12"), needOfTask("LEG-13", "work"), needOfTask("LEG-14", "work")),
			check,
		},
		"LEG-11": {work}, "LEG-13": {other}, "LEG-14": {work},
		"LEG-22": {needingTask("work", "", needOfTask("LEG-23", "work"))}, "LEG-23": {other},
		"LEG-25": {needingTask("work", "", needOfTask("LEG-26", "work"))}, "LEG-26": {work},
		"LEG-30": {work},
		"LEG-31": {needingTask("work", "", needOfTask("LEG-30", "work"))},
		"LEG-32": {other},
		"LEG-33": {needingTask("work", "", needOfTask("LEG-30", "new"))},
		"LEG-35": {needingTask("work", "", needOfTask("LEG-36", "work"))},
		"LEG-36": {needingTask("work", "", needOfTask("LEG-35", "work"))},
	} {
		putPlan(t, pool, qualifiedNeedPlan(issue, 1, tasks...), minute(0))
	}

	start := func(issue string) DependencyNode { return issueMilestone(issue, IssueStart) }
	for _, walk := range []struct {
		name    string
		from    []DependencyNode
		goal    DependencyNode
		limit   int
		want    string
		refused bool
	}{
		{"two equally long ways of three links", []DependencyNode{start("LEG-1")}, start("LEG-6"), 32,
			"LEG-1 start → LEG-3 delivery → LEG-3 close → LEG-3 start → LEG-5 delivery → LEG-5 close → LEG-5 start → LEG-6 delivery → LEG-6 close → LEG-6 start", false},
		{"two equally long ways from two sources", []DependencyNode{start("LEG-2"), start("LEG-3")}, start("LEG-6"), 32,
			"LEG-3 start → LEG-5 delivery → LEG-5 close → LEG-5 start → LEG-6 delivery → LEG-6 close → LEG-6 start", false},
		{"task needs around a whole-issue need", []DependencyNode{taskMilestone("LEG-10", work, TaskResult)}, start("LEG-15"), 32,
			"LEG-10/work result → LEG-11/work delivery → LEG-11/work result → LEG-11 start → LEG-15 delivery → LEG-15 close → LEG-15 start", false},
		{"a task need after a whole-issue need", []DependencyNode{taskMilestone("LEG-10", check, TaskResult)}, start("LEG-15"), 32,
			"LEG-10/check result → LEG-12 delivery → LEG-12 close → LEG-12 start → LEG-15 delivery → LEG-15 close → LEG-15 start", false},
		{"a check's need of a task's result", []DependencyNode{taskMilestone("LEG-10", check, TaskResult)}, start("LEG-11"), 32,
			"LEG-10/check result → LEG-11/work result → LEG-11 start", false},
		{"a chain past the limit", []DependencyNode{start("LEG-20")}, start("LEG-6"), 1, "", true},
		{"a missing task past the limit", []DependencyNode{start("LEG-20")}, start("LEG-6"), 2, "", false},
		{"a task past the limit", []DependencyNode{start("LEG-24")}, start("LEG-26"), 1, "", true},
		{"a task at the limit", []DependencyNode{start("LEG-24")}, start("LEG-26"), 2,
			"LEG-24 start → LEG-25 delivery → LEG-25/work delivery → LEG-25/work result → LEG-26/work delivery → LEG-26/work result → LEG-26 start", false},
		{"a seen milestone past the limit", []DependencyNode{issueMilestone("LEG-27", IssueDelivery)}, start("LEG-6"), 1, "", false},
	} {
		t.Run("path/"+walk.name, func(t *testing.T) {
			path, err := NewDependencyGraph(pool, nil).Path(t.Context(), walk.from, walk.goal, walk.limit)
			if errors.Is(err, ErrDependencyPathDepth) != walk.refused || err != nil && !walk.refused {
				t.Fatalf("path error = %v, want a depth refusal: %t", err, walk.refused)
			}
			if got := milestonePath(path); got != walk.want {
				t.Fatalf("path = %q\nwant   %q", got, walk.want)
			}
		})
	}

	long := "LEG-40/work delivery → LEG-40/work result"
	for number := 41; number <= 79; number++ {
		long += fmt.Sprintf(" → LEG-%[1]d delivery → LEG-%[1]d close → LEG-%[1]d start", number)
	}
	long += " → LEG-40 delivery → LEG-40/work delivery"
	for _, ring := range []struct {
		name  string
		issue string
		tasks []PlanTask
		want  string
	}{
		{"through another issue's task", "LEG-30", []PlanTask{needingTask("work", "", needOfTask("LEG-31", "work"))},
			"LEG-30/work delivery → LEG-30/work result → LEG-31/work delivery → LEG-31/work result → LEG-30/work delivery"},
		{"a task need's before a whole-issue need's", "LEG-30", []PlanTask{
			needingTask("new", "", needOfTask("LEG-32", "work"), needOfTask("LEG-33", "work"), needOfIssue("LEG-34")),
		}, "LEG-30/new delivery → LEG-30/new result → LEG-33/work delivery → LEG-33/work result → LEG-30/new delivery"},
		{"a whole-issue need's before a task need's", "LEG-30", []PlanTask{
			needingTask("new", "", needOfTask("LEG-32", "work"), needOfIssue("LEG-34"), needOfTask("LEG-33", "work")),
		}, "LEG-30/new delivery → LEG-30/new result → LEG-34 delivery → LEG-34 close → LEG-34 start → LEG-30 delivery → LEG-30/new delivery"},
		{"none through a missing task", "LEG-30", []PlanTask{needingTask("new", "", needOfTask("LEG-32", "work"))}, ""},
		{"none through the stored plan", "LEG-35", []PlanTask{work}, ""},
		{"through more issues than a path may follow", "LEG-40", []PlanTask{needingTask("work", "", needOfIssue("LEG-41"))}, long},
	} {
		t.Run("ring/"+ring.name, func(t *testing.T) {
			cycle, err := NewDependencyGraph(pool, nil).PlanCycle(t.Context(), &Plan{Issue: ring.issue, Tasks: ring.tasks})
			if err != nil {
				t.Fatal(err)
			}
			if got := milestonePath(cycle); got != ring.want {
				t.Fatalf("cycle = %q\nwant    %q", got, ring.want)
			}
		})
	}
}

func TestAWalkReadsALevelInOneGo(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	seedOpenIssues(t, pool, 1, 54)
	blockers := map[string][]string{"LEG-1": {"LEG-3", "LEG-4"}}
	for number := 5; number <= 54; number++ {
		blockers["LEG-2"] = append(blockers["LEG-2"], fmt.Sprintf("LEG-%d", number))
	}
	seedWaits(t, pool, blockers)
	for name, walk := range map[string]func(*DependencyGraph, string) error{
		"path": func(graph *DependencyGraph, issue string) error {
			_, err := graph.Path(t.Context(), []DependencyNode{issueMilestone(issue, IssueStart)}, DependencyNode{}, 32)
			return err
		},
		"plan cycle": func(graph *DependencyGraph, issue string) error {
			_, err := graph.PlanCycle(t.Context(), &Plan{Issue: issue, Tasks: []PlanTask{{ID: "work", Role: "implementer"}}})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			few, many := &walkWitness{Queryer: pool}, &walkWitness{Queryer: pool}
			if err := walk(NewDependencyGraph(few, nil), "LEG-1"); err != nil {
				t.Fatal(err)
			}
			if err := walk(NewDependencyGraph(many, nil), "LEG-2"); err != nil {
				t.Fatal(err)
			}
			if len(few.calls) == 0 || len(many.calls) != len(few.calls) {
				t.Fatalf("an issue with 50 blockers took %d queries, want the %d of one with 2", len(many.calls), len(few.calls))
			}
		})
	}
}

var errTreeRefused = errors.New("the tree cannot be held")

type walkCall struct {
	hold   bool
	issues []string
}

type walkWitness struct {
	store.Queryer
	refuses string
	calls   []walkCall
}

func (w *walkWitness) Hold(_ context.Context, issues []string) error {
	w.calls = append(w.calls, walkCall{hold: true, issues: slices.Clone(issues)})
	if slices.Contains(issues, w.refuses) {
		return errTreeRefused
	}
	return nil
}

func (w *walkWitness) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	w.noteRead(args)
	return w.Queryer.Query(ctx, sql, args...)
}

func (w *walkWitness) WithOwnerReads(ctx context.Context, rule store.OwnerRule, fn func(store.Queryer) error) error {
	return store.AsOwnerIn(ctx, w.Queryer, rule, func(store.Queryer) error { return fn(w) })
}

func (w *walkWitness) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	w.noteRead(args)
	return w.Queryer.QueryRow(ctx, sql, args...)
}

func (w *walkWitness) noteRead(args []any) {
	var issues []string
	for _, arg := range args {
		switch arg := arg.(type) {
		case string:
			issues = append(issues, arg)
		case []string:
			issues = append(issues, arg...)
		}
	}
	w.calls = append(w.calls, walkCall{issues: issues})
}

func (w *walkWitness) first(hold bool, issue string) int {
	return slices.IndexFunc(w.calls, func(call walkCall) bool {
		return call.hold == hold && slices.Contains(call.issues, issue)
	})
}

func (w *walkWitness) levels() []string {
	var levels []string
	for i, call := range w.calls {
		if call.hold && w.first(true, call.issues[0]) == i {
			levels = append(levels, strings.Join(slices.Sorted(slices.Values(call.issues)), " "))
		}
	}
	return levels
}

func TestAWalkHoldsEachIssueBeforeItReadsIt(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	seedOpenIssues(t, pool, 1, 23)
	for child, parent := range map[string]string{"LEG-1": "LEG-2", "LEG-7": "LEG-1"} {
		if _, err := pool.Exec(t.Context(), `update issues set parent_key = $2 where key = $1`, child, parent); err != nil {
			t.Fatalf("move %s under %s: %v", child, parent, err)
		}
	}
	seedWaits(t, pool, map[string][]string{
		"LEG-1": {"LEG-3"}, "LEG-5": {"LEG-8"}, "LEG-20": {"LEG-21"}, "LEG-21": {"LEG-22"},
	})
	work := PlanTask{ID: "work", Role: "implementer"}
	kept := []PlanTask{
		needingTask("work", "", needOfIssue("LEG-4"), needOfTask("LEG-5", "work"), needOfTask("LEG-6", "gone"), needOfTask("LEG-90", "work")),
		{ID: "split", Role: "implementer", ChildIssue: "LEG-7"},
	}
	for issue, tasks := range map[string][]PlanTask{
		"LEG-1":  append(slices.Clone(kept), needingTask("old", "", needOfIssue("LEG-9"))),
		"LEG-5":  {work},
		"LEG-6":  {work},
		"LEG-10": {work},
		"LEG-22": {needingTask("work", "", needOfTask("LEG-23", "gone"))},
		"LEG-23": {work},
	} {
		putPlan(t, pool, qualifiedNeedPlan(issue, 1, tasks...), minute(0))
	}

	closing := []DependencyNode{issueMilestone("LEG-1", IssueClose)}
	chain := []DependencyNode{issueMilestone("LEG-20", IssueStart)}
	path := func(from []DependencyNode, limit int) func(*DependencyGraph) error {
		return func(graph *DependencyGraph) error {
			_, err := graph.Path(t.Context(), from, issueMilestone("LEG-11", IssueStart), limit)
			return err
		}
	}
	readAll := func(from []DependencyNode, limit int) func(*DependencyGraph) error {
		return func(graph *DependencyGraph) error { return graph.ReadAll(t.Context(), from, limit) }
	}
	planCycle := func(graph *DependencyGraph) error {
		candidate := &Plan{Issue: "LEG-1", Tasks: append(slices.Clone(kept), needingTask("new", "", needOfTask("LEG-10", "work")))}
		_, err := graph.PlanCycle(t.Context(), candidate)
		return err
	}
	stored := []string{"LEG-1", "LEG-2 LEG-3 LEG-4 LEG-5 LEG-6 LEG-7 LEG-9 LEG-90", "LEG-8"}
	for _, walk := range []struct {
		name   string
		read   func(*DependencyGraph) error
		levels []string
		err    error
	}{
		{"path", path(closing, 32), stored, nil},
		{"read all", readAll(closing, 32), stored, nil},
		{"plan cycle", planCycle, []string{"LEG-1", "LEG-10 LEG-2 LEG-3 LEG-4 LEG-5 LEG-6 LEG-7 LEG-90", "LEG-8"}, nil},
		{"path of a chain as long as the limit", path(chain, 2), []string{"LEG-20", "LEG-21", "LEG-22", "LEG-23"}, nil},
		{"read all of a chain as long as the limit", readAll(chain, 2), []string{"LEG-20", "LEG-21", "LEG-22", "LEG-23"}, nil},
		{"path of a chain past the limit", path(chain, 1), []string{"LEG-20", "LEG-21", "LEG-22"}, ErrDependencyPathDepth},
		{"read all of a chain past the limit", readAll(chain, 1), []string{"LEG-20", "LEG-21", "LEG-22"}, nil},
	} {
		t.Run(walk.name, func(t *testing.T) {
			witness := &walkWitness{Queryer: pool}
			if err := walk.read(NewDependencyGraph(witness, witness)); !errors.Is(err, walk.err) {
				t.Fatalf("walk error = %v, want %v", err, walk.err)
			}
			if got := witness.levels(); !slices.Equal(got, walk.levels) {
				t.Fatalf("held = %q\nwant   %q", got, walk.levels)
			}
			for _, issue := range strings.Fields(strings.Join(walk.levels, " ")) {
				held, read := witness.first(true, issue), witness.first(false, issue)
				if read < held {
					t.Errorf("%s was held by call %d and read by call %d, want it held and then read", issue, held, read)
				}
				again := slices.ContainsFunc(witness.calls[read:], func(call walkCall) bool { return call.hold && slices.Contains(call.issues, issue) })
				if exists := issue != "LEG-90"; again != exists {
					t.Errorf("%s was held again after call %d read it = %t, want %t", issue, read, again, exists)
				}
			}
		})
	}

	for name, read := range map[string]func(*DependencyGraph) error{
		"path": path(closing, 32), "read all": readAll(closing, 32), "plan cycle": planCycle,
	} {
		t.Run("refused "+name, func(t *testing.T) {
			witness := &walkWitness{Queryer: pool, refuses: "LEG-5"}
			if err := read(NewDependencyGraph(witness, witness)); !errors.Is(err, errTreeRefused) {
				t.Fatalf("walk error = %v, want the holder's", err)
			}
			if last := witness.calls[len(witness.calls)-1]; !last.hold || !slices.Contains(last.issues, "LEG-5") {
				t.Fatalf("the walk went on after the refusal: %+v", witness.calls)
			}
		})
	}
}

func TestNewestPlansAnswersTheNewestPlanOfEachIssue(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	seedOpenIssues(t, pool, 1, 4)
	work := PlanTask{ID: "work", Role: "implementer"}
	higher := putPlan(t, pool, qualifiedNeedPlan("LEG-1", 2, work), minute(0))
	putPlan(t, pool, qualifiedNeedPlan("LEG-1", 1, work), minute(1))
	later := putPlan(t, pool, qualifiedNeedPlan("LEG-2", 1, work), minute(3))
	putPlan(t, pool, qualifiedNeedPlan("LEG-2", 1, work), minute(2))
	putPlan(t, pool, qualifiedNeedPlan("LEG-4", 3, work), minute(4))

	plans, err := NewestPlans(t.Context(), pool, []string{"LEG-1", "LEG-2", "LEG-3"})
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]string)
	for issue, plan := range plans {
		got[issue] = plan.ID
	}
	if want := map[string]string{"LEG-1": higher.ID, "LEG-2": later.ID}; !maps.Equal(got, want) {
		t.Fatalf("newest plans = %v, want %v", got, want)
	}
}
