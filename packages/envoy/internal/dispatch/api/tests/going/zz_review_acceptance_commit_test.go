//go:build testhooks

package going_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestReviewAnAcceptanceFromTheBarLeavesThePullRequestAccepted(t *testing.T) {
	t.Parallel()
	w, issue := goingAssignedIssue(t, apitest.CommandWitnessAlice)
	accepted := func(when string) bool {
		t.Helper()
		step, found, err := workflowstore.AcceptanceForPR(t.Context(), w.Db.Pool, issue, "acme/widgets", 70, "feature/x")
		if err != nil {
			t.Fatal(err)
		}
		commit, passed := workflowstore.AcceptedCommit(step)
		t.Logf("%s: found %t, record %s, result %q, commit %q, accepted %t", when, found, step.ID, step.Result, commit, passed)
		return found && passed
	}
	body := map[string]any{"task": "assignee-acceptance", "step": 1, "kind": "step", "role": "acceptance", "generation": 1, "result": "passed",
		"ended_at": goingAcceptanceEnded, "repo": "acme/widgets", "pull_request": 70, "end_commit": goingAcceptedCommit}
	apitest.RequireCommandStatus(t, "record an acceptance", apitest.DispatchRequest(t, w.Alice, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+goingAcceptanceRun, body, ""), http.StatusOK)
	if !accepted("before the bar") {
		t.Fatal("control: the acceptance that names its commit does not count")
	}
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{
		Yes:   []string{"instructs", "touch:result", "touch:repo", "touch:pull_request"},
		Picks: map[string]string{"group": "issues", "route": goingStepWrite, "path:key": issue, "value:result": "passed", "value:pull_request": "70"},
	}, `{"repo":"acme/widgets"}`)
	path := w.Ask(t, going.GoingRunInputForTest{Words: "record that I accept pull request 70 of acme/widgets on " + issue + ": passed", Line: "do"})
	run := w.Settled(t, path)
	t.Logf("the run is %s and says %q", run.State, w.Replies(t, path))
	if run.State == "waiting" {
		for _, row := range run.Plan.Rows {
			t.Logf("row: %q %s also %q", row.Says, row.Arguments, row.Also)
		}
		w.Approve(t, path)
		w.RequireRowsDone(t, w.Reaches(t, path, "done"), 1)
	}
	if !accepted("after the bar") {
		t.Fatal("after the person accepted the pull request again in the bar, the merge gate no longer counts it as accepted")
	}
}
