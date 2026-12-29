package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestTaskCIFailuresShareTheActiveJoinFix(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	const repo, number = "acme/widgets", 70
	rig.serveTaskPullIdentity(repo, number)
	rig.setPlan(t, map[string]any{"id": "join", "role": "joiner", "merges": true},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"join"}})
	team := uuid.NewString()
	source := rig.take(t, "join", team)
	joining := rig.worker(t, "session-joiner")
	binding := uuid.NewString()
	wantStatus(t, "confirm the joiner's pull request", rig.call(t, http.MethodPut, "/runs/"+source+"/launches/1"+durableReportBind, rig.daemon, map[string]any{
		"team_run": team, "session": joining.Token, "agent_key": "join-author", "binding_id": binding,
		"repository": repo, "pull_request": number, "revision": taskWorkflowHead,
		"readiness_revision": rig.launchRevision(t, source),
	}), http.StatusOK)
	wantStatus(t, "record the joined revision", rig.submit(t, source, binding, joining,
		report.Facts{Summary: "Joined work", Verdict: "pass", Commit: taskWorkflowHead}), http.StatusOK)
	writeHead(t, rig.database, repo, number, taskWorkflowHead, "open", rig.issue.Key)
	review := rig.take(t, "review", team)
	reviewer := rig.worker(t, "session-reviewer")
	reviewBinding := rig.confirm(t, review, team, reviewer)
	settler := newCheckStatesSettler(rig.served.deps, nil, checkStatesTestSchedule, checkStatesHooks{})
	publish := func(checks ...string) {
		t.Helper()
		head := headStates{repo: repo, head: taskWorkflowHead, pullRequests: []int{number}, checks: checks}
		for _, check := range checks {
			head.states = append(head.states, checkStateAt{check: check, state: "no", reason: "fail", ciCase: "failure", version: 1})
		}
		// Publish the issue's owed pull-scope marks with the states, as publishAt does: a
		// publication that leaves a mark owed keeps producer CI intake waiting (c988f7e0).
		scope := taskSettlementFixture{taskWorkflowRig: rig}.scopeMarks(t)
		if _, err := settler.publish(t.Context(), rig.issue.Key, nil, 0, checkStatesComputed{artifact: &rig.issue.Document, pullScopeOwed: scope, heads: []headStates{head}}); err != nil {
			t.Fatal(err)
		}
	}
	publish("first")
	publish("first", "second")
	publish("first", "second")
	read := decodeBody[struct {
		CIFailures []workflowstore.TaskCIFailure    `json:"ci_failures"`
		Attempts   []workflowstore.TaskAttempt      `json:"attempts"`
		Rounds     []workflowstore.TaskFailureRound `json:"failure_rounds"`
	}](t, wantStatus(t, "read the pending joint fix", rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if len(read.CIFailures) != 2 || len(read.Rounds) != 1 || read.CIFailures[0].Source != source || read.CIFailures[1].Source != source ||
		read.CIFailures[0].Fix == "" || read.CIFailures[0].Fix != read.CIFailures[1].Fix || read.CIFailures[0].Round != read.CIFailures[1].Round {
		t.Fatalf("CI failures did not share one active join fix: %+v", read)
	}
	fix := read.CIFailures[0].Fix
	if len(read.Attempts) != 3 || !slices.Contains(read.Rounds[0].Members, review) || !slices.Contains(read.Rounds[0].Members, fix) {
		t.Fatalf("the round lost the join fix or running review: %+v", read)
	}
	wantStatus(t, "the owed review can finish during the fix", rig.submit(t, review, reviewBinding, reviewer,
		report.Facts{Summary: "Changes requested", Verdict: "fail", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK)
	if after := rig.snapshot(t); len(after.Rounds) != 1 || len(after.Attempts) != 3 {
		t.Fatalf("the review started a second fix or closed the live round: %+v", after)
	}
}
