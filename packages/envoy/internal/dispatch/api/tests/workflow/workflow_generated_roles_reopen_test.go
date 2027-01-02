//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type reopenMerge struct {
	task, head, landed string
	number             int
}

var (
	firstReopenMerge  = reopenMerge{"first", apitest.TaskWorkflowHead, strings.Repeat("a", 40), apitest.SettlementPull}
	secondReopenMerge = reopenMerge{"second", apitest.LifecycleNextHead, strings.Repeat("c", 40), apitest.SettlementPull + 1}
)

// reopenRig drives one issue through Dispatch's own routes: the daemon's plans, its workers' takes,
// confirmations and reports, and the issue's close and reopen. Only GitHub's view of a pull request
// is written into the store, as the other tests of protected delivery write it.
type reopenRig struct {
	testserver.TaskSettlementFixture
	close testserver.CloseRig
}

func newReopenRig(t *testing.T) reopenRig {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	rig.ServeTaskPullIdentity(apitest.SettlementRepo, secondReopenMerge.number)
	apitest.SeedExec(t, rig.Database, "the protected base of "+apitest.SettlementRepo, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
	r := reopenRig{
		TaskSettlementFixture: testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()},
		close: testserver.CloseRig{RouteTour: rig.RouteTour, Project: core.LegionProjectOfForTest(rig.Issue.Key),
			Issue: rig.Issue.Key, Daemon: rig.Daemon},
	}
	listAfterMergeCheck(t, r.TaskSettlementFixture)
	return r
}

// passCheck records the pass of the Verification's check at the merge m, which the close needs.
func (r reopenRig) passCheck(t *testing.T, m reopenMerge) {
	t.Helper()
	passAfterMerge(t, r.TaskSettlementFixture, "d1", m.landed)
}

// selectPlan selects the daemon's plan of generation, in which each task merges separately.
func (r reopenRig) selectPlan(t *testing.T, generation int, tasks ...string) {
	t.Helper()
	planned := make([]map[string]any, len(tasks))
	for i, task := range tasks {
		planned[i] = map[string]any{"id": task, "role": "implementer", "agent": "implement-" + task, "merges": true}
	}
	apitest.WantStatus(t, fmt.Sprintf("select the plan of generation %d", generation),
		r.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), r.Daemon, map[string]any{
			"source": "default", "generation": generation, "tasks": planned,
		}), http.StatusOK)
}

// deliver has the task's worker report its pull request, then records GitHub's merge of that pull
// request into the protected base.
func (r reopenRig) deliver(t *testing.T, m reopenMerge) string {
	t.Helper()
	apitest.WriteHead(t, r.Database, apitest.SettlementRepo, m.number, m.head, "open", r.Issue.Key)
	apitest.VerifyFixturePullRepository(t, r.Database, apitest.SettlementRepo, m.number)
	apitest.SeedExec(t, r.Database, "the complete attribution of the pull request", `update pull_request_heads
		set attribution_complete = true where repo = $1 and number = $2 and issue_key = $3`,
		apitest.SettlementRepo, m.number, r.Issue.Key)
	attempt := r.Take(t, m.task, r.Team)
	worker := r.Worker(t, "session-reopen-"+m.task)
	r.ReportFor(t, attempt, r.Confirm(t, attempt, r.Team, worker), worker, report.Facts{
		Summary: "Work published", Body: "{}", Commit: m.head,
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: m.number},
	})
	apitest.WriteKnownMergeOnBase(t, r.Database, apitest.SettlementRepo, m.number, m.head, r.Issue.Key, "main", m.landed)
	apitest.VerifyFixturePullRepository(t, r.Database, apitest.SettlementRepo, m.number)
	if !apitest.TaskAttemptIn(t, r.Workflow(t), attempt).Delivered {
		t.Fatalf("the protected merge of %s did not deliver its attempt %s", m.task, attempt)
	}
	return attempt
}

// offered returns the retro slots that the workflow offers for this merge.
func (r reopenRig) offered(t *testing.T, serves string) []workflowstore.TaskSlot {
	t.Helper()
	var offered []workflowstore.TaskSlot
	for _, slot := range r.Workflow(t).Tasks {
		if slot.Serves != nil && *slot.Serves == serves && slot.Role == "retro" &&
			(slot.Ready || slot.LaunchReady) {
			offered = append(offered, slot)
		}
	}
	return offered
}

type reopenRun struct {
	slot             workflowstore.TaskSlot
	attempt, binding string
	worker           testserver.TourCaller
}

