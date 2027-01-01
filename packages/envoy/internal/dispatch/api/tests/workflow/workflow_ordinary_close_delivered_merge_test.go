//go:build testhooks

package workflow_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// deliveredMergeChecks are the two timings of a Verification check that a task's delivered merge must
// pass on a build that contains it before the issue closes (#19888).
var deliveredMergeChecks = []struct{ phase, check, verification string }{
	{"after_merge", "k1", ownCheckAfterMerge},
	{"default_branch", "d1", apitest.CloseDocumentCheck},
}

// TestAnOrdinaryCloseWithNoMergedHeadAttributedRunsTheChecksOfTheDeliveredMerge holds an ordinary close,
// a status write to done with no close request, to the Verification checks of the merge that the
// workflow's task delivered, also when no merged head is attributed to the issue (INFRA-10393). A head
// row can lose its issue while the task still reports its pull (delivery RecordObservedTaskPullHead).
// The control closes a second issue with the same delivery and its head attributed: the close is refused
// with a 409 that names the check. With the head taken off the issue, the close must answer the same
// refusal and leave the issue open.
func TestAnOrdinaryCloseWithNoMergedHeadAttributedRunsTheChecksOfTheDeliveredMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range deliveredMergeChecks {
		t.Run(tc.phase, func(t *testing.T) {
			t.Parallel()
			attributedFixture, _ := deliverMergeUnderCheck(t, tc.verification)
			attributed := agentOrdinaryClose(t, attributedFixture)
			t.Logf("with the merged head attributed, the agent's write to done with no pass of %s answered %d %s", tc.check, attributed.Code, attributed.Body)
			if attributed.Code != http.StatusConflict || refusalCodeOf(t, attributed) != "ISSUE_CHECKS_NOT_PASSING" || !strings.Contains(attributed.Body.String(), tc.check) {
				t.Fatalf("control: with the merged head attributed, the agent's close answered %d %s; want 409 ISSUE_CHECKS_NOT_PASSING that names %s",
					attributed.Code, attributed.Body, tc.check)
			}

			f, merge := deliverMergeUnderCheck(t, tc.verification)
			detachMergedHeadOf(t, f, merge)
			detached := agentOrdinaryClose(t, f)
			t.Logf("with no merged head attributed, the agent's write to done with no pass of %s answered %d %s", tc.check, detached.Code, detached.Body)
			if detached.Code != attributed.Code || refusalCodeOf(t, detached) != refusalCodeOf(t, attributed) || !strings.Contains(detached.Body.String(), tc.check) {
				t.Errorf("with no merged head attributed, the agent's close answered %d %s; want the refusal of the attributed close, %d %s",
					detached.Code, detached.Body, attributed.Code, refusalCodeOf(t, attributed))
			}
			requireIssueStillOpen(t, f)
		})
	}
}

// TestAnOrdinaryCloseWithNoMergedHeadAttributedIsRefusedWithoutAPassProvedToContainTheDeliveredMerge holds
// the rule itself. With no merged head attributed, a pass on a build that does not contain the delivered
// merge is no pass of that merge: the close is refused with 409 ISSUE_CHECKS_NOT_PASSING. A pass on a
// build that GitHub cannot compare with the merge leaves the check unread: 503 ISSUE_CHECKS_UNREADABLE,
// which asks the caller to retry. Both leave the issue open.
func TestAnOrdinaryCloseWithNoMergedHeadAttributedIsRefusedWithoutAPassProvedToContainTheDeliveredMerge(t *testing.T) {
	t.Parallel()
	builds := []struct {
		name, commit string
		status       int
		code         string
		place        func(t *testing.T, f testserver.TaskSettlementFixture, commit, merge string)
	}{
		{"not_containing", strings.Repeat("e", 40), http.StatusConflict, "ISSUE_CHECKS_NOT_PASSING",
			func(t *testing.T, f testserver.TaskSettlementFixture, commit, merge string) {
				apitest.SeedExec(t, f.Database, "record that the build does not contain the delivered merge", `insert into commit_holds
					(repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $3, false, now())`, apitest.SettlementRepo, commit, merge)
			}},
		{"unread", strings.Repeat("f", 40), http.StatusServiceUnavailable, "ISSUE_CHECKS_UNREADABLE",
			func(t *testing.T, f testserver.TaskSettlementFixture, commit, merge string) {
				f.Github.Answer(http.MethodGet, "/repos/"+apitest.SettlementRepo+"/compare/"+commit+"..."+merge, func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
				})
			}},
	}
	for _, tc := range deliveredMergeChecks {
		for _, build := range builds {
			t.Run(tc.phase+"/"+build.name, func(t *testing.T) {
				t.Parallel()
				f, merge := deliverMergeUnderCheck(t, tc.verification)
				build.place(t, f, build.commit, merge)
				recordPassAt(t, f, tc.check, build.commit, func(w http.ResponseWriter, _ *http.Request) {
					core.WriteJSON(w, http.StatusOK, map[string]any{"status": "behind"})
				})
				detachMergedHeadOf(t, f, merge)
				closed := agentOrdinaryClose(t, f)
				t.Logf("with no merged head attributed and a pass of %s at %s (%s), the agent's write to done answered %d %s",
					tc.check, build.commit, build.name, closed.Code, closed.Body)
				apitest.RequireRefused(t, closed, build.status, build.code, tc.check)
				requireIssueStillOpen(t, f)
			})
		}
	}
}

