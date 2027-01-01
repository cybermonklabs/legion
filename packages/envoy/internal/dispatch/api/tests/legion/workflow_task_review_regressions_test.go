//go:build testhooks

package legion_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestCompletedTaskReleaseKeepsItsStandingResult(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	producer := testserver.NewDependencyPlanIssue(t, tour, "work", "check")
	consumer := testserver.NewDependencyPlanIssue(t, tour, "waiting")
	checkTask := apitest.GraphTask("check")
	checkTask["role"], checkTask["attests"] = "reviewer", []string{"work"}
	apitest.WantStatus(t, "select the source and its attester", tour.Serve(producer.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("work"), checkTask)), http.StatusOK)
	apitest.WantStatus(t, "select the qualified prerequisite", tour.Serve(consumer.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("waiting", producer.Need("work")))), http.StatusOK)
	key := testserver.SelectedDependencyTaskPath(t, producer, "work")
	team := uuid.NewString()
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the prerequisite",
		producer.Call(t, http.MethodPost, "/tasks/"+key+"/take", producer.Daemon,
			apitest.TakeTaskBody(team, uuid.NewString(), producer.Revision(t, "work"))), http.StatusOK))
	worker := producer.Worker(t, "session-completed-prerequisite")
	binding := producer.Confirm(t, grant.Attempt, team, worker)
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the original result", producer.Submit(t, grant.Attempt, binding, worker,
		report.Facts{Summary: "Completed prerequisite", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK))
	if receipt.ID == "" || receipt.Status != report.Accepted {
		t.Fatalf("original receipt = %+v", receipt)
	}
	reviewerKey := testserver.SelectedDependencyTaskPath(t, producer, "check")
	review := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the current attester",
		producer.Call(t, http.MethodPost, "/tasks/"+reviewerKey+"/take", producer.Daemon,
			apitest.TakeTaskBody(team, uuid.NewString(), producer.Revision(t, "check"))), http.StatusOK))
	reviewer := producer.Worker(t, "session-review-retained-result")
	reviewBinding := producer.Confirm(t, review.Attempt, team, reviewer)
	check := func(held bool) {
		t.Helper()
		source := testserver.ReadDependencyWorkflow(t, producer.TaskWorkflowRig)
		slot := apitest.TaskSlotIn(t, *source.TaskWorkflow, "work")
		attempt := apitest.TaskAttemptIn(t, *source.TaskWorkflow, grant.Attempt)
		if slot.Ready || !attempt.PassStands || attempt.Report == nil || attempt.Report.ID != receipt.ID {
			t.Errorf("original standing result changed: slot = %+v, attempt = %+v", slot, attempt)
		}
		if held && (slot.Attempt != grant.Attempt || slot.TeamRun != team) ||
			!held && (slot.Attempt != "" || slot.TeamRun != "" || attempt.Current) {
			t.Errorf("slot custody after release state %t: slot = %+v, attempt = %+v", held, slot, attempt)
		}
		dependent := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, consumer.TaskWorkflowRig).TaskWorkflow, "waiting")
		if !dependent.Ready || len(dependent.DependencyInputs) != 1 || dependent.DependencyInputs[0].Issue != producer.Issue.Key ||
			dependent.DependencyInputs[0].Attempt != grant.Attempt || dependent.DependencyInputs[0].Revision != apitest.TaskWorkflowHead {
			t.Errorf("dependent lost the original result: %+v", dependent)
		}
	}
	check(true)
	path := "/tasks/" + key
	release := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close the completed worker's grant", producer.Call(t, http.MethodPost,
		path+"/release/close", producer.Daemon, map[string]string{"team_run": team, "attempt": grant.Attempt}), http.StatusOK))
	if release.ReleaseID == "" || release.ClosedAt == nil || len(release.Launches) != 1 ||
		release.Launches[0] != (workflowstore.LaunchEnd{Attempt: grant.Attempt, Number: 1}) {
		t.Fatalf("release did not name the original launch: %+v", release)
	}
	check(true)
	apitest.WantStatus(t, "release after the exact original process ends", producer.Call(t, http.MethodPost, path+"/release/open", producer.Daemon,
		map[string]any{"team_run": team, "release_id": release.ReleaseID,
			"ended": []workflowstore.LaunchEnd{{Attempt: grant.Attempt, Number: 1, BindingID: binding}}}), http.StatusOK)
	check(false)
	apitest.WantStatus(t, "do not start a replacement of completed work", producer.Call(t, http.MethodPost, path+"/take", producer.Daemon,
		apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), producer.Revision(t, "work"))), http.StatusConflict)
	apitest.WantStatus(t, "the current attester can invalidate the released unmerged result", producer.Submit(t, review.Attempt, reviewBinding,
		reviewer, report.Facts{Summary: "The original result needs correction", Commit: apitest.TaskWorkflowHead, Verdict: "fail", Body: "{}"}), http.StatusOK)
	dependent := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, consumer.TaskWorkflowRig).TaskWorkflow, "waiting")
	if dependent.Ready || len(dependent.DependencyInputs) != 0 {
		t.Fatalf("the dependent still used the failed result: %+v", dependent)
	}
	after := testserver.ReadDependencyWorkflow(t, producer.TaskWorkflowRig)
	if result := apitest.TaskAttemptIn(t, *after.TaskWorkflow, grant.Attempt); result.PassStands || result.Report == nil || result.Report.ID != receipt.ID {
		t.Fatalf("the failure must stop the result standing and retain its original receipt: %+v", result)
	}
	if slot := apitest.TaskSlotIn(t, *after.TaskWorkflow, "work"); !slot.Ready || slot.Attempt != "" || slot.TeamRun != "" {
		t.Fatalf("the failed result should be takeable without reviving the released grant: %+v", slot)
	}
}

func TestRetiredTaskFailureStaysHistorical(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("late"), apitest.ReviewOfJoin("current"))
	join := f.Take(t, "join", f.Team)
	f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	late := f.Take(t, "late", f.Team)
	current := f.Take(t, "current", f.Team)
	lateWorker := f.Worker(t, "session-late-reviewer")
	currentWorker := f.Worker(t, "session-current-reviewer")
	lateBinding := f.ConfirmAt(t, late, lateWorker, apitest.TaskWorkflowHead)
	currentBinding := f.ConfirmAt(t, current, currentWorker, apitest.TaskWorkflowHead)
	apitest.WantStatus(t, "retire only the earlier review launch", f.Call(t, http.MethodDelete,
		"/runs/"+late+"/launches/1?cancel=true", f.Daemon, nil), http.StatusOK)
	merge := strings.Repeat("c", 40)
	apitest.SeedExec(t, f.Database, "record the repository's protected base", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, merge)
	now := time.Now().UTC()
	if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: apitest.SettlementRepo, Number: apitest.SettlementPull, HeadSHA: apitest.TaskWorkflowHead, HeadRef: "legion/review-source",
		VerifiedHeadRepository: apitest.SettlementRepo, BaseRef: "main", State: "merged", MergeCommitSHA: merge,
		IssueKey: &f.Issue.Key, AttributionComplete: true, AttributionSource: "title",
		EventAt: &now, CheckedAt: &now, MergedAt: &now,
	})); err != nil {
		t.Fatal(err)
	}
	if attempt := apitest.TaskAttemptIn(t, f.Workflow(t), join); !attempt.Delivered {
		t.Fatalf("protected source result did not establish the test precondition: %+v", attempt)
	}
	facts := report.Facts{Summary: "Found a defect after merge", Commit: apitest.TaskWorkflowHead, Verdict: "fail", Body: "{}"}
	retired := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "retain the retired review as history",
		f.Submit(t, late, lateBinding, lateWorker, facts), http.StatusOK))
	if retired.ID == "" || retired.Status != report.Historical {
		t.Fatalf("retired receipt = %+v", retired)
	}
	if got := f.Workflow(t).Defects; len(got) != 0 {
		t.Errorf("historical receipt %s changed current defects: %+v", retired.ID, got)
	}
	accepted := f.ReportFor(t, current, currentBinding, currentWorker, facts)
	if got := f.Workflow(t).Defects; len(got) != 1 || got[0].Attempt != join || got[0].Receipt != accepted.ID {
		t.Fatalf("current review must record its defect against the delivered attempt %s: %+v", join, got)
	}
}

// A check still running on an older attempt A0 keeps its own inputs. When a changed input gives the
// task a new attempt A1, the failure group of A1 holds only the checks of A1, so A1 returns without
// waiting for the A0 check, also when every attempt has the same Git head. The A0 check's delayed
// report neither joins nor changes the group, the returned attempt A2 or its queued or running
// check, and it supplies no pass for A2. A launch of the A2 check that its replacement launch
// superseded keeps its pass as history only; the replacement launch alone passes A2.
func TestOlderAttemptCheckStaysOutOfTheNewerAttemptsGroup(t *testing.T) {
	t.Parallel()
	const fixedBase = "dddddddddddddddddddddddddddddddddddddddd"
	for _, heads := range []struct{ name, h0, h1, h2 string }{
		{"distinct heads", strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)},
		{"one head", strings.Repeat("a", 40), strings.Repeat("a", 40), strings.Repeat("a", 40)},
	} {
		for _, running := range []bool{false, true} {
			for _, verdict := range []string{"pass", "fail"} {
				state := "queued"
				if running {
					state = "running"
				}
				t.Run(heads.name+"/"+state+" current check/old "+verdict, func(t *testing.T) {
					t.Parallel()
					olderAttemptCheckStaysOutOfTheNewerGroup(t, fixedBase, heads.h0, heads.h1, heads.h2, running, verdict)
				})
			}
		}
	}
}

