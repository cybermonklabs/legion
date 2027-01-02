//go:build testhooks

package checks_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// The acceptance that applies to a pull request (INFRA-7964, spec v215, "Which acceptance applies
// to a pull request"): on an issue Legion runs, a pull request on a task's Legion branch needs that
// task's acceptance:owner steps alone, each naming this pull request at its head or across merges
// of the base; any other pull request linked on the issue needs its approval and its checks only.

var ownTaskSteps = []string{"implementer", "acceptance:owner"}

// requirePullAcceptance reads the gate of pull request number at head and fails unless its
// acceptance passed as ready says, with an acceptance-specific refusal where it did not.
func requirePullAcceptance(t *testing.T, r gateRig, number int, head string, ready bool) {
	t.Helper()
	results, got := r.readinessAt(t, head, number)
	if !results.Read || !results.AcceptanceRequired || results.AcceptancePassed != ready || got.Ready != ready ||
		!ready && got.Reason != mergebot.LeftOutIssueAcceptanceNotPassed {
		t.Fatalf("#%d at %s: results=%+v readiness=%+v; want the acceptance read as passed=%t and an acceptance-specific refusal when held",
			number, head, results, got, ready)
	}
}

func acceptanceOf(task string, number int, head string, minute int) gateTaskRun {
	return gateTaskRun{task: task, number: number, place: 2, generation: 1, role: workflowstore.RoleAcceptance,
		result: workflowstore.ResultPassed, head: head, now: apitest.At(minute)}
}

// TestTheMergeBotLandsATasksPullRequestOnItsOwnTasksAcceptance: of a plan of two tasks, each with
// one acceptance step, #70 on task a's branch is ready once a accepted it, while b has not run.
// The controls: #70 is not ready before a's acceptance, b's acceptance of #70 is not a's, and a's
// acceptance of another pull request is not #70's.
func TestTheMergeBotLandsATasksPullRequestOnItsOwnTasksAcceptance(t *testing.T) {
	t.Parallel()
	rig := func(t *testing.T) (gateRig, string) {
		t.Helper()
		r, h := newUnplannedAcceptanceGateRig(t)
		acceptanceTasksPlan(t, r, 1, gatePlanTask{"a", ownTaskSteps}, gatePlanTask{"b", ownTaskSteps})
		head := h.Origin.SHA("p11")
		r.Head(t, 70, ownBranch(r)+".a", head, nil)
		return r, head
	}
	t.Run("while the other task has not run", func(t *testing.T) {
		t.Parallel()
		r, head := rig(t)
		requirePullAcceptance(t, r, 70, head, false)
		recordGateTaskRun(t, r, acceptanceOf("a", 70, head, 15))
		requirePullAcceptance(t, r, 70, head, true)
	})
	t.Run("another task's acceptance of the pull request", func(t *testing.T) {
		t.Parallel()
		r, head := rig(t)
		recordGateTaskRun(t, r, acceptanceOf("b", 70, head, 15))
		requirePullAcceptance(t, r, 70, head, false)
	})
	t.Run("the task's acceptance of another pull request", func(t *testing.T) {
		t.Parallel()
		r, head := rig(t)
		r.Head(t, 71, "GATE-1/other", head, nil)
		recordGateTaskRun(t, r, acceptanceOf("a", 71, head, 15))
		requirePullAcceptance(t, r, 70, head, false)
	})
}

// TestTheMergeBotCountsOnlyAProvenRunOfTheOwnTasksAcceptance: #70 is the own pull request of the
// one task of the plan. An unproven run of the task's acceptance:owner step, which passed for #70
// at its head, does not accept #70, even where a later proven run of acceptance outside the plan's
// steps names #70. A proven run of the step, the control, does.
func TestTheMergeBotCountsOnlyAProvenRunOfTheOwnTasksAcceptance(t *testing.T) {
	t.Parallel()
	r, h := newAcceptanceGateRig(t, true)
	head := h.Origin.SHA("p11")
	unproven := acceptanceOf("a", 70, head, 15)
	unproven.unproven = true
	recordGateTaskRun(t, r, unproven)
	outside := acceptanceOf("a", 70, head, 16)
	outside.place = 3
	recordGateTaskRun(t, r, outside)
	requirePullAcceptance(t, r, 70, head, false)
	recordGateTaskRun(t, r, acceptanceOf("a", 70, head, 17))
	requirePullAcceptance(t, r, 70, head, true)
}

