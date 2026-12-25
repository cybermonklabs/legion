package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestCompletedTaskReleaseKeepsItsStandingResult(t *testing.T) {
	tour := newRouteTour(t)
	producer := newDependencyPlanIssue(t, tour, "work", "check")
	consumer := newDependencyPlanIssue(t, tour, "waiting")
	checkTask := graphTask("check")
	checkTask["role"], checkTask["attests"] = "reviewer", []string{"work"}
	wantStatus(t, "select the source and its attester", tour.serve(producer.selection(t, uuid.NewString(), 2,
		graphTask("work"), checkTask)), http.StatusOK)
	wantStatus(t, "select the qualified prerequisite", tour.serve(consumer.selection(t, uuid.NewString(), 2,
		graphTask("waiting", producer.need("work")))), http.StatusOK)
	key := selectedDependencyTaskPath(t, producer, "work")
	team := uuid.NewString()
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the prerequisite",
		producer.call(t, http.MethodPost, "/tasks/"+key+"/take", producer.daemon,
			takeTaskBody(team, uuid.NewString(), producer.revision(t, "work"))), http.StatusOK))
	worker := producer.worker(t, "session-completed-prerequisite")
	binding := producer.confirm(t, grant.Attempt, team, worker)
	receipt := decodeBody[report.Receipt](t, wantStatus(t, "accept the original result", producer.submit(t, grant.Attempt, binding, worker,
		report.Facts{Summary: "Completed prerequisite", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK))
	if receipt.ID == "" || receipt.Status != report.Accepted {
		t.Fatalf("original receipt = %+v", receipt)
	}
	reviewerKey := selectedDependencyTaskPath(t, producer, "check")
	review := decodeBody[taskTakeResult](t, wantStatus(t, "take the current attester",
		producer.call(t, http.MethodPost, "/tasks/"+reviewerKey+"/take", producer.daemon,
			takeTaskBody(team, uuid.NewString(), producer.revision(t, "check"))), http.StatusOK))
	reviewer := producer.worker(t, "session-review-retained-result")
	reviewBinding := producer.confirm(t, review.Attempt, team, reviewer)
	check := func(held bool) {
		t.Helper()
		source := readDependencyWorkflow(t, producer.taskWorkflowRig)
		slot := taskSlotIn(t, *source.TaskWorkflow, "work")
		attempt := taskAttemptIn(t, *source.TaskWorkflow, grant.Attempt)
		if slot.Ready || !attempt.PassStands || attempt.Report == nil || attempt.Report.ID != receipt.ID {
			t.Errorf("original standing result changed: slot = %+v, attempt = %+v", slot, attempt)
		}
		if held && (slot.Attempt != grant.Attempt || slot.TeamRun != team) ||
			!held && (slot.Attempt != "" || slot.TeamRun != "" || attempt.Current) {
			t.Errorf("slot custody after release state %t: slot = %+v, attempt = %+v", held, slot, attempt)
		}
		dependent := taskSlotIn(t, *readDependencyWorkflow(t, consumer.taskWorkflowRig).TaskWorkflow, "waiting")
		if !dependent.Ready || len(dependent.DependencyInputs) != 1 || dependent.DependencyInputs[0].Issue != producer.issue.Key ||
			dependent.DependencyInputs[0].Attempt != grant.Attempt || dependent.DependencyInputs[0].Revision != taskWorkflowHead {
			t.Errorf("dependent lost the original result: %+v", dependent)
		}
	}
	check(true)
	path := "/tasks/" + key
	release := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "close the completed worker's grant", producer.call(t, http.MethodPost,
		path+"/release/close", producer.daemon, map[string]string{"team_run": team, "attempt": grant.Attempt}), http.StatusOK))
	if release.ReleaseID == "" || release.ClosedAt == nil || len(release.Launches) != 1 ||
		release.Launches[0] != (workflowstore.LaunchEnd{Attempt: grant.Attempt, Number: 1}) {
		t.Fatalf("release did not name the original launch: %+v", release)
	}
	check(true)
	wantStatus(t, "release after the exact original process ends", producer.call(t, http.MethodPost, path+"/release/open", producer.daemon,
		map[string]any{"team_run": team, "release_id": release.ReleaseID,
			"ended": []workflowstore.LaunchEnd{{Attempt: grant.Attempt, Number: 1}}}), http.StatusOK)
	check(false)
	wantStatus(t, "do not start a replacement of completed work", producer.call(t, http.MethodPost, path+"/take", producer.daemon,
		takeTaskBody(uuid.NewString(), uuid.NewString(), producer.revision(t, "work"))), http.StatusConflict)
	wantStatus(t, "the current attester can invalidate the released unmerged result", producer.submit(t, review.Attempt, reviewBinding,
		reviewer, report.Facts{Summary: "The original result needs correction", Commit: taskWorkflowHead, Verdict: "fail", Body: "{}"}), http.StatusOK)
	dependent := taskSlotIn(t, *readDependencyWorkflow(t, consumer.taskWorkflowRig).TaskWorkflow, "waiting")
	if dependent.Ready || len(dependent.DependencyInputs) != 0 {
		t.Fatalf("the dependent still used the failed result: %+v", dependent)
	}
	after := readDependencyWorkflow(t, producer.taskWorkflowRig)
	if result := taskAttemptIn(t, *after.TaskWorkflow, grant.Attempt); result.PassStands || result.Report == nil || result.Report.ID != receipt.ID {
		t.Fatalf("the failure must stop the result standing and retain its original receipt: %+v", result)
	}
	if slot := taskSlotIn(t, *after.TaskWorkflow, "work"); !slot.Ready || slot.Attempt != "" || slot.TeamRun != "" {
		t.Fatalf("the failed result should be takeable without reviving the released grant: %+v", slot)
	}
}

