package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestTaskCIFailuresShareTheActiveJoinFix(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(), map[string]any{"id": "review", "role": "reviewer", "attests": []string{"join"}})
	architect := f.worker(t, "session-multiple-ci-architect")
	wantStatus(t, "register the architect before taking a CI fix", f.call(t, http.MethodPut, "/role-holder-session-set",
		f.daemon, map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: architect.Token}}}), http.StatusOK)
	source := f.take(t, "join", f.team)
	f.reportCIProducer(t, source, "session-joiner")
	review := f.take(t, "review", f.team)
	reviewer := f.worker(t, "session-reviewer")
	reviewBinding := f.confirmAt(t, review, reviewer, taskWorkflowHead)
	first := checkStateAt{check: "first", state: "no", reason: "fail", ciCase: "failure", version: 1}
	second := first
	second.check = "second"
	f.publishAt(t, taskWorkflowHead, nil, first)
	held := f.workflow(t)
	if len(held.Attempts) != 2 || len(held.CIFailures) != 0 || len(held.FailureRounds) != 1 ||
		len(held.CIObservations) != 1 || !slices.Contains(held.FailureRounds[0].Members, review) ||
		taskSlotIn(t, held, "join").Attempt != source {
		t.Fatalf("publication must freeze the owed reviewer and keep the original join: %+v", held)
	}
	stale := report.TaskRetry{Attempt: source, Round: held.FailureRounds[0].ID, CI: &held.CIObservations[0].Failure}
	requireRefused(t, f.retryAt(t, "join", architect.Token, held, stale), http.StatusConflict, apicode.RunReportConflict.Name())
	earlier, err := json.Marshal([]map[string]any{{"attempt": source, "failure": held.CIObservations[0].Failure}})
	if err != nil {
		t.Fatal(err)
	}
	changed, err := f.database.Pool.Exec(t.Context(), `update workflow_task_failure_rounds set observed_ci = $3::jsonb
		where issue_key = $1 and id = $2::uuid`, f.issue.Key, held.FailureRounds[0].ID, earlier)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("UNKNOWN: writing the prior CI observation shape changed %d rows: %v", changed.RowsAffected(), err)
	}
	reloaded := f.workflow(t)
	if len(reloaded.CIObservations) != 1 || reloaded.CIObservations[0].Attempt != source ||
		reloaded.CIObservations[0].Failure.Head != taskWorkflowHead ||
		reloaded.CIObservations[0].Failure.PullID <= 0 || reloaded.CIObservations[0].Failure.RepositoryID <= 0 {
		t.Fatalf("the saved CI observation lost its subject before a fresh publication: %+v", reloaded.CIObservations)
	}
	fix := decodeBody[report.TaskGrant](t, wantStatus(t, "take the first CI repair while the reviewer runs",
		f.retryCIAt(t, "join", architect.Token, reloaded, source), http.StatusOK)).Attempt
	f.reportFor(t, review, reviewBinding, reviewer,
		report.Facts{Summary: "Completed the owed review", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}"})
	f.publishAt(t, taskWorkflowHead, nil, first, second)
	f.publishAt(t, taskWorkflowHead, nil, first, second)
	before := f.workflow(t)
	if len(before.Attempts) != 3 || len(before.CIFailures) != 1 || taskSlotIn(t, before, "join").Attempt != fix {
		t.Fatalf("later publication changed the active repair: %+v", before)
	}
	grant := decodeBody[report.TaskGrant](t, wantStatus(t, "add the later check to the active repair",
		f.retryCIAt(t, "join", architect.Token, before, fix), http.StatusOK))
	got := f.workflow(t)
	if grant.Attempt != fix || len(got.Attempts) != 3 || len(got.CIFailures) != 2 || len(got.FailureRounds) != 1 ||
		!slices.Contains(got.FailureRounds[0].Members, review) || slices.ContainsFunc(got.CIFailures, func(failure report.TaskCIFailure) bool {
		return failure.Source != source || failure.Fix != fix || failure.Round != got.FailureRounds[0].ID
	}) {
		t.Fatalf("CI findings did not share the one authenticated join fix: %+v", got)
	}
}

func (f taskSettlementFixture) reportCIProducer(t *testing.T, attempt, session string) {
	t.Helper()
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	worker := f.worker(t, session)
	f.reportFor(t, attempt, f.confirmAt(t, attempt, worker, taskWorkflowHead), worker, report.Facts{
		Summary: "Work ready at the bound pull", Commit: taskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
	})
}

