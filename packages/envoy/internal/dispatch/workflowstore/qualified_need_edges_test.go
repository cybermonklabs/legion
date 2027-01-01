package workflowstore

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// qualifiedNeedPlan is a task-form plan of issue at generation whose tasks are given whole.
func qualifiedNeedPlan(issue string, generation int64, tasks ...PlanTask) PlanWrite {
	return PlanWrite{ID: uuid.NewString(), Issue: issue, Generation: new(generation), Source: new(PlanSourceDefault), Tasks: tasks}
}

// needingTask is a task of id (block id block, none where "") that needs each of needs, a
// qualified need into another issue's task or delivery.
func needingTask(id, block string, needs ...TaskNeed) PlanTask {
	refs := []string{}
	for _, need := range needs {
		refs = append(refs, need.Reference)
	}
	return PlanTask{ID: id, BlockID: block, Role: "implementer", Needs: &refs, QualifiedNeeds: needs}
}

func TestQualifiedNeedEdgesReadTheNewestPlansNeedsIntoOtherIssues(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	seedIssues(t, pool, "LEG",
		seededIssue{"LEG-1", "todo", nil}, seededIssue{"LEG-2", "todo", nil}, seededIssue{"LEG-3", "todo", nil},
		seededIssue{"LEG-4", "todo", nil}, seededIssue{"LEG-5", "todo", nil})
	intoTask := TaskNeed{Reference: "dispatch://LEG-2/spec#b-target", Issue: "LEG-2", TaskKey: "b-target"}
	intoIssue := TaskNeed{Reference: "dispatch://LEG-3", Issue: "LEG-3"}
	intoSelf := TaskNeed{Reference: "dispatch://LEG-1/spec#b-docs", Issue: "LEG-1", TaskKey: "b-docs"}
	intoOld := TaskNeed{Reference: "dispatch://LEG-4", Issue: "LEG-4"}
	// LEG-1's older run needed LEG-4; its newest run needs LEG-2's task and LEG-3, and one of its
	// own tasks, which is no edge into another issue.
	putPlan(t, pool, qualifiedNeedPlan("LEG-1", 1, needingTask("work", "b-work", intoOld)), minute(0))
	putPlan(t, pool, qualifiedNeedPlan("LEG-1", 2,
		needingTask("work", "b-work", intoTask, intoIssue, intoSelf),
		PlanTask{ID: "docs", BlockID: "b-docs", Role: "implementer"},
		needingTask("later", "", intoTask)), minute(1))
	// LEG-5's older run needed LEG-2; its newest run needs nothing, so it waits on nothing.
	putPlan(t, pool, qualifiedNeedPlan("LEG-5", 1, needingTask("work", "", intoTask)), minute(2))
	putPlan(t, pool, qualifiedNeedPlan("LEG-5", 2, PlanTask{ID: "work", Role: "implementer"}), minute(3))

	held := []QualifiedNeedEdge{
		{Waiter: "LEG-1", Task: "b-work", Target: "LEG-2", Reference: intoTask.Reference},
		{Waiter: "LEG-1", Task: "default/later", Target: "LEG-2", Reference: intoTask.Reference},
		{Waiter: "LEG-1", Task: "b-work", Target: "LEG-3", Reference: intoIssue.Reference},
	}
	for _, read := range []struct {
		name string
		got  func() ([]QualifiedNeedEdge, error)
		want []QualifiedNeedEdge
	}{
		{"of the waiters", func() ([]QualifiedNeedEdge, error) {
			return QualifiedNeedsOf(t.Context(), pool, []string{"LEG-5", "LEG-1", "LEG-4"})
		}, held},
		{"into the targets", func() ([]QualifiedNeedEdge, error) {
			return QualifiedNeedsInto(t.Context(), pool, []string{"LEG-3", "LEG-2", "LEG-1"})
		}, held},
		{"into one target", func() ([]QualifiedNeedEdge, error) {
			return QualifiedNeedsInto(t.Context(), pool, []string{"LEG-3"})
		}, held[2:]},
		{"into a target only an older run needed", func() ([]QualifiedNeedEdge, error) {
			return QualifiedNeedsInto(t.Context(), pool, []string{"LEG-4"})
		}, nil},
		{"of a waiter whose newest run needs nothing", func() ([]QualifiedNeedEdge, error) {
			return QualifiedNeedsOf(t.Context(), pool, []string{"LEG-5"})
		}, nil},
		{"of no waiter", func() ([]QualifiedNeedEdge, error) {
			return QualifiedNeedsOf(t.Context(), pool, nil)
		}, nil},
	} {
		t.Run(read.name, func(t *testing.T) {
			got, err := read.got()
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(read.want) || len(got) != 0 && !slices.Equal(got, read.want) {
				t.Fatalf("edges = %+v, want %+v", got, read.want)
			}
		})
	}

	// The wait graph follows the same edges: LEG-1's waiting task's result waits on LEG-2's task
	// and on LEG-3's delivery, and on nothing of LEG-4 (the control that the two reads agree).
	plan, err := NewestPlan(t.Context(), pool, "LEG-1")
	if err != nil || plan == nil {
		t.Fatalf("newest plan of LEG-1 = %+v, %v", plan, err)
	}
	graph := NewDependencyGraph(pool, nil)
	if err := graph.load(t.Context(), []string{"LEG-1"}); err != nil {
		t.Fatal(err)
	}
	inputs := graph.prerequisites(taskMilestone("LEG-1", *plan.TaskByKey("b-work"), TaskResult))
	if !slices.Contains(inputs, issueMilestone("LEG-3", IssueDelivery)) ||
		slices.ContainsFunc(inputs, func(node DependencyNode) bool { return node.Issue == "LEG-4" }) {
		t.Fatalf("the wait graph's inputs of LEG-1 b-work = %+v, want LEG-3's delivery and nothing of LEG-4", inputs)
	}
}
