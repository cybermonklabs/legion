//go:build testhooks

package legion_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func TestTaskCIFailuresShareTheActiveJoinFix(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	const repo, number = "acme/widgets", 70
	rig.ServeTaskPullIdentity(repo, number)
	rig.SetPlan(t, map[string]any{"id": "join", "role": "joiner", "merges": true},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"join"}})
	team := uuid.NewString()
	source := rig.Take(t, "join", team)
	joining := rig.Worker(t, "session-joiner")
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm the joiner's pull request", rig.Call(t, http.MethodPut, "/runs/"+source+"/launches/1"+apitest.DurableReportBind, rig.Daemon, map[string]any{
		"team_run": team, "session": joining.Token, "agent_key": "join-author", "binding_id": binding,
		"repository": repo, "pull_request": number, "revision": apitest.TaskWorkflowHead,
		"readiness_revision": rig.LaunchRevision(t, source),
	}), http.StatusOK)
	apitest.WriteHead(t, rig.Database, repo, number, apitest.TaskWorkflowHead, "open", rig.Issue.Key)
	apitest.WantStatus(t, "record the joined revision", rig.Submit(t, source, binding, joining,
		report.Facts{Summary: "Joined work", Verdict: "pass", Commit: apitest.TaskWorkflowHead}), http.StatusOK)
	review := rig.Take(t, "review", team)
	reviewer := rig.Worker(t, "session-reviewer")
	reviewBinding := rig.Confirm(t, review, team, reviewer)
	settler := delivery.NewCheckStatesSettlerForTest((*api.ServerDepsForTest(rig.Served)), nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	publish := func(checks ...string) {
		t.Helper()
		head := *delivery.NewHeadStatesForTest(delivery.HeadStatesFieldsForTest{Repo: repo, Head: apitest.TaskWorkflowHead, PullRequests: []int{number}, Checks: checks})
		for _, check := range checks {
			(*delivery.HeadStatesStatesForTest(&head)) = append((*delivery.HeadStatesStatesForTest(&head)), *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: check, State: "no", Reason: "fail", CiCase: "failure", Version: 1}))
		}
		// Publish the issue's owed pull-scope marks with the states, as publishAt does: a
		// publication that leaves a mark owed keeps producer CI intake waiting (c988f7e0).
		scope := testserver.TaskSettlementFixture{TaskWorkflowRig: rig}.ScopeMarks(t)
		if _, err := delivery.CheckStatesSettlerPublishForTest(settler, t.Context(), rig.Issue.Key, nil, 0, *delivery.NewCheckStatesComputedForTest(delivery.CheckStatesComputedFieldsForTest{Artifact: &rig.Issue.Document, PullScopeOwed: scope, Heads: []delivery.HeadStatesForTest{head}})); err != nil {
			t.Fatal(err)
		}
	}
	publish("first")
	publish("first", "second")
	publish("first", "second")
	read := apitest.DecodeBody[struct {
		CIFailures []workflowstore.TaskCIFailure    `json:"ci_failures"`
		Attempts   []workflowstore.TaskAttempt      `json:"attempts"`
		Rounds     []workflowstore.TaskFailureRound `json:"failure_rounds"`
	}](t, apitest.WantStatus(t, "read the pending joint fix", rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if len(read.CIFailures) != 2 || len(read.Rounds) != 1 || read.CIFailures[0].Source != source || read.CIFailures[1].Source != source ||
		read.CIFailures[0].Fix == "" || read.CIFailures[0].Fix != read.CIFailures[1].Fix || read.CIFailures[0].Round != read.CIFailures[1].Round {
		t.Fatalf("CI failures did not share one active join fix: %+v", read)
	}
	fix := read.CIFailures[0].Fix
	if len(read.Attempts) != 3 || !slices.Contains(read.Rounds[0].Members, review) || !slices.Contains(read.Rounds[0].Members, fix) {
		t.Fatalf("the round lost the join fix or running review: %+v", read)
	}
	apitest.WantStatus(t, "the owed review can finish during the fix", rig.Submit(t, review, reviewBinding, reviewer,
		report.Facts{Summary: "Changes requested", Verdict: "fail", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
	if after := rig.Snapshot(t); len(after.Rounds) != 1 || len(after.Attempts) != 3 {
		t.Fatalf("the review started a second fix or closed the live round: %+v", after)
	}
}
