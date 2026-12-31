//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

// TestAStopOfTheExecutingTeamEndsItsLaunchesReportAuthorityAtOnce holds a report of the local team's
// bound launch while a person parks the issue (R34). The commit of the stop ends that launch's
// authority to supply a current result while its process still runs: the report Dispatch takes after
// the commit is history only, and the task stays without a result, also after a later todo (R45). An
// outside team that holds the issue's other task under a transfer is not the stopped team: its report
// after the same park is the current result. Where a person parks the outside team's own issue
// instead, that team is the stopped one: its report is history only and the local report stays
// current. The control takes the same held report with no stop.
func TestAStopOfTheExecutingTeamEndsItsLaunchesReportAuthorityAtOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		moves        []string
		outsideMoves []string
		want         string
		wantOutside  string
	}{
		{name: "control: no stop", want: report.Accepted, wantOutside: report.Accepted},
		{name: "a person's backlog", moves: []string{"backlog"}, want: report.Historical, wantOutside: report.Accepted},
		{name: "a person's icebox, then todo", moves: []string{"icebox", "todo"}, want: report.Historical, wantOutside: report.Accepted},
		{name: "a person's backlog of the outside team", outsideMoves: []string{"backlog"}, want: report.Accepted, wantOutside: report.Historical},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "moved", "role": "implementer"})
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), "acme/source")
			team := uuid.NewString()
			worker := rig.Worker(t, "session-0123456789abcdef")
			attempt := rig.Take(t, "work", team)
			binding := rig.Confirm(t, attempt, team, worker)

			taker, outside := testserver.ActiveTaskTeam(t, rig.RouteTour)
			grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "an outside team takes the other task",
				rig.Call(t, http.MethodPost, "/tasks/moved/take", taker.Daemon, apitest.OutsideTaskTakeBody(
					taker.Issue.Key, outside, rig.Revision(t, "moved"), "acme/source", "implementer")), http.StatusOK))
			holder := taker.Worker(t, "session-outside-holder")
			holderBinding := uuid.NewString()
			apitest.WantStatus(t, "confirm the outside launch", rig.Call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1"+apitest.DurableReportBind,
				taker.Daemon, map[string]any{"team_run": outside, "session": holder.Token, "binding_id": holderBinding,
					"readiness_revision": rig.LaunchRevision(t, grant.Attempt)}), http.StatusOK)

			facts := report.Facts{Summary: "Finished the work", Commit: apitest.TaskWorkflowHead, Body: "{}"}
			pending := rig.ReportRequest(t, attempt, worker, report.Submission{Launch: 1, BindingID: binding, Facts: facts}, uuid.NewString())
			for _, status := range tc.moves {
				apitest.SetIssueStatus(t, rig.Handler, rig.Issue.Key, status)
			}
			for _, status := range tc.outsideMoves {
				apitest.SetIssueStatus(t, rig.Handler, taker.Issue.Key, status)
			}
			receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the held report after the moves", rig.Serve(pending), http.StatusOK))
			current := apitest.TaskAttemptIn(t, taskWorkflowOf(t, rig), attempt).Report
			if receipt.Status != tc.want || !receipt.ForLaunch(rig.Issue.Key, attempt, 1, worker.Token) || !receipt.Facts.SameAs(facts) {
				t.Fatalf("the local launch's report after %v = %+v, want a %s receipt of that launch with its facts", tc.moves, receipt, tc.want)
			}
			if tc.want == report.Historical && current != nil || tc.want == report.Accepted && (current == nil || current.ID != receipt.ID) {
				t.Fatalf("after the report of the local launch the task's current result is %+v, want it to be the %s receipt %s only when accepted",
					current, tc.want, receipt.ID)
			}

			held := report.Facts{Summary: "Finished the moved work", Commit: apitest.TaskWorkflowHead, Body: "{}"}
			kept := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the outside holder reports its task",
				rig.Submit(t, grant.Attempt, holderBinding, holder, held), http.StatusOK))
			if kept.Status != tc.wantOutside || !kept.ForLaunch(rig.Issue.Key, grant.Attempt, 1, holder.Token) {
				t.Fatalf("the outside holder's report after %v and %v = %+v, want a %s receipt of its launch", tc.moves, tc.outsideMoves, kept, tc.wantOutside)
			}
			got := apitest.TaskAttemptIn(t, taskWorkflowOf(t, rig), grant.Attempt).Report
			if tc.wantOutside == report.Historical && got != nil || tc.wantOutside == report.Accepted && (got == nil || got.ID != kept.ID) {
				t.Fatalf("the outside holder's task has result %+v after its report, want it to be the %s receipt %s only when accepted", got, tc.wantOutside, kept.ID)
			}
		})
	}
}

func taskWorkflowOf(t *testing.T, rig testserver.TaskWorkflowRig) workflowstore.TaskWorkflow {
	t.Helper()
	return apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the task workflow",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
}
