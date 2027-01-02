//go:build testhooks

package workflow_test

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

// A generated merger or retro launches at a new head only when that head holds the approved
// report, and a retro also once the work it serves is delivered. This holds at launch 1 when the
// head moved after the take, and at the launch after an ended one. A merged pull request is no
// delivery by itself (R51: unknown evidence is not delivery): the protected merge at a later
// commit delivers the approved work only once the post-merge read finds the approved commit in it.
func TestAGeneratedRoleLaunchesAgainOnlyAtTheApprovedHeadOrAfterDelivery(t *testing.T) {
	t.Parallel()
	const approved, next = apitest.TaskWorkflowHead, apitest.LifecycleNextHead
	for _, tc := range []struct {
		name, role, head, state            string
		closeIssue, delivered, firstLaunch bool
		want                               int
	}{
		{name: "the head is unchanged", role: "merger", head: approved, state: "open", want: http.StatusOK},
		{name: "the head is unchanged", role: "retro", head: approved, state: "open", want: http.StatusOK},
		{name: "an ordinary commit is pushed", role: "merger", head: next, state: "open", want: http.StatusConflict},
		{name: "an ordinary commit is pushed", role: "retro", head: next, state: "open", want: http.StatusConflict},
		{name: "an ordinary commit is pushed and the issue is closed", role: "merger", head: next, state: "open", closeIssue: true, want: http.StatusConflict},
		{name: "an ordinary commit is pushed and the issue is closed", role: "retro", head: next, state: "open", closeIssue: true, want: http.StatusConflict},
		{name: "the pull request merged at a later commit that delivered the approved work", role: "retro", head: next, state: "merged", delivered: true, want: http.StatusOK},
		{name: "the pull request merged at a later commit not yet known to hold the approved work", role: "retro", head: next, state: "merged", want: http.StatusConflict},
		{name: "an ordinary commit is pushed after the take and before launch 1", role: "merger", head: next, state: "open", firstLaunch: true, want: http.StatusConflict},
		{name: "an ordinary commit is pushed after the take and before launch 1", role: "retro", head: next, state: "open", firstLaunch: true, want: http.StatusConflict},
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
				if state == "merged" {
					apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, head, f.Issue.Key, "main", apitest.MergeCommit)
				} else {
					apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, head, state, f.Issue.Key)
				}
				if _, err := f.Database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
					where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key); err != nil {
					t.Fatal(err)
				}
				apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
				apitest.HoldFixtureSignedLaunchObservation(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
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
			if tc.firstLaunch {
				see(tc.head, tc.state)
				response, _ := f.LaunchAt(t, attempt, f.Worker(t, "session-relaunch-head-"+tc.role), tc.head)
				apitest.WantStatus(t, "launch 1 of the "+tc.role+" at "+tc.head, response, tc.want)
				return
			}
			f.ConfirmAt(t, attempt, f.Worker(t, "session-relaunch-head-"+tc.role), approved)
			if tc.head != approved || tc.state != "open" {
				see(tc.head, tc.state)
			}
			if tc.closeIssue {
				if _, err := f.Database.Pool.Exec(t.Context(), `update issues set closed_at = clock_timestamp() where key = $1`, f.Issue.Key); err != nil {
					t.Fatal(err)
				}
			}
			if tc.state == "merged" {
				if tc.delivered {
					stored, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
					if err != nil {
						t.Fatal(err)
					}
					key, _, _ := stored.ReportMergeInclusion(stored.Attempt(work))
					if !key.CanCompare() || key.Reported != approved || key.Head != tc.head || key.Merge != apitest.MergeCommit {
						t.Fatalf("the protected merge of #%d at %s asks no read of the approved commit %s: %+v", apitest.SettlementPull, tc.head, approved, key)
					}
					apitest.SeedExec(t, f.Database, "the post-merge read finds the approved commit in the protected merge",
						`insert into workflow_merge_inclusions (repo, reported_sha, head_sha, merge_sha, accepted_attempt,
							repository_id, pull_number, accepted_report, pull_request_id, included)
						values ($1, $2, $3, $4, $5::text::uuid, $6, $7, $8::text::uuid, $9, true)`, key.Repository, key.Reported, key.Head, key.Merge,
						key.AcceptedAttempt, key.RepositoryID, key.PullNumber, key.AcceptedReport, key.PullRequestID)
				}
				if got := apitest.TaskAttemptIn(t, f.Workflow(t), work).Delivered; got != tc.delivered {
					t.Fatalf("the protected merge at %s delivered the approved work: %t, want %t", tc.head, got, tc.delivered)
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
