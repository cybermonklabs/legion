//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

// In rehearsal 20270101T181810Z-59cf340bcd04-a61a, a joiner opened the pull request of its branch and
// then sent a report that named no pull request. Dispatch keeps one report for each launch. A tester
// launched at the reported commit with no pull request reads its checks only from the pull request
// that the attested work's report names (visitTestingCheckTargets), so it waited with its checks
// passed, and nothing could move it. Dispatch now reads the pull request that the task's own branch
// (legion/<issue>.<task>) holds at the reported commit as the report's pull request. The tester and
// the work's merger read it, whether Dispatch records that pull request before the report or after.
func TestAReportThatNamesNoPullRequestTakesThePullRequestOfItsTaskBranchAtItsCommit(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		name := "the pull request is recorded before the report"
		if late {
			name = "the pull request is recorded after the report"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := branchPullFixture(t, "work", "open")
			if late {
				apitest.SeedExec(t, f.Database, "hold the pull request's attribution to the issue",
					`update pull_request_heads set issue_key = null where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
			}
			work := reportWithoutPull(t, f)
			test := testAtHead(t, f, 1)
			if late {
				if got := storedDecision(t, f, test); got != string(report.TaskWaiting) {
					t.Fatalf("before Dispatch records the pull request, the tester's decision is %q, want %q", got, report.TaskWaiting)
				}
				apitest.SeedExec(t, f.Database, "record the pull request for the issue",
					`update pull_request_heads set issue_key = $3 where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key)
				publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull, passingProof(2)))
			}
			if got := storedDecision(t, f, test); got != string(report.TaskPass) {
				t.Fatalf("the work's report names no pull request while its branch's pull request %s#%d is open at the reported commit %s. "+
					"The tester's report %s has the decision %q with its one check passed, want %q",
					apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, test, got, report.TaskPass)
			}
			f.RequireStoredDecision(t, test, string(report.TaskPass))
			if repository, number := mergerPull(t, f, work); !strings.EqualFold(repository, apitest.SettlementRepo) || number != apitest.SettlementPull {
				t.Fatalf("the work's merger names pull request %s#%d, want %s#%d", repository, number, apitest.SettlementRepo, apitest.SettlementPull)
			}
		})
	}
}

// Only the task's own branch gives a report that names no pull request its pull request. A sibling
// task's pull request at the same commit, and the task branch's pull request after it closed without
// a merge, give it none: the tester waits, as it did before, and the work's merger names no pull request.
func TestAReportThatNamesNoPullRequestTakesNoPullRequestOfAnotherBranchOrAClosedOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, task, state string }{
		{"a sibling task's branch", "other", "open"},
		{"its own branch, closed", "work", "closed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := branchPullFixture(t, tc.task, tc.state)
			work := reportWithoutPull(t, f)
			test := testAtHead(t, f, 1)
			if got := storedDecision(t, f, test); got != string(report.TaskWaiting) {
				t.Fatalf("the tester's decision is %q, want %q: the pull request of %s is not the work's", got, report.TaskWaiting, tc.name)
			}
			if repository, number := mergerPull(t, f, work); repository != "" || number != 0 {
				t.Fatalf("the work's merger names pull request %s#%d, want none", repository, number)
			}
		})
	}
}

// A pull request of the task's branch that closes without a merge after the report ends the wait of
// the work's tester, as the closure of a pull request that the report names does (testedPullsClosed).
func TestATesterWaitingOnThePullRequestOfTheTaskBranchGoesStaleWhenItClosesWithoutAMerge(t *testing.T) {
	t.Parallel()
	f := branchPullFixture(t, "work", "open")
	reportWithoutPull(t, f)
	test, tester := f.Take(t, "test", f.Team), f.Worker(t, "session-branch-pull-tester")
	binding := f.ConfirmRevision(t, test, tester, apitest.TaskWorkflowHead)
	publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull, unknownProof(1)))
	receipt := f.ReportFor(t, test, binding, tester, report.Facts{Summary: "Tested the work", Commit: apitest.TaskWorkflowHead, Body: "{}"}).ID
	if got := storedDecision(t, f, receipt); got != string(report.TaskWaiting) {
		t.Fatalf("while its one check is unknown, the tester's decision is %q, want %q", got, report.TaskWaiting)
	}
	apitest.SeedExec(t, f.Database, "close the pull request without a merge",
		`update pull_request_heads set state = 'closed', event_at = clock_timestamp() where repo = $1 and number = $2`,
		apitest.SettlementRepo, apitest.SettlementPull)
	publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull, unknownProof(2)))
	if got := storedDecision(t, f, receipt); got != string(report.TaskStale) {
		t.Fatalf("after the pull request of the work's branch %s#%d closed without a merge, the waiting tester's decision is %q, want %q",
			apitest.SettlementRepo, apitest.SettlementPull, got, report.TaskStale)
	}
}