func olderAttemptCheckStaysOutOfTheNewerGroup(t *testing.T, fixedBase, h0, h1, h2 string, running bool, verdict string) {
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "base", "role": "implementer", "merges": false},
		map[string]any{"id": "base-review", "role": "reviewer", "attests": []string{"base"}},
		map[string]any{"id": "work", "role": "implementer", "needs": []string{"base"}, "merges": false},
		map[string]any{"id": "old", "role": "reviewer", "attests": []string{"work"}},
		map[string]any{"id": "check", "role": "reviewer", "attests": []string{"work"}})
	implementer := f.Worker(t, "session-implementer")
	produce := func(attempt, checkout, head string) report.Receipt {
		t.Helper()
		receipt := f.ReportFor(t, attempt, f.ConfirmAt(t, attempt, implementer, checkout), implementer,
			report.Facts{Summary: "Implemented the change", Commit: head, Body: "{}"})
		apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, head, "open", f.Issue.Key)
		apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
		return receipt
	}
	review := func(attempt, binding string, worker testserver.TourCaller, verdict, head string) report.Receipt {
		t.Helper()
		return f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Review " + verdict, Verdict: verdict, Commit: head, Body: "{}"})
	}
	// Dispatch returns failed work when its failure round settles; returned reads that next attempt.
	returned := func(task, previous string, findings ...string) string {
		t.Helper()
		view := f.Workflow(t)
		next := apitest.TaskAttemptIn(t, view, apitest.TaskSlotIn(t, view, task).Attempt)
		if next.ID == previous || next.Previous != previous || !slices.Equal(next.Findings, findings) {
			t.Fatalf("%s did not return %s once with the findings %v: %+v", task, previous, findings, next)
		}
		return next.ID
	}
	pinned := func(view workflowstore.TaskWorkflow, attempt, input, head string) workflowstore.TaskAttempt {
		t.Helper()
		a := apitest.TaskAttemptIn(t, view, attempt)
		if latest := a.LatestLaunch(); !slices.Equal(a.Inputs, []workflowstore.AttemptInput{{Attempt: input, Attests: true}}) ||
			latest == nil || latest.Placement == nil || latest.Placement.Revision != head {
			t.Fatalf("check %s must stay pinned to attempt %s at %s: %+v", attempt, input, head, a)
		}
		return a
	}

	// A0 is reported at H0 and the check of A0 starts and keeps running.
	base0 := f.Take(t, "base", f.Team)
	produce(base0, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	baseReview := f.Take(t, "base-review", f.Team)
	baseReviewer := f.Worker(t, "session-base-reviewer")
	baseReviewBinding := f.ConfirmAt(t, baseReview, baseReviewer, apitest.TaskWorkflowHead)
	a0 := f.Take(t, "work", f.Team)
	produce(a0, apitest.TaskWorkflowHead, h0)
	old := f.Take(t, "old", f.Team)
	oldWorker := f.Worker(t, "session-older-attempt-checker")
	oldBinding := f.ConfirmAt(t, old, oldWorker, h0)

	// The base input changes, so the work gets attempt A1 at H1 while the A0 check runs.
	baseFailure := review(baseReview, baseReviewBinding, baseReviewer, "fail", apitest.TaskWorkflowHead)
	base1 := returned("base", base0, baseFailure.ID)
	produce(base1, h0, fixedBase)
	a1 := f.Take(t, "work", f.Team)
	produce(a1, fixedBase, h1)
	if a1 == a0 || apitest.TaskAttemptIn(t, f.Workflow(t), a1).Previous != a0 {
		t.Fatalf("the changed input did not give the work a new attempt after %s: %s", a0, a1)
	}
	check1 := f.Take(t, "check", f.Team)
	checker := f.Worker(t, "session-current-checker")
	finding := review(check1, f.ConfirmAt(t, check1, checker, h1), checker, "fail", h1)
	held := f.Workflow(t)
	if a := pinned(held, old, a0, h0); !a.Current || a.Report != nil || a.LatestLaunch().Retired {
		t.Fatalf("the A0 check %s must still be running: %+v", old, a)
	}

	// A1 returns at once with only the A1 finding while the A0 check runs, and A2 is reported at H2.
	a2 := returned("work", a1, finding.ID)
	var members, inputs, failed, reports []string
	if err := f.Database.Pool.QueryRow(t.Context(), `select members::text[], inputs::text[], failed::text[], reports::text[]
		from workflow_task_failure_rounds where issue_key = $1 and $2::uuid = any(failed)`, f.Issue.Key, a1).Scan(&members, &inputs, &failed, &reports); err != nil ||
		!slices.Equal(members, []string{check1}) || !slices.Equal(inputs, []string{a1}) ||
		!slices.Equal(failed, []string{a1}) || !slices.Equal(reports, []string{finding.ID}) {
		t.Fatalf("the A1 group must hold only its own check %s, not the A0 check %s: members %v, inputs %v, failed %v, reports %v (%v)",
			check1, old, members, inputs, failed, reports, err)
	}
	a2Receipt := produce(a2, h1, h2)
	check2 := f.Take(t, "check", f.Team)
	revision := f.LaunchRevision(t, check2)
	confirm := func(number int64, worker testserver.TourCaller, readiness int64) (*httptest.ResponseRecorder, string) {
		binding := uuid.NewString()
		return f.Call(t, http.MethodPut, fmt.Sprintf("/runs/%s/launches/%d%s", check2, number, apitest.DurableReportBind), f.Daemon, report.Binding{
			TeamRun: f.Team, Session: worker.Token, AgentKey: worker.Token, BindingID: binding, Repository: apitest.SettlementRepo,
			PullRequest: apitest.SettlementPull, Revision: h2, ReadinessRevision: readiness,
		}), binding
	}
	var check2Binding string
	if running {
		var started *httptest.ResponseRecorder
		started, check2Binding = confirm(1, checker, revision)
		apitest.WantStatus(t, "start the current check of A2", started, http.StatusOK)
	}

	// The A0 check delivers its delayed report.
	before := f.Workflow(t)
	facts := report.Facts{Summary: "Delayed review of the older attempt", Verdict: verdict, Commit: h0, Body: "{}"}
	late := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "deliver the A0 check's delayed report",
		f.Submit(t, old, oldBinding, oldWorker, facts), http.StatusOK))
	if late.ID == "" || !late.ForLaunch(f.Issue.Key, old, 1, oldWorker.Token) || !late.Facts.SameAs(facts) || late.Status != report.Accepted {
		t.Fatalf("the A0 check's report was not accepted as its own receipt: %+v", late)
	}
	after := f.Workflow(t)
	if !running {
		var started *httptest.ResponseRecorder
		started, check2Binding = confirm(1, checker, revision)
		apitest.WantStatus(t, "start the queued check of A2 with the revision it was taken at", started, http.StatusOK)
	}
	decision := report.TaskStale
	if verdict == "fail" {
		decision = report.TaskFail
	}
	if a := pinned(after, old, a0, h0); a.PassStands || a.Decision != decision || a.Report == nil || a.Report.ID != late.ID {
		t.Fatalf("the A0 check's report must stay with A0 with decision %q and give no pass: %+v", decision, a)
	}
	for _, attempt := range []string{a2, check2} {
		if got, want := apitest.TaskAttemptIn(t, after, attempt), apitest.TaskAttemptIn(t, before, attempt); !reflect.DeepEqual(got, want) {
			t.Fatalf("the A0 report changed attempt %s: before %+v, after %+v", attempt, want, got)
		}
	}
	for _, task := range []string{"check", "work"} {
		if got, want := apitest.TaskSlotIn(t, after, task), apitest.TaskSlotIn(t, before, task); !reflect.DeepEqual(got, want) {
			t.Fatalf("the A0 report changed task %s: before %+v, after %+v", task, want, got)
		}
	}
	current := apitest.TaskAttemptIn(t, after, check2)
	if running {
		current = pinned(after, check2, a2, h2)
	}
	if !slices.Equal(current.Inputs, []workflowstore.AttemptInput{{Attempt: a2, Attests: true}}) ||
		running == (current.LatestLaunch() == nil) || current.LatestLaunch() != nil && current.LatestLaunch().Retired ||
		current.Report != nil || !current.Current {
		t.Fatalf("the current check %s of A2 must stay queued or running with no report: %+v", check2, current)
	}
	if len(after.Attempts) != len(before.Attempts) || len(after.FailureRounds) != 0 || len(after.Defects) != 0 ||
		apitest.TaskSlotIn(t, after, "work").Attempt != a2 {
		t.Fatalf("the A0 report created an attempt, a group or a defect: before %+v, after %+v", before, after)
	}
	passesA2 := func(view workflowstore.TaskWorkflow) []string {
		var passes []string
		for _, a := range view.Attempts {
			if a.PassStands && slices.Contains(a.Inputs, workflowstore.AttemptInput{Attempt: a2, Attests: true}) {
				passes = append(passes, a.ID+"/"+a.Report.ID)
			}
		}
		return passes
	}
	if passes := passesA2(after); len(passes) != 0 {
		t.Fatalf("A2 has a standing pass before its own check reports: %v", passes)
	}

	// The current check's launch is superseded by an authorized replacement launch.
	apitest.WantStatus(t, "retire the current check's first launch", f.Call(t, http.MethodDelete,
		"/runs/"+check2+"/launches/1", f.Daemon, nil), http.StatusOK)
	replacementWorker := f.Worker(t, "session-replacement-checker")
	replaced, replacementBinding := confirm(2, replacementWorker, f.LaunchRevision(t, check2))
	apitest.WantStatus(t, "authorize the replacement launch", replaced, http.StatusOK)
	pass := report.Facts{Summary: "Review pass", Verdict: "pass", Commit: h2, Body: "{}"}
	superseded := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "keep the superseded launch's pass",
		f.Submit(t, check2, check2Binding, checker, pass), http.StatusOK))
	if superseded.Status != report.Historical || !superseded.ForLaunch(f.Issue.Key, check2, 1, checker.Token) {
		t.Fatalf("the superseded launch's pass must be history only: %+v", superseded)
	}
	view := f.Workflow(t)
	if a := apitest.TaskAttemptIn(t, view, check2); a.Report != nil || a.PassStands || a.Decision != "" {
		t.Fatalf("the superseded launch passed the replacement: %+v", a)
	}
	if passes := passesA2(view); len(passes) != 0 {
		t.Fatalf("A2 has a standing pass from the superseded launch: %v", passes)
	}
	accepted := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the replacement launch's pass",
		f.Serve(f.ReportRequest(t, check2, replacementWorker, report.Submission{Launch: 2, BindingID: replacementBinding, Facts: pass}, uuid.NewString())), http.StatusOK))
	final := f.Workflow(t)
	if a := apitest.TaskAttemptIn(t, final, check2); accepted.Status != report.Accepted || a.Report == nil || a.Report.ID != accepted.ID || a.Report.Launch != 2 {
		t.Fatalf("the replacement launch's own pass must be the check's report: receipt %+v, attempt %+v", accepted, a)
	}
	if a := apitest.TaskAttemptIn(t, final, a2); !a.Current || a.Report == nil || a.Report.ID != a2Receipt.ID {
		t.Fatalf("A2 lost its own report %s: %+v", a2Receipt.ID, a)
	}
	if passes := passesA2(final); !slices.Equal(passes, []string{check2 + "/" + accepted.ID}) {
		t.Fatalf("A2's standing passes = %v, want only the replacement launch's %s", passes, accepted.ID)
	}
}

func TestTaskFirstDeliveryRefusesStaleInputsButBoundNoticeRemainsEligible(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	producer := testserver.NewDependencyPlanIssue(t, tour, "work", "spare")
	producer.ServeRepositoryRead(apitest.DispositionRepo)
	testserver.SetDefaultRepository(t, producer.Handler, core.LegionProjectOfForTest(producer.Issue.Key), apitest.DispositionRepo)
	consumer := testserver.NewDependencyPlanIssue(t, tour, "waiting")
	apitest.WantStatus(t, "select the consumer with a foreign prerequisite", tour.Serve(consumer.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("waiting", producer.Need("work")))), http.StatusOK)
	team := uuid.NewString()
	producerSlot := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, producer.TaskWorkflowRig).TaskWorkflow, "work")
	producerKey := testserver.SelectedDependencyTaskPath(t, producer, "work")
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the producer's task", producer.Call(t, http.MethodPost,
		"/tasks/"+producerKey+"/take", producer.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), producer.Revision(t, "work"))), http.StatusOK))
	producerWorker := producer.Worker(t, "session-delivery-prerequisite")
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm the prerequisite in the repository that will hold its archive", producer.Call(t, http.MethodPut,
		"/runs/"+grant.Attempt+"/launches/1"+apitest.DurableReportBind, producer.Daemon, report.Binding{
			BindingID: binding, TeamRun: team, Session: producerWorker.Token, Repository: apitest.DispositionRepo,
			Revision: apitest.TaskWorkflowHead, ReadinessRevision: producer.LaunchRevision(t, grant.Attempt),
		}), http.StatusOK)
	apitest.WantStatus(t, "report the prerequisite", producer.Submit(t, grant.Attempt, binding, producerWorker,
		report.Facts{Summary: "Produced input", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
	waiting := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, consumer.TaskWorkflowRig).TaskWorkflow, "waiting")
	if !waiting.Ready || len(waiting.DependencyInputs) != 1 || waiting.DependencyInputs[0].Attempt != grant.Attempt {
		t.Fatalf("the eligible consumer has the wrong input: %+v", waiting)
	}
	body := apitest.TakeTaskBody(team, uuid.NewString(), waiting.ReadinessRevision)
	body["dependency_inputs"] = waiting.DependencyInputs
	waiterKey := testserver.SelectedDependencyTaskPath(t, consumer, "waiting")
	dependent := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the confirmed consumer's task", consumer.Call(t, http.MethodPost,
		"/tasks/"+waiterKey+"/take", consumer.Daemon, body), http.StatusOK))
	worker := consumer.Worker(t, "session-stale-first-work")
	binding = consumer.Confirm(t, dependent.Attempt, team, worker)
	path := "/runs/" + dependent.Attempt + "/launches/1?task=" + waiterKey
	forward := func(want int) {
		t.Helper()
		request := consumer.RequestFor(t, http.MethodGet, path, consumer.Daemon, nil)
		request.Header.Set("X-Dispatch-Task-Session", worker.Token)
		request.Header.Set("X-Dispatch-Task-Team", team)
		request.Header.Set("X-Dispatch-Task-Binding", binding)
		apitest.WantStatus(t, "authorize the pending task delivery through the daemon", consumer.Serve(request), want)
	}
	forward(http.StatusOK)
	const tag = "retained-prerequisite"
	testserver.ServeDispositionArchive(t, producer.TaskWorkflowRig, tag, apitest.TaskWorkflowHead)
	apitest.WantStatus(t, "archive and remove the original prerequisite after confirmation and before work receipt",
		producer.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), producer.Daemon, map[string]any{
			"source": "owner", "artifact_id": producer.Issue.Document, "version": 1, "generation": 2,
			"tasks":         []map[string]any{apitest.GraphTask("spare")},
			"cancellations": []map[string]string{{"task": "work", "reason": "Replace the original prerequisite."}},
			"archives": []workflowstore.TaskArchive{{
				Task: producerSlot.Key, Repository: apitest.DispositionRepo, Tag: tag, Commit: apitest.TaskWorkflowHead,
			}},
		}), http.StatusOK)
	consumer.RequireLaunchReady(t, dependent.Attempt, false)
	forward(http.StatusConflict)
	apitest.WantStatus(t, "the exact bound worker can receive a notice about the change",
		consumer.Call(t, http.MethodGet, path, worker, nil), http.StatusOK)
}

