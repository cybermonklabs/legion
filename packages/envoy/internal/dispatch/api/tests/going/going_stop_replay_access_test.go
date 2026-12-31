//go:build testhooks

package going_test

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestARepeatedStopGivesNoPlanThatItsOwnerNoLongerSees(t *testing.T) {
	t.Parallel()
	const project, before, after, key = "VAULT", "Private chart before the run", "Private chart after the run", "stop-the-private-run"
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Bob, project, before)
	apitest.SeedExec(t, w.Db, "make the target private", `update projects set owner = $1, visibility = 'private' where key = $2`, apitest.CommandWitnessBob, project)
	testserver.SeedMember(t, w.Db, (*api.ServerDepsForTest(w.Server)), apitest.CommandWitnessAlice, "full", project)
	path, _ := w.Propose(t, "Rename the chart", apitest.E4Rename(t, issue, after))

	stop := func() (body []byte, replayed bool) {
		t.Helper()
		answer := apitest.KeyedRequest(t, w.Alice, http.MethodPut, path+"/state", map[string]string{"state": "stopped"}, "", key)
		apitest.RequireCommandStatus(t, "stop the run", answer, http.StatusOK)
		return answer.Body.Bytes(), apitest.Replayed(answer)
	}
	first, replayed := stop()
	if replayed || !bytes.Contains(first, []byte(before)) || !bytes.Contains(first, []byte(after)) {
		t.Fatalf("the first stop (replayed %t) answers %s, want the plan with both titles", replayed, first)
	}
	if again, replayed := stop(); !replayed || !bytes.Contains(again, []byte(before)) || !bytes.Contains(again, []byte(after)) {
		t.Errorf("a repeat by somebody who sees the project (replayed %t) answers %s, want the plan with both titles", replayed, again)
	}
	apitest.SeedExec(t, w.Db, "the owner of the run loses the project", `delete from project_access where project_key = $1 and principal = $2`, project, apitest.CommandWitnessAlice)
	again, replayed := stop()
	run := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
	if !replayed || !apitest.JsonEqual(t, again, run.Body.String()) {
		t.Errorf("the repeat (replayed %t) answers %s, want what a read of the run answers now: %s", replayed, again, run.Body.String())
	}
	for _, name := range []string{issue, before, after} {
		if bytes.Contains(again, []byte(name)) {
			t.Errorf("the repeat names %q of a project that the run's owner no longer sees: %s", name, again)
		}
	}
}