func (r reopenRig) take(t *testing.T, slot workflowstore.TaskSlot) reopenRun {
	t.Helper()
	return reopenRun{slot: slot, attempt: testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, slot),
		worker: r.Worker(t, "session-reopen-"+uuid.NewString())}
}

func (r reopenRig) launch(t *testing.T, run reopenRun) reopenRun {
	t.Helper()
	run.binding = r.Confirm(t, run.attempt, r.Team, run.worker)
	return run
}

// report records the run's passing report through the report route.
func (r reopenRig) report(t *testing.T, run reopenRun) {
	t.Helper()
	r.ReportFor(t, run.attempt, run.binding, run.worker, report.Facts{Summary: "Retrospective of the delivered merge"})
}

func (r reopenRig) requireOneRetro(t *testing.T, serves string, generation int) workflowstore.TaskSlot {
	t.Helper()
	offered := r.offered(t, serves)
	if len(offered) != 1 || !offered[0].Ready || offered[0].Key != generatedRetroKey(generation, serves) {
		t.Fatalf("the protected merge of %s is offered %+v, want its single retrospective", serves, offered)
	}
	return offered[0]
}

// requireTakeRefused checks that Dispatch refuses a take of the generated slot key at the slot's
// own readiness revision. The slot is read from the store, because the workflow snapshot leaves out
// an untaken generated slot that is not ready.
func (r reopenRig) requireTakeRefused(t *testing.T, key string) {
	t.Helper()
	stored, err := workflowstore.ReadTaskWorkflow(t.Context(), r.Database.Pool, r.Issue.Key)
	if err != nil {
		t.Fatalf("read the task workflow of %s: %v", r.Issue.Key, err)
	}
	slot := stored.Slot(key)
	if slot == nil {
		t.Fatalf("the plan holds no slot %s, so a refused take of it proves nothing", key)
	}
	apitest.WantStatus(t, "refuse a second run of the merge's "+key, r.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(key)+"/take",
		r.Daemon, apitest.TakeTaskBody(r.Team, uuid.NewString(), slot.ReadinessRevision)), http.StatusConflict)
}

func (r reopenRig) requireClosed(t *testing.T) {
	t.Helper()
	testserver.WantClosed(t, r.close.Close(t, r.close.Daemon, uuid.NewString(), r.close.Revision(t)), core.CloseOutcomeClosedForTest)
}

func (r reopenRig) reopen(t *testing.T, generation int, tasks ...string) {
	t.Helper()
	apitest.SetIssueStatus(t, r.Handler, r.Issue.Key, "todo")
	r.selectPlan(t, generation, tasks...)
	apitest.SetIssueStatus(t, r.Handler, r.Issue.Key, "in_progress")
}

func generatedRetroKey(generation int, serves string) string {
	return fmt.Sprintf("generated/retro/%d/%s", generation, serves)
}

func TestAReopenOffersNoSecondRetroForAMergeThatHasOne(t *testing.T) {
	r := newReopenRig(t)
	r.selectPlan(t, 1, "first")
	r.deliver(t, firstReopenMerge)
	firstKey := apitest.TaskSlotIn(t, r.Workflow(t), "first").Key
	r.report(t, r.launch(t, r.take(t, r.requireOneRetro(t, firstKey, 1))))
	if offered := r.offered(t, firstKey); len(offered) != 0 {
		t.Fatalf("the finished retro of first is still offered: %+v", offered)
	}
	r.passCheck(t, firstReopenMerge)
	r.requireClosed(t)

	r.reopen(t, 2, "first", "second")
	if offered := r.offered(t, firstKey); len(offered) != 0 {
		t.Fatalf("after the reopen Dispatch offers %+v for the merge whose retro reported", offered)
	}
	r.requireTakeRefused(t, generatedRetroKey(2, firstKey))
	if second := apitest.TaskSlotIn(t, r.Workflow(t), "second"); !second.Ready {
		t.Fatalf("the reopen did not start the requested task: %+v", second)
	}

	r.deliver(t, secondReopenMerge)
	apitest.SeedExec(t, r.Database, "the second protected merge contains the first", `insert into commit_holds
		(repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $3, true, now())`,
		apitest.SettlementRepo, secondReopenMerge.landed, firstReopenMerge.landed)
	secondKey := apitest.TaskSlotIn(t, r.Workflow(t), "second").Key
	secondRetro := r.requireOneRetro(t, secondKey, 2)
	if offered := r.offered(t, firstKey); len(offered) != 0 {
		t.Fatalf("the merge of second brought back the duties of first's merge: %+v", offered)
	}
	r.report(t, r.launch(t, r.take(t, secondRetro)))
	r.passCheck(t, secondReopenMerge)
	r.requireClosed(t)
}

