//go:build testhooks

package going_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
)

// TestASavedRowThatNamesAWriteThisBuildDoesNotKnowIsRefusedWithItsName approves a waiting plan
// whose saved row names a write that no build of Dispatch knows, as a row an earlier build saved
// with a write this build dropped would: the approval is refused before the row runs, with a
// reason that names the write, and the plan still waits.
func TestASavedRowThatNamesAWriteThisBuildDoesNotKnowIsRefusedWithItsName(t *testing.T) {
	t.Parallel()
	const unknown = "dispatch_a_write_no_build_of_dispatch_knows"
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:create"}, Picks: map[string]string{"project:$0": apitest.CommandWitnessProject}})
	api.ServerDepsForTest(w.Server).ChangeWriter = apitest.ScriptedTitles(`{"issues":[{"title":"Test the navigation beacon"}]}`)
	testserver.RunPlanner(t, w.Server)
	path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "file a beacon test like " + issue + " for " + apitest.CommandWitnessProject, Line: "do"})
	w.Reaches(t, path, "waiting")
	plan := w.ReadPlan(t, path)
	if _, err := api.ServerDepsForTest(w.Server).Store.Pool.Exec(t.Context(), `update going_plan_rows set change = jsonb_set(change::jsonb, '{tool}', to_jsonb($2::text))::json
		where run_id = $1::uuid and plan = $3 and row = 0`, apitest.RunIDOf(path), unknown, plan.Number); err != nil {
		t.Fatalf("name a write no build knows in the saved plan: %v", err)
	}
	res := w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true})
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), unknown) {
		t.Fatalf("approve a saved row that names %s: %d %s; want 400 naming the write", unknown, res.Code, res.Body)
	}
	if state := w.Reaches(t, path, "waiting").State; state != "waiting" {
		t.Fatalf("the run whose saved row names %s is %s; want its plan still waiting", unknown, state)
	}
	if created := testserver.RunCount(t, w, `select count(*) from issues where title = 'Test the navigation beacon'`); created != 0 {
		t.Fatalf("the refused row made %d issues", created)
	}
}