func TestPublicTaskSnapshotConcealsPrivateTaker(t *testing.T) {
	source := testserver.NewTaskWorkflowRig(t)
	const agentOfThePlan, agentOfTheStart = "agent-of-the-plan", "agent-of-the-start"
	source.SetPlan(t, apitest.WithFields(apitest.GraphTask("work"), map[string]any{"agent": agentOfThePlan}))
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	taker, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	takerProject := core.LegionProjectOfForTest(taker.Issue.Key)
	apitest.SeedExec(t, source.Database, "make the executing project private", `update projects set visibility = 'private' where key = $1`, takerProject)
	outsider := source.Project(t)
	outsiderDaemon := testserver.OutageByItsDaemon(t, source.RouteTour, outsider, nil).As
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "the private team takes the original public task", source.Call(t, http.MethodPost,
		"/tasks/work/take", taker.Daemon, apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, "work"), "acme/source", "implementer")), http.StatusOK))
	worker, binding := taker.Worker(t, "session-private-executing-worker"), uuid.NewString()
	apitest.WantStatus(t, "the taking daemon confirms the exact source attempt", source.Call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1"+apitest.DurableReportBind, taker.Daemon,
		map[string]any{"team_run": team, "session": worker.Token, "binding_id": binding, "agent_key": agentOfTheStart,
			"readiness_revision": source.LaunchRevision(t, grant.Attempt)}), http.StatusOK)
	apitest.WantStatus(t, "the worker reports", source.Submit(t, grant.Attempt, binding, worker,
		report.Facts{Summary: "The work.", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
	for _, tc := range []struct {
		name   string
		caller testserver.TourCaller
		sees   bool
	}{{"unrelated daemon", outsiderDaemon, false}, {"source daemon", source.Daemon, true}, {"taking daemon", taker.Daemon, true},
		{"person outside the executing project", testserver.TourPerson("bob"), false}} {
		t.Run(tc.name, func(t *testing.T) {
			response := apitest.WantStatus(t, "read the public source's workflow", source.Call(t, http.MethodGet, "/workflow", tc.caller, nil), http.StatusOK)
			view := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, response)
			if view.Issue != source.Issue.Key || len(view.Attempts) != 1 || view.Attempts[0].ID != grant.Attempt ||
				apitest.TaskSlotIn(t, *view.TaskWorkflow, "work").Attempt != grant.Attempt {
				t.Fatalf("workflow lost the original held attempt: %+v", view)
			}
			got := view.Attempts[0]
			if len(got.Launches) != 1 || got.Launches[0].Number != 1 || got.Report == nil || got.Report.Commit != apitest.TaskWorkflowHead {
				t.Fatalf("the attempt lost its start or its result: %+v", got)
			}
			if tc.sees {
				if got.TeamIssue != taker.Issue.Key || got.TeamProject != takerProject {
					t.Fatalf("authorized view lost custody identity: %+v", got)
				}
				if start := got.Launches[0]; start.Session != worker.Token || start.Agent != agentOfTheStart || start.Placement == nil ||
					got.Report.Session != worker.Token || got.Definition.Agent != agentOfThePlan {
					t.Errorf("the authorized view lost the agent, the session or the place of the start: %+v", got)
				}
				return
			}
			if start := got.Launches[0]; start.Session != "" || start.Agent != "" || start.Placement != nil || got.PreparedPlacement != nil ||
				got.Report.Session != "" || got.Definition.Agent != "" {
				t.Errorf("the public source disclosed the private agent, its session or its place: %+v", got)
			}
			for _, private := range []string{worker.Token, agentOfTheStart} {
				if strings.Contains(response.Body.String(), private) {
					t.Errorf("the public source disclosed %s: %s", private, response.Body.String())
				}
			}
			if got.TeamIssue != "" || got.TeamProject != "" || strings.Contains(response.Body.String(), taker.Issue.Key) ||
				strings.Contains(response.Body.String(), takerProject) {
				t.Fatalf("public source disclosed private custody identity: %s", response.Body.String())
			}
		})
	}
}

func TestSelectedWorkflowConcealsAFormerlyVisibleQualifiedNeed(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	private := testserver.DefaultDependencyIssue(t, tour)
	other := testserver.DefaultDependencyIssue(t, tour)
	waiter := testserver.DefaultDependencyIssue(t, tour)
	const privateTask = "private-input-proof"
	private.SetPlan(t, apitest.GraphTask(privateTask))
	other.SetPlan(t, apitest.GraphTask("visible-input"))
	hiddenRef := "dispatch://" + private.Issue.Key + "/tasks/default/" + privateTask
	shownRef := "dispatch://" + other.Issue.Key + "/tasks/default/visible-input"
	waiter.SetPlan(t, apitest.GraphTask("local"), apitest.GraphTask("waiting", "local", hiddenRef, shownRef))
	read := func(caller testserver.TourCaller) (legionkit.IssueWorkflowSnapshotForTest, string) {
		t.Helper()
		response := apitest.WantStatus(t, "read the waiter workflow", waiter.Call(t, http.MethodGet, "/workflow", caller, nil), http.StatusOK)
		workflow := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, response)
		if workflow.Issue != waiter.Issue.Key || workflow.Plan == nil || len(workflow.Plan.Tasks) != 2 {
			t.Fatalf("read lost the visible issue or selected plan: %s", response.Body)
		}
		return workflow, response.Body.String()
	}
	before, _ := read(waiter.Daemon)
	if needs := before.Plan.Tasks[1].QualifiedNeeds; len(needs) != 2 || needs[0].Reference != hiddenRef || needs[0].Issue != private.Issue.Key || needs[0].TaskKey != "default/"+privateTask || needs[1].Reference != shownRef {
		t.Fatalf("plan did not bind the two real foreign inputs before the privacy change: %+v", needs)
	}
	project := core.LegionProjectOfForTest(private.Issue.Key)
	ctx := t.Context()
	tx, err := tour.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	actor := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, api.ServerDepsForTest(tour.Served).Events, project, "alice", actor); err != nil {
		t.Fatal(err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, api.ServerDepsForTest(tour.Served).Events, project, model.ProjectPrivate, actor); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	apitest.WantStatus(t, "the waiting daemon cannot see the now-private input issue", private.Call(t, http.MethodGet, "/workflow", waiter.Daemon, nil), http.StatusNotFound)
	for _, reader := range []testserver.TourCaller{waiter.Daemon, testserver.OutageByItsDaemon(t, tour, other.Project(t), nil).As} {
		snapshot, body := read(reader)
		needs := snapshot.Plan.Tasks[1].QualifiedNeeds
		raw := snapshot.Plan.Tasks[1].Needs
		if len(needs) != 1 || needs[0].Reference != shownRef || raw == nil || !slices.Equal(*raw, []string{"local", shownRef}) ||
			strings.Contains(body, private.Issue.Key) || strings.Contains(body, privateTask) {
			t.Errorf("workflow discloses the private input or loses visible needs: qualified=%+v raw=%v", needs, raw)
		}
		if slot := apitest.TaskSlotIn(t, *snapshot.TaskWorkflow, "waiting"); slot.Key != "default/waiting" || slot.Ready {
			t.Errorf("read changed the visibility-independent task identity or made it takeable: %+v", slot)
		}
	}
	approved, _ := read(testserver.TourPerson("alice"))
	if !reflect.DeepEqual(approved.Plan, before.Plan) {
		t.Errorf("the authorized reader's selected plan changed when another reader lost scope: before=%+v after=%+v", before.Plan, approved.Plan)
	}
}

func TestOutsideTaskActivityKeepsTheSourceAndHidesThePrivateDaemon(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	source.SetPlan(t, apitest.GraphTask("work"))
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	taker, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	takerProject := core.LegionProjectOfForTest(taker.Issue.Key)
	makeSightProjectPrivate(t, source.RouteTour, takerProject)
	outsider := testserver.OutageByItsDaemon(t, source.RouteTour, source.Project(t), nil).As
	apitest.WantStatus(t, "verify the unrelated daemon cannot read the taking team's issue", taker.Call(t, http.MethodGet, "/workflow", outsider, nil), http.StatusNotFound)
	const architectSession = "session-private-source-wake-architect"
	apitest.WantStatus(t, "the executing daemon records its current architect", taker.Call(t, http.MethodPut,
		"/role-holder-session-set", taker.Daemon, map[string]any{
			"holders": []map[string]any{{"role": "architect", "session": architectSession}},
		}), http.StatusOK)
	take := apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, "work"), "acme/source", "implementer")
	take["architect_session"] = architectSession
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "the proven current architect takes the original public task", source.Call(t, http.MethodPost,
		"/tasks/work/take", taker.Daemon, take), http.StatusOK))
	worker := taker.Worker(t, "session-private-team-recorded-work")
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm the private team's bound launch", source.Call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1"+apitest.DurableReportBind, taker.Daemon,
		map[string]any{"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": source.LaunchRevision(t, grant.Attempt)}), http.StatusOK)
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the bound worker's standing result", source.Submit(t, grant.Attempt, binding, worker,
		report.Facts{Summary: "Produced the public task result", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK))
	if receipt.ID == "" || receipt.Status != report.Accepted {
		t.Fatalf("worker did not produce a standing result: %+v", receipt)
	}

	const member, unlisted = "alice", "bob"
	broker := testserver.NewBrokerCaller(t)
	agent, daemon := apitest.LiveNamedToken(broker.Jkt), testserver.LiveDaemonTokenOf(broker.Jkt, takerProject)
	agent.Projects, daemon.Person = []string{takerProject}, unlisted
	tokenOf := func(name string) testserver.TourCaller { return testserver.TourCaller{Token: name, Broker: broker} }
	source.BrokerSays("daemon-of-an-unlisted-person", daemon)
	agent.Person = member
	source.BrokerSays("agent-of-a-member", agent)
	agent.Person = unlisted
	source.BrokerSays("agent-of-an-unlisted-person", agent)
	agent.Projects = []string{core.LegionProjectOfForTest(source.Issue.Key)}
	source.BrokerSays("agent-of-an-unlisted-person-elsewhere", agent)
	for _, reader := range []struct {
		name        string
		caller      testserver.TourCaller
		teamVisible bool
	}{
		{"taking daemon", taker.Daemon, true}, {"source daemon", source.Daemon, true}, {"unrelated daemon", outsider, false},
		{"taking daemon of an unlisted person", tokenOf("daemon-of-an-unlisted-person"), true},
		{"a member's agent that names the taking project", tokenOf("agent-of-a-member"), true},
		{"an unlisted person's agent that names the taking project", tokenOf("agent-of-an-unlisted-person"), false},
		{"the unlisted person's sign-in", testserver.TourPerson(unlisted), false},
	} {
		t.Run(reader.name, func(t *testing.T) {
			response := apitest.WantStatus(t, "read the original source and standing result", source.Call(t, http.MethodGet, "/workflow", reader.caller, nil), http.StatusOK)
			view := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, response)
			slot := apitest.TaskSlotIn(t, *view.TaskWorkflow, "work")
			if view.Issue != source.Issue.Key || slot.Key != "default/work" || slot.Attempt != grant.Attempt || slot.Ready || len(view.Attempts) != 1 {
				t.Fatalf("public source, task key or held attempt changed: %s", response.Body)
			}
			attempt := view.Attempts[0]
			if attempt.ID != grant.Attempt || !attempt.Current || !attempt.PassStands || attempt.Report == nil || attempt.Report.ID != receipt.ID {
				t.Fatalf("visible source lost its original held, standing result: %+v", attempt)
			}
			if reader.teamVisible && (attempt.TeamIssue != taker.Issue.Key || attempt.TeamProject != takerProject) ||
				!reader.teamVisible && (attempt.TeamIssue != "" || attempt.TeamProject != "" || strings.Contains(response.Body.String(), takerProject)) {
				t.Errorf("private team identity disagrees with caller's authority: %s", response.Body)
			}
			var teamRun string
			if reader.teamVisible {
				teamRun = team
			}
			if slot.TeamRun != teamRun || attempt.TeamRun != teamRun || !reader.teamVisible && strings.Contains(response.Body.String(), team) {
				t.Errorf("slot and attempt team run = %q and %q, want %q", slot.TeamRun, attempt.TeamRun, teamRun)
			}
		})
	}

	for _, asker := range []struct {
		name, token string
		status      int
		code        apicode.Code
	}{
		{"the taking daemon of an unlisted person", "daemon-of-an-unlisted-person", http.StatusNotFound, apicode.RunReportMissing},
		{"a member's agent that names the taking project", "agent-of-a-member", http.StatusNotFound, apicode.RunReportMissing},
		{"an unlisted person's agent that names the taking project", "agent-of-an-unlisted-person", http.StatusForbidden, apicode.RunReportForbidden},
		{"an unlisted person's agent that names the source's project", "agent-of-an-unlisted-person-elsewhere", http.StatusForbidden, apicode.RunReportForbidden},
	} {
		for what, answer := range map[string]*httptest.ResponseRecorder{
			"reads a receipt that nobody has": source.Call(t, http.MethodGet, "/runs/"+grant.Attempt+"/reports/"+uuid.NewString(), tokenOf(asker.token), nil),
			"reports on a launch that nobody has": source.Serve(source.ReportRequest(t, grant.Attempt, tokenOf(asker.token), report.Submission{Launch: 99, BindingID: binding,
				Facts: report.Facts{Summary: "No such launch", Commit: apitest.TaskWorkflowHead, Body: "{}"}}, uuid.NewString())),
		} {
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, answer); answer.Code != asker.status || refusal.Code != asker.code.Name() {
				t.Errorf("%s %s: %d %s, want %d %s", asker.name, what, answer.Code, answer.Body, asker.status, asker.code.Name())
			}
		}
	}

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/" + version + "/issues/" + source.Issue.Key + "/events"
			read := func(caller testserver.TourCaller) (map[string]model.Event, string) {
				t.Helper()
				response := apitest.WantStatus(t, "read the source's activity", source.Serve(source.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{
					Method: http.MethodGet, Pattern: path,
				}}), testserver.TourRequest{As: caller}, "")), http.StatusOK)
				var rows []model.Event
				if version == "v1" {
					rows = apitest.DecodeBody[[]model.Event](t, response)
				} else {
					rows = apitest.DecodeBody[core.PageForTest[model.Event]](t, response).Items
				}
				events := make(map[string]model.Event, len(rows))
				for _, row := range rows {
					if _, seen := events[row.Type]; !seen {
						events[row.Type] = row
					}
				}
				return events, response.Body.String()
			}
			approved, _ := read(taker.Daemon)
			outside, body := read(outsider)
			for eventType, actor := range map[string]string{
				report.TaskChangedEvent: "legion-daemon:" + takerProject,
				"handoff.recorded":      worker.Token,
				report.Event:            worker.Token,
			} {
				held := approved[eventType]
				if held.ID == 0 || held.Actor.ID != actor || held.Actor.Project == nil || *held.Actor.Project != takerProject {
					t.Fatalf("private team's own reader did not see the recorded %s actor: %+v", eventType, held)
				}
				public := outside[eventType]
				if public.ID != held.ID || public.Seq != held.Seq || public.IssueKey == nil || *public.IssueKey != source.Issue.Key ||
					!reflect.DeepEqual(public.Payload, held.Payload) {
					t.Fatalf("read hid or changed the visible source's %s: approved=%+v outside=%+v", eventType, held, public)
				}
				if public.Actor.Project != nil && *public.Actor.Project == takerProject ||
					strings.Contains(public.Actor.ID, takerProject) {
					t.Errorf("%s exposed the private taking project in event %d actor %+v", eventType, public.ID, public.Actor)
				}
			}
			if strings.Contains(body, takerProject) {
				t.Errorf("the public source activity exposed the private project in %v", apitest.LeakedFields(body, []string{takerProject}, apitest.SightCall{}))
			}
		})
	}
}