func TestARetroStartedBeforeAReopenStaysTheMergesOneRun(t *testing.T) {
	r := newReopenRig(t)
	r.selectPlan(t, 1, "first")
	r.deliver(t, firstReopenMerge)
	firstKey := apitest.TaskSlotIn(t, r.Workflow(t), "first").Key
	retro := r.launch(t, r.take(t, r.requireOneRetro(t, firstKey, 1)))
	r.passCheck(t, firstReopenMerge)
	r.close.PatchDone(t, r.Issue.Key)

	r.reopen(t, 2, "first")
	r.requireTakeRefused(t, generatedRetroKey(2, firstKey))
	for _, slot := range r.offered(t, firstKey) {
		if slot.Ready || slot.Key != retro.slot.Key {
			t.Fatalf("after the reopen Dispatch offers %+v, want only the retro taken before it", slot)
		}
	}
	r.report(t, retro)
	if offered := r.offered(t, firstKey); len(offered) != 0 {
		t.Fatalf("the retro taken before the reopen reported, and Dispatch still offers %+v", offered)
	}
	r.requireTakeRefused(t, generatedRetroKey(2, firstKey))
	r.requireClosed(t)
}

func TestNewWorkUsesOnlyTheFreshReviewAtTheSameRevision(t *testing.T) {
	t.Parallel()
	r := newReopenRig(t)
	delivery := firstReopenMerge
	work := map[string]any{"id": delivery.task, "role": "implementer", "merges": true}
	review := map[string]any{"id": "review", "role": "reviewer", "attests": []string{delivery.task}, "merges": false}
	selectPlan := func(generation int, tasks []map[string]any, cancellations ...report.PlanTaskCancellation) {
		t.Helper()
		apitest.WantStatus(t, "select the next plan of the issue", r.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), r.Daemon, map[string]any{
			"source": "default", "generation": generation, "tasks": tasks, "cancellations": cancellations,
		}), http.StatusOK)
	}
	selectPlan(1, []map[string]any{work, review})
	openNextChangePulls(t, r.TaskSettlementFixture, nextChangeWork{head: delivery.head, pull: delivery.number})
	producer := r.Take(t, delivery.task, r.Team)
	writer := r.Worker(t, "session-first-writer")
	r.ReportFor(t, producer, r.ConfirmAt(t, producer, writer, delivery.head), writer, report.Facts{
		Summary: "Published the first change", Commit: delivery.head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: delivery.number},
	})
	old := r.Take(t, "review", r.Team)
	oldReviewer := r.Worker(t, "session-first-reviewer")
	oldBinding := r.ConfirmAt(t, old, oldReviewer, delivery.head)
	oldReport := r.ReportReview(t, old, oldBinding, oldReviewer, "pass")
	initial := r.Workflow(t)
	oldSlot := apitest.TaskSlotIn(t, initial, "review")
	if a := apitest.TaskAttemptIn(t, initial, old); !a.Current || !a.PassStands || a.Report == nil ||
		a.Report.ID != oldReport.ID || a.Report.Commit != delivery.head {
		t.Fatalf("first change did not record the review's current pass: %+v", a)
	}
	nextChangeWork{head: delivery.head, merge: delivery.landed, pull: delivery.number}.merged(t, r.TaskSettlementFixture)
	r.passCheck(t, delivery)
	r.requireClosed(t)

	reopened := apitest.ChangeIssue(t, r.Handler, r.Issue.Key, map[string]string{"status": "todo"}, "alice")
	if reopened.Status != "todo" || !r.Workflow(t).Open {
		t.Fatalf("the person's new-work request did not reopen the issue: status %q", reopened.Status)
	}
	selectPlan(2, []map[string]any{work}, report.PlanTaskCancellation{Task: "review", Reason: "The new work needs its own review."})
	apitest.WantStatus(t, "record the first reviewer's exact launch end", r.Call(t, http.MethodPut,
		"/runs/"+old+"/launches/1/execution", r.Daemon, report.LaunchExecution{
			TeamRun: r.Team, BindingID: oldBinding, EndedAt: new(time.Now().UTC()),
		}), http.StatusOK)
	consumer := map[string]any{"id": "next", "role": "reviewer", "needs": []string{"review"}}
	selectPlan(2, []map[string]any{work, review, consumer})
	apitest.SetIssueStatus(t, r.Handler, r.Issue.Key, "in_progress")
	fresh := r.Take(t, "review", r.Team)
	freshReviewer := r.Worker(t, "session-next-reviewer")
	freshBinding := r.ConfirmAt(t, fresh, freshReviewer, delivery.head)
	before := r.Workflow(t)
	earlier, pending := apitest.TaskAttemptIn(t, before, old), apitest.TaskAttemptIn(t, before, fresh)
	if earlier.Current || earlier.PassStands || earlier.Report == nil || earlier.Report.ID != oldReport.ID ||
		earlier.LatestLaunch() == nil || !earlier.LatestLaunch().Retired ||
		!pending.Current || pending.Previous != old || pending.TaskKey != oldSlot.Key || pending.Report != nil ||
		apitest.TaskSlotIn(t, before, "next").Ready {
		t.Fatalf("the old report must not release the new work: old %+v, fresh %+v", earlier, pending)
	}
	freshReport := r.ReportReview(t, fresh, freshBinding, freshReviewer, "pass")
	after := r.Workflow(t)
	active, history := apitest.TaskAttemptIn(t, after, fresh), apitest.TaskAttemptIn(t, after, old)
	if fresh == old || active.Report == nil || active.Report.Commit != delivery.head || active.Report.ID != freshReport.ID ||
		!active.Current || !active.PassStands || history.Current || history.PassStands || history.Report == nil ||
		history.Report.Commit != delivery.head || history.Report.ID != oldReport.ID || apitest.TaskSlotIn(t, after, "review").Attempt != fresh {
		t.Fatalf("the new pass must stand at the unchanged revision without reviving the old one: old %+v, fresh %+v", history, active)
	}
	next := r.Take(t, "next", r.Team)
	if inputs := apitest.TaskAttemptIn(t, r.Workflow(t), next).Inputs; len(inputs) != 1 || inputs[0].Attempt != fresh {
		t.Fatalf("the next task consumed %+v, want the fresh review %s alone", inputs, fresh)
	}
	t.Logf("same revision %s: old attempt %s receipt %s no longer stands; fresh attempt %s receipt %s passed and unlocked %s",
		delivery.head, old, oldReport.ID, fresh, freshReport.ID, next)
}

