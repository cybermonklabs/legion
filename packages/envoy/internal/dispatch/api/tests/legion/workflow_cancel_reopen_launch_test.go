//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func cancelThroughParent(t *testing.T, rig testserver.TaskWorkflowRig, status string) (parent testserver.TaskWorkflowRig, cancel, reopen func()) {
	t.Helper()
	person := testserver.TourPerson("alice")
	parent = rig
	parent.Issue = apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create the Legion parent",
		apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": core.LegionProjectOfForTest(rig.Issue.Key), "title": "The parent of the work", "labels": []string{"legion"}, "force": true,
		}, "alice"), http.StatusCreated))
	apitest.WantStatus(t, "attach the child to its parent", rig.Call(t, http.MethodPatch, "", person,
		map[string]any{"parent": parent.Issue.Key}), http.StatusOK)
	architect := rig.Worker(t, "session-cancelling-architect")
	apitest.WantStatus(t, "the daemon publishes the parent's proven architect",
		parent.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon, map[string]any{
			"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: architect.Token}},
		}), http.StatusOK)
	cancel = func() {
		t.Helper()
		apitest.WantStatus(t, "the parent's architect cancels the unfinished child", rig.Call(t, http.MethodPost, "/close", architect, map[string]any{
			"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, rig.Database, rig.Issue.Key),
			"reason": "The parent no longer wants the work.",
		}), http.StatusOK)
		state := apitest.DecodeBody[issues.IssueCloseStateForTest](t, apitest.WantStatus(t, "read the close", rig.Call(t, http.MethodGet, "/close", person, nil), http.StatusOK))
		if state.State != "closed" || state.Disposition == nil || *state.Disposition != model.IssueCloseCancelled || state.FoldedInto != "" {
			t.Fatalf("the close is %+v, want a cancellation that is not a fold", state)
		}
	}
	reopen = func() {
		t.Helper()
		apitest.WantStatus(t, "a person reopens the child", rig.Call(t, http.MethodPatch, "", person, map[string]any{"status": status}), http.StatusOK)
	}
	return parent, cancel, reopen
}

func firstLaunch(t *testing.T, rig testserver.TaskWorkflowRig, attempt, team string, daemon, worker testserver.TourCaller) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, daemon, map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": attempt, "agent_key": worker.Token,
		"readiness_revision": rig.LaunchRevision(t, attempt),
	})
}

func TestAReopenAfterACancelLaunchesOnlyAnAttemptGrantedSince(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	apitest.WantStatus(t, "move the work to testing", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{"status": "testing"}), http.StatusOK)
	_, cancel, reopen := cancelThroughParent(t, rig, "testing")
	team := uuid.NewString()
	before := rig.Take(t, "work", team)
	cancel()
	reopen()

	apitest.RequireRefused(t, firstLaunch(t, rig, before, team, rig.Daemon, rig.Worker(t, "session-granted-before-the-cancel")), http.StatusConflict, "RUN_REPORT_CONFLICT")

	release := uuid.NewString()
	apitest.WantStatus(t, "release the attempt granted before the cancel", rig.Call(t, http.MethodPost, "/tasks/work/release/close", rig.Daemon,
		map[string]any{"team_run": team, "attempt": before, "release_id": release}), http.StatusOK)
	apitest.WantStatus(t, "open the task again", rig.Call(t, http.MethodPost, "/tasks/work/release/open", rig.Daemon, map[string]any{
		"team_run": team, "release_id": release, "ended": []workflowstore.LaunchEnd{},
	}), http.StatusOK)
	apitest.WantStatus(t, "launch the attempt granted after the reopen",
		firstLaunch(t, rig, rig.Take(t, "work", team), team, rig.Daemon, rig.Worker(t, "session-granted-after-the-reopen")), http.StatusOK)
}

func TestARetryGrantedToACancelledTeamDoesNotLaunchAfterTheReopen(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	taker, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	_, cancel, reopen := cancelThroughParent(t, taker, "in_progress")
	work := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the work for the outside team", source.Call(t, http.MethodPost, "/tasks/work/take",
		taker.Daemon, apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, "work"), apitest.SettlementRepo, "implementer")), http.StatusOK)).Attempt
	worker := taker.Worker(t, "session-cancelled-team-worker")
	apitest.WantStatus(t, "launch the work", firstLaunch(t, source.TaskWorkflowRig, work, team, taker.Daemon, worker), http.StatusOK)
	source.ReportFor(t, work, work, worker, report.Facts{Summary: "Produced the input", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	review := source.Take(t, "review", source.Team)
	reviewer := source.Worker(t, "session-source-reviewer")
	apitest.WantStatus(t, "launch the source team's review", firstLaunch(t, source.TaskWorkflowRig, review, source.Team, source.Daemon, reviewer), http.StatusOK)

	cancel()
	source.ReportFor(t, review, review, reviewer,
		report.Facts{Summary: "The input needs a correction", Verdict: "fail", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	workflow := source.Workflow(t)
	retry := apitest.TaskAttemptIn(t, workflow, apitest.TaskSlotIn(t, workflow, "work").Attempt)
	if retry.ID == work || retry.Previous != work || retry.TeamIssue != taker.Issue.Key {
		t.Fatalf("the failed review left %+v, want a retry for the cancelled team", retry)
	}
	reopen()
	apitest.RequireRefused(t, firstLaunch(t, source.TaskWorkflowRig, retry.ID, team, taker.Daemon, taker.Worker(t, "session-late-retry")), http.StatusConflict, "RUN_REPORT_CONFLICT")
}

// TestChildRunWithoutMergeReleasesParentOnVerifiedClose is the verified close that releases the
// parent; this is the cancelled one beside it.
func TestACancelledChildCloseCompletesNoParentTask(t *testing.T) {
	t.Parallel()
	child := testserver.NewTaskWorkflowRig(t)
	child.SetPlan(t, apitest.GraphTask("work"))
	apitest.WantStatus(t, "start the child", child.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]any{"status": "in_progress"}), http.StatusOK)
	parent, cancel, _ := cancelThroughParent(t, child, "in_progress")
	delegate := apitest.GraphTask("delegate")
	delegate["child_issue"] = child.Issue.Key
	parent.SetPlan(t, delegate, apitest.GraphTask("wait", "delegate"))
	requireWaiting := func(when string) {
		t.Helper()
		slots := testserver.ReadDependencyWorkflow(t, parent).Tasks
		index := slices.IndexFunc(slots, func(slot workflowstore.TaskSlot) bool { return slot.ID == "wait" })
		if index < 0 {
			t.Fatalf("%s the parent's plan has no task wait: %+v", when, slots)
		}
		if slot := slots[index]; slot.Ready || len(slot.DependencyInputs) != 0 {
			t.Fatalf("%s the parent's task wait = %+v, want it waiting with no input from %s", when, slot, child.Issue.Key)
		}
	}
	requireWaiting("before the child's close")
	cancel()
	requireWaiting("after the child's cancelled close")
}
