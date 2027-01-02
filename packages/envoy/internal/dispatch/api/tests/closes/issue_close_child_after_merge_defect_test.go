//go:build testhooks

package closes_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func childDeliveredByParent(t *testing.T, project, verification string) (testserver.CloseRig, *apitest.AfterMergeGitHub, func()) {
	t.Helper()
	child, github := testserver.NewAfterMergeCloseRig(t, project)
	parent := child
	parent.Issue = apitest.IssueOfProject(t, child.Handler, child.Project, "The parent delivering the child's work", apitest.CloseDocumentCheck)
	terminalIssue := apitest.IssueOfProject(t, child.Handler, child.Project, "The issue owning the protected pull", apitest.CloseDocumentCheck)
	apitest.WantStatus(t, "attach the original child", apitest.DispatchRequest(t, child.Handler, http.MethodPatch, "/api/v1/issues/"+child.Issue,
		map[string]string{"parent": parent.Issue}, "alice"), http.StatusOK)
	apitest.PublishGatedSteps(t, child.Handler, child.Project, []string{model.GatedStepCriteria})
	child.ApproveVerification(t, verification)
	childTasks := []any{apitest.CloseTask("work", map[string]any{"merges": false})}
	apitest.WantStatus(t, "select the child's work without a separate pull", child.PutPlan(t, uuid.NewString(), map[string]any{"tasks": childTasks}), http.StatusOK)
	apitest.WantStatus(t, "select the parent's delegation and delivery", parent.PutPlan(t, uuid.NewString(), map[string]any{
		"tasks": []any{apitest.CloseTask("delegate", map[string]any{"child_issue": child.Issue, "merges": false}), apitest.CloseTask("deliver", map[string]any{"merges": true})},
	}), http.StatusOK)

	childCommit := strings.Repeat("8", 40)
	childAttempt, childReceipt := uuid.NewString(), uuid.NewString()
	child.SeedAttempt(t, "work", childAttempt, childReceipt, "null")
	apitest.SeedExec(t, child.Database, "accept a child result with no pull", `update workflow_run_reports
		set commit_id = $2, task_decision = 'pass', result_pull_request = null, pull_repository_id = null, pull_request_id = null
		where id = $1`, childReceipt, childCommit)
	apitest.SeedExec(t, child.Database, "record the child's exact repository placement", `update workflow_run_launches
		set placement = $3 where issue_key = $1 and run_id = $2 and launch = 1`, child.Issue, childAttempt,
		report.Placement{Repository: apitest.CloseRepo, Revision: childCommit})
	const intermediatePull, terminalPull = 70, 72
	deliveryAttempt := uuid.NewString()
	parent.SeedAttempt(t, "deliver", deliveryAttempt, uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":%d}`, apitest.CloseRepo, intermediatePull))
	input := report.TaskDependencyResult{Issue: child.Issue, TaskKey: "default/work", Attempt: childAttempt, Repository: apitest.CloseRepo, Revision: childCommit}
	apitest.SeedExec(t, child.Database, "bind the parent's delivery to the accepted child revision", `update workflow_task_attempts
		set task = jsonb_set(task, '{dependency_inputs}', $3::jsonb) where issue_key = $1 and id = $2`,
		parent.Issue, deliveryAttempt, []report.TaskDependencyResult{input})

	observe := func(issue string, number int, head, merge string) {
		t.Helper()
		at := time.Now().UTC()
		pull := delivery.PullRequestHead{Repo: apitest.CloseRepo, Number: number, HeadSHA: head, HeadRef: "legion/" + issue,
			BaseRef: "main", State: "open", IssueKey: &issue, AttributionSource: "title", AttributionComplete: true,
			VerifiedHeadRepository: apitest.CloseRepo, EventAt: &at, CheckedAt: &at}
		if merge != "" {
			pull.State, pull.MergeCommitSHA, pull.MergedAt = "merged", merge, &at
		}
		if err := delivery.UpsertPullRequestHead(t.Context(), child.Database.Pool, api.ServerDepsForTest(child.Served).Events, apitest.WithTestPullIDs(pull)); err != nil {
			t.Fatalf("record %s#%d for %s: %v", apitest.CloseRepo, number, issue, err)
		}
	}
	observe(terminalIssue, terminalPull, apitest.IntegrationCommit, "")
	observe(parent.Issue, intermediatePull, apitest.HeadCommit, apitest.IntegrationCommit)
	return child, github, func() {
		t.Helper()
		observe(terminalIssue, terminalPull, apitest.IntegrationCommit, apitest.MergeCommit)
		apitest.SeedExec(t, child.Database, "the protected merge contains the child's exact accepted commit", `insert into commit_holds
			(repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $3, true, now())`, apitest.CloseRepo, apitest.MergeCommit, childCommit)
		github.Carry("main", apitest.MergeCommit, apitest.AfterMergeC0, apitest.AfterMergeC1, apitest.AfterMergeC2)
		github.Hold(apitest.MergeCommit, apitest.AfterMergeC0, apitest.AfterMergeC1, apitest.AfterMergeC2)
	}
}

func TestAnAfterMergeFailureAtTheParentMergeThatDeliversAChildIsTheChildsDefectAndTellsItsArchitectOnce(t *testing.T) {
	t.Parallel()
	child, _, land := childDeliveredByParent(t, "VCLCJ", ":::check{#d1 when=\"after_merge\"}\nThe protected merge contains the child's work.\n:::\n")
	check := "dispatch://" + child.Issue + "/artifact/verification-md#b-d1"
	testserver.RecordAfterMerge(t, child.Handler, child.Issue, check, "tester", "pass", apitest.IntegrationCommit)
	testserver.WantCloseRefused(t, child.Close(t, child.Daemon, uuid.NewString(), child.Revision(t)), apicode.CloseCheckPending, "d1")

	land()
	apitest.WantBases(t, "the child's check uses the terminal pull's protected merge", apitest.ReadAfterMerge(t, child.Handler, child.Issue)["d1"],
		apitest.BranchBasis("main", apitest.MergeCommit))
	testserver.WantCloseRefused(t, child.Close(t, child.Daemon, uuid.NewString(), child.Revision(t)), apicode.CloseCheckPending, "d1")
	apitest.RequireRefused(t, patchPersonalDone(t, child, testserver.TourPerson("alice")),
		http.StatusConflict, apitest.CloseCheckNotPassing, "d1")
	requirePersonalDoneOpen(t, child)

	notices := func(t *testing.T, result string) []string {
		t.Helper()
		var targets []string
		if err := child.Database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(target order by created_at), '{}') from messages
			where issue_key = $1 and strpos(body, $2) > 0`, child.Issue, result).Scan(&targets); err != nil {
			t.Fatalf("read the messages naming result %s: %v", result, err)
		}
		return targets
	}
	defects := func(t *testing.T) []string {
		t.Helper()
		for _, blocker := range child.CloseState(t, child.Daemon).Blockers {
			if blocker.Rule == apicode.CloseDefectOpen.Name() {
				return blocker.Keys
			}
		}
		return nil
	}
	const architect = "session-child-architect"
	holders := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPut, Pattern: "/api/v2/issues/" + child.Issue + "/role-holder-session-set"}})
	// The tester stays a holder, so the later results do not publish the set again without the
	// daemon's proof of the architect.
	apitest.WantStatus(t, "publish the child's architect", child.Serve(child.Request(t, holders, testserver.TourRequest{As: child.Daemon,
		Body: map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: architect}, {Role: "tester", Session: "ses-tester"}}}}, "")), http.StatusOK)
	provenArchitect := func(t *testing.T) {
		t.Helper()
		var proven bool
		if err := child.Database.Pool.QueryRow(t.Context(), `select daemon_proven from issue_role_session_holders
			where issue_key = $1 and role = 'architect' and session = $2`, child.Issue, architect).Scan(&proven); err != nil || !proven {
			t.Fatalf("UNKNOWN: the test wants the daemon to prove the child's architect %s: proven %t (%v)", architect, proven, err)
		}
	}
	provenArchitect(t)
	offMain := testserver.RecordAfterMerge(t, child.Handler, child.Issue, check, "tester", "fail", apitest.IntegrationCommit)
	if sent, open := notices(t, offMain), defects(t); len(sent) != 0 || len(open) != 0 {
		t.Fatalf("control: a failure at the merging pull's head, off main, sent %v and holds the defects %v open, want neither", sent, open)
	}
	failed := testserver.RecordAfterMerge(t, child.Handler, child.Issue, check, "tester", "fail", apitest.MergeCommit)
	provenArchitect(t)
	told := func(t *testing.T, when string) {
		t.Helper()
		if sent := notices(t, failed); !slices.Equal(sent, []string{"session:" + architect}) {
			t.Fatalf("%s: the messages naming the failure %s at the merge go to %v, want one to the child's architect %s", when, failed, sent, architect)
		}
		if sent := notices(t, offMain); len(sent) != 0 {
			t.Fatalf("%s: control: the failure %s off main was sent to %v, want no one", when, offMain, sent)
		}
		if open := defects(t); !slices.Equal(open, []string{failed}) {
			t.Fatalf("%s: the child's close state holds the defects %v open, want only the failure %s at its recognized protected merge", when, open, failed)
		}
	}
	told(t, "after the failure")
	refused := child.Close(t, child.Daemon, uuid.NewString(), child.Revision(t))
	if refused.Code == http.StatusOK {
		t.Fatalf("the child closed with its defect %s open: %s", failed, refused.Body.String())
	}
	told(t, "after a refused close")
	testserver.RecordAfterMerge(t, child.Handler, child.Issue, check, "tester", "pass", apitest.MergeCommit)
	told(t, "after a later pass at the merge")
	childTasks := []any{
		apitest.CloseTask("work", map[string]any{"merges": false}),
		apitest.CloseTask("fix", map[string]any{"merges": false, "fixes_defect": failed}),
	}
	apitest.WantStatus(t, "plan the fix of the failure at the merge", child.PutPlan(t, uuid.NewString(), map[string]any{"tasks": childTasks}), http.StatusOK)
	told(t, "after the plan of its fix")
}

const parentProductionChecks = `:::check{#c-deploy-step when="after_merge" subject="production" program="dispatch"}
The deployed build contains the child's accepted change.
:::

:::check{#c-real-live when="after_merge" subject="production" program="dispatch"}
The service uses the child's change.
:::
`

func TestPersonalDoneChecksTheChildsProtectedParentDelivery(t *testing.T) {
	t.Parallel()
	child, _, land := childDeliveredByParent(t, "PDCH", parentProductionChecks)
	land()
	recordPersonalDoneDeploy(t, child, apitest.AfterMergeC0, apitest.DatabaseClock(t, child.Database))
	apitest.RequireRefused(t, patchPersonalDone(t, child, testserver.TourPerson("alice")),
		http.StatusConflict, apitest.CloseCheckNotPassing, "c-deploy-step")
	requirePersonalDoneOpen(t, child)
	recordPersonalDonePrevious(t, child, "pass", "pass")
	recordPersonalDoneCurrent(t, child)
	testserver.WantCloseRefused(t, child.Close(t, child.Daemon, uuid.NewString(), child.Revision(t)), apicode.CloseCheckPending, "c-real-live")
	receipts := child.CloseRecords(t)
	if receipts != 1 {
		t.Fatalf("verified close refusal left %d receipts, want one", receipts)
	}
	requireOrdinaryPersonalDone(t, child, patchPersonalDone(t, child, testserver.TourPerson("alice")))
	recordPersonalDoneDeploy(t, child, apitest.StrayCommit, apitest.DatabaseClock(t, child.Database))
	older := testserver.RecordAfterMerge(t, child.Handler, child.Issue, "c-real-live", "tester", "fail", apitest.AfterMergeC1)
	failed := testserver.RecordAfterMerge(t, child.Handler, child.Issue, "c-real-live", "tester", "fail", apitest.AfterMergeC2)
	kept, err := core.RetainedCheckDefects(t.Context(), child.Database.Pool, child.Issue, []string{older, failed}, false)
	if err != nil || len(kept) != 1 || kept[0].Key != failed {
		t.Fatalf("retained child defects = %+v, %v; want only failure %s on the build recorded at close", kept, err, failed)
	}
	if status, events, got := child.Status(t), child.Events(t, "issue.closed"), child.CloseRecords(t); status != "done" || events != 1 || got != receipts {
		t.Fatalf("late failures changed ordinary Done: status=%s, close events=%d, verified close receipts=%d (was %d)", status, events, got, receipts)
	}
	apitest.WantStatus(t, "the person explicitly starts the next change",
		apitest.DispatchRequest(t, child.Handler, http.MethodPatch, "/api/v1/issues/"+child.Issue,
			map[string]any{"status": "in_progress"}, "alice"), http.StatusOK)
	apitest.WantStatus(t, "the next change can name the retained child defect",
		child.PutPlan(t, uuid.NewString(), map[string]any{"tasks": []any{
			apitest.CloseTask("work", map[string]any{"merges": false}),
			apitest.CloseTask("fix", map[string]any{"fixes_defect": failed}),
		}}),
		http.StatusOK)
}

func TestPersonalDoneRequiresInheritedDeliveryForDefaultBranchProductionChecks(t *testing.T) {
	t.Parallel()
	for _, covers := range []bool{true, false} {
		t.Run(fmt.Sprintf("contains the inherited merge=%t", covers), func(t *testing.T) {
			t.Parallel()
			checks := strings.ReplaceAll(parentProductionChecks, `when="after_merge"`, `when="default_branch"`)
			child, github, land := childDeliveredByParent(t, "PDDF", checks)
			land()
			recordPersonalDonePrevious(t, child, "pass", "pass")
			commit := apitest.AfterMergeC2
			if !covers {
				commit = apitest.StrayCommit
				github.Carry("main", commit)
			}
			recordPersonalDoneDeploy(t, child, commit, apitest.DatabaseClock(t, child.Database))
			answer := patchPersonalDone(t, child, testserver.TourPerson("alice"))
			if covers {
				requireOrdinaryPersonalDone(t, child, answer)
			} else {
				apitest.WantStatus(t, "a rollback cannot borrow the previous pass", answer, http.StatusConflict)
				requirePersonalDoneOpen(t, child)
			}
		})
	}
}

func TestPersonalDoneChildRejectsAnUnqualifiedDeployment(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"no deploy", "a build with the wrong parent's merge", "passes only two deployments ago"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			child, github, land := childDeliveredByParent(t, "PDCD", parentProductionChecks)
			land()
			switch name {
			case "a build with the wrong parent's merge":
				other := child
				other.Issue = apitest.IssueOfProject(t, child.Handler, child.Project, "An unrelated parent", apitest.CloseDocumentCheck)
				other.ProtectedMergeAt(t, 75, apitest.StrayCommit, apitest.AfterMergeM)
				github.Carry("main", apitest.AfterMergeM)
				recordPersonalDonePrevious(t, child, "pass", "pass")
				recordPersonalDoneDeploy(t, child, apitest.AfterMergeM, apitest.DatabaseClock(t, child.Database))
				requirePersonalDoneStanding(t, child, "c-real-live", apitest.AfterMergeM, "unknown", "deploy_not_merged")
			case "passes only two deployments ago":
				recordPersonalDoneDeploy(t, child, apitest.AfterMergeC0, apitest.DatabaseClock(t, child.Database))
				for _, check := range []string{"c-deploy-step", "c-real-live"} {
					testserver.RecordAfterMerge(t, child.Handler, child.Issue, check, "tester", "pass", apitest.AfterMergeC0)
					requirePersonalDoneStanding(t, child, check, apitest.AfterMergeC0, "yes", "")
				}
				recordPersonalDonePrevious(t, child, "", "")
				recordPersonalDoneCurrent(t, child)
			}
			apitest.RequireRefused(t, patchPersonalDone(t, child, testserver.TourPerson("alice")),
				http.StatusConflict, apitest.CloseCheckNotPassing, "c-real-live")
			requirePersonalDoneOpen(t, child)
		})
	}
}