func TestAPlanEditKeepsItsInputCheckAndRetainedWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, role                          string
		reopen, heldMerge, addMerge, refuse bool
	}{
		{name: "reopen with the original reviewer", role: "reviewer", reopen: true},
		{name: "review the open input pull without claiming it", role: "reviewer"},
		{name: "retain a tester that reports its input pull", role: "tester"},
		{name: "retain an existing merge declaration", role: "reviewer", heldMerge: true},
		{name: "reopen with an explicit merge duty for the delivered pull", role: "reviewer", reopen: true, addMerge: true},
		{name: "refuse a new merge binding for the open pull", role: "reviewer", addMerge: true, refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newReopenRig(t)
			source := nextChangeWork{head: firstReopenMerge.head, pull: firstReopenMerge.number, merge: firstReopenMerge.landed}
			openNextChangePulls(t, r.TaskSettlementFixture, source)
			read := func() *workflowstore.TaskWorkflow {
				t.Helper()
				w, err := workflowstore.ReadTaskWorkflow(t.Context(), r.Database.Pool, r.Issue.Key)
				if err != nil {
					t.Fatalf("read the issue's workflow: %v", err)
				}
				return w
			}
			document := testserver.CreateIssueDocument(t, r.Handler, r.Issue.Key, "plan.md",
				":::plan_task{#work}\nImplement the change.\n:::\n\n:::plan_task{#check}\nCheck the change.\n:::\n")
			work := map[string]any{"id": "work", "role": "implementer", "merges": true}
			check := map[string]any{"id": "check", "role": tc.role, "needs": []string{"work"}, "attests": []string{"work"},
				"repository": apitest.SettlementRepo, "pull_request": source.pull}
			if tc.heldMerge {
				check["merges"] = true
			}
			selectVersion := func(version, wantStatus int, tasks ...map[string]any) {
				t.Helper()
				testserver.AwaitSettled(t, r.Database, document.ID)
				planID := uuid.NewString()
				response := r.Call(t, http.MethodPut, "/plans/"+planID, r.Daemon, map[string]any{
					"source": "owner", "generation": version, "artifact_id": document.ID, "version": version, "tasks": tasks,
				})
				apitest.WantStatus(t, fmt.Sprintf("select the authored plan version %d", version), response, wantStatus)
				selected, err := workflowstore.NewestPlan(t.Context(), r.Database.Pool, r.Issue.Key)
				if err != nil || selected == nil {
					t.Fatalf("read the selected plan: %+v, %v", selected, err)
				}
				if wantStatus == http.StatusOK {
					if selected.ID != planID || selected.Generation != int64(version) || selected.Document == nil || selected.Document.Version != version {
						t.Fatalf("plan version %d was not selected: %+v", version, selected)
					}
				} else {
					apitest.RequireRefused(t, response, http.StatusBadRequest, "PLAN_INPUT")
					reason := workflowstore.DuplicateTaskPullBindingReason("work", "check", apitest.SettlementRepo, source.pull)
					if !strings.Contains(response.Body.String(), reason) || selected.Generation != 1 {
						t.Fatalf("the duplicate refusal did not preserve the prior plan: %s, selected %+v", response.Body, selected)
					}
				}
			}
			selectVersion(1, http.StatusOK, work, check)
			implementation := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "work"))
			implementer := r.Worker(t, "session-reopen-work")
			receipt := r.ReportFor(t, implementation, r.ConfirmAt(t, implementation, implementer, source.head), implementer, source.published("Published the work"))
			checked := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "check"))
			worker := r.Worker(t, "session-reopen-check")
			binding := r.ConfirmAt(t, checked, worker, source.head)
			facts := report.Facts{Summary: "Checked the work", Commit: source.head, Verdict: "pass", Body: "{}"}
			if tc.role == "tester" {
				facts.PullRequest = &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: source.pull}
			}
			checkReport := r.ReportFor(t, checked, binding, worker, facts)
			if tc.role == "tester" && (checkReport.PullRequest == nil ||
				checkReport.PullRequest.Repository != apitest.SettlementRepo || checkReport.PullRequest.Number != source.pull) {
				t.Fatalf("the tester's receipt did not name the input pull: %+v", checkReport)
			}
			if tc.reopen {
				workKey := apitest.TaskSlotIn(t, r.Workflow(t), "work").Key
				retro := r.launch(t, r.take(t, r.requireOneRetro(t, workKey, 1)))
				source.merged(t, r.TaskSettlementFixture)
				r.passCheck(t, firstReopenMerge)
				r.requireClosed(t)
				retrospective := apitest.TaskAttemptIn(t, *read(), retro.attempt)
				launch := retrospective.LatestLaunch()
				if launch == nil || launch.Session != retro.worker.Token || launch.Placement == nil ||
					launch.Retired || launch.EndedAt != nil || launch.ScopeEndedAt != nil {
					t.Fatalf("the retrospective's confirmed launch did not survive verified close: %+v", launch)
				}
				apitest.SetIssueStatus(t, r.Handler, r.Issue.Key, "todo")
				before := read()
				if !before.Open || before.Status != "todo" || !before.Attempt(implementation).Delivered ||
					before.Attempt(retro.attempt).Report != nil {
					t.Fatal("want delivered work and a running retrospective at the reopen")
				}
			}
			if tc.addMerge {
				check["merges"] = true
			}

			apitest.EditToVersion(t, r.Handler, document.ID, 2, map[string]any{
				"op": "insert", "after": "end", "markdown": ":::plan_task{#next}\nMake the next change.\n:::\n",
			})
			want := http.StatusOK
			if tc.refuse {
				want = http.StatusBadRequest
			}
			before := read()
			selectVersion(2, want, work, check, map[string]any{"id": "next", "role": "implementer", "merges": false})
			if tc.refuse {
				if after := read(); !workflowstore.SameSelectedTaskPlan(before.Plan, after.Plan) || before.Revision != after.Revision {
					t.Fatal("the refused plan changed the selected workflow")
				}
				return
			}
			after := read()
			workSlot := apitest.TaskSlotIn(t, *after, "work")
			retained := after.TaskResultAttempt(&workSlot)
			if retained == nil || retained.Delivered != tc.reopen || retained.Report == nil ||
				retained.Report.ID != receipt.ID || !retained.Report.Facts.SameAs(receipt.Facts) {
				t.Fatalf("plan version 2 did not retain the work report: %+v", retained)
			}
			checkSlot := apitest.TaskSlotIn(t, *after, "check")
			if retained := after.TaskResultAttempt(&checkSlot); retained == nil || retained.Report == nil ||
				retained.Report.ID != checkReport.ID || !retained.Report.Facts.SameAs(checkReport.Facts) {
				t.Fatalf("plan version 2 did not retain the check report: %+v", retained)
			}
			if tc.reopen {
				testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, *after, "next"))
			}
		})
	}
}
