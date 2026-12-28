package metrics

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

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
