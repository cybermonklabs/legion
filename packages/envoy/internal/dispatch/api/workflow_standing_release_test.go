package api

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func closeReportedTask(t *testing.T, f taskSettlementFixture, task, attempt string) workflowstore.TaskRelease {
	t.Helper()
	closed := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "close the exact held task",
		f.call(t, http.MethodPost, "/tasks/"+task+"/release/close", f.daemon, map[string]string{"team_run": f.team, "attempt": attempt}), http.StatusOK))
	if closed.ClosedAt == nil || closed.ReleaseID == "" || !slices.Equal(closed.Launches, []workflowstore.LaunchEnd{{Attempt: attempt, Number: 1}}) {
		t.Fatalf("close did not identify the exact launch to end: %+v", closed)
	}
	return closed
}

func TestTaskStopKeepsItsSelectedPassButRefusesItsLaunchUntilRelease(t *testing.T) {
	work := map[string]any{"id": "work", "role": "implementer", "merges": false}
	join := joinedTask()
	join["needs"] = []string{"work"}
	reviewWork := map[string]any{"id": "review-work", "role": "reviewer", "attests": []string{"work"}}
	f := newTaskSettlementFixture(t, work, join, reviewOfJoin("review"), reviewWork)
	firstInput := f.take(t, "work", f.team)
	implementer := f.worker(t, "session-implementer")
	reportWork := func(id, sha string) {
		t.Helper()
		f.reportFor(t, id, f.confirm(t, id, f.team, implementer), implementer, report.Facts{Summary: "Made the input", Commit: sha, Body: "{}"})
	}
	reportWork(firstInput, strings.Repeat("a", 40))
	attempt := f.take(t, "join", f.team)
	worker := f.worker(t, "session-joiner")
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	receipt := f.reportFor(t, attempt, binding, worker, report.Facts{Summary: "Joined work", Verdict: "pass", Commit: taskWorkflowHead})
	before := f.workflow(t)
	if old := taskAttemptIn(t, before, attempt); !old.Current || !old.PassStands || !taskSlotIn(t, before, "review").Ready {
		t.Fatalf("the accepted report did not supply an eligible review before stop: %+v", old)
	}
	closed := closeReportedTask(t, f, "join", attempt)
	after := f.workflow(t)
	old := taskAttemptIn(t, after, attempt)
	slot := taskSlotIn(t, after, "join")
	if slot.Attempt != attempt || slot.ClosedAt == nil || slot.LaunchReady || old.Current || !old.PassStands || old.Report == nil || old.Report.ID != receipt.ID ||
		!taskSlotIn(t, after, "review").Ready {
		t.Errorf("the stopped task did not keep its accepted pass without authorization: attempt=%+v slot=%+v review=%+v", old, slot, taskSlotIn(t, after, "review"))
	}
	wantStatus(t, "the stopped worker cannot receive work", f.call(t, http.MethodGet,
		"/runs/"+attempt+"/launches/1?task=join", worker, nil), http.StatusConflict)
	newTeam := uuid.NewString()
	wantStatus(t, "a second team cannot take before exact end proof", f.call(t, http.MethodPost, "/tasks/join/take", f.daemon,
		takeTaskBody(newTeam, uuid.NewString(), slot.ReadinessRevision)), http.StatusConflict)
	review := f.take(t, "review", f.team)
	if input := taskAttemptIn(t, f.workflow(t), review).Inputs; !slices.Equal(input, []workflowstore.AttemptInput{{Attempt: attempt, Attests: true}}) {
		t.Fatalf("review did not take the exact standing stopped attempt: %+v", input)
	}
	reviewer := f.worker(t, "session-reviewer")
	f.reportReview(t, review, f.confirmAt(t, review, reviewer, taskWorkflowHead), reviewer, "pass")
	if dependent := taskAttemptIn(t, f.workflow(t), review); !dependent.PassStands || !slices.Equal(dependent.Independent, []string{"default/join"}) {
		t.Fatalf("the dependent's accepted pass did not stand on the stopped input: %+v", dependent)
	}
	ended := slices.Clone(closed.Launches)
	ended[0].BindingID = binding
	wantStatus(t, "complete release only with the exact launch proof", f.call(t, http.MethodPost, "/tasks/join/release/open", f.daemon, map[string]any{
		"team_run": f.team, "release_id": closed.ReleaseID, "ended": ended,
	}), http.StatusOK)
	path := "/tasks/" + url.PathEscape(slot.Key) + "/release/"
	untaken := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "close the released slot with its accepted result",
		f.call(t, http.MethodPost, path+"close", f.daemon, map[string]any{}), http.StatusOK))
	wantStatus(t, "explicitly reopen the slot that still has its accepted result", f.call(t, http.MethodPost, path+"open", f.daemon, map[string]any{
		"release_id": untaken.ReleaseID, "ended": []any{},
	}), http.StatusOK)
	reopened := f.workflow(t)
	if kept := taskAttemptIn(t, reopened, attempt); kept.Current || !kept.PassStands || kept.Report == nil || kept.Report.ID != receipt.ID {
		t.Fatalf("closing and opening untaken custody detached the accepted result: %+v", kept)
	}
	openSlot := taskSlotIn(t, reopened, "join")
	if openSlot.ClosedAt != nil || openSlot.Attempt != "" || openSlot.Ready || !taskAttemptIn(t, reopened, review).PassStands {
		t.Fatalf("the open slot must keep its accepted join and dependent pass without owning an attempt: %+v", openSlot)
	}
	wantStatus(t, "another team cannot retake a task whose pass still stands", f.call(t, http.MethodPost, "/tasks/join/take", f.daemon,
		takeTaskBody(newTeam, uuid.NewString(), openSlot.ReadinessRevision)), http.StatusConflict)

	check := f.take(t, "review-work", f.team)
	inputReviewer := f.worker(t, "session-input-reviewer")
	f.reportFor(t, check, f.confirm(t, check, f.team, inputReviewer), inputReviewer,
		report.Facts{Summary: "Change the input", Verdict: "fail", Commit: strings.Repeat("a", 40), Body: "{}"})
	nextInput := taskSlotIn(t, f.workflow(t), "work").Attempt
	if nextInput == "" || nextInput == firstInput {
		t.Fatalf("failed review did not replace the input attempt %s: %s", firstInput, nextInput)
	}
	reportWork(nextInput, strings.Repeat("b", 40))
	fresh := f.take(t, "join", newTeam)
	reassigned := f.workflow(t)
	if retired := taskAttemptIn(t, reassigned, attempt); retired.Current || retired.PassStands ||
		taskAttemptIn(t, reassigned, review).PassStands || taskSlotIn(t, reassigned, "review").LaunchReady ||
		taskSlotIn(t, reassigned, "join").Attempt != fresh || fresh == attempt {
		t.Fatalf("the replaced report still supplies standing inputs after reassignment: %+v", reassigned)
	}
}