// The reviewer of work whose report names no pull request is placed on the pull request of the work's
// task branch, as every reader of the work's result reads it (ResultPullRequest); a sibling task's pull
// request at the same commit places it on none.
func TestAReviewerOfAReportThatNamesNoPullRequestReviewsThePullRequestOfItsTaskBranch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, task string
		want       int
	}{
		{"its own branch", "work", apitest.SettlementPull},
		{"a sibling task's branch", "other", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := branchPullFixture(t, tc.task, "open", "reviewer")
			reportWithoutPull(t, f)
			review, reviewer := f.Take(t, "reviewer", f.Team), f.Worker(t, "session-branch-pull-reviewer")
			f.ConfirmRevision(t, review, reviewer, apitest.TaskWorkflowHead)
			launches := apitest.TaskAttemptIn(t, f.Workflow(t), review).Launches
			if len(launches) != 1 || launches[0].Placement == nil || launches[0].Placement.PullRequest != tc.want {
				t.Fatalf("the reviewer of work whose report names no pull request, with the pull request on %s, has the launches %+v, want one placed on pull request %d",
					tc.name, launches, tc.want)
			}
		})
	}
}

// Where the task's branch holds two pull requests at the reported commit, neither binds: the work's
// tester waits and its merger names no pull request. The notice that tells the architect about the
// wait names both pull requests, so the architect can choose one. A tester whose launch was assigned
// one of them checks that one alone, so its notice names no choice.
func TestTheNoticeOfATesterWaitNamesBothPullRequestsWhereTheTaskBranchHoldsTwoAtTheReportedCommit(t *testing.T) {
	t.Parallel()
	for _, assigned := range []bool{false, true} {
		name := "the tester's launch names no pull request"
		if assigned {
			name = "the tester's launch names the first pull request"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const other = apitest.SettlementPull + 1
			f := branchPullFixture(t, "work", "open")
			apitest.WriteHead(t, f.Database, apitest.SettlementRepo, other, apitest.TaskWorkflowHead, "open", f.Issue.Key)
			apitest.SeedExec(t, f.Database, "put a second pull request on the branch of work",
				`update pull_request_heads set head_ref = $3 where repo = $1 and number = $2`, apitest.SettlementRepo, other, "legion/"+f.Issue.Key+".work")
			architect := f.Worker(t, "session-branch-pull-architect")
			apitest.WantStatus(t, "record the issue's architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
				map[string]any{"holders": []map[string]any{{"role": "architect", "session": architect.Token}}}), http.StatusOK)
			work := reportWithoutPull(t, f)
			test := testAtHead(t, f, 1)
			if got := storedDecision(t, f, test); got != string(report.TaskWaiting) {
				t.Fatalf("with two pull requests on the work's branch at the reported commit, the tester's decision is %q, want %q", got, report.TaskWaiting)
			}
			if repository, number := mergerPull(t, f, work); repository != "" || number != 0 {
				t.Fatalf("with two pull requests on the work's branch at the reported commit, the work's merger names pull request %s#%d, want none", repository, number)
			}
			if assigned {
				apitest.SeedExec(t, f.Database, "name the first pull request in the placement of the tester's launch",
					`update workflow_run_launches l set placement = l.placement || jsonb_build_object('pull_request', $3::int)
					from workflow_run_reports r
					where r.issue_key = $1 and r.id = $2::uuid and l.issue_key = r.issue_key and l.run_id = r.run_id and l.launch = r.launch`,
					f.Issue.Key, test, apitest.SettlementPull)
			}
			var received time.Time
			if err := f.Database.Pool.QueryRow(t.Context(), `select received_at from workflow_run_reports where issue_key = $1 and id = $2`,
				f.Issue.Key, test).Scan(&received); err != nil {
				t.Fatal(err)
			}
			if _, err := api.NoticeTesterWaitsForTest(testwait.Context(t), *api.ServerDepsForTest(f.Served), received.Add(testerWaitTenMinutes), time.Minute); err != nil {
				t.Fatalf("the notice pass: %v", err)
			}
			rows, err := f.Database.Pool.Query(t.Context(), `
				select c.body from comments c join comment_mentions m on m.comment_id = c.id
				where c.issue_key = $1 and m.target = $2 order by c.created_at, c.id`,
				f.Issue.Key, "session:"+architect.Token)
			if err != nil {
				t.Fatal(err)
			}
			bodies, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			first, second := fmt.Sprintf("%s#%d", apitest.SettlementRepo, apitest.SettlementPull), fmt.Sprintf("%s#%d", apitest.SettlementRepo, other)
			switch {
			case len(bodies) != 1:
				t.Fatalf("the architect got the notices %q, want one", bodies)
			case !assigned && (!strings.Contains(bodies[0], first) || !strings.Contains(bodies[0], second)):
				t.Fatalf("the architect got the notice %q, want one that names %s and %s", bodies[0], first, second)
			case assigned && strings.Contains(bodies[0], second):
				t.Fatalf("the tester's launch names %s, and the architect got the notice %q, want one that names no choice of %s", first, bodies[0], second)
			}
		})
	}
}

