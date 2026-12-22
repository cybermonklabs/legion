package metrics

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// The read of the issues' plans takes a step word that joins steps that run together with `+` as
// each of its steps, each by its own role, in the word's order, which is what the fallback
// timeline reads the order of a task's phases from (Issue.phaseLine). The plan here joins the
// reviewer to the tester. The fault it catches is the word read whole, `reviewer+tester` as one
// role (its control: readPlans with the word uncut, under which the steps read implementer,
// reviewer+tester and acceptance).
func TestTheReadOfAPlanTakesAJoinedStepWordAsItsSteps(t *testing.T) {
	database := corpus(t)
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the plan's write: %v", err)
	}
	defer tx.Rollback(ctx)
	generation, source := int64(1), workflowstore.PlanSourceDefault
	if _, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{ID: uuid.NewString(), Issue: "INFRA-2", Generation: &generation,
		Source: &source, Tasks: []workflowstore.PlanTask{{ID: "default", Steps: []string{"implementer", "reviewer+tester", "acceptance:owner"}}}},
		model.Actor{Kind: "session", ID: "legion-daemon:INFRA"}, after(0)); err != nil {
		t.Fatalf("write the plan of INFRA-2: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the plan of INFRA-2: %v", err)
	}
	population, err := ReadProject(ctx, database.Pool, "INFRA", after(24))
	if err != nil {
		t.Fatalf("read the population: %v", err)
	}
	child := population.Issues["INFRA-2"]
	if child == nil {
		t.Fatalf("the population holds %v, want INFRA-2 among them", population.Keys)
	}
	want := []string{"implementer", "reviewer", "tester", "acceptance"}
	if len(child.Plans) != 1 || !slices.Equal(child.Plans[0].Steps, want) {
		t.Fatalf("the plans of INFRA-2 read %+v, want one plan whose steps are %q, the joined word as its two steps", child.Plans, want)
	}
}
