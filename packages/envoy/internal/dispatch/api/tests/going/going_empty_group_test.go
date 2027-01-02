//go:build testhooks

package going_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/testwait"
	"net/http"
	"strings"
	"testing"
)

func TestTheBarSaysAnIssueHasNoSubIssuesAlikeWhenTheOnlyOnesAreHidden(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	bare := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	veiled := apitest.CommandWitnessProject + "-60"
	apitest.SeedExec(t, w.Db, "a second issue", `insert into issues (key, project_key, number, title, created_by, rank)
		values ($1 || '-60', $1, 60, 'Refit the ferry', '{"kind":"user","id":"alice@d.example"}', 'U60')`, apitest.CommandWitnessProject)
	apitest.SeedExec(t, w.Db, "a project the person may not see", `insert into projects (key, name, default_assignee, visibility, owner)
		values ('HIDDEN', 'HIDDEN', $1, 'private', $2)`, apitest.CommandWitnessAlice, apitest.CommandWitnessBob)
	apitest.SeedExec(t, w.Db, "a sub-issue the person may not see", `insert into issues (key, project_key, number, title, created_by, rank, parent_key)
		values ('HIDDEN-50', 'HIDDEN', 50, 'Paint the hull', '{"kind":"user","id":"bob@d.example"}', 'U50', $1)`, veiled)
	before := w.Issues(t)
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{
		Yes:   []string{"op:priority", "children", "children:" + bare, "children:" + veiled},
		Picks: map[string]string{"priority:" + bare: "1", "priority:" + veiled: "1"},
	}, "")
	replies := map[string]string{}
	for _, parent := range []string{bare, veiled} {
		path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "make " + parent + "'s sub-issues P1", Line: "do"})
		run := testwait.Until(t, "the run to settle", func() (apiMoveGoing.GoingRunWithPlanForTest, bool) {
			res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
			apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
			run := apitest.DecodeBody[apiMoveGoing.GoingRunWithPlanForTest](t, res)
			return run, run.State == "done" || run.State == "waiting" || run.State == "failed"
		})
		if run.State != "done" || run.Plan != nil {
			t.Fatalf("the sub-issues of %s end %s with the plan %+v, want done with no plan", parent, run.State, run.Plan)
		}
		replies[parent] = strings.ReplaceAll(w.Replies(t, path), parent, "the issue")
	}
	w.Unchanged(t, before)
	if want := "the issue has no sub-issues."; replies[bare] != want || replies[veiled] != want {
		t.Fatalf("replies = %q, want %q for both the issue without sub-issues and the one whose only sub-issue is hidden", replies, want)
	}
}