func TestRetiredTaskFailureStaysHistorical(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("late"), reviewOfJoin("current"))
	join := f.take(t, "join", f.team)
	f.reportJoin(t, join, taskWorkflowHead, taskWorkflowHead)
	late := f.take(t, "late", f.team)
	current := f.take(t, "current", f.team)
	lateWorker := f.worker(t, "session-late-reviewer")
	currentWorker := f.worker(t, "session-current-reviewer")
	lateBinding := f.confirmAt(t, late, lateWorker, taskWorkflowHead)
	currentBinding := f.confirmAt(t, current, currentWorker, taskWorkflowHead)
	wantStatus(t, "retire only the earlier review launch", f.call(t, http.MethodDelete,
		"/runs/"+late+"/launches/1?cancel=true", f.daemon, nil), http.StatusOK)
	merge := strings.Repeat("c", 40)
	seedExec(t, f.database, "record the repository's protected base", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, settlementRepo, merge)
	now := time.Now().UTC()
	if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, nil, delivery.PullRequestHead{
		Repo: settlementRepo, Number: settlementPull, HeadSHA: taskWorkflowHead, HeadRef: "legion/review-source",
		VerifiedHeadRepository: settlementRepo, BaseRef: "main", State: "merged", MergeCommitSHA: merge,
		IssueKey: &f.issue.Key, AttributionComplete: true, AttributionSource: "title",
		EventAt: &now, CheckedAt: &now, MergedAt: &now,
	}); err != nil {
		t.Fatal(err)
	}
	if attempt := taskAttemptIn(t, f.workflow(t), join); !attempt.Delivered {
		t.Fatalf("protected source result did not establish the test precondition: %+v", attempt)
	}
	facts := report.Facts{Summary: "Found a defect after merge", Commit: taskWorkflowHead, Verdict: "fail", Body: "{}"}
	retired := decodeBody[report.Receipt](t, wantStatus(t, "retain the retired review as history",
		f.submit(t, late, lateBinding, lateWorker, facts), http.StatusOK))
	if retired.ID == "" || retired.Status != report.Historical {
		t.Fatalf("retired receipt = %+v", retired)
	}
	if got := f.workflow(t).Defects; len(got) != 0 {
		t.Errorf("historical receipt %s changed current defects: %+v", retired.ID, got)
	}
	accepted := f.reportFor(t, current, currentBinding, currentWorker, facts)
	if got := f.workflow(t).Defects; len(got) != 1 || got[0].Attempt != join || got[0].Receipt != accepted.ID {
		t.Fatalf("current review must record its defect against the delivered attempt %s: %+v", join, got)
	}
}