func TestTaskStoppedPassLosesStandingWhenItsInputChanges(t *testing.T) {
	work := map[string]any{"id": "work", "role": "implementer", "merges": false}
	join := joinedTask()
	join["needs"] = []string{"work"}
	reviewWork := map[string]any{"id": "review-work", "role": "reviewer", "attests": []string{"work"}}
	f := newTaskSettlementFixture(t, work, join, reviewWork, reviewOfJoin("review-join"))
	original := f.take(t, "work", f.team)
	implementer := f.worker(t, "session-implementer")
	reportWork := func(id, sha string) {
		t.Helper()
		f.reportFor(t, id, f.confirm(t, id, f.team, implementer), implementer, report.Facts{Summary: "Made the input", Commit: sha, Body: "{}"})
	}
	reportWork(original, strings.Repeat("a", 40))
	joined := f.take(t, "join", f.team)
	f.reportJoin(t, joined, taskWorkflowHead, taskWorkflowHead)
	closeReportedTask(t, f, "join", joined)
	if stopped := f.workflow(t); !taskAttemptIn(t, stopped, joined).PassStands || !taskSlotIn(t, stopped, "review-join").Ready {
		t.Errorf("the stopped join lost its pass before any input changed: %+v", stopped)
	}
	check := f.take(t, "review-work", f.team)
	reviewer := f.worker(t, "session-reviewer")
	f.reportFor(t, check, f.confirm(t, check, f.team, reviewer), reviewer, report.Facts{
		Summary: "Change the input", Verdict: "fail", Commit: strings.Repeat("a", 40), Body: "{}",
	})
	changed := taskSlotIn(t, f.workflow(t), "work").Attempt
	if changed == "" || changed == original {
		t.Fatalf("the real failed review did not replace the input: %s", changed)
	}
	reportWork(changed, strings.Repeat("b", 40))
	stale := f.workflow(t)
	if got := taskAttemptIn(t, stale, joined); got.Current || got.PassStands || got.Report == nil || taskSlotIn(t, stale, "review-join").Ready {
		t.Fatalf("an accepted report on the stopped join still stood after its original input was replaced: %+v", stale)
	}
}

func TestTaskStoppedPassLosesStandingWhenTheSelectedPlanCancelsIt(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"))
	part := f.take(t, "join", f.team)
	f.reportJoin(t, part, taskWorkflowHead, taskWorkflowHead)
	review := f.take(t, "review", f.team)
	worker := f.worker(t, "session-reviewer")
	receipt := f.reportReview(t, review, f.confirmAt(t, review, worker, taskWorkflowHead), worker, "pass")
	closeReportedTask(t, f, "review", review)
	if stopped := taskAttemptIn(t, f.workflow(t), review); !stopped.PassStands || stopped.Current || len(stopped.Independent) != 1 {
		t.Errorf("the closed reviewer lost its independent pass before cancellation: %+v", stopped)
	}
	wantStatus(t, "remove the stopped reviewer from the selected plan", f.call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.daemon, map[string]any{
		"source": "default", "generation": 2, "tasks": []map[string]any{joinedTask()},
	}), http.StatusOK)
	cancelled := f.workflow(t)
	if got := taskAttemptIn(t, cancelled, review); got.Current || got.PassStands || len(got.Independent) != 0 || got.Report == nil || got.Report.ID != receipt.ID ||
		!taskSlotIn(t, cancelled, "review").Cancelled {
		t.Fatalf("cancellation kept the old pass in standing evidence or lost its historical receipt: %+v", cancelled)
	}
}
