package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// cancelThroughParent gives the rig's issue a parent. It returns the cancel by that parent's architect
// and a person's reopen to status.
func (rig taskWorkflowRig) cancelThroughParent(t *testing.T, status string) (cancel, reopen func()) {
	t.Helper()
	person := tourPerson("alice")
	parent := rig
	parent.issue = decodeBody[tourIssue](t, wantStatus(t, "create the Legion parent",
		dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": legionProjectOf(rig.issue.Key), "title": "The parent of the work", "labels": []string{"legion"}, "force": true,
		}, "alice"), http.StatusCreated))
	wantStatus(t, "attach the child to its parent", rig.call(t, http.MethodPatch, "", person,
		map[string]any{"parent": parent.issue.Key}), http.StatusOK)
	architect := rig.worker(t, "session-cancelling-architect")
	wantStatus(t, "the daemon publishes the parent's proven architect",
		parent.call(t, http.MethodPut, "/role-holder-session-set", rig.daemon, map[string]any{
			"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: architect.Token}},
		}), http.StatusOK)
	cancel = func() {
		t.Helper()
		wantStatus(t, "the parent's architect cancels the unfinished child", rig.call(t, http.MethodPost, "/close", architect, map[string]any{
			"request_id": uuid.NewString(), "expected_revision": issueLastSeq(t, rig.database, rig.issue.Key),
			"reason": "The parent no longer wants the work.",
		}), http.StatusOK)
		state := decodeBody[issueCloseState](t, wantStatus(t, "read the close", rig.call(t, http.MethodGet, "/close", person, nil), http.StatusOK))
		if state.Disposition == nil || *state.Disposition != model.IssueCloseCancelled || state.FoldedInto != "" {
			t.Fatalf("the close is %+v, want a cancellation that is not a fold", state)
		}
	}
	reopen = func() {
		t.Helper()
		wantStatus(t, "a person reopens the child", rig.call(t, http.MethodPatch, "", person, map[string]any{"status": status}), http.StatusOK)
	}
	return cancel, reopen
}

func TestAReopenAfterACancelLaunchesOnlyAnAttemptGrantedSince(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	wantStatus(t, "move the work to testing", rig.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{"status": "testing"}), http.StatusOK)
	cancel, reopen := rig.cancelThroughParent(t, "testing")
	team := uuid.NewString()
	launch := func(attempt, session string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, rig.daemon, map[string]any{
			"team_run": team, "session": rig.worker(t, session).Token, "binding_id": uuid.NewString(),
			"readiness_revision": rig.launchRevision(t, attempt),
		})
	}
	before := rig.take(t, "work", team)
	cancel()
	reopen()

	requireRefused(t, launch(before, "session-granted-before-the-cancel"), http.StatusConflict, "RUN_REPORT_CONFLICT")

	release := uuid.NewString()
	wantStatus(t, "release the attempt granted before the cancel", rig.call(t, http.MethodPost, "/tasks/work/release/close", rig.daemon,
		map[string]any{"team_run": team, "attempt": before, "release_id": release}), http.StatusOK)
	wantStatus(t, "open the task again", rig.call(t, http.MethodPost, "/tasks/work/release/open", rig.daemon, map[string]any{
		"team_run": team, "release_id": release, "ended": []workflowstore.LaunchEnd{},
	}), http.StatusOK)
	wantStatus(t, "launch the attempt granted after the reopen",
		launch(rig.take(t, "work", team), "session-granted-after-the-reopen"), http.StatusOK)
}

func TestARetryGrantedToACancelledTeamDoesNotLaunchAfterTheReopen(t *testing.T) {
	t.Parallel()
	source := newTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	taker, team := activeTaskTeam(t, source.routeTour)
	cancel, reopen := taker.cancelThroughParent(t, "in_progress")
	confirm := func(attempt, team string, daemon, worker tourCaller) *httptest.ResponseRecorder {
		t.Helper()
		return source.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, daemon, map[string]any{
			"team_run": team, "session": worker.Token, "binding_id": attempt, "agent_key": worker.Token,
			"readiness_revision": source.launchRevision(t, attempt),
		})
	}
	work := decodeBody[taskTakeResult](t, wantStatus(t, "take the work for the outside team", source.call(t, http.MethodPost, "/tasks/work/take",
		taker.daemon, outsideTaskTakeBody(taker.issue.Key, team, source.revision(t, "work"), settlementRepo, "implementer")), http.StatusOK)).Attempt
	worker := taker.worker(t, "session-cancelled-team-worker")
	wantStatus(t, "launch the work", confirm(work, team, taker.daemon, worker), http.StatusOK)
	source.reportFor(t, work, work, worker, report.Facts{Summary: "Produced the input", Commit: taskWorkflowHead, Body: "{}"})
	review := source.take(t, "review", source.team)
	reviewer := source.worker(t, "session-source-reviewer")
	wantStatus(t, "launch the source team's review", confirm(review, source.team, source.daemon, reviewer), http.StatusOK)

	cancel()
	source.reportFor(t, review, review, reviewer,
		report.Facts{Summary: "The input needs a correction", Verdict: "fail", Commit: taskWorkflowHead, Body: "{}"})
	workflow := source.workflow(t)
	retry := taskAttemptIn(t, workflow, taskSlotIn(t, workflow, "work").Attempt)
	if retry.ID == work || retry.Previous != work || retry.TeamIssue != taker.issue.Key {
		t.Fatalf("the failed review left %+v, want a retry for the cancelled team", retry)
	}
	reopen()
	requireRefused(t, confirm(retry.ID, team, taker.daemon, taker.worker(t, "session-late-retry")), http.StatusConflict, "RUN_REPORT_CONFLICT")
}