// branchPullFixture plans work that merges and its checker, a tester unless checker names another
// role. The fixture's pull request stands at the work's commit on the branch of task, in state.
func branchPullFixture(t *testing.T, task, state string, checker ...string) testserver.TaskSettlementFixture {
	t.Helper()
	role, id := "tester", "test"
	if len(checker) != 0 {
		role, id = checker[0], checker[0]
	}
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": true},
		map[string]any{"id": id, "role": role, "attests": []string{"work"}})
	apitest.SeedExec(t, f.Database, "put the pull request on the branch of "+task,
		`update pull_request_heads set head_ref = $3, state = $4 where repo = $1 and number = $2`,
		apitest.SettlementRepo, apitest.SettlementPull, "legion/"+f.Issue.Key+"."+task, state)
	return f
}

// reportWithoutPull launches the work at the fixture's commit with no pull request and takes its
// report, which names no pull request. It answers the work's attempt.
func reportWithoutPull(t *testing.T, f testserver.TaskSettlementFixture) string {
	t.Helper()
	work, producer := f.Take(t, "work", f.Team), f.Worker(t, "session-branch-pull-producer")
	receipt := f.ReportFor(t, work, f.ConfirmRevision(t, work, producer, apitest.TaskWorkflowHead), producer,
		report.Facts{Summary: "probe", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	if receipt.PullRequest != nil {
		t.Fatalf("the report that names no pull request was stored with %+v", receipt.PullRequest)
	}
	return work
}

// testAtHead launches the tester at the fixture's commit with no pull request, publishes its one
// check passed there, and takes its report. It answers the tester's receipt.
func testAtHead(t *testing.T, f testserver.TaskSettlementFixture, version int) string {
	t.Helper()
	test, tester := f.Take(t, "test", f.Team), f.Worker(t, "session-branch-pull-tester")
	binding := f.ConfirmRevision(t, test, tester, apitest.TaskWorkflowHead)
	publishTesterHeads(t, f, taskTesterHead(apitest.TaskWorkflowHead, apitest.SettlementPull, passingProof(version)))
	return f.ReportFor(t, test, binding, tester, report.Facts{Summary: "Tested the work", Commit: apitest.TaskWorkflowHead, Body: "{}"}).ID
}

func passingProof(version int) apidelivery.CheckStateAtForTest {
	return *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: version})
}

func unknownProof(version int) apidelivery.CheckStateAtForTest {
	return *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "unknown", Version: version})
}

func storedDecision(t *testing.T, f testserver.TaskSettlementFixture, receipt string) string {
	t.Helper()
	var decision string
	if err := f.Database.Pool.QueryRow(t.Context(), `select coalesce(task_decision, '') from workflow_run_reports where issue_key = $1 and id = $2`,
		f.Issue.Key, receipt).Scan(&decision); err != nil {
		t.Fatal(err)
	}
	return decision
}

// mergerPull reads the pull request that the merger of work names, as Dispatch reads the workflow.
func mergerPull(t *testing.T, f testserver.TaskSettlementFixture, work string) (string, int) {
	t.Helper()
	stored, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	for _, slot := range stored.Tasks {
		if slot.Role != "merger" || slot.Cancelled || slot.Serves == nil || *slot.Serves != apitest.TaskSlotIn(t, *stored, "work").Key {
			continue
		}
		task := stored.PlanTask(slot.ID)
		if task == nil {
			t.Fatalf("the merger slot %s has no task", slot.Key)
		}
		return task.Repository, task.PullRequest
	}
	t.Fatalf("the workflow has no merger of the work attempt %s: %+v", work, stored.Tasks)
	return "", 0
}