func (f taskSettlementFixture) retryCIAt(t *testing.T, task, architect string, view workflowstore.TaskWorkflow, attempt string) *httptest.ResponseRecorder {
	t.Helper()
	i := slices.IndexFunc(view.CIObservations, func(observed report.TaskCIObservation) bool {
		return observed.Attempt == attempt
	})
	if i < 0 {
		t.Fatalf("no exact CI observation for %s: %+v", attempt, view.CIObservations)
	}
	observed := view.CIObservations[i]
	basis := report.TaskRetry{Attempt: attempt, Round: observed.Round, CI: &observed.Failure}
	if observed.Round != "" {
		i = slices.IndexFunc(view.FailureRounds, func(round report.TaskFailureRound) bool { return round.ID == observed.Round })
		if i < 0 {
			t.Fatalf("CI observation for %s points to a missing round %s", attempt, observed.Round)
		}
		basis.Reports = view.FailureRounds[i].Reports
	}
	return f.retryAt(t, task, architect, view, basis)
}

func (f taskSettlementFixture) takeObservedCIFix(t *testing.T, view workflowstore.TaskWorkflow, task, attempt, head, architect string) report.TaskCIFailure {
	t.Helper()
	grant := decodeBody[report.TaskGrant](t, wantStatus(t, "take the exact observed CI repair",
		f.retryCIAt(t, task, architect, view, attempt), http.StatusOK))
	got := f.workflow(t)
	i := slices.IndexFunc(got.CIFailures, func(failure report.TaskCIFailure) bool {
		return failure.Source == attempt && failure.Fix == grant.Attempt && failure.Head == head
	})
	if i < 0 || len(got.CIFailures) != len(view.CIFailures)+1 || len(got.Attempts) != len(view.Attempts)+1 ||
		taskSlotIn(t, got, task).Attempt != grant.Attempt {
		t.Fatalf("the authenticated retry did not grant exactly one new fix for %s at %s: %+v", attempt, head, got)
	}
	return got.CIFailures[i]
}

func (f taskSettlementFixture) registerCIRetryArchitect(t *testing.T) string {
	t.Helper()
	architect := f.worker(t, "session-ci-retry-architect")
	wantStatus(t, "register the architect before taking the exact CI repair", f.call(t, http.MethodPut, "/role-holder-session-set",
		f.daemon, map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: architect.Token}}}), http.StatusOK)
	return architect.Token
}

func TestOwedReviewReturnsChangedCIFixAfterItReports(t *testing.T) {
	t.Run("fix reports first", func(t *testing.T) { testOwedReviewReturnsChangedCIFix(t, false) })
	t.Run("review reports first", func(t *testing.T) { testOwedReviewReturnsChangedCIFix(t, true) })
}

func testOwedReviewReturnsChangedCIFix(t *testing.T, reviewFirst bool) {
	t.Helper()
	f := newTaskSettlementFixture(t, joinedTask(), map[string]any{"id": "review", "role": "reviewer", "attests": []string{"join"}})
	architect := f.registerCIRetryArchitect(t)
	source := f.take(t, "join", f.team)
	f.reportCIProducer(t, source, "session-joiner")
	review := f.take(t, "review", f.team)
	reviewer := f.worker(t, "session-review-of-old-join")
	boundReview := f.confirmAt(t, review, reviewer, taskWorkflowHead)
	f.publishAt(t, taskWorkflowHead, nil, failedBuild())
	prior := f.workflow(t)
	if len(prior.FailureRounds) != 1 || len(prior.Attempts) != 2 || len(prior.CIFailures) != 0 ||
		!slices.Contains(prior.FailureRounds[0].Members, review) {
		t.Fatalf("expected a frozen CI observation and its running reviewer before any retry: %+v", prior)
	}
	fix := f.takeObservedCIFix(t, prior, "join", source, taskWorkflowHead, architect)
	fixer := f.worker(t, "session-fix-changes-join")
	fixBinding := f.confirmAt(t, fix.Fix, fixer, taskWorkflowHead)
	reportReview := func() report.Receipt {
		return f.reportFor(t, review, boundReview, reviewer, report.Facts{
			Summary: "The original review found a separate defect", Commit: taskWorkflowHead, Verdict: "fail",
			FailedTasks: []string{"join"}, Body: "{}",
		})
	}
	var finding report.Receipt
	if reviewFirst {
		finding = reportReview()
		beforeFix := f.workflow(t)
		if len(beforeFix.Attempts) != 3 || taskSlotIn(t, beforeFix, "join").Attempt != fix.Fix {
			t.Fatalf("the owed review displaced the ongoing CI repair: %+v", beforeFix)
		}
	}
	f.reportFor(t, fix.Fix, fixBinding, fixer, report.Facts{Summary: "Fixed the failing build", Commit: lifecycleNextHead})
	writeHead(t, f.database, settlementRepo, settlementPull, lifecycleNextHead, "open", f.issue.Key)
	if !reviewFirst {
		retained := f.workflow(t)
		if len(retained.FailureRounds) != 1 || !slices.Contains(retained.FailureRounds[0].Members, review) {
			t.Fatalf("reporting a changed fix must keep the original reviewer owed: %+v", retained)
		}
		finding = reportReview()
	}
	after := f.workflow(t)
	if len(after.Attempts) != 3 || len(after.FailureRounds) != 1 ||
		!slices.Contains(after.FailureRounds[0].Failed, fix.Fix) || taskSlotIn(t, after, "join").Attempt != fix.Fix {
		t.Fatalf("the owed review must stay actionable on the recorded fix before another take: %+v", after)
	}
	round := after.FailureRounds[0]
	retry := decodeBody[report.TaskGrant](t, wantStatus(t, "take the ordinary retry of the changed CI fix",
		f.retryAt(t, "join", architect, after, report.TaskRetry{Attempt: fix.Fix, Round: round.ID, Reports: round.Reports}), http.StatusOK))
	final := f.workflow(t)
	replacement := taskAttemptIn(t, final, retry.Attempt)
	if len(final.Attempts) != 4 || len(final.CIFailures) != 1 || replacement.Previous != fix.Fix ||
		replacement.FixCheck != "" || !slices.Contains(replacement.Findings, finding.ID) {
		t.Fatalf("expected one ordinary successor with the retained finding: %+v", final)
	}
}