func makeSightProjectPrivate(t *testing.T, tour *testserver.RouteTour, project string) {
	t.Helper()
	ctx := t.Context()
	tx, err := tour.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	actor := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, api.ServerDepsForTest(tour.Served).Events, project, "alice", actor); err != nil {
		t.Fatal(err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, api.ServerDepsForTest(tour.Served).Events, project, model.ProjectPrivate, actor); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestVisiblePlanReadsConcealAQualifiedDependencyAfterPrivacyChanges(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	input, public, waiter := testserver.DefaultDependencyIssue(t, tour), testserver.DefaultDependencyIssue(t, tour), testserver.DefaultDependencyIssue(t, tour)
	const privateTask, publicTask, addedPublicTask = "late-private-plan-input", "visible-plan-input", "additional-visible-plan-input"
	input.SetPlan(t, apitest.GraphTask(privateTask))
	public.SetPlan(t, apitest.GraphTask(publicTask), apitest.GraphTask(addedPublicTask))
	privateIssue := "dispatch://" + input.Issue.Key
	publicIssue := "dispatch://" + public.Issue.Key
	privateRef := privateIssue + "/tasks/default/" + privateTask
	publicRef := publicIssue + "/tasks/default/" + publicTask
	privateNeeds := []model.TaskNeed{
		{Reference: privateIssue, Issue: input.Issue.Key},
		{Reference: privateRef, Issue: input.Issue.Key, TaskKey: "default/" + privateTask},
	}
	publicNeeds := []model.TaskNeed{
		{Reference: publicIssue, Issue: public.Issue.Key},
		{Reference: publicRef, Issue: public.Issue.Key, TaskKey: "default/" + publicTask},
		{Reference: publicIssue + "/tasks/default/" + addedPublicTask, Issue: public.Issue.Key, TaskKey: "default/" + addedPublicTask},
	}
	needsByGeneration := map[int64][]model.TaskNeed{
		1: slices.Concat(privateNeeds, publicNeeds[:2]),
		2: slices.Concat(privateNeeds, publicNeeds),
	}
	write := func(generation int64) model.PlanRecord {
		t.Helper()
		expected := needsByGeneration[generation]
		var references []string
		for _, need := range expected {
			references = append(references, need.Reference)
		}
		tasks := []map[string]any{apitest.GraphTask("wait", references...)}
		id := uuid.NewString()
		response := apitest.WantStatus(t, "the proven source daemon records the qualified plan", waiter.Call(t, http.MethodPut,
			"/plans/"+id, waiter.Daemon, map[string]any{"source": "default", "generation": generation, "tasks": tasks}), http.StatusOK)
		plan := apitest.DecodeBody[model.PlanRecord](t, response)
		if plan.ID != id || plan.Generation != generation || len(plan.Tasks) != 1 || len(plan.Tasks[0].QualifiedNeeds) != len(expected) {
			t.Fatalf("writer did not retain generation %d's canonical dependencies: %+v", generation, plan)
		}
		return plan
	}
	replayAfter := apitest.EventHead(t, tour.Database)
	original := write(1)
	makeSightProjectPrivate(t, tour, core.LegionProjectOfForTest(input.Issue.Key))
	apitest.WantStatus(t, "the scoped source daemon cannot access the private target", input.Call(t, http.MethodGet, "/workflow", waiter.Daemon, nil), http.StatusNotFound)

	caller := testserver.NewBrokerCaller(t)
	const token = "late-private-plan-event-reader"
	tokenAnswer := apitest.LiveNamedToken(caller.Jkt)
	tokenAnswer.Projects = []string{core.LegionProjectOfForTest(waiter.Issue.Key)}
	tour.BrokerSays(token, tokenAnswer)
	limited := testserver.TourCaller{Broker: caller, Token: token}
	approved := testserver.TourPerson("alice")
	server := httptest.NewServer(tour.Handler)
	testcleanup.Add(t, server.Close)
	socket := func(t *testing.T, authorized bool) *testserver.SocketClient {
		t.Helper()
		head := apitest.AsUser("alice")
		if !authorized {
			head = caller.Presenting(t, http.MethodGet, "/ws/live", token, nil).Header
		}
		return testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=late-private-plan", head).
			ServedBy(tour.Database).Read()
	}
	inside, outside := socket(t, true), socket(t, false)
	insideAfter := testserver.SubscribeEvents(t, inside, "events", nil)
	outsideAfter := testserver.SubscribeEvents(t, outside, "events", nil)
	current := write(2)
	apitest.WantStatus(t, "administratively close the issue for its ordinary finished-plan readers", waiter.Call(t, http.MethodPatch, "", approved,
		map[string]string{"status": "done"}), http.StatusOK)
	marker := tour.Issue(t)
	generationByID := map[string]int64{original.ID: 1, current.ID: 2}
	visibleNeeds := func(generation int64, authorized bool) []model.TaskNeed {
		needs := needsByGeneration[generation]
		if authorized {
			return needs
		}
		return needs[len(privateNeeds):]
	}
	checkAuthored := func(t *testing.T, generation int64, needs *[]string, authorized bool) {
		t.Helper()
		want := visibleNeeds(generation, authorized)
		if needs == nil || !slices.EqualFunc(*needs, want, func(ref string, expected model.TaskNeed) bool {
			return ref == expected.Reference
		}) {
			t.Errorf("generation %d authored needs = %v, want %+v for approved=%t", generation, needs, want, authorized)
		}
	}
	checkPlan := func(t *testing.T, plan model.PlanRecord, wantID string, authorized bool) {
		t.Helper()
		generation, known := generationByID[wantID]
		if !known || plan.ID != wantID || plan.Generation != generation || plan.Issue != waiter.Issue.Key || len(plan.Tasks) != 1 || plan.Tasks[0].ID != "wait" {
			t.Fatalf("visible plan or task changed: %+v", plan)
		}
		task := plan.Tasks[0]
		checkAuthored(t, generation, task.Needs, authorized)
		want := visibleNeeds(generation, authorized)
		if !slices.EqualFunc(task.QualifiedNeeds, want, func(need, expected model.TaskNeed) bool {
			return need.Reference == expected.Reference && need.Issue == expected.Issue && need.TaskKey == expected.TaskKey
		}) {
			t.Errorf("plan %s qualified needs = %+v, want %+v for approved=%t", wantID, task.QualifiedNeeds, want, authorized)
		}
	}
	readerFor := func(authorized bool) testserver.TourCaller {
		if authorized {
			return approved
		}
		return limited
	}
	eventPlan := func(t *testing.T, payload any) model.PlanRecord {
		t.Helper()
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		var plan model.PlanRecordedEventPayload
		if err := json.Unmarshal(encoded, &plan); err != nil {
			t.Fatal(err)
		}
		return plan.PlanRecord
	}
	checkEvents := func(t *testing.T, rows []model.Event, authorized bool, wantIDs ...string) {
		t.Helper()
		seen := map[string]bool{}
		for _, row := range rows {
			// No issue owns a plan's plan.recorded: the record belongs to the issue its payload names.
			if row.Type != model.PlanRecordedEventType {
				continue
			}
			plan := eventPlan(t, row.Payload)
			if plan.Issue == waiter.Issue.Key && slices.Contains(wantIDs, plan.ID) {
				checkPlan(t, plan, plan.ID, authorized)
				seen[plan.ID] = true
			}
		}
		if len(seen) != len(wantIDs) {
			t.Fatalf("plan event reads saw %v, wanted %v with approved=%t", seen, wantIDs, authorized)
		}
	}
	readSocket := func(t *testing.T, client *testserver.SocketClient, after int64) []model.Event {
		t.Helper()
		var rows []model.Event
		for range 96 {
			frame, event := testserver.NextEvent(t, client, "events")
			if event.ID <= after {
				t.Fatalf("event position reversed from %d to %d", after, event.ID)
			}
			after = event.ID
			if event.Type == "issue.created" && event.IssueKey != nil && *event.IssueKey == marker.Key {
				return rows
			}
			if event.Type == model.PlanRecordedEventType {
				var decoded model.Event
				if err := json.Unmarshal(frame.Event, &decoded); err != nil {
					t.Fatal(err)
				}
				rows = append(rows, decoded)
			}
		}
		t.Fatal("the pulse did not reach the visible marker")
		return nil
	}
	t.Run("live", func(t *testing.T) {
		checkEvents(t, readSocket(t, inside, insideAfter), true, current.ID)
		checkEvents(t, readSocket(t, outside, outsideAfter), false, current.ID)
	})
	t.Run("replay", func(t *testing.T) {
		for _, authorized := range []bool{true, false} {
			client := socket(t, authorized)
			if start := testserver.SubscribeEventsStart(t, client, "events", &replayAfter); start.ReplayComplete != authorized {
				t.Fatalf("a resume from before the project was private began with %+v, want a complete replay only for the reader who still sees it, approved=%t", start, authorized)
			}
			checkEvents(t, readSocket(t, client, replayAfter), authorized, original.ID, current.ID)
		}
	})
	read := func(t *testing.T, path string, authorized bool) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.WantStatus(t, path, tour.Serve(tour.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: path}}),
			testserver.TourRequest{As: readerFor(authorized)}, "")), http.StatusOK)
	}
	checkPrivateKey := func(t *testing.T, body string, authorized bool) {
		t.Helper()
		if !authorized && strings.Contains(body, input.Issue.Key) {
			t.Errorf("%s exposed the private issue key %q to the limited reader: %s", t.Name(), input.Issue.Key, body)
		}
	}
	for _, path := range []string{"/api/v1/events/log", "/api/v2/events", "/api/v1/issues/" + waiter.Issue.Key + "/events", "/api/v2/issues/" + waiter.Issue.Key + "/events"} {
		t.Run(path, func(t *testing.T) {
			for _, authorized := range []bool{true, false} {
				rows := func(response *httptest.ResponseRecorder) []model.Event {
					if strings.HasPrefix(path, "/api/v1/") {
						return apitest.DecodeBody[[]model.Event](t, response)
					}
					return apitest.DecodeBody[core.PageForTest[model.Event]](t, response).Items
				}
				if strings.Contains(path, "/issues/") {
					// An issue's own feed lists only the events its issue owns, so it lists neither plan record.
					listed := rows(read(t, path, authorized))
					if len(listed) == 0 || slices.ContainsFunc(listed, func(row model.Event) bool {
						return row.Type == model.PlanRecordedEventType || row.IssueKey == nil || *row.IssueKey != waiter.Issue.Key
					}) {
						t.Fatalf("the feed of %s lists %+v, want only events it owns and no plan.recorded (approved=%t)", waiter.Issue.Key, listed, authorized)
					}
					continue
				}
				target := fmt.Sprintf("%s?after=%d", path, replayAfter)
				events := apitest.AwaitHorizonRead(t, tour.Database, target, func() []model.Event {
					return rows(read(t, target, authorized))
				}, func(rows []model.Event) bool {
					return slices.ContainsFunc(rows, func(row model.Event) bool {
						return row.Type == "issue.created" && row.IssueKey != nil && *row.IssueKey == marker.Key
					})
				}, func(rows []model.Event) string { return fmt.Sprintf("%d events", len(rows)) })
				checkEvents(t, events, authorized, original.ID, current.ID)
			}
		})
	}
	for _, version := range []string{"v1", "v2"} {
		t.Run(version+"-step-tasks", func(t *testing.T) {
			for _, authorized := range []bool{true, false} {
				var tasks []model.StepTask
				if version == "v1" {
					response := read(t, "/api/v1/issues/"+waiter.Issue.Key+"/steps", authorized)
					checkPrivateKey(t, response.Body.String(), authorized)
					tasks = apitest.DecodeBody[model.IssueSteps](t, response).Tasks
				} else {
					response := read(t, "/api/v2/issues/"+waiter.Issue.Key+"/step-tasks", authorized)
					checkPrivateKey(t, response.Body.String(), authorized)
					tasks = apitest.DecodeBody[core.PageForTest[model.StepTask]](t, response).Items
				}
				if len(tasks) != 1 || tasks[0].Task != "wait" {
					t.Fatalf("current Steps lost its task: %+v", tasks)
				}
				checkAuthored(t, 2, tasks[0].Needs, authorized)
			}
		})
	}
	t.Run("blocker-evidence-plan-versions", func(t *testing.T) {
		for _, authorized := range []bool{true, false} {
			response := read(t, "/api/v2/issues/"+waiter.Issue.Key+"?include=blocker_evidence", authorized)
			checkPrivateKey(t, response.Body.String(), authorized)
			answer := apitest.DecodeBody[struct {
				Evidence struct {
					Plans []struct {
						Generation int64 `json:"generation"`
						Tasks      []struct {
							ID    string    `json:"id"`
							Needs *[]string `json:"needs"`
						} `json:"tasks"`
					} `json:"plans"`
				} `json:"blocker_evidence"`
			}](t, response)
			seen := make(map[int64]bool)
			for _, plan := range answer.Evidence.Plans {
				if needsByGeneration[plan.Generation] == nil || seen[plan.Generation] || len(plan.Tasks) != 1 || plan.Tasks[0].ID != "wait" {
					t.Fatalf("unexpected blocker evidence plan: %+v", plan)
				}
				checkAuthored(t, plan.Generation, plan.Tasks[0].Needs, authorized)
				seen[plan.Generation] = true
			}
			if len(seen) != len(needsByGeneration) {
				t.Fatalf("blocker evidence omitted a generation: %v", seen)
			}
		}
	})
	for _, version := range []string{"v1", "v2"} {
		t.Run(version+"-finished-plans", func(t *testing.T) {
			path := "/api/" + version + "/projects/" + core.LegionProjectOfForTest(waiter.Issue.Key) + "/plans"
			for _, authorized := range []bool{true, false} {
				response := read(t, path, authorized)
				checkPrivateKey(t, response.Body.String(), authorized)
				listed := apitest.DecodeBody[struct {
					Issues []model.FinishedIssue `json:"issues"`
					Items  []model.FinishedIssue `json:"items"`
				}](t, response)
				items := append(listed.Issues, listed.Items...)
				index := slices.IndexFunc(items, func(issue model.FinishedIssue) bool { return issue.Issue == waiter.Issue.Key && issue.Plan != nil })
				if index < 0 {
					t.Fatalf("finished plan page lost the visible issue and plan: %s", response.Body)
				}
				checkPlan(t, *items[index].Plan, current.ID, authorized)
			}
		})
	}
}

