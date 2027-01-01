//go:build testhooks

package going_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestARunAskedLongAgoStillActsBehindTheProxy works a run asked an hour ago whose grant is the
// person's assertion behind the Identity-Aware Proxy: a run has no time limit, so that authority
// lasts while the run holds its lease, however long ago the run was asked.
func TestARunAskedLongAgoStillActsBehindTheProxy(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:create"}, Picks: map[string]string{"project:$0": apitest.CommandWitnessProject}})
	api.ServerDepsForTest(w.Server).ChangeWriter = apitest.ScriptedTitles(`{"issues":[{"title":"Test the navigation beacon"}]}`)
	path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "file a beacon test like " + issue + " for " + apitest.CommandWitnessProject, Line: "do"})
	run := apitest.RunIDOf(path)
	pool := api.ServerDepsForTest(w.Server).Store.Pool
	if _, err := pool.Exec(t.Context(), `update going_run_grants set kind = $2, generation = null, expires_at = null, token_id = null
		where run_id = $1::uuid`, run, core.GoingGrantIAPForTest); err != nil {
		t.Fatalf("give the run the grant of the proxy's assertion: %v", err)
	}
	if _, err := pool.Exec(t.Context(), `update going_runs set created_at = created_at - interval '1 hour' where id = $1::uuid`, run); err != nil {
		t.Fatalf("date the run an hour back: %v", err)
	}
	testserver.RunPlanner(t, w.Server)
	// The claim has a bound of its own, far inside the test binary's deadline: a planner claims a
	// queued run at once, however long ago it was asked, so a claim that passes over an old run
	// fails here in a minute with these words, not at the binary's deadline in the wait below.
	testwait.Eventually(t, "the run asked an hour ago to be claimed (a planner claims a queued run at once, however long ago it was asked)", func() bool {
		return testserver.ReadRunLease(t, w, run).State != "queued"
	})
	if plan := w.Reaches(t, path, "waiting").Plan; plan == nil || len(plan.Rows) == 0 {
		t.Fatalf("the run asked an hour ago planned %+v; want the new issue", plan)
	}
}