func TestFailedCIFixWaitsForTheOriginalReview(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"))
	architect := f.registerCIRetryArchitect(t)
	source := f.take(t, "join", f.team)
	f.reportCIProducer(t, source, "session-joiner")
	review := f.take(t, "review", f.team)
	reviewer := f.worker(t, "session-reviewer-of-failed-fix")
	reviewBinding := f.confirmAt(t, review, reviewer, taskWorkflowHead)
	f.publishAt(t, taskWorkflowHead, nil, failedBuild())
	before := f.workflow(t)
	if len(before.FailureRounds) != 1 || !slices.Contains(before.FailureRounds[0].Members, review) {
		t.Fatalf("expected the confirmed original reviewer in the CI round: %+v", before.FailureRounds)
	}
	fix := f.takeObservedCIFix(t, before, "join", source, taskWorkflowHead, architect)
	fixer := f.worker(t, "session-failed-ci-repair")
	failed := f.reportFor(t, fix.Fix, f.confirmAt(t, fix.Fix, fixer, taskWorkflowHead), fixer, report.Facts{
		Summary: "The repair did not work", Verdict: "fail", Commit: taskWorkflowHead, Body: "{}",
	})
	after := f.workflow(t)
	if len(after.FailureRounds) != 1 || after.FailureRounds[0].ID != fix.Round ||
		!slices.Contains(after.FailureRounds[0].Members, review) ||
		!slices.Contains(after.FailureRounds[0].Failed, fix.Fix) {
		t.Fatalf("the failed fix must retain the original checking round: %+v", after.FailureRounds)
	}
	round := after.FailureRounds[0]
	early := report.TaskRetry{Attempt: fix.Fix, Round: round.ID, Reports: round.Reports}
	requireRefused(t, f.retryAt(t, "join", architect, after, early), http.StatusConflict, apicode.RunReportConflict.Name())
	if held := f.workflow(t); len(held.Attempts) != 3 || taskSlotIn(t, held, "join").Attempt != fix.Fix {
		t.Fatalf("refusing the premature retry changed custody: %+v", held.Attempts)
	}
	checked := f.reportReview(t, review, reviewBinding, reviewer, "pass")
	after = f.workflow(t)
	if len(after.FailureRounds) != 1 || after.FailureRounds[0].ID != round.ID ||
		!slices.Contains(after.FailureRounds[0].Reports, checked.ID) {
		t.Fatalf("the original review did not settle the checking round: %+v", after.FailureRounds)
	}
	grant := decodeBody[report.TaskGrant](t, wantStatus(t, "take an ordinary retry after the original review",
		f.retryAt(t, "join", architect, after, report.TaskRetry{
			Attempt: fix.Fix, Round: round.ID, Reports: after.FailureRounds[0].Reports,
		}), http.StatusOK))
	final := f.workflow(t)
	replacement := taskAttemptIn(t, final, grant.Attempt)
	if len(final.Attempts) != 4 || len(final.CIFailures) != 1 || replacement.Previous != fix.Fix ||
		replacement.FixCheck != "" || !slices.Contains(replacement.Findings, failed.ID) {
		t.Fatalf("the failed fix did not receive exactly one ordinary replacement: %+v", final)
	}
}
