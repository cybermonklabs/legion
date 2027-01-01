//go:build testhooks

package legion_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

// v-check-wait: the issue's pull request merged into its protected base and the issue is still
// open, as it is while its after-merge check has no pass. The issue's architect still holds launch 1
// of the issue's @plan attempt, and its daemon declares, with that launch's proof, the architect's
// wait for the check. Dispatch records the wait as current; the merge does not refuse it.
func TestAnArchitectsTaskWaitIsTakenAfterItsPullRequestMergedIntoTheProtectedBase(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	testserver.ActivateTaskTeamIssue(t, rig)
	workflow := func() report.IssueWorkflowSnapshot {
		return apitest.DecodeBody[report.IssueWorkflowSnapshot](t, apitest.WantStatus(t, "read the issue's workflow",
			rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	team := uuid.NewString()
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the issue's @plan for the team",
		rig.Call(t, http.MethodPost, "/tasks/@plan/take", rig.Daemon,
			apitest.TakeTaskBody(team, uuid.NewString(), workflow().PlanCustody.ReadinessRevision)), http.StatusOK))
	architect := rig.Worker(t, "session-architect")
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm the architect's launch 1 of @plan", rig.Call(t, http.MethodPut,
		"/runs/"+grant.Attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, map[string]any{
			"team_run": team, "session": architect.Token, "binding_id": binding,
			"readiness_revision": workflow().PlanCustody.ReadinessRevision,
		}), http.StatusOK)

	const head, merge = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	now := time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: apitest.SettlementRepo, Number: apitest.SettlementPull, HeadSHA: head, HeadRef: "legion/" + rig.Issue.Key, BaseRef: "main",
		IssueKey: &rig.Issue.Key, AttributionSource: "branch", AttributionComplete: true, State: "merged", MergeCommitSHA: merge,
		MergedAt: &now, EventAt: &now, CheckedAt: &now, VerifiedHeadRepository: apitest.SettlementRepo,
	})); err != nil {
		t.Fatal(err)
	}
	merged := workflow()
	if !merged.Open || !slices.ContainsFunc(merged.PullRequests, func(p report.TaskPull) bool {
		return p.Number == apitest.SettlementPull && p.State == "merged" && p.Merge == merge && p.Protected
	}) {
		t.Fatalf("the workflow reads open=%t with pulls %+v, want the open issue with its protected merge %s", merged.Open, merged.PullRequests, merge)
	}

	id := uuid.NewString()
	declaration := report.TaskWaitDeclaration{
		TaskWaitProof: report.TaskWaitProof{Task: "@plan", Attempt: grant.Attempt, Launch: 1, Session: architect.Token, TeamRun: team, BindingID: binding},
		WaitingOn:     "the after-merge check of " + rig.Issue.Key, WakeAt: now.Add(time.Hour).UTC().Truncate(time.Microsecond),
	}
	taken := apitest.DecodeBody[workflowstore.WorkflowWait](t, apitest.WantStatus(t, "declare the architect's wait after the merge",
		rig.Call(t, http.MethodPut, "/workflow/waits/"+id, rig.Daemon, map[string]any{"task_wait": declaration}), http.StatusOK))
	if taken.ID != id || !taken.Current || taken.TaskWait == nil || taken.TaskWait.Task != "@plan" || taken.TaskWait.Attempt != grant.Attempt ||
		taken.TaskWait.Launch != 1 || taken.TaskWait.Session != architect.Token || !taken.TaskWait.WakeAt.Equal(declaration.WakeAt) {
		t.Fatalf("Dispatch answered %+v, want the current wait %s of the architect's @plan launch 1", taken, id)
	}
}