func TestWorkflowSnapshotConcealsOnlyThePrivateChildBinding(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	parent, private, public := testserver.DefaultDependencyIssue(t, tour), testserver.DefaultDependencyIssue(t, tour), testserver.DefaultDependencyIssue(t, tour)
	for _, child := range []testserver.TaskWorkflowRig{private, public} {
		apitest.WantStatus(t, "attach a real existing child", child.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
			map[string]string{"parent": parent.Issue.Key}), http.StatusOK)
	}
	hidden, visible := apitest.GraphTask("delegated"), apitest.GraphTask("visible-child")
	hidden["child_issue"], visible["child_issue"] = private.Issue.Key, public.Issue.Key
	parent.SetPlan(t, hidden, visible, apitest.GraphTask("work"))
	team := uuid.NewString()
	attempt := parent.Take(t, "work", team)
	worker := parent.Worker(t, "session-parent-work-preserved")
	binding := parent.Confirm(t, attempt, team, worker)
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "record the source's real standing result", parent.Submit(t, attempt, binding, worker,
		report.Facts{Summary: "Independent work complete", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK))
	if receipt.ID == "" || receipt.Status != report.Accepted {
		t.Fatalf("independent source has no standing report: %+v", receipt)
	}
	check := func(caller testserver.TourCaller, authorized bool) {
		t.Helper()
		response := apitest.WantStatus(t, "read the visible parent workflow", parent.Call(t, http.MethodGet, "/workflow", caller, nil), http.StatusOK)
		view := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, response)
		if view.Issue != parent.Issue.Key || view.Plan == nil || len(view.Plan.Tasks) != 3 {
			t.Fatalf("parent or selected plan disappeared: %s", response.Body)
		}
		task := apitest.TaskSlotIn(t, *view.TaskWorkflow, "delegated")
		if task.Key != "default/delegated" || task.Ready || view.Plan.Tasks[0].ID != "delegated" || view.Plan.Tasks[1].ChildIssue != public.Issue.Key ||
			!slices.ContainsFunc(view.Children, func(child report.WorkflowChildSnapshot) bool { return child.Issue == public.Issue.Key }) {
			t.Fatalf("visible binding, task key or readiness changed: %s", response.Body)
		}
		if work := apitest.TaskSlotIn(t, *view.TaskWorkflow, "work"); work.Attempt != attempt || work.Ready {
			t.Fatalf("held independent task changed: %+v", work)
		}
		standing := apitest.TaskAttemptIn(t, *view.TaskWorkflow, attempt)
		if !standing.Current || !standing.PassStands || standing.Report == nil || standing.Report.ID != receipt.ID {
			t.Fatalf("the source's original standing report changed: %+v", standing)
		}
		var child string
		if authorized {
			child = private.Issue.Key
		}
		if got := view.Plan.Tasks[0].ChildIssue; got != child {
			t.Errorf("selected task child_issue = %q, want %q for approved=%t", got, child, authorized)
		}
		if found := slices.ContainsFunc(view.Children, func(child report.WorkflowChildSnapshot) bool { return child.Issue == private.Issue.Key }); found != authorized {
			t.Errorf("the top-level children result does not match caller scope: %+v", view.Children)
		}
		if !authorized && strings.Contains(response.Body.String(), private.Issue.Key) {
			t.Errorf("snapshot disclosed the private child in %v", apitest.LeakedFields(response.Body.String(), []string{private.Issue.Key}, apitest.SightCall{}))
		}
	}
	check(parent.Daemon, true)
	makeSightProjectPrivate(t, tour, core.LegionProjectOfForTest(private.Issue.Key))
	apitest.WantStatus(t, "the parent daemon does not see the now-private child directly", private.Call(t, http.MethodGet, "/workflow", parent.Daemon, nil), http.StatusNotFound)
	check(testserver.TourPerson("alice"), true)
	check(parent.Daemon, false)
}

func TestPublicPlanEventConcealsForeignPrivateArchitect(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	source := testserver.NewTaskWorkflowRig(t)
	tour := source.RouteTour
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	const repository = "acme/source"
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), repository)
	source.SetPlan(t, apitest.GraphTask("work"))
	consumer := testserver.DefaultDependencyIssue(t, tour)
	consumer.SetPlan(t, apitest.GraphTask("waiting", "dispatch://"+source.Issue.Key))
	holder, team := testserver.ActiveTaskTeam(t, tour)
	privateProject := core.LegionProjectOfForTest(holder.Issue.Key)
	const architect = "session-private-plan-current-architect"
	apitest.WantStatus(t, "publish the executing team's current architect through its verified daemon", holder.Call(t, http.MethodPut,
		"/role-holder-session-set", holder.Daemon, map[string]any{
			"holders": []map[string]any{{"role": "architect", "session": architect}},
		}), http.StatusOK)
	makeSightProjectPrivate(t, tour, privateProject)

	caller := testserver.NewBrokerCaller(t)
	const publicToken = "source-only-plan-event-reader"
	const approvedToken = "approved-plan-event-reader"
	for token, project := range map[string]string{publicToken: core.LegionProjectOfForTest(source.Issue.Key), approvedToken: privateProject} {
		answer := apitest.LiveNamedToken(caller.Jkt)
		answer.Projects = []string{project}
		tour.BrokerSays(token, answer)
	}
	read := func(t *testing.T, token, path string, status int) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.WantStatus(t, path, tour.Serve(caller.Presenting(t, http.MethodGet, path, token, nil)), status)
	}
	read(t, publicToken, "/api/v2/issues/"+holder.Issue.Key, http.StatusNotFound)
	read(t, approvedToken, "/api/v2/issues/"+holder.Issue.Key, http.StatusOK)
	read(t, publicToken, "/api/v2/issues/"+source.Issue.Key, http.StatusOK)

	initial := testserver.ReadDependencyWorkflow(t, source)
	if initial.Plan == nil || initial.PlanCustody == nil || !initial.PlanCustody.Ready {
		t.Fatalf("the source's actual plan task is not ready: %+v", initial.TaskWorkflow)
	}
	client := testserver.RunTaskDependencyOutbox(t, tour)
	beforeGrant := apitest.EventHead(t, tour.Database)
	take := apitest.OutsideTaskTakeBody(holder.Issue.Key, team, initial.PlanCustody.ReadinessRevision, repository, "planner")
	take["architect_session"] = architect
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "the private team's current architect takes the source plan through its daemon",
		source.Call(t, http.MethodPost, "/tasks/@plan/take", holder.Daemon, take), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("the foreign plan grant lost exact custody: %+v", grant)
	}
	grantEvent := testserver.DependencyEventAfter(t, tour, source.Issue.Key, report.TaskChangedEvent, beforeGrant)
	testserver.AssertTaskDependencyReceipts(t, tour, client.JS(), grantEvent, map[string]string{
		consumer.Issue.Key: core.LegionProjectOfForTest(consumer.Issue.Key),
		holder.Issue.Key:   privateProject,
	})

	server := httptest.NewServer(tour.Handler)
	testcleanup.Add(t, server.Close)
	dial := func(t *testing.T, token string) *testserver.SocketClient {
		t.Helper()
		header := caller.Presenting(t, http.MethodGet, "/ws/live", token, nil).Header
		url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/live?web_build=foreign-plan-actor"
		return testserver.OpenLiveSocketAt(t, gws.DefaultDialer, url, header).ServedBy(tour.Database).Read()
	}
	approved, limited := dial(t, approvedToken), dial(t, publicToken)
	approvedAfter := testserver.SubscribeEvents(t, approved, "events", nil)
	limitedAfter := testserver.SubscribeEvents(t, limited, "events", nil)
	beforePlan := apitest.EventHead(t, tour.Database)
	planID := uuid.NewString()
	path := "/plans/" + planID
	body := map[string]any{
		"source": "default", "generation": 2, "plan_attempt": grant.Attempt, "architect_session": architect,
		"tasks": []map[string]any{apitest.GraphTask("work"), apitest.GraphTester("verify", "work")},
	}
	write := func() model.PlanRecord {
		t.Helper()
		response := apitest.WantStatus(t, "the foreign daemon selects a public plan using the exact current architect and grant",
			source.Call(t, http.MethodPut, path, holder.Daemon, body), http.StatusOK)
		written := apitest.DecodeBody[model.PlanRecord](t, response)
		if written.ID != planID || written.Issue != source.Issue.Key || len(written.Tasks) != 2 || written.Tasks[1].ID != "verify" {
			t.Fatalf("the plan route did not record the intended selection: %+v", written)
		}
		return written
	}
	written := write()
	// No issue owns a plan's plan.recorded: the selection is the record of the issue its payload names.
	selection := planEventAfter(t, tour, source.Issue.Key, beforePlan)
	storedEvents := apitest.PlanEventsOf(t, tour.Database, source.Issue.Key)
	index := slices.IndexFunc(storedEvents, func(row apitest.RecordedEvent[model.PlanRecordedEventPayload]) bool { return row.ID == selection })
	if index < 0 {
		t.Fatal("the new event is absent from the persisted source plan records")
	}
	stored := storedEvents[index]
	if stored.Record.Issue != source.Issue.Key || !reflect.DeepEqual(stored.Record.PlanRecord, written) ||
		stored.Actor.ID != core.LegionDaemonSessionOfForTest(holder.Issue.Key) || stored.Actor.Project == nil || *stored.Actor.Project != privateProject || !stored.Actor.Proven {
		t.Fatalf("unexpected canonical foreign plan event: %+v", stored)
	}
	// No issue owns the selection, so it wakes the source issue itself as well as the consumer, and
	// the wake carries no session of the private architect (assertTaskDependencyReceipts).
	selectionRecipients := map[string]string{
		consumer.Issue.Key: core.LegionProjectOfForTest(consumer.Issue.Key),
		source.Issue.Key:   core.LegionProjectOfForTest(source.Issue.Key),
	}
	testserver.AssertTaskDependencyReceipts(t, tour, client.JS(), selection, selectionRecipients)
	recordSubject := contracts.DispatchRecordSubject(core.LegionProjectOfForTest(source.Issue.Key), source.Issue.Key, model.PlanRecordedEventType)
	if receipts := apitest.PublishedDestinations(t, tour.Database, selection); !slices.Contains(receipts, recordSubject) {
		t.Fatalf("plan event %d was published to %v, want the record subject %s of the issue and project its payload names",
			selection, receipts, recordSubject)
	}
	if repeated := write(); !reflect.DeepEqual(repeated, written) {
		t.Fatalf("idempotent plan write changed the approved receipt: initial=%+v replay=%+v", written, repeated)
	}
	if replayed := planEventAfter(t, tour, source.Issue.Key, beforePlan); replayed != selection {
		t.Fatalf("replaying the PUT changed the durable wake source from %d to %d", selection, replayed)
	}
	testserver.AssertTaskDependencyReceipts(t, tour, client.JS(), selection, selectionRecipients)
	marker := tour.Issue(t)

	check := func(t *testing.T, rows []model.Event, token string) {
		t.Helper()
		found := false
		for _, row := range rows {
			if row.ID != selection {
				continue
			}
			// The read keeps the stored row's identity: its id, sequence and owner (no issue owns it).
			// It names no project but that of the issue its payload names, never the private one.
			if found || row.Seq != stored.Seq || row.Notify != stored.Notify || row.Type != model.PlanRecordedEventType ||
				!reflect.DeepEqual(row.IssueKey, stored.IssueKey) || (row.Project != "" && row.Project != core.LegionProjectOfForTest(source.Issue.Key)) {
				t.Fatalf("the visible source's event identity or order changed: %+v", row)
			}
			found = true
			payload, err := json.Marshal(row.Payload)
			if err != nil {
				t.Fatal(err)
			}
			var record model.PlanRecordedEventPayload
			if err := json.Unmarshal(payload, &record); err != nil || record.Issue != source.Issue.Key || !reflect.DeepEqual(record, stored.Record) {
				t.Fatalf("the selected plan payload changed: %s (%v)", payload, err)
			}
			if token == approvedToken {
				if !reflect.DeepEqual(row.Actor, stored.Actor) {
					t.Errorf("approved reader lost the canonical writer actor: got %+v, want %+v", row.Actor, stored.Actor)
				}
			} else if !reflect.DeepEqual(row.Actor, model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}) {
				t.Errorf("source-only reader saw the foreign private actor on public plan event %d: %+v", row.ID, row.Actor)
			}
		}
		if !found {
			t.Fatalf("visible public source lost plan event %d", selection)
		}
	}
	readSocket := func(t *testing.T, socket *testserver.SocketClient, after int64) []model.Event {
		t.Helper()
		var rows []model.Event
		for range 96 {
			frame, got := testserver.NextEvent(t, socket, "events")
			if got.ID <= after {
				t.Fatalf("event ids must advance beyond %d, got %d", after, got.ID)
			}
			after = got.ID
			if got.Type == "issue.created" && got.IssueKey != nil && *got.IssueKey == marker.Key {
				return rows
			}
			var event model.Event
			if err := json.Unmarshal(frame.Event, &event); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, event)
		}
		t.Fatal("the event pulse did not reach the public marker")
		return nil
	}
	t.Run("live", func(t *testing.T) {
		check(t, readSocket(t, approved, approvedAfter), approvedToken)
		check(t, readSocket(t, limited, limitedAfter), publicToken)
	})
	t.Run("resumed", func(t *testing.T) {
		for _, reader := range []struct {
			token string
			after int64
		}{{approvedToken, approvedAfter}, {publicToken, limitedAfter}} {
			socket := dial(t, reader.token)
			if started := testserver.SubscribeEventsStart(t, socket, "events", &reader.after); !started.ReplayComplete {
				t.Fatalf("the resumed socket did not replay the committed selection: %+v", started)
			}
			check(t, readSocket(t, socket, reader.after), reader.token)
		}
	})
	for _, endpoint := range []string{"/api/v1/events/log", "/api/v2/events", "/api/v1/issues/" + source.Issue.Key + "/events", "/api/v2/issues/" + source.Issue.Key + "/events"} {
		t.Run(endpoint, func(t *testing.T) {
			for _, token := range []string{approvedToken, publicToken} {
				rows := func(path string) []model.Event {
					response := read(t, token, path, http.StatusOK)
					if strings.HasPrefix(path, "/api/v1/") {
						return apitest.DecodeBody[[]model.Event](t, response)
					}
					return apitest.DecodeBody[core.PageForTest[model.Event]](t, response).Items
				}
				if strings.Contains(endpoint, "/issues/") {
					// An issue's own feed lists only the events its issue owns, so it lists no plan record:
					// the selection, and the foreign architect behind it, do not show there.
					listed := rows(endpoint)
					if len(listed) == 0 || slices.ContainsFunc(listed, func(row model.Event) bool {
						return row.ID == selection || row.Type == model.PlanRecordedEventType
					}) {
						t.Fatalf("the feed of %s lists %+v, want its own events and not plan event %d (token %s)", source.Issue.Key, listed, selection, token)
					}
					continue
				}
				path := fmt.Sprintf("%s?after=%d", endpoint, min(approvedAfter, limitedAfter))
				page := apitest.AwaitHorizonRead(t, tour.Database, path, func() []model.Event { return rows(path) }, func(rows []model.Event) bool {
					return slices.ContainsFunc(rows, func(row model.Event) bool {
						return row.Type == "issue.created" && row.IssueKey != nil && *row.IssueKey == marker.Key
					})
				}, func(rows []model.Event) string { return fmt.Sprintf("%d events", len(rows)) })
				check(t, page, token)
			}
		})
	}
}

