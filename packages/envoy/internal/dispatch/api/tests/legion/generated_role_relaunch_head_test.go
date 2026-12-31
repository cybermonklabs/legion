//go:build testhooks

package legion_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestAGeneratedRoleLaunchesAgainOnlyAtTheApprovedHeadOrAfterDelivery(t *testing.T) {
	t.Parallel()
	const approved, next = apitest.TaskWorkflowHead, apitest.LifecycleNextHead
	for _, tc := range []struct {
		name, role, head, state string
		closeIssue              bool
		want                    int
	}{
		{name: "the head is unchanged", role: "merger", head: approved, state: "open", want: http.StatusOK},
		{name: "the head is unchanged", role: "retro", head: approved, state: "open", want: http.StatusOK},
		{name: "an ordinary commit is pushed", role: "merger", head: next, state: "open", want: http.StatusConflict},
		{name: "an ordinary commit is pushed", role: "retro", head: next, state: "open", want: http.StatusConflict},
		{name: "an ordinary commit is pushed and the issue is closed", role: "merger", head: next, state: "open", closeIssue: true, want: http.StatusConflict},
		{name: "an ordinary commit is pushed and the issue is closed", role: "retro", head: next, state: "open", closeIssue: true, want: http.StatusConflict},
		{name: "the pull request merged at a later commit", role: "retro", head: next, state: "merged", want: http.StatusOK},
	} {
		t.Run(tc.role+"/"+tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			rig.HoldSettlementRepository(t)
			f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
			f.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": true},
				map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
			see := func(head, state string) {
				t.Helper()
				apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, head, state, f.Issue.Key)
				if _, err := f.Database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
					where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key); err != nil {
					t.Fatal(err)
				}
				apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
			}
			see(approved, "open")
			work, implementer := f.Take(t, "work", f.Team), f.Worker(t, "session-relaunch-head-implementer")
			f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, approved), implementer, report.Facts{Summary: "Done", Commit: approved, Body: "{}"})
			review, reviewer := f.Take(t, "review", f.Team), f.Worker(t, "session-relaunch-head-reviewer")
			f.ReportReview(t, review, f.ConfirmAt(t, review, reviewer, approved), reviewer, "pass")
			slots := generatedRoleSlots(f.Workflow(t), "work", "review")
			at := slices.IndexFunc(slots, func(slot workflowstore.TaskSlot) bool { return slot.Role == tc.role })
			if at < 0 {
				t.Fatalf("the reviewed work has no %s: %+v", tc.role, slots)
			}
			attempt := testserver.TakeGeneratedRolesTask(t, f, slots[at])
			f.ConfirmAt(t, attempt, f.Worker(t, "session-relaunch-head-"+tc.role), approved)
			if tc.head != approved || tc.state != "open" {
				see(tc.head, tc.state)
			}
			if tc.closeIssue {
				if _, err := f.Database.Pool.Exec(t.Context(), `update issues set closed_at = clock_timestamp() where key = $1`, f.Issue.Key); err != nil {
					t.Fatal(err)
				}
			}
			apitest.WantStatus(t, "the daemon retires the "+tc.role+"'s launch 1", f.Call(t, http.MethodDelete,
				"/runs/"+attempt+"/launches/1", f.Daemon, nil), http.StatusOK)
			worker := f.Worker(t, "session-relaunch-head-"+tc.role+"-2")
			apitest.WantStatus(t, "launch 2 of the "+tc.role+" at "+tc.head, f.Call(t, http.MethodPut,
				"/runs/"+attempt+"/launches/2"+apitest.DurableReportBind, f.Daemon, map[string]any{
					"team_run": f.Team, "session": worker.Token, "binding_id": uuid.NewString(), "agent_key": worker.Token,
					"readiness_revision": f.LaunchRevision(t, attempt),
					"repository":         apitest.SettlementRepo, "pull_request": apitest.SettlementPull, "revision": tc.head,
				}), tc.want)
			if tc.want != http.StatusOK {
				return
			}
			launches := apitest.TaskAttemptIn(t, f.Workflow(t), attempt).Launches
			if p := launches[len(launches)-1].Placement; len(launches) != 2 || p == nil || p.Revision != tc.head || p.PullRequest != apitest.SettlementPull {
				t.Fatalf("the %s's launches are %+v, want launch 2 at #%d %s", tc.role, launches, apitest.SettlementPull, tc.head)
			}
		})
	}
}