// TestTheMergeBotLandsTheNextTasksPullRequestAfterTheFirstLanded: #70, task a's pull request,
// landed squashed on main. #71, task b's, needs b's acceptance alone: a's acceptance does not ready
// it, b's does, and b's carries across #71's merge of main that holds #70's squashed commit. An own
// commit after b's acceptance, the control, needs b's acceptance again.
func TestTheMergeBotLandsTheNextTasksPullRequestAfterTheFirstLanded(t *testing.T) {
	t.Parallel()
	r, h := newUnplannedAcceptanceGateRig(t)
	acceptanceTasksPlan(t, r, 1, gatePlanTask{"a", ownTaskSteps}, gatePlanTask{"b", ownTaskSteps})
	o := h.Origin
	work := o.Clone(t)
	main := o.SHA("main")
	first := o.SHA("p11")
	r.Head(t, 70, ownBranch(r)+".a", first, nil)
	recordGateTaskRun(t, r, acceptanceOf("a", 70, first, 15))
	requirePullAcceptance(t, r, 70, first, true)

	second := o.Commit(t, work, main, "task b's work", map[string]string{"b.txt": "task b\n"})
	r.Head(t, 71, ownBranch(r)+".b", second, nil)
	squashed := o.Commit(t, work, main, "task a's work, squashed (#70)", map[string]string{"a.txt": "task a\n"})
	landed := time.Now()
	r.Head(t, 70, ownBranch(r)+".a", first, &landed)
	h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, squashed, r.repo)
	r.base = squashed
	requirePullAcceptance(t, r, 71, second, false)
	recordGateTaskRun(t, r, acceptanceOf("b", 71, second, 16))
	requirePullAcceptance(t, r, 71, second, true)

	o.Git(t, work, "checkout", "--quiet", "--detach", second)
	o.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", squashed)
	merged := o.Git(t, work, "rev-parse", "HEAD")
	o.Push(t, work, merged)
	r.Head(t, 71, ownBranch(r)+".b", merged, nil)
	requirePullAcceptance(t, r, 71, merged, true)

	own := o.Commit(t, work, merged, "change after acceptance", map[string]string{"own.txt": "an own change\n"})
	r.Head(t, 71, ownBranch(r)+".b", own, nil)
	requirePullAcceptance(t, r, 71, own, false)
}

// TestTheMergeBotAsksOnlyApprovalAndChecksOfAPullRequestNoTaskOwns: a pull request linked on an
// issue Legion runs, on a branch that is no task's, needs no acceptance, the assignee's included,
// whatever its branch's name: one named for the issue, one off the issue's Legion branch, one of a
// task the plan does not hold and one of another issue. The task's own pull request, the control,
// still needs the task's acceptance.
func TestTheMergeBotAsksOnlyApprovalAndChecksOfAPullRequestNoTaskOwns(t *testing.T) {
	t.Parallel()
	r, h := newAcceptanceGateRig(t, true)
	head := h.Origin.SHA("p11")
	if _, err := api.ServerDepsForTest(r.served).Store.Pool.Exec(t.Context(), `update issues set assignee = 'alice' where key = $1`, r.issue); err != nil {
		t.Fatal(err)
	}
	for number, branch := range map[int]string{
		71: r.issue + "/words-revision",
		72: ownBranch(r) + "-comment-without-request",
		73: ownBranch(r) + ".fix",
		74: "legion/GATE-10",
	} {
		r.Head(t, number, branch, head, nil)
		requirePullAcceptance(t, r, number, head, true)
	}
	requirePullAcceptance(t, r, 70, head, false)
}

// TestTheMergeBotLandsTheLinkedPullRequestsOfAnIssueWhoseTaskHasNoPullRequest is INFRA-10465 on
// 2 January: the plan's one task, default, has an acceptance:owner step that has not run, no pull
// request is on legion/<issue>, and the issue links several pull requests on other branches. The
// daemon's running implementer names the newest of them in its record. Each needs its approval and
// its checks only. A pull request on legion/<issue>, the control, is default's own and needs
// default's acceptance.
func TestTheMergeBotLandsTheLinkedPullRequestsOfAnIssueWhoseTaskHasNoPullRequest(t *testing.T) {
	t.Parallel()
	r, h := newUnplannedAcceptanceGateRig(t)
	acceptanceTasksPlan(t, r, 1, gatePlanTask{"default", []string{"implementer", "tester", "reviewer", "acceptance:owner"}})
	head := h.Origin.SHA("p11")
	linked := map[int]string{
		70: ownBranch(r) + "-write-without-request",
		71: ownBranch(r) + "-left-out-note",
		72: ownBranch(r) + "-comment-without-request",
		73: ownBranch(r) + "-words-revision-tests",
	}
	for number, branch := range linked {
		r.Head(t, number, branch, head, nil)
	}
	recordGateTaskRun(t, r, gateTaskRun{task: "default", number: 73, place: 1, generation: 1, role: "implementer", now: apitest.At(15)})
	for number := range linked {
		requirePullAcceptance(t, r, number, head, true)
	}
	r.Head(t, 74, ownBranch(r), head, nil)
	requirePullAcceptance(t, r, 74, head, false)
	recordGateTaskRun(t, r, gateTaskRun{task: "default", number: 74, place: 4, generation: 1, role: workflowstore.RoleAcceptance,
		result: workflowstore.ResultPassed, head: head, now: apitest.At(16)})
	requirePullAcceptance(t, r, 74, head, true)
}

// TestTheMergeBotAsksTheAssigneesAcceptanceOnAnIssueLegionNeverRan: without a plan, a pull request
// named for the issue needs its assignee's acceptance, as before INFRA-7964.
func TestTheMergeBotAsksTheAssigneesAcceptanceOnAnIssueLegionNeverRan(t *testing.T) {
	t.Parallel()
	r, h := newUnplannedAcceptanceGateRig(t)
	head := h.Origin.SHA("p11")
	r.Head(t, 71, r.issue+"/words-revision", head, nil)
	requirePullAcceptance(t, r, 71, head, false)
	recordAssigneeGateAcceptanceOf(t, r, 71, head)
	requirePullAcceptance(t, r, 71, head, true)
	if plan, err := workflowstore.NewestPlan(t.Context(), api.ServerDepsForTest(r.served).Store.Pool, r.issue); err != nil || plan != nil {
		t.Fatalf("the plan of %s = %+v, %v; want none", r.issue, plan, err)
	}
}