func TestPublicDocumentVersionEventConcealsForeignPrivateWriter(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	sourceProject := core.LegionProjectOfForTest(source.Issue.Key)
	const repository = "acme/source"
	testserver.SetDefaultRepository(t, source.Handler, sourceProject, repository)
	const sourceText = "The source plan."
	const localText = "A source-project revision."
	const foreignText = "A revision by the current architect."
	document := testserver.UploadIssueDocument(t, source.Handler, source.Issue.Key, "plan.md", sourceText)
	edit := func(writer testserver.TourCaller, text string) model.Version {
		t.Helper()
		path := "/api/v1/artifacts/" + document.ID + "/edits"
		response := source.Serve(writer.Broker.Presenting(t, http.MethodPost, path, writer.Token, map[string]any{
			"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": text}}, "summary": text,
		}))
		written := apitest.DecodeBody[documents.EditArtifactResponseForTest](t, apitest.WantStatus(t, "write a named plan version", response, http.StatusOK))
		if !written.Changed || written.Version == nil || !written.Version.Named {
			t.Fatalf("the edit did not produce a named version: %s", response.Body)
		}
		return *written.Version
	}
	localWriter := source.Worker(t, "session-source-document-writer")
	local := edit(localWriter, localText)
	source.SetPlan(t, apitest.GraphTask("work"))

	holder, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	privateProject := core.LegionProjectOfForTest(holder.Issue.Key)
	const foreignSession = "session-private-document-writer"
	apitest.WantStatus(t, "record the foreign team's current architect", holder.Call(t, http.MethodPut, "/role-holder-session-set", holder.Daemon,
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": foreignSession}}}), http.StatusOK)
	makeSightProjectPrivate(t, source.RouteTour, privateProject)
	workflow := testserver.ReadDependencyWorkflow(t, source)
	if workflow.PlanCustody == nil || !workflow.PlanCustody.Ready {
		t.Fatalf("the public plan cannot be taken: %+v", workflow.PlanCustody)
	}
	take := apitest.OutsideTaskTakeBody(holder.Issue.Key, team, workflow.PlanCustody.ReadinessRevision, repository, "planner")
	take["architect_session"] = foreignSession
	apitest.WantStatus(t, "the private team takes custody of the public plan", source.Call(t, http.MethodPost, "/tasks/@plan/take", holder.Daemon, take), http.StatusOK)
	foreignWriter := holder.Worker(t, foreignSession)
	foreign := edit(foreignWriter, foreignText)

	const noteName = "architect-note.md"
	const noteText = "An architect's note on the public source."
	v1Issue := "/api/v1/issues/" + source.Issue.Key
	upload := source.Serve(foreignWriter.Broker.Presenting(t, http.MethodPost, v1Issue+"/artifacts", foreignWriter.Token,
		map[string]string{"name": noteName, "content": noteText}))
	note := apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, apitest.WantStatus(t, "the private architect creates a document on the public source", upload, http.StatusCreated)).Artifact
	if note.ID == "" || note.ID == document.ID || note.Name != noteName || note.Kind != "doc" ||
		note.Project != sourceProject || core.DerefForTest(note.IssueKey) != source.Issue.Key {
		t.Fatalf("the architect's upload did not create a separate document on %s: %+v", source.Issue.Key, note)
	}
	for _, repeat := range []bool{false, true} {
		request := localWriter.Broker.Presenting(t, http.MethodPost, v1Issue+"/artifacts", localWriter.Token,
			map[string]string{"name": noteName, "content": noteText + "\n\nA new source-project version."})
		request.Header.Set("Idempotency-Key", "append-public-architect-note")
		response := apitest.WantStatus(t, "upload or replay the source-project version", source.Serve(request), http.StatusCreated)
		got := apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, response)
		if apitest.Replayed(response) != repeat || got.Artifact.ID != note.ID || got.Version.Number <= 1 ||
			!slices.ContainsFunc(got.Version.Authors, func(a model.Actor) bool { return a.ID == localWriter.Token }) {
			t.Fatalf("upload replay=%t did not return the same readable document and the source-project author's version: %+v", repeat, got)
		}
		if got.Artifact.CreatedBy.ID == foreignSession || slices.ContainsFunc(got.Artifact.Versions, func(v model.Version) bool {
			return slices.ContainsFunc(v.Authors, func(a model.Actor) bool { return a.ID == foreignSession })
		}) {
			t.Errorf("v1 upload replay=%t returned hidden attribution", repeat)
		}
	}
	v1Rename := "/api/v1/artifacts/" + document.ID
	renamed := apitest.DecodeBody[model.Artifact](t, apitest.WantStatus(t, "rename the public document with the v1 route",
		source.Serve(localWriter.Broker.Presenting(t, http.MethodPatch, v1Rename, localWriter.Token,
			map[string]string{"name": "plan-v1-rename.md"})), http.StatusOK))
	if renamed.ID != document.ID || !slices.ContainsFunc(renamed.Versions, func(version model.Version) bool {
		return version.Number == local.Number && slices.ContainsFunc(version.Authors, func(author model.Actor) bool {
			return author.ID == localWriter.Token
		})
	}) || !slices.ContainsFunc(renamed.Versions, func(version model.Version) bool {
		return version.Number == foreign.Number
	}) {
		t.Fatalf("v1 rename lost the readable document or its version history: %+v", renamed)
	}
	for _, version := range renamed.Versions {
		if slices.ContainsFunc(version.Authors, func(author model.Actor) bool { return author.ID == foreignSession }) {
			t.Errorf("v1 rename returned the hidden author on version %d", version.Number)
		}
	}
	const renamedDocument = "revised-plan.md"
	apitest.WantStatus(t, "rename the public document as its source-project user",
		apitest.DispatchRequest(t, source.Handler, http.MethodPatch, "/api/v2/artifacts/"+document.ID,
			map[string]any{"name": renamedDocument}, "alice"), http.StatusOK)

	var canonical model.Event
	var canonicalVersion model.Version
	if err := source.Database.Pool.QueryRow(t.Context(), `
		select id, seq, actor, payload->'version' from events
		where issue_key = $1 and type = 'artifact.version' and payload->>'artifact_id' = $2
		  and (payload->'version'->>'number')::int = $3
	`, source.Issue.Key, document.ID, foreign.Number).Scan(&canonical.ID, &canonical.Seq, &canonical.Actor, &canonicalVersion); err != nil {
		t.Fatalf("read the canonical artifact.version event: %v", err)
	}
	if canonical.Actor.Kind != "session" || canonical.Actor.ID != foreignSession || !canonical.Actor.Proven ||
		canonical.Actor.Project == nil || *canonical.Actor.Project != privateProject ||
		!slices.ContainsFunc(canonicalVersion.Authors, func(author model.Actor) bool { return reflect.DeepEqual(author, canonical.Actor) }) {
		t.Fatalf("the real edit did not record the foreign actor and author: %+v / %+v", canonical.Actor, canonicalVersion.Authors)
	}
	if !reflect.DeepEqual(note.CreatedBy, canonical.Actor) {
		t.Fatalf("created artifact %s creator = %+v, want the proven session %q from project %q", note.ID, note.CreatedBy, foreignSession, privateProject)
	}

	type versionEvent struct {
		model.Event
		Payload struct {
			ArtifactID string         `json:"artifact_id"`
			Artifact   model.Artifact `json:"artifact"`
			Previous   string         `json:"previous_name"`
			Version    model.Version  `json:"version"`
		} `json:"payload"`
	}
	for _, reader := range []struct {
		name    string
		caller  testserver.TourCaller
		allowed bool
	}{
		{"has private project", holder.Worker(t, "session-document-reader-approved"), true},
		{"has source project only", source.Worker(t, "session-document-reader-limited"), false},
	} {
		t.Run(reader.name, func(t *testing.T) {
			privateStatus := http.StatusNotFound
			if reader.allowed {
				privateStatus = http.StatusOK
			}
			apitest.WantStatus(t, "confirm reader visibility of the writer's issue", holder.Call(t, http.MethodGet, "", reader.caller, nil), privateStatus)
			response := apitest.WantStatus(t, "read the public issue's events", source.Call(t, http.MethodGet, "/events", reader.caller, nil), http.StatusOK)
			events := apitest.DecodeBody[core.PageForTest[versionEvent]](t, response).Items
			find := func(number int) versionEvent {
				t.Helper()
				i := slices.IndexFunc(events, func(row versionEvent) bool {
					return row.Type == "artifact.version" && row.Payload.ArtifactID == document.ID && row.Payload.Version.Number == number
				})
				if i < 0 {
					t.Fatalf("the public issue's event log lost document version %d", number)
				}
				return events[i]
			}
			row := find(foreign.Number)
			if row.ID != canonical.ID || row.Seq != canonical.Seq || row.Project != sourceProject || row.IssueKey == nil || *row.IssueKey != source.Issue.Key {
				t.Fatalf("the public issue's document version event changed identity: %+v", row.Event)
			}
			wantActor, wantAuthors := canonical.Actor, canonicalVersion.Authors
			wantNoteCreator := note.CreatedBy
			if !reader.allowed {
				wantActor = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
				wantNoteCreator = wantActor
				wantAuthors = slices.DeleteFunc(slices.Clone(wantAuthors), func(author model.Actor) bool { return author.ID == foreignSession })
			}
			if !reflect.DeepEqual(row.Actor, wantActor) {
				t.Errorf("published event actor = %+v, want %+v", row.Actor, wantActor)
			}
			if !slices.EqualFunc(row.Payload.Version.Authors, wantAuthors, func(got, want model.Actor) bool { return reflect.DeepEqual(got, want) }) {
				t.Errorf("published version authors = %+v, want %+v", row.Payload.Version.Authors, wantAuthors)
			}
			renameEvent := slices.IndexFunc(events, func(row versionEvent) bool {
				return row.Type == "artifact.renamed" && row.Payload.Artifact.ID == document.ID && row.Payload.Artifact.Name == renamedDocument
			})
			if renameEvent < 0 {
				t.Fatal("the issue's event log lost the rename")
			}
			snapshot := events[renameEvent]
			if snapshot.Actor.Kind != "user" || snapshot.Actor.ID != "alice" ||
				snapshot.Payload.Artifact.Name != renamedDocument || snapshot.Payload.Previous != renamed.Name {
				t.Fatalf("the rename lost its public actor or name: %+v", snapshot)
			}
			index := slices.IndexFunc(snapshot.Payload.Artifact.Versions, func(version model.Version) bool {
				return version.Number == foreign.Number
			})
			if index < 0 || !slices.EqualFunc(snapshot.Payload.Artifact.Versions[index].Authors, wantAuthors, func(got, want model.Actor) bool { return reflect.DeepEqual(got, want) }) {
				t.Errorf("the rename's artifact snapshot has the wrong authors: %+v, want %+v for version %d", snapshot.Payload.Artifact.Versions, wantAuthors, foreign.Number)
			}
			control := find(local.Number)
			if control.Actor.ID != localWriter.Token || !slices.ContainsFunc(control.Payload.Version.Authors, func(author model.Actor) bool {
				return author.ID == localWriter.Token && author.Project != nil && *author.Project == sourceProject
			}) {
				t.Errorf("the source-project event lost its writer or author: %+v", control)
			}

			read := func(t *testing.T, path string) *httptest.ResponseRecorder {
				t.Helper()
				response := source.Serve(reader.caller.Broker.Presenting(t, http.MethodGet, path, reader.caller.Token, nil))
				return apitest.WantStatus(t, path, response, http.StatusOK)
			}
			checkAuthors := func(t *testing.T, surface string, versions []model.Version, want model.Version, authors []model.Actor) {
				t.Helper()
				index := slices.IndexFunc(versions, func(version model.Version) bool { return version.Number == want.Number })
				if index < 0 {
					t.Errorf("%s lost readable version %d", surface, want.Number)
					return
				}
				got := versions[index].Authors
				if !slices.EqualFunc(got, authors, func(got, want model.Actor) bool { return reflect.DeepEqual(got, want) }) {
					t.Errorf("%s version %d authors = %+v, want %+v (private writer %q from %q)",
						surface, want.Number, got, authors, foreignSession, privateProject)
				}
			}
			type artifactAttributionRead struct {
				model.Artifact
				VersionCount *int    `json:"version_count"`
				Markdown     *string `json:"markdown"`
			}
			findArtifact := func(t *testing.T, artifacts []artifactAttributionRead, id string) artifactAttributionRead {
				t.Helper()
				index := slices.IndexFunc(artifacts, func(artifact artifactAttributionRead) bool { return artifact.ID == id })
				if index < 0 {
					t.Fatalf("the response lost public artifact %s on %s", id, source.Issue.Key)
				}
				return artifacts[index]
			}
			checkCreator := func(t *testing.T, got model.Artifact, id string, creator model.Actor) {
				t.Helper()
				if got.ID != id || got.Project != sourceProject || core.DerefForTest(got.IssueKey) != source.Issue.Key {
					t.Fatalf("got artifact %s on %s/%s, want %s on %s/%s",
						got.ID, got.Project, core.DerefForTest(got.IssueKey), id, sourceProject, source.Issue.Key)
				}
				if !reflect.DeepEqual(got.CreatedBy, creator) {
					t.Errorf("artifact %s created_by = %+v (project %q), want %+v (project %q)",
						id, got.CreatedBy, core.DerefForTest(got.CreatedBy.Project), creator, core.DerefForTest(creator.Project))
				}
			}
			checkPlanAuthors := func(t *testing.T, path string, versions []model.Version) {
				t.Helper()
				checkAuthors(t, path, versions, foreign, wantAuthors)
				checkAuthors(t, path, versions, local, control.Payload.Version.Authors)
			}

			t.Run("v1 project artifacts", func(t *testing.T) {
				path := "/api/v1/projects/" + sourceProject + "/artifacts"
				rows := apitest.DecodeBody[[]artifactAttributionRead](t, read(t, path))
				plan := findArtifact(t, rows, document.ID)
				checkPlanAuthors(t, path, plan.Versions)
				checkCreator(t, findArtifact(t, rows, note.ID).Artifact, note.ID, wantNoteCreator)
			})

			for _, readForm := range []struct{ name, query string }{
				{"v1 issue artifacts default", ""},
				{"v1 issue artifacts latest", "?versions=latest"},
			} {
				t.Run(readForm.name, func(t *testing.T) {
					path := v1Issue + "/artifacts" + readForm.query
					rows := apitest.DecodeBody[[]artifactAttributionRead](t, read(t, path))
					plan := findArtifact(t, rows, document.ID)
					if readForm.query == "" {
						checkPlanAuthors(t, path, plan.Versions)
					} else {
						if len(plan.Versions) != 1 || plan.VersionCount == nil || *plan.VersionCount <= len(plan.Versions) {
							t.Errorf("%s did not select the latest plan version from its history: %+v", path, plan)
						}
						checkAuthors(t, path, plan.Versions, foreign, wantAuthors)
					}
					checkCreator(t, plan.Artifact, document.ID, document.CreatedBy)
					checkCreator(t, findArtifact(t, rows, note.ID).Artifact, note.ID, wantNoteCreator)
				})
			}
			for _, version := range []string{"v1", "v2"} {
				prefix := "/api/" + version
				t.Run(version+" artifact detail", func(t *testing.T) {
					path := prefix + "/artifacts/" + note.ID
					if version == "v2" {
						path += "?include=text"
					}
					got := apitest.DecodeBody[artifactAttributionRead](t, read(t, path))
					checkCreator(t, got.Artifact, note.ID, wantNoteCreator)
					if version == "v2" && !strings.Contains(core.DerefForTest(got.Markdown), noteText) {
						t.Errorf("%s lost the public document text %q", path, noteText)
					}
					path = prefix + "/artifacts/" + document.ID
					plan := apitest.DecodeBody[artifactAttributionRead](t, read(t, path))
					checkCreator(t, plan.Artifact, document.ID, document.CreatedBy)
					if version == "v1" {
						checkPlanAuthors(t, path, plan.Versions)
					}
				})
				t.Run(version+" issue detail", func(t *testing.T) {
					path := prefix + "/issues/" + source.Issue.Key
					issue := apitest.DecodeBody[struct {
						Key       string                    `json:"key"`
						Artifacts []artifactAttributionRead `json:"artifacts"`
					}](t, read(t, path))
					if issue.Key != source.Issue.Key {
						t.Fatalf("%s returned issue %q, want %q", path, issue.Key, source.Issue.Key)
					}
					checkCreator(t, findArtifact(t, issue.Artifacts, note.ID).Artifact, note.ID, wantNoteCreator)
					plan := findArtifact(t, issue.Artifacts, document.ID)
					checkCreator(t, plan.Artifact, document.ID, document.CreatedBy)
					if version == "v1" {
						checkPlanAuthors(t, path, plan.Versions)
					}
				})
			}

			v1 := "/api/v1/artifacts/" + document.ID
			v2 := "/api/v2/artifacts/" + document.ID
			listed := apitest.DecodeBody[core.PageForTest[model.Version]](t, read(t, v2+"/versions"))
			checkPlanAuthors(t, v2+"/versions", listed.Items)
			for _, version := range []struct {
				written model.Version
				authors []model.Actor
				text    string
			}{
				{foreign, wantAuthors, foreignText},
				{local, control.Payload.Version.Authors, localText},
			} {
				for _, artifactPath := range []string{v1, v2} {
					path := fmt.Sprintf("%s/versions/%d", artifactPath, version.written.Number)
					detail := apitest.DecodeBody[documents.ArtifactVersionTextForTest](t, read(t, path))
					if !strings.Contains(detail.Markdown, sourceText) || !strings.Contains(detail.Markdown, version.text) {
						t.Errorf("%s lost readable text %q or %q: %q", path, sourceText, version.text, detail.Markdown)
					}
					checkAuthors(t, path, []model.Version{detail.Version}, version.written, version.authors)
				}
			}
		})
	}
}