func TestTaskFirstDeliveryRefusesStaleInputsButBoundNoticeRemainsEligible(t *testing.T) {
	tour := newRouteTour(t)
	producer := newDependencyPlanIssue(t, tour, "work", "spare")
	consumer := newDependencyPlanIssue(t, tour, "waiting")
	wantStatus(t, "select the consumer with a foreign prerequisite", tour.serve(consumer.selection(t, uuid.NewString(), 2,
		graphTask("waiting", producer.need("work")))), http.StatusOK)
	team := uuid.NewString()
	producerKey := selectedDependencyTaskPath(t, producer, "work")
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the producer's task", producer.call(t, http.MethodPost,
		"/tasks/"+producerKey+"/take", producer.daemon, takeTaskBody(team, uuid.NewString(), producer.revision(t, "work"))), http.StatusOK))
	producerWorker := producer.worker(t, "session-delivery-prerequisite")
	binding := producer.confirm(t, grant.Attempt, team, producerWorker)
	wantStatus(t, "report the prerequisite", producer.submit(t, grant.Attempt, binding, producerWorker,
		report.Facts{Summary: "Produced input", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK)
	waiting := taskSlotIn(t, *readDependencyWorkflow(t, consumer.taskWorkflowRig).TaskWorkflow, "waiting")
	if !waiting.Ready || len(waiting.DependencyInputs) != 1 || waiting.DependencyInputs[0].Attempt != grant.Attempt {
		t.Fatalf("the eligible consumer has the wrong input: %+v", waiting)
	}
	body := takeTaskBody(team, uuid.NewString(), waiting.ReadinessRevision)
	body["dependency_inputs"] = waiting.DependencyInputs
	waiterKey := selectedDependencyTaskPath(t, consumer, "waiting")
	dependent := decodeBody[taskTakeResult](t, wantStatus(t, "take the confirmed consumer's task", consumer.call(t, http.MethodPost,
		"/tasks/"+waiterKey+"/take", consumer.daemon, body), http.StatusOK))
	worker := consumer.worker(t, "session-stale-first-work")
	binding = consumer.confirm(t, dependent.Attempt, team, worker)
	path := "/runs/" + dependent.Attempt + "/launches/1?task=" + waiterKey
	forward := func(want int) {
		t.Helper()
		request := consumer.requestFor(t, http.MethodGet, path, consumer.daemon, nil)
		request.Header.Set("X-Dispatch-Task-Session", worker.Token)
		request.Header.Set("X-Dispatch-Task-Team", team)
		request.Header.Set("X-Dispatch-Task-Binding", binding)
		wantStatus(t, "authorize the pending task delivery through the daemon", consumer.serve(request), want)
	}
	forward(http.StatusOK)
	wantStatus(t, "remove the original prerequisite after confirmation and before work receipt", tour.serve(producer.selection(t,
		uuid.NewString(), 2, graphTask("spare"))), http.StatusOK)
	consumer.requireLaunchReady(t, dependent.Attempt, false)
	forward(http.StatusConflict)
	wantStatus(t, "the exact bound worker can receive a notice about the change",
		consumer.call(t, http.MethodGet, path, worker, nil), http.StatusOK)
}

func TestPublicTaskSnapshotConcealsPrivateTaker(t *testing.T) {
	source := newTaskWorkflowRig(t)
	source.setPlan(t, graphTask("work"))
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	taker, team := activeTaskTeam(t, source.routeTour)
	takerProject := legionProjectOf(taker.issue.Key)
	seedExec(t, source.database, "make the executing project private", `update projects set visibility = 'private' where key = $1`, takerProject)
	outsider := source.project(t)
	outsiderDaemon := outageByItsDaemon(t, source.routeTour, outsider, nil).As
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "the private team takes the original public task", source.call(t, http.MethodPost,
		"/tasks/work/take", taker.daemon, outsideTaskTakeBody(taker.issue.Key, team, source.revision(t, "work"), "acme/source", "implementer")), http.StatusOK))
	for _, tc := range []struct {
		name   string
		caller tourCaller
		sees   bool
	}{{"unrelated daemon", outsiderDaemon, false}, {"source daemon", source.daemon, true}, {"taking daemon", taker.daemon, true}} {
		t.Run(tc.name, func(t *testing.T) {
			response := wantStatus(t, "read the public source's workflow", source.call(t, http.MethodGet, "/workflow", tc.caller, nil), http.StatusOK)
			view := decodeBody[issueWorkflowSnapshot](t, response)
			if view.Issue != source.issue.Key || len(view.Attempts) != 1 || view.Attempts[0].ID != grant.Attempt ||
				taskSlotIn(t, *view.TaskWorkflow, "work").Attempt != grant.Attempt {
				t.Fatalf("workflow lost the original held attempt: %+v", view)
			}
			got := view.Attempts[0]
			if tc.sees {
				if got.TeamIssue != taker.issue.Key || got.TeamProject != takerProject {
					t.Fatalf("authorized view lost custody identity: %+v", got)
				}
			} else if got.TeamIssue != "" || got.TeamProject != "" || strings.Contains(response.Body.String(), taker.issue.Key) ||
				strings.Contains(response.Body.String(), takerProject) {
				t.Fatalf("public source disclosed private custody identity: %s", response.Body.String())
			}
		})
	}
	worker := taker.worker(t, "session-private-executing-worker")
	launch := "/runs/" + grant.Attempt + "/launches/1"
	wantStatus(t, "the taking daemon still confirms the exact source attempt", source.call(t, http.MethodPut, launch, taker.daemon,
		map[string]any{"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(),
			"readiness_revision": source.launchRevision(t, grant.Attempt)}), http.StatusOK)
}