// TestAnOrdinaryCloseWithNoMergedHeadAttributedRunsTheChecksOfAMergeNotYetProvedDelivered holds the
// ordinary close to the checks of a merge whose task reported an earlier commit of its pull request. Only
// a verified close records that such a report is in the merge, so before one the task's delivery is not
// proved (TaskCloseMerge is empty) while its pull request merged (ExpectedTaskCloseMerge names the merge).
// With no merged head attributed and no pass of the check, the close must still be refused with 409
// ISSUE_CHECKS_NOT_PASSING that names the check, and the issue stays open.
func TestAnOrdinaryCloseWithNoMergedHeadAttributedRunsTheChecksOfAMergeNotYetProvedDelivered(t *testing.T) {
	t.Parallel()
	for _, tc := range deliveredMergeChecks {
		t.Run(tc.phase, func(t *testing.T) {
			t.Parallel()
			f, merge := deliverMergeUnderCheck(t, tc.verification)
			finalHead := strings.Repeat("9", 40)
			apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, finalHead, f.Issue.Key, "main", merge)
			apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
			apitest.SeedExec(t, f.Database, "take the issue off the merged head", `update pull_request_heads set issue_key = null
				where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
			stored, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
			if err != nil || stored.Plan == nil {
				t.Fatalf("setup: read the stored workflow of %s: %v", f.Issue.Key, err)
			}
			input := stored.Slot("default/input")
			if input == nil || stored.TaskCloseMerge(input) != "" || stored.ExpectedTaskCloseMerge(input) != merge {
				t.Fatalf("setup: the input %+v has the proved merge %q and the expected merge %q; want no proved merge and the expected merge %s",
					input, stored.TaskCloseMerge(input), stored.ExpectedTaskCloseMerge(input), merge)
			}
			closed := agentOrdinaryClose(t, f)
			t.Logf("with no merged head attributed and the report %s before the final head %s, the agent's write to done with no pass of %s answered %d %s",
				apitest.TaskWorkflowHead, finalHead, tc.check, closed.Code, closed.Body)
			apitest.RequireRefused(t, closed, http.StatusConflict, "ISSUE_CHECKS_NOT_PASSING", tc.check)
			requireIssueStillOpen(t, f)
		})
	}
}

// TestAnOrdinaryCloseWithTwoDeliveredMergesIsRefusedAtTheMergeThatDecides holds the judgement of a check
// at two merges, one from each of two tasks. The only pass of the check is on a build that does not
// contain one merge, and GitHub cannot compare the build with the other merge. The definite answer at
// the one merge decides the check in either order of the merges: the close is refused with 409
// ISSUE_CHECKS_NOT_PASSING, not 503 ISSUE_CHECKS_UNREADABLE, and the issue stays open.
func TestAnOrdinaryCloseWithTwoDeliveredMergesIsRefusedAtTheMergeThatDecides(t *testing.T) {
	t.Parallel()
	build := strings.Repeat("e", 40)
	orders := []struct {
		name       string
		unreadLast bool
	}{{"not_containing_then_unread", true}, {"unread_then_not_containing", false}}
	for _, tc := range deliveredMergeChecks {
		for _, order := range orders {
			t.Run(tc.phase+"/"+order.name, func(t *testing.T) {
				t.Parallel()
				f, merges := deliverTwoMergesUnderCheck(t, tc.verification)
				unread, notContaining := merges[0], merges[1]
				if order.unreadLast {
					unread, notContaining = merges[1], merges[0]
				}
				apitest.SeedExec(t, f.Database, "record that the build does not contain one delivered merge", `insert into commit_holds
					(repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $3, false, now())`, apitest.SettlementRepo, build, notContaining)
				f.Github.Answer(http.MethodGet, "/repos/"+apitest.SettlementRepo+"/compare/"+build+"..."+unread, func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
				})
				recordPassAt(t, f, tc.check, build, func(w http.ResponseWriter, _ *http.Request) {
					core.WriteJSON(w, http.StatusOK, map[string]any{"status": "behind"})
				})
				apitest.SeedExec(t, f.Database, "take the issue off both merged heads", `update pull_request_heads set issue_key = null
					where repo = $1 and number = any($2)`, apitest.SettlementRepo, []int{apitest.SettlementPull, secondDeliveredPull})
				closed := agentOrdinaryClose(t, f)
				t.Logf("with no merged head attributed and a pass of %s at %s, outside %s and unread at %s, the agent's write to done answered %d %s",
					tc.check, build, notContaining, unread, closed.Code, closed.Body)
				apitest.RequireRefused(t, closed, http.StatusConflict, "ISSUE_CHECKS_NOT_PASSING", tc.check)
				requireIssueStillOpen(t, f)
			})
		}
	}
}

const secondDeliveredPull = apitest.SettlementPull + 1

// deliverTwoMergesUnderCheck delivers a merge of each of two tasks, input through the fixture's pull
// request and second through another, under an approved Verification that holds the check. It returns
// the merges in the order of the plan's tasks, which is the order in which the close judges them.
func deliverTwoMergesUnderCheck(t *testing.T, verification string) (testserver.TaskSettlementFixture, [2]string) {
	t.Helper()
	f := deliverProductionInput(t, "", map[string]any{"id": "second", "role": "implementer", "merges": true})
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, secondDeliveredPull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
	apitest.SeedExec(t, f.Database, "give each task's pull request its own branch and complete its attribution", `
		update pull_request_heads set head_ref = case when number = $3 then 'input' else 'second' end, attribution_complete = true
		where repo = $1 and issue_key = $2`, apitest.SettlementRepo, f.Issue.Key, apitest.SettlementPull)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, secondDeliveredPull)
	producer := f.Worker(t, "session-production-second")
	second := f.Take(t, "second", f.Team)
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm the second task on its own pull request", f.Call(t, http.MethodPut, "/runs/"+second+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
		"team_run": f.Team, "session": producer.Token, "binding_id": binding, "agent_key": producer.Token,
		"repository": apitest.SettlementRepo, "pull_request": secondDeliveredPull, "revision": apitest.TaskWorkflowHead, "readiness_revision": f.LaunchRevision(t, second),
	}), http.StatusOK)
	f.ReportFor(t, second, binding, producer, report.Facts{Summary: "Second work published", Commit: apitest.TaskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: secondDeliveredPull}})
	close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
	apitest.PublishGatedSteps(t, f.Handler, close.Project, []string{model.GatedStepCriteria})
	close.ApproveVerification(t, verification)
	merges := [2]string{strings.Repeat("a", 40), strings.Repeat("7", 40)}
	for i, pull := range []int{apitest.SettlementPull, secondDeliveredPull} {
		apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, pull, apitest.TaskWorkflowHead, f.Issue.Key, "main", merges[i])
		apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, pull)
	}
	stored, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
	if err != nil || stored.Plan == nil {
		t.Fatalf("setup: read the stored workflow of %s: %v", f.Issue.Key, err)
	}
	for i, task := range []string{"default/input", "default/second"} {
		if slot := stored.Slot(task); slot == nil || stored.ExpectedTaskCloseMerge(slot) != merges[i] {
			t.Fatalf("setup: the workflow holds the task %s as %+v; want its merge %s", task, slot, merges[i])
		}
	}
	return f, merges
}

// TestAnOrdinaryCloseWithNoMergedHeadAttributedClosesOnAPassProvedToContainTheDeliveredMerge is the
// control of TestAnOrdinaryCloseWithNoMergedHeadAttributedRunsTheChecksOfTheDeliveredMerge: with no merged head
// attributed, a pass of the check on a build proved to
// contain the delivered merge lets the agent's status write to done close the issue.
func TestAnOrdinaryCloseWithNoMergedHeadAttributedClosesOnAPassProvedToContainTheDeliveredMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range deliveredMergeChecks {
		t.Run(tc.phase, func(t *testing.T) {
			t.Parallel()
			f, merge := deliverMergeUnderCheck(t, tc.verification)
			later := strings.Repeat("c", 40)
			apitest.SeedExec(t, f.Database, "record that the later build contains the delivered merge", `insert into commit_holds
				(repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $3, true, now())`, apitest.SettlementRepo, later, merge)
			// passAfterMerge proves that the pass stands through the issue's results, which read the attributed
			// heads, so the head is taken off the issue only after that proof.
			passAfterMerge(t, f, tc.check, later)
			detachMergedHeadOf(t, f, merge)
			closed := agentOrdinaryClose(t, f)
			t.Logf("with no merged head attributed and a pass of %s at %s, which contains the merge, the agent's write to done answered %d %s",
				tc.check, later, closed.Code, closed.Body)
			apitest.RequireTaken(t, "an agent's close with a pass proved to contain the delivered merge", closed, http.StatusOK)
			var status string
			if err := f.Database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, f.Issue.Key).Scan(&status); err != nil || status != "done" {
				t.Errorf("after the agent's close %s is %q (%v); want done", f.Issue.Key, status, err)
			}
		})
	}
}

// deliverMergeUnderCheck delivers the input task's merge into the default branch under an approved
// Verification that holds the check, with the merged head attributed to the issue.
func deliverMergeUnderCheck(t *testing.T, verification string) (testserver.TaskSettlementFixture, string) {
	t.Helper()
	f := deliverProductionInput(t, "")
	close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
	apitest.PublishGatedSteps(t, f.Handler, close.Project, []string{model.GatedStepCriteria})
	close.ApproveVerification(t, verification)
	merge := strings.Repeat("a", 40)
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", merge)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	return f, merge
}

// detachMergedHeadOf takes the issue off the delivered pull request's head row and checks that no head
// stays attributed to the issue while the workflow keeps the input task's delivered merge.
func detachMergedHeadOf(t *testing.T, f testserver.TaskSettlementFixture, merge string) {
	t.Helper()
	apitest.SeedExec(t, f.Database, "take the issue off the merged head", `update pull_request_heads set issue_key = null
		where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
	var attributed int
	if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from pull_request_heads where issue_key = $1`, f.Issue.Key).Scan(&attributed); err != nil || attributed != 0 {
		t.Fatalf("setup: %d heads stay attributed to %s (%v), want none", attributed, f.Issue.Key, err)
	}
	stored, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
	if err != nil || stored.Plan == nil {
		t.Fatalf("setup: read the stored workflow of %s: %v", f.Issue.Key, err)
	}
	if input := stored.Slot("default/input"); input == nil || stored.TaskCloseMerge(input) != merge {
		t.Fatalf("setup: with no merged head attributed the workflow holds the input %+v; want its delivered merge %s", input, merge)
	}
}

func agentOrdinaryClose(t *testing.T, f testserver.TaskSettlementFixture) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.SessionRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+f.Issue.Key, map[string]any{
		"status": "done", "actor": map[string]any{"kind": "session", "id": "session-0123456789abcdef"},
	})
}

func refusalCodeOf(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("read the code of the answer %d %s: %v", response.Code, response.Body, err)
	}
	return body.Code
}

func requireIssueStillOpen(t *testing.T, f testserver.TaskSettlementFixture) {
	t.Helper()
	var status string
	if err := f.Database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, f.Issue.Key).Scan(&status); err != nil {
		t.Fatalf("read %s's status: %v", f.Issue.Key, err)
	}
	if status == "done" {
		t.Errorf("after the refused close %s is done; want it open", f.Issue.Key)
	}
}