func TestArtifactAttributionProjectsStoredActorsForEachReader(t *testing.T) {
	t.Parallel()
	source, private := "PUBLIC", "PRIVATE"
	actor := model.Actor{Kind: "session", ID: "private-document-writer", Project: &private, Proven: true}
	approval := model.ArtifactApproval{By: &actor, RequestedBy: &actor}
	document := model.Artifact{Project: source, CreatedBy: actor, DeletedBy: &actor, Approval: &approval}

	lacksProject := core.WithHeldViewerForTest(t.Context(), model.Viewer{Sees: []string{source}})
	seesProject := core.WithHeldViewerForTest(t.Context(), model.Viewer{Sees: []string{source, private}})
	got := core.VisibleArtifactAttributionForTest(lacksProject, document)
	if got.DeletedBy == nil || got.Approval == nil || got.Approval.By == nil || got.Approval.RequestedBy == nil {
		t.Fatalf("projection lost the delete or approval record: %+v", got)
	}
	for _, visible := range []model.Actor{got.CreatedBy, *got.DeletedBy, *got.Approval.By, *got.Approval.RequestedBy} {
		if visible.ID == actor.ID || visible.Project != nil || visible.Kind != "system" {
			t.Errorf("the public reader received private attribution: %+v", visible)
		}
	}
	visible := core.VisibleArtifactAttributionForTest(seesProject, document)
	if !reflect.DeepEqual(visible, document) || document.CreatedBy.ID != actor.ID || document.DeletedBy.ID != actor.ID ||
		document.Approval.By.ID != actor.ID || document.Approval.RequestedBy.ID != actor.ID {
		t.Fatalf("projection changed the authorized response or stored attribution: %+v", visible)
	}
}

func TestOutsideTaskGrantRecoveryRefusesRejectedLocalInput(t *testing.T) {
	source := testserver.NewTaskWorkflowRig(t)
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	source.SetPlan(t, apitest.GraphTask("work"), apitest.GraphTask("outside", "work"),
		map[string]any{"id": "rejection", "role": "reviewer", "needs": []string{"work"}, "attests": []string{"work"}})
	team := uuid.NewString()
	work := source.Take(t, "work", team)
	worker := source.Worker(t, "session-outside-local-prerequisite")
	binding := source.Confirm(t, work, team, worker)
	result := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "report the same-issue prerequisite",
		source.Submit(t, work, binding, worker, report.Facts{Summary: "Produced the prerequisite", Commit: apitest.TaskWorkflowHead, Body: "{}"}),
		http.StatusOK))
	if result.ID == "" || result.Status != report.Accepted || !result.ForLaunch(source.Issue.Key, work, 1, worker.Token) {
		t.Fatalf("prerequisite report did not establish the original result: %+v", result)
	}
	release := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close the prerequisite's custody",
		source.Call(t, http.MethodPost, "/tasks/work/release/close", source.Daemon, map[string]string{"team_run": team, "attempt": work}),
		http.StatusOK))
	apitest.WantStatus(t, "release the prerequisite after proving its launch ended",
		source.Call(t, http.MethodPost, "/tasks/work/release/open", source.Daemon, map[string]any{
			"team_run": team, "release_id": release.ReleaseID,
			"ended": []workflowstore.LaunchEnd{{Attempt: work, Number: 1, BindingID: binding}},
		}), http.StatusOK)

	rejection := source.Take(t, "rejection", team)
	rejector := source.Worker(t, "session-outside-local-rejector")
	rejectionBinding := source.Confirm(t, rejection, team, rejector)
	held := testserver.TakeOutsideTaskForRecovery(t, source, "outside")
	before, beforeSlot := held.Read(t)
	prerequisite := apitest.TaskAttemptIn(t, *before.TaskWorkflow, work)
	attempt := apitest.TaskAttemptIn(t, *before.TaskWorkflow, held.Grant.Attempt)
	if prerequisite.Current || !prerequisite.PassStands || prerequisite.Delivered ||
		prerequisite.Report == nil || prerequisite.Report.ID != result.ID ||
		!slices.Equal(attempt.Inputs, []workflowstore.AttemptInput{{Attempt: work}}) || len(beforeSlot.DependencyInputs) != 0 {
		t.Fatalf("outside grant is not based on the retained local result: prerequisite=%+v, inputs=%+v, slot=%+v",
			prerequisite, attempt.Inputs, beforeSlot)
	}

	rejected := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "reject the released local prerequisite",
		source.Submit(t, rejection, rejectionBinding, rejector,
			report.Facts{Summary: "Rework the prerequisite", Commit: apitest.TaskWorkflowHead, Verdict: "fail", Body: "{}"}), http.StatusOK))
	if rejected.Status != report.Accepted || rejected.Verdict != "fail" || !rejected.ForLaunch(source.Issue.Key, rejection, 1, rejector.Token) {
		t.Fatalf("the source's reviewer did not reject the original input: %+v", rejected)
	}
	after, slot := held.Read(t)
	prerequisite = apitest.TaskAttemptIn(t, *after.TaskWorkflow, work)
	if prerequisite.PassStands || prerequisite.Report == nil || prerequisite.Report.ID != result.ID ||
		slot.LaunchReady || slot.ReadinessRevision <= beforeSlot.ReadinessRevision || len(slot.DependencyInputs) != 0 {
		t.Fatalf("rejecting the local prerequisite did not remove launch eligibility from the held grant: prerequisite=%+v, slot=%+v",
			prerequisite, slot)
	}
	apitest.WantStatus(t, "the bound launch can no longer receive work through its daemon", held.LaunchEligibility(t), http.StatusConflict)
	t.Run("exact-replay", func(t *testing.T) {
		held.RequireRefusal(t, held.Take)
	})
	t.Run("held-observation", func(t *testing.T) {
		held.RequireRefusal(t, held.Observation(slot.ReadinessRevision))
	})
}

func TestOutsideTaskGrantRecoveryRequiresSourceApproval(t *testing.T) {
	source := testserver.NewTaskWorkflowRig(t)
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	source.SetPlan(t, apitest.GraphTask("work"))
	apitest.PublishGatedSteps(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), []string{model.GatedStepSpec})
	apitest.WantStatus(t, "record the original source's required design", source.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{
		"design_gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": source.Issue.Document, "holds": true}},
	}), http.StatusOK)
	version := apitest.ApproveAdviceDocument(t, source.Handler, source.Issue.Document)
	held := testserver.TakeOutsideTaskForRecovery(t, source, "work")
	requireApproval := func(view legionkit.IssueWorkflowSnapshotForTest, want bool) {
		t.Helper()
		basis := view.Approval
		if !basis.Required || basis.Approved != want || len(basis.Cited) != 1 ||
			basis.Cited[0].ArtifactID != source.Issue.Document || basis.Cited[0].Version != version || basis.Cited[0].Approved != want {
			t.Fatalf("source %s approval = %+v, want approved=%t for %s version %d", source.Issue.Key, basis, want, source.Issue.Document, version)
		}
	}
	before, _ := held.Read(t)
	requireApproval(before, true)

	apitest.ReviewDocument(t, source.Handler, source.Issue.Document, "alice", "changes_requested", "The approved implementation scope must be revised.")
	after, slot := held.Read(t)
	requireApproval(after, false)
	attempt := apitest.TaskAttemptIn(t, *after.TaskWorkflow, held.Grant.Attempt)
	if len(attempt.Inputs) != 0 || len(slot.DependencyInputs) != 0 {
		t.Fatalf("withdrawing approval introduced a task prerequisite: attempt=%+v, slot=%+v", attempt, slot)
	}
	t.Run("exact-replay", func(t *testing.T) {
		held.RequireRefusal(t, held.Take)
	})
	t.Run("held-observation", func(t *testing.T) {
		held.RequireRefusal(t, held.Observation(slot.ReadinessRevision))
	})
}

func TestOutsideRetakeRespectsLiveCustodyAndUsesTheNewDependencyResult(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	prerequisite := testserver.NewDependencyPlanIssue(t, tour, "seed")
	producer := testserver.NewDependencyPlanIssue(t, tour, "work")
	source := testserver.NewDependencyPlanIssue(t, tour, "live", "reported", "retired")
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	taker, team := testserver.ActiveTaskTeam(t, tour)
	producerRun := uuid.NewString()
	publish := func(rig testserver.DependencyPlanIssue, task, run, session, commit string) string {
		t.Helper()
		slot := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, rig.TaskWorkflowRig).TaskWorkflow, task)
		if !slot.Ready {
			t.Fatalf("producer task %s is unready: %+v", task, slot)
		}
		body := apitest.TakeTaskBody(run, uuid.NewString(), slot.ReadinessRevision)
		body["dependency_inputs"] = slot.DependencyInputs
		grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the prerequisite task", rig.Call(t, http.MethodPost,
			"/tasks/"+testserver.SelectedDependencyTaskPath(t, rig, task)+"/take", rig.Daemon, body), http.StatusOK))
		worker := rig.Worker(t, session)
		binding := rig.Confirm(t, grant.Attempt, run, worker)
		apitest.WantStatus(t, "record the prerequisite result", rig.Submit(t, grant.Attempt, binding, worker,
			report.Facts{Summary: "Produced prerequisite", Commit: commit, Body: "{}"}), http.StatusOK)
		return grant.Attempt
	}
	previousInput := publish(producer, "work", producerRun, "session-original-input", apitest.TaskWorkflowHead)
	require := producer.Need("work")
	apitest.WantStatus(t, "select the tasks that consume the outside result", tour.Serve(source.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("live", require), apitest.GraphTask("reported", require), apitest.GraphTask("retired", require))), http.StatusOK)
	type heldTask struct {
		key, task, binding, attempt string
		worker                      testserver.TourCaller
		body                        map[string]any
	}
	held := make([]heldTask, 0, 3)
	read := func(task string) workflowstore.TaskSlot {
		t.Helper()
		return apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, source.TaskWorkflowRig).TaskWorkflow, task)
	}
	bodyFor := func(slot workflowstore.TaskSlot) map[string]any {
		body := apitest.OutsideTaskTakeBody(taker.Issue.Key, team, slot.ReadinessRevision, "acme/source", "implementer")
		body["dependency_inputs"] = slot.DependencyInputs
		return body
	}
	for _, task := range []string{"live", "reported", "retired"} {
		slot := read(task)
		if !slot.Ready || len(slot.DependencyInputs) != 1 || slot.DependencyInputs[0].Attempt != previousInput {
			t.Fatalf("%s did not see the original prerequisite: %+v", task, slot)
		}
		key := testserver.SelectedDependencyTaskPath(t, source, task)
		body := bodyFor(slot)
		grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the original outside task", source.Call(t,
			http.MethodPost, "/tasks/"+key+"/take", taker.Daemon, body), http.StatusOK))
		worker := taker.Worker(t, "session-original-"+task)
		binding := uuid.NewString()
		apitest.WantStatus(t, "confirm the outside launch", source.Call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1"+apitest.DurableReportBind, taker.Daemon,
			map[string]any{"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": source.LaunchRevision(t, grant.Attempt)}), http.StatusOK)
		if task == "reported" {
			apitest.WantStatus(t, "consume the original launch's result", source.Submit(t, grant.Attempt, binding, worker,
				report.Facts{Summary: "Used the original input", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
		}
		if task == "retired" {
			apitest.WantStatus(t, "record that the unreported worker's launch retired", source.Call(t, http.MethodDelete,
				"/runs/"+grant.Attempt+"/launches/1", taker.Daemon, nil), http.StatusOK)
		}
		held = append(held, heldTask{key: key, task: task, binding: binding, attempt: grant.Attempt, worker: worker, body: body})
	}

	publish(prerequisite, "seed", uuid.NewString(), "session-upstream-seed", apitest.TaskWorkflowHead)
	apitest.WantStatus(t, "change the producer's input without editing the consuming plan", tour.Serve(producer.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("work", prerequisite.Need("seed")))), http.StatusOK)
	nextInput := publish(producer, "work", producerRun, "session-new-input", strings.Repeat("2", 40))
	if nextInput == "" || nextInput == previousInput {
		t.Fatalf("the producer did not publish a replacement result: old %s, new %s", previousInput, nextInput)
	}

	for _, old := range held {
		slot := read(old.task)
		if slot.Attempt != old.attempt || slot.LaunchReady || len(slot.DependencyInputs) != 1 || slot.DependencyInputs[0].Attempt != nextInput {
			t.Fatalf("%s must keep its old grant and show the new input: %+v", old.task, slot)
		}
		path := "/tasks/" + old.key
		apitest.WantStatus(t, "refuse original request replay after its exact inputs change", source.Call(t,
			http.MethodPost, path+"/take", taker.Daemon, old.body), http.StatusConflict)
		observe := apitest.WithFields(bodyFor(slot), map[string]any{"held_attempt": old.attempt})
		apitest.WantStatus(t, "refuse observation as a usable grant after the input changes", source.Call(t,
			http.MethodPost, path+"/take", taker.Daemon, observe), http.StatusConflict)
		if old.task != "retired" {
			if slot.Ready {
				t.Fatalf("%s can retake while the original confirmed launch is unretired: %+v", old.task, slot)
			}
			apitest.WantStatus(t, "a new input does not displace a confirmed launch", source.Call(t,
				http.MethodPost, path+"/take", taker.Daemon, bodyFor(slot)), http.StatusConflict)
			closed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close the exact original grant", source.Call(t,
				http.MethodPost, path+"/release/close", taker.Daemon, map[string]string{"team_run": team, "attempt": old.attempt}), http.StatusOK))
			if closed.ReleaseID == "" || len(closed.Launches) != 1 || closed.Launches[0].Attempt != old.attempt || closed.Launches[0].Number != 1 {
				t.Fatalf("release did not census the original launch of %s: %+v", old.task, closed)
			}
			reopen := map[string]any{"team_run": team, "release_id": closed.ReleaseID, "ended": []workflowstore.LaunchEnd{}}
			apitest.WantStatus(t, "a missing launch proof cannot open the task", source.Call(t, http.MethodPost,
				path+"/release/open", taker.Daemon, reopen), http.StatusConflict)
			reopen["ended"] = []workflowstore.LaunchEnd{{Attempt: old.attempt, Number: 1, BindingID: old.binding}}
			apitest.WantStatus(t, "a binding cannot open an outside launch before its end is recorded", source.Call(t, http.MethodPost,
				path+"/release/open", taker.Daemon, reopen), http.StatusConflict)
			endedAt := time.Now()
			apitest.WantStatus(t, "record the original launch end", source.Call(t, http.MethodPut,
				"/runs/"+old.attempt+"/launches/1/execution", taker.Daemon,
				stoppedOutsideExecution(team, old.binding, old.worker.Token, endedAt)), http.StatusOK)
			apitest.WantStatus(t, "open after exact launch end proof", source.Call(t, http.MethodPost,
				path+"/release/open", taker.Daemon, reopen), http.StatusOK)
			open := read(old.task)
			if open.Attempt != "" || open.ReadinessRevision <= slot.ReadinessRevision {
				t.Fatalf("release did not open new readiness for %s: before %+v, after %+v", old.task, slot, open)
			}
			slot = open
		}
		if !slot.Ready || len(slot.DependencyInputs) != 1 || slot.DependencyInputs[0].Attempt != nextInput {
			t.Fatalf("%s is not ready with the replacement input: %+v", old.task, slot)
		}
		fresh := bodyFor(slot)
		next := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take with the replacement exact basis", source.Call(t,
			http.MethodPost, path+"/take", taker.Daemon, fresh), http.StatusOK))
		if next.Attempt == "" || next.Attempt == old.attempt || next.TeamRun != team {
			t.Fatalf("retake returned %+v for the old %s attempt %s", next, old.task, old.attempt)
		}
		replayed := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "replay the new exact request without minting another grant", source.Call(t,
			http.MethodPost, path+"/take", taker.Daemon, fresh), http.StatusOK))
		if replayed != next {
			t.Fatalf("retry changed grant from %+v to %+v", next, replayed)
		}
		apitest.WantStatus(t, "the old worker cannot receive work again", source.Call(t, http.MethodGet,
			"/runs/"+old.attempt+"/launches/1?task="+old.key, old.worker, nil), http.StatusConflict)
		view := *testserver.ReadDependencyWorkflow(t, source.TaskWorkflowRig).TaskWorkflow
		attempt := apitest.TaskAttemptIn(t, view, next.Attempt)
		if !attempt.Current || !apitest.TaskSlotIn(t, view, old.task).LaunchReady || attempt.Previous != old.attempt ||
			len(attempt.Definition.DependencyInputs) != 1 || attempt.Definition.DependencyInputs[0].Attempt != nextInput {
			t.Fatalf("new attempt does not bind the original task to the new result: %+v", attempt)
		}
		worker := taker.Worker(t, "session-replacement-"+old.task)
		binding := uuid.NewString()
		launch := "/runs/" + next.Attempt + "/launches/1"
		confirmation := map[string]any{"team_run": team, "session": worker.Token, "binding_id": binding,
			"readiness_revision": source.LaunchRevision(t, next.Attempt)}
		for range 2 {
			apitest.WantStatus(t, "confirm the same replacement launch", source.Call(t, http.MethodPut, launch+apitest.DurableReportBind, taker.Daemon, confirmation), http.StatusOK)
		}
		work := source.RequestFor(t, http.MethodGet, launch+"?task="+old.key, taker.Daemon, nil)
		work.Header.Set("X-Dispatch-Task-Session", worker.Token)
		work.Header.Set("X-Dispatch-Task-Team", team)
		work.Header.Set("X-Dispatch-Task-Binding", binding)
		apitest.WantStatus(t, "receive work for the new exact launch", source.Serve(work), http.StatusOK)
		receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept work on the replacement basis", source.Submit(t, next.Attempt, binding, worker,
			report.Facts{Summary: "Used the replacement input", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK))
		after := *testserver.ReadDependencyWorkflow(t, source.TaskWorkflowRig).TaskWorkflow
		replacement := apitest.TaskAttemptIn(t, after, next.Attempt)
		if receipt.Status != report.Accepted || !receipt.ForLaunch(source.Issue.Key, next.Attempt, 1, worker.Token) ||
			len(replacement.Launches) != 1 || replacement.Report == nil || replacement.Report.ID != receipt.ID {
			t.Fatalf("replacement did not retain a single authored launch receipt: %+v, %+v", receipt, replacement)
		}
		if old.task == "retired" {
			endedAt := time.Now()
			apitest.WantStatus(t, "record the successor's exact execution end", source.Call(t, http.MethodPut,
				launch+"/execution", taker.Daemon, stoppedOutsideExecution(team, binding, worker.Token, endedAt)), http.StatusOK)
			apitest.WantStatus(t, "retire the successor after its exact end", source.Call(t,
				http.MethodDelete, launch+"?cancel=true", taker.Daemon, nil), http.StatusOK)
			requireOutsidePredecessorEnd(t, source.TaskWorkflowRig, taker.Daemon, team, path, next.Attempt, old.attempt, old.binding)
		}
	}
	if got := testserver.ReadDependencyWorkflow(t, source.TaskWorkflowRig); len(got.Attempts) != 6 {
		t.Fatalf("expected exactly one replacement per original task, got %+v", got.Attempts)
	}
}

func TestOutsideLaunchPlacementDoesNotAuthorizeAnotherHolder(t *testing.T) {
	source := testserver.NewTaskWorkflowRig(t)
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	source.SetPlan(t, apitest.GraphTask("work"))
	held := testserver.TakeOutsideTaskForRecovery(t, source, "work")
	other, otherRun := testserver.ActiveTaskTeam(t, source.RouteTour)
	if other.Issue.Key == held.Taker.Issue.Key || otherRun == held.Grant.TeamRun {
		t.Fatal("the test did not create a second holder")
	}

	view, slot := held.Read(t)
	before := apitest.TaskAttemptIn(t, *view.TaskWorkflow, held.Grant.Attempt)
	launch := "/runs/" + held.Grant.Attempt + "/launches/1"
	binding := report.Binding{
		TeamRun: held.Grant.TeamRun, Session: held.Worker.Token, BindingID: held.Binding,
		ReadinessRevision: slot.ReadinessRevision, Repository: "acme/source",
	}
	apitest.WantStatus(t, "the source issue's daemon cannot confirm the executing team's launch",
		source.Call(t, http.MethodPut, launch, source.Daemon, binding), http.StatusForbidden)
	apitest.WantStatus(t, "an unrelated daemon cannot confirm the executing team's launch",
		source.Call(t, http.MethodPut, launch, other.Daemon, binding), http.StatusForbidden)
	confirm := func() report.Placement {
		t.Helper()
		answer := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the placed outside launch as its actual holder",
			source.Call(t, http.MethodPut, launch, held.Taker.Daemon, binding), http.StatusOK))
		if answer.Placement == nil || answer.Placement.Repository != binding.Repository ||
			answer.Placement.Workspace != "issue" || answer.Placement.PlaceKey != source.Issue.Key {
			t.Fatalf("confirmation returned a different placement: %+v", answer.Placement)
		}
		return *answer.Placement
	}
	placement := confirm()

	request := func(team string, daemon testserver.TourCaller) *httptest.ResponseRecorder {
		t.Helper()
		q := source.RequestFor(t, http.MethodGet, launch+"?task="+held.Grant.Task, daemon, nil)
		q.Header.Set("X-Dispatch-Task-Session", binding.Session)
		q.Header.Set("X-Dispatch-Task-Team", team)
		q.Header.Set("X-Dispatch-Task-Binding", binding.BindingID)
		return source.Serve(q)
	}
	apitest.WantStatus(t, "the same placed launch refuses a different holder run", request(otherRun, held.Taker.Daemon), http.StatusForbidden)
	apitest.WantStatus(t, "the other project's daemon cannot receive the same placed launch", request(held.Grant.TeamRun, other.Daemon), http.StatusForbidden)
	apitest.WantStatus(t, "the real holder can still receive the same placed launch", request(held.Grant.TeamRun, held.Taker.Daemon), http.StatusOK)

	wrong := binding
	wrong.TeamRun = otherRun
	apitest.WantStatus(t, "the same physical placement cannot confirm the wrong outside holder",
		source.Call(t, http.MethodPut, launch, held.Taker.Daemon, wrong), http.StatusConflict)
	wrong = binding
	wrong.Repository = "acme/other"
	apitest.WantStatus(t, "the right holder cannot confirm a different repository",
		source.Call(t, http.MethodPut, launch, held.Taker.Daemon, wrong), http.StatusConflict)

	after, _ := held.Read(t)
	if got := apitest.TaskAttemptIn(t, *after.TaskWorkflow, held.Grant.Attempt); len(after.Attempts) != len(view.Attempts) ||
		got.TeamRun != before.TeamRun || !reflect.DeepEqual(got.Launches, before.Launches) || !reflect.DeepEqual(confirm(), placement) {
		t.Fatal("a refused holder or placement changed the original attempt or launch")
	}
}
