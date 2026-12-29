package api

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
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestCompletedTaskReleaseKeepsItsStandingResult(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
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
			"ended": []workflowstore.LaunchEnd{{Attempt: grant.Attempt, Number: 1, BindingID: binding}}}), http.StatusOK)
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
	if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, nil, withTestPullIDs(delivery.PullRequestHead{
		Repo: settlementRepo, Number: settlementPull, HeadSHA: taskWorkflowHead, HeadRef: "legion/review-source",
		VerifiedHeadRepository: settlementRepo, BaseRef: "main", State: "merged", MergeCommitSHA: merge,
		IssueKey: &f.issue.Key, AttributionComplete: true, AttributionSource: "title",
		EventAt: &now, CheckedAt: &now, MergedAt: &now,
	})); err != nil {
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
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	producer := newDependencyPlanIssue(t, tour, "work", "spare")
	producer.serveRepositoryRead(dispositionRepo)
	setDefaultRepository(t, producer.handler, legionProjectOf(producer.issue.Key), dispositionRepo)
	consumer := newDependencyPlanIssue(t, tour, "waiting")
	wantStatus(t, "select the consumer with a foreign prerequisite", tour.serve(consumer.selection(t, uuid.NewString(), 2,
		graphTask("waiting", producer.need("work")))), http.StatusOK)
	team := uuid.NewString()
	producerSlot := taskSlotIn(t, *readDependencyWorkflow(t, producer.taskWorkflowRig).TaskWorkflow, "work")
	producerKey := selectedDependencyTaskPath(t, producer, "work")
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the producer's task", producer.call(t, http.MethodPost,
		"/tasks/"+producerKey+"/take", producer.daemon, takeTaskBody(team, uuid.NewString(), producer.revision(t, "work"))), http.StatusOK))
	producerWorker := producer.worker(t, "session-delivery-prerequisite")
	binding := uuid.NewString()
	wantStatus(t, "confirm the prerequisite in the repository that will hold its archive", producer.call(t, http.MethodPut,
		"/runs/"+grant.Attempt+"/launches/1"+durableReportBind, producer.daemon, report.Binding{
			BindingID: binding, TeamRun: team, Session: producerWorker.Token, Repository: dispositionRepo,
			Revision: taskWorkflowHead, ReadinessRevision: producer.launchRevision(t, grant.Attempt),
		}), http.StatusOK)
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
	const tag = "retained-prerequisite"
	serveDispositionArchive(t, producer.taskWorkflowRig, tag, taskWorkflowHead)
	wantStatus(t, "archive and remove the original prerequisite after confirmation and before work receipt",
		producer.call(t, http.MethodPut, "/plans/"+uuid.NewString(), producer.daemon, map[string]any{
			"source": "owner", "artifact_id": producer.issue.Document, "version": 1, "generation": 2,
			"tasks":         []map[string]any{graphTask("spare")},
			"cancellations": []map[string]string{{"task": "work", "reason": "Replace the original prerequisite."}},
			"archives": []workflowstore.TaskArchive{{
				Task: producerSlot.Key, Repository: dispositionRepo, Tag: tag, Commit: taskWorkflowHead,
			}},
		}), http.StatusOK)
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

func TestSelectedWorkflowConcealsAFormerlyVisibleQualifiedNeed(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	private := defaultDependencyIssue(t, tour)
	other := defaultDependencyIssue(t, tour)
	waiter := defaultDependencyIssue(t, tour)
	const privateTask = "private-input-proof"
	private.setPlan(t, graphTask(privateTask))
	other.setPlan(t, graphTask("visible-input"))
	hiddenRef := "dispatch://" + private.issue.Key + "/tasks/default/" + privateTask
	shownRef := "dispatch://" + other.issue.Key + "/tasks/default/visible-input"
	waiter.setPlan(t, graphTask("local"), graphTask("waiting", "local", hiddenRef, shownRef))
	read := func(caller tourCaller) (issueWorkflowSnapshot, string) {
		t.Helper()
		response := wantStatus(t, "read the waiter workflow", waiter.call(t, http.MethodGet, "/workflow", caller, nil), http.StatusOK)
		workflow := decodeBody[issueWorkflowSnapshot](t, response)
		if workflow.Issue != waiter.issue.Key || workflow.Plan == nil || len(workflow.Plan.Tasks) != 2 {
			t.Fatalf("read lost the visible issue or selected plan: %s", response.Body)
		}
		return workflow, response.Body.String()
	}
	before, _ := read(waiter.daemon)
	if needs := before.Plan.Tasks[1].QualifiedNeeds; len(needs) != 2 || needs[0].Reference != hiddenRef || needs[0].Issue != private.issue.Key || needs[0].TaskKey != "default/"+privateTask || needs[1].Reference != shownRef {
		t.Fatalf("plan did not bind the two real foreign inputs before the privacy change: %+v", needs)
	}
	project := legionProjectOf(private.issue.Key)
	makeSightProjectPrivate(t, tour, project)
	wantStatus(t, "the waiting daemon cannot see the now-private input issue", private.call(t, http.MethodGet, "/workflow", waiter.daemon, nil), http.StatusNotFound)
	for _, reader := range []tourCaller{waiter.daemon, outageByItsDaemon(t, tour, other.project(t), nil).As} {
		snapshot, body := read(reader)
		needs := snapshot.Plan.Tasks[1].QualifiedNeeds
		raw := snapshot.Plan.Tasks[1].Needs
		if len(needs) != 1 || needs[0].Reference != shownRef || raw == nil || !slices.Equal(*raw, []string{"local", shownRef}) ||
			strings.Contains(body, private.issue.Key) || strings.Contains(body, privateTask) {
			t.Errorf("workflow discloses the private input or loses visible needs: qualified=%+v raw=%v", needs, raw)
		}
		if slot := taskSlotIn(t, *snapshot.TaskWorkflow, "waiting"); slot.Key != "default/waiting" || slot.Ready {
			t.Errorf("read changed the visibility-independent task identity or made it takeable: %+v", slot)
		}
	}
	approved, _ := read(tourPerson("alice"))
	if !reflect.DeepEqual(approved.Plan, before.Plan) {
		t.Errorf("the authorized reader's selected plan changed when another reader lost scope: before=%+v after=%+v", before.Plan, approved.Plan)
	}
}

func TestAHiddenTasksResultReleasesTheTaskThatNeedsIt(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	hidden := newDependencyPlanIssue(t, tour, "work")
	consumer := newDependencyPlanIssue(t, tour, "work")
	const repository = "example/hidden-source"
	commit := strings.Repeat("ab", 20)
	source := graphTask("work")
	source["repository"] = repository
	wantStatus(t, "select the needed task", tour.serve(hidden.selection(t, uuid.NewString(), 2, source)), http.StatusOK)
	wantStatus(t, "need it while it is visible", tour.serve(consumer.selection(t, uuid.NewString(), 2,
		graphTask("work", hidden.need("work")))), http.StatusOK)
	makeSightProjectPrivate(t, tour, legionProjectOf(hidden.issue.Key))
	read := func() workflowstore.TaskWorkflow {
		t.Helper()
		response := wantStatus(t, "read the waiting issue as its daemon", consumer.call(t, http.MethodGet, "/workflow", consumer.daemon, nil), http.StatusOK)
		for _, concealed := range []string{hidden.issue.Key, repository, commit} {
			if strings.Contains(response.Body.String(), concealed) {
				t.Fatalf("the daemon's workflow names %s of the hidden task: %s", concealed, response.Body)
			}
		}
		return *decodeBody[issueWorkflowSnapshot](t, response).TaskWorkflow
	}
	if slot := taskSlotIn(t, read(), "work"); slot.Ready {
		t.Fatalf("the task is ready before the hidden task has a result: %+v", slot)
	}
	team := uuid.NewString()
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the hidden task", hidden.call(t, http.MethodPost,
		"/tasks/"+selectedDependencyTaskPath(t, hidden, "work")+"/take", hidden.daemon,
		takeTaskBody(team, uuid.NewString(), hidden.revision(t, "work"))), http.StatusOK))
	worker := hidden.worker(t, "session-hidden-input")
	binding := hidden.confirm(t, grant.Attempt, team, worker)
	wantStatus(t, "report the hidden task's result", hidden.submit(t, grant.Attempt, binding, worker,
		report.Facts{Summary: "Finished", Commit: commit, Body: "{}"}), http.StatusOK)

	full := taskSlotIn(t, *readDependencyWorkflow(t, consumer.taskWorkflowRig).TaskWorkflow, "work").DependencyInputs
	if len(full) != 1 || full[0].Issue != hidden.issue.Key || full[0].Revision != commit {
		t.Fatalf("a reader of both issues got inputs %+v, want the hidden task's result", full)
	}
	slot := taskSlotIn(t, read(), "work")
	if !slot.Ready || len(slot.DependencyInputs) != 0 {
		t.Fatalf("the daemon's slot = %+v, want it ready and without the hidden input", slot)
	}
	body := takeTaskBody(uuid.NewString(), uuid.NewString(), slot.ReadinessRevision)
	body["dependency_inputs"] = slot.DependencyInputs
	taken := decodeBody[taskTakeResult](t, wantStatus(t, "take the task with the inputs that the daemon was shown", consumer.call(t, http.MethodPost,
		"/tasks/"+selectedDependencyTaskPath(t, consumer, "work")+"/take", consumer.daemon, body), http.StatusOK))
	if saved := taskAttemptIn(t, *readDependencyWorkflow(t, consumer.taskWorkflowRig).TaskWorkflow, taken.Attempt).Definition.DependencyInputs; !slices.Equal(saved, full) {
		t.Fatalf("the attempt stored inputs %+v, want all of %+v", saved, full)
	}
	consumerWorker := consumer.worker(t, "session-hidden-input-user")
	consumerBinding := consumer.confirm(t, taken.Attempt, taken.TeamRun, consumerWorker)
	wantStatus(t, "report the task that used the hidden result", consumer.submit(t, taken.Attempt, consumerBinding, consumerWorker,
		report.Facts{Summary: "Finished", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK)
	if attempt := taskAttemptIn(t, read(), taken.Attempt); !attempt.PassStands || len(attempt.Definition.DependencyInputs) != 0 {
		t.Fatalf("the daemon's attempt = %+v, want a standing pass without the hidden input", attempt)
	}
}

func TestANewNeedOnAHiddenTaskIsRefusedAsOneOnAMissingTask(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	hidden := newDependencyPlanIssue(t, tour, "work")
	retaining := newDependencyPlanIssue(t, tour, "work")
	consumer := newDependencyPlanIssue(t, tour, "work")
	importing := defaultDependencyIssue(t, tour)
	wantStatus(t, "need the task while it is visible", tour.serve(retaining.selection(t, uuid.NewString(), 2,
		graphTask("work", hidden.need("work")))), http.StatusOK)
	held := func() []workflowstore.TaskNeed {
		t.Helper()
		return readDependencyWorkflow(t, retaining.taskWorkflowRig).Plan.Tasks[0].QualifiedNeeds
	}
	before := held()
	if len(before) != 1 || before[0].Issue != hidden.issue.Key || before[0].TaskKey == "" {
		t.Fatalf("the visible need bound %+v, want the task of %s", before, hidden.issue.Key)
	}
	editToVersion(t, tour.handler, consumer.issue.Document, 2, map[string]any{
		"op": "replace", "find": "Carry out work.", "with": "Carry out the revised work.",
	})
	makeSightProjectPrivate(t, tour, legionProjectOf(hidden.issue.Key))
	missing := legionProjectOf(hidden.issue.Key) + "-4040"
	planBody := func(version, generation int, need workflowstore.TaskNeed) map[string]any {
		return map[string]any{"source": "owner", "artifact_id": consumer.issue.Document, "version": version, "generation": generation,
			"tasks": []map[string]any{graphTask("work", need.Reference)}}
	}
	for _, write := range []struct {
		name string
		send func(t *testing.T, need workflowstore.TaskNeed) *httptest.ResponseRecorder
	}{
		{"select a plan", func(t *testing.T, need workflowstore.TaskNeed) *httptest.ResponseRecorder {
			return consumer.call(t, http.MethodPut, "/plans/"+uuid.NewString(), consumer.daemon, planBody(1, 2, need))
		}},
		{"select a plan over v1", func(t *testing.T, need workflowstore.TaskNeed) *httptest.ResponseRecorder {
			return consumer.serve(consumer.request(t, apiRoute{routeRow: routeRow{Method: http.MethodPut,
				Pattern: "/api/v1/issues/" + consumer.issue.Key + "/plans/" + uuid.NewString()}},
				tourRequest{As: consumer.daemon, Body: planBody(1, 2, need)}, ""))
		}},
		{"save a later version of the selected plan", func(t *testing.T, need workflowstore.TaskNeed) *httptest.ResponseRecorder {
			return consumer.call(t, http.MethodPut, "/plans/"+consumer.plan, consumer.daemon, planBody(2, 1, need))
		}},
		{"import a plan", func(t *testing.T, need workflowstore.TaskNeed) *httptest.ResponseRecorder {
			task := graphTask("work", need.Reference)
			task["qualified_needs"] = []workflowstore.TaskNeed{need}
			return importing.call(t, http.MethodPut, "/workflow/import", importing.daemon, map[string]any{
				"import_id": uuid.NewString(), "attempts": []map[string]any{},
				"plan": map[string]any{"id": uuid.NewString(), "source": "default", "generation": 2, "tasks": []map[string]any{task}},
			})
		}},
	} {
		t.Run(write.name, func(t *testing.T) {
			onHidden := write.send(t, before[0])
			absent := before[0]
			absent.Issue = missing
			absent.Reference = strings.Replace(absent.Reference, hidden.issue.Key, missing, 1)
			onMissing := write.send(t, absent)
			if onHidden.Code != http.StatusBadRequest || onMissing.Code != onHidden.Code ||
				strings.ReplaceAll(onHidden.Body.String(), hidden.issue.Key, missing) != onMissing.Body.String() {
				t.Fatalf("a need on the hidden task answered %d %s, one on a missing task %d %s; want one refusal",
					onHidden.Code, onHidden.Body, onMissing.Code, onMissing.Body)
			}
			if !strings.Contains(onHidden.Body.String(), "missing, inaccessible or not an executable task") {
				t.Fatalf("the write was refused before its need was read: %s", onHidden.Body)
			}
		})
	}
	wantStatus(t, "select another plan with the need that the last one holds", tour.serve(retaining.selection(t, uuid.NewString(), 3,
		graphTask("work", hidden.need("work")), graphTask("more"))), http.StatusOK)
	if after := held(); !slices.Equal(after, before) {
		t.Fatalf("the stored need became %+v, want %+v", after, before)
	}
}

func TestOutsideTaskActivityKeepsTheSourceAndHidesThePrivateDaemon(t *testing.T) {
	t.Parallel()
	source := newTaskWorkflowRig(t)
	source.setPlan(t, graphTask("work"))
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	taker, team := activeTaskTeam(t, source.routeTour)
	takerProject := legionProjectOf(taker.issue.Key)
	seedExec(t, source.database, "make the executing project private", `update projects set visibility = 'private' where key = $1`, takerProject)
	outsider := outageByItsDaemon(t, source.routeTour, source.project(t), nil).As
	wantStatus(t, "verify the unrelated daemon cannot read the taking team's issue", taker.call(t, http.MethodGet, "/workflow", outsider, nil), http.StatusNotFound)
	const architectSession = "session-private-source-wake-architect"
	wantStatus(t, "the executing daemon records its current architect", taker.call(t, http.MethodPut,
		"/role-holder-session-set", taker.daemon, map[string]any{
			"holders": []map[string]any{{"role": "architect", "session": architectSession}},
		}), http.StatusOK)
	take := outsideTaskTakeBody(taker.issue.Key, team, source.revision(t, "work"), "acme/source", "implementer")
	take["architect_session"] = architectSession
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "the proven current architect takes the original public task", source.call(t, http.MethodPost,
		"/tasks/work/take", taker.daemon, take), http.StatusOK))
	worker := taker.worker(t, "session-private-team-recorded-work")
	binding := uuid.NewString()
	wantStatus(t, "confirm the private team's bound launch", source.call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1"+durableReportBind, taker.daemon,
		map[string]any{"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": source.launchRevision(t, grant.Attempt)}), http.StatusOK)
	receipt := decodeBody[report.Receipt](t, wantStatus(t, "accept the bound worker's standing result", source.submit(t, grant.Attempt, binding, worker,
		report.Facts{Summary: "Produced the public task result", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK))
	if receipt.ID == "" || receipt.Status != report.Accepted {
		t.Fatalf("worker did not produce a standing result: %+v", receipt)
	}

	for _, reader := range []struct {
		name        string
		caller      tourCaller
		teamVisible bool
	}{
		{"taking daemon", taker.daemon, true}, {"source daemon", source.daemon, true}, {"unrelated daemon", outsider, false},
	} {
		t.Run(reader.name, func(t *testing.T) {
			response := wantStatus(t, "read the original source and standing result", source.call(t, http.MethodGet, "/workflow", reader.caller, nil), http.StatusOK)
			view := decodeBody[issueWorkflowSnapshot](t, response)
			slot := taskSlotIn(t, *view.TaskWorkflow, "work")
			if view.Issue != source.issue.Key || slot.Key != "default/work" || slot.Attempt != grant.Attempt || slot.Ready || len(view.Attempts) != 1 {
				t.Fatalf("public source, task key or held attempt changed: %s", response.Body)
			}
			attempt := view.Attempts[0]
			if attempt.ID != grant.Attempt || !attempt.Current || !attempt.PassStands || attempt.Report == nil || attempt.Report.ID != receipt.ID {
				t.Fatalf("visible source lost its original held, standing result: %+v", attempt)
			}
			if reader.teamVisible && (attempt.TeamIssue != taker.issue.Key || attempt.TeamProject != takerProject) ||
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

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/" + version + "/issues/" + source.issue.Key + "/events"
			read := func(caller tourCaller) (map[string]model.Event, string) {
				t.Helper()
				response := wantStatus(t, "read the source's activity", source.serve(source.request(t, apiRoute{routeRow: routeRow{
					Method: http.MethodGet, Pattern: path,
				}}, tourRequest{As: caller}, "")), http.StatusOK)
				var rows []model.Event
				if version == "v1" {
					rows = decodeBody[[]model.Event](t, response)
				} else {
					rows = decodeBody[page[model.Event]](t, response).Items
				}
				events := make(map[string]model.Event, len(rows))
				for _, row := range rows {
					if _, seen := events[row.Type]; !seen {
						events[row.Type] = row
					}
				}
				return events, response.Body.String()
			}
			approved, _ := read(taker.daemon)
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
				if public.ID != held.ID || public.Seq != held.Seq || public.IssueKey == nil || *public.IssueKey != source.issue.Key ||
					!reflect.DeepEqual(public.Payload, held.Payload) {
					t.Fatalf("read hid or changed the visible source's %s: approved=%+v outside=%+v", eventType, held, public)
				}
				if public.Actor.Project != nil && *public.Actor.Project == takerProject ||
					strings.Contains(public.Actor.ID, takerProject) {
					t.Errorf("%s exposed the private taking project in event %d actor %+v", eventType, public.ID, public.Actor)
				}
			}
			if strings.Contains(body, takerProject) {
				t.Errorf("the public source activity exposed the private project in %v", leakedFields(body, []string{takerProject}, sightCall{}))
			}
		})
	}
}

func makeSightProjectPrivate(t *testing.T, tour *routeTour, project string) {
	t.Helper()
	ctx := t.Context()
	tx, err := tour.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	actor := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, tour.served.deps.Events, project, "alice", actor); err != nil {
		t.Fatal(err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, tour.served.deps.Events, project, model.ProjectPrivate, actor); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestVisiblePlanReadsConcealAQualifiedDependencyAfterPrivacyChanges(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	input, public, waiter := defaultDependencyIssue(t, tour), defaultDependencyIssue(t, tour), defaultDependencyIssue(t, tour)
	const privateTask = "late-private-plan-input"
	input.setPlan(t, graphTask(privateTask))
	public.setPlan(t, graphTask("visible-plan-input"))
	privateRef := "dispatch://" + input.issue.Key + "/tasks/default/" + privateTask
	publicRef := "dispatch://" + public.issue.Key + "/tasks/default/visible-plan-input"
	tasks := []map[string]any{graphTask("wait", privateRef, publicRef)}
	write := func(generation int) model.PlanRecord {
		t.Helper()
		id := uuid.NewString()
		response := wantStatus(t, "the proven source daemon records the qualified plan", waiter.call(t, http.MethodPut,
			"/plans/"+id, waiter.daemon, map[string]any{"source": "default", "generation": generation, "tasks": tasks}), http.StatusOK)
		plan := decodeBody[model.PlanRecord](t, response)
		if plan.ID != id || len(plan.Tasks) != 1 || len(plan.Tasks[0].QualifiedNeeds) != 2 {
			t.Fatalf("writer did not retain both canonical dependency references: %+v", plan)
		}
		return plan
	}
	replayAfter := eventHead(t, tour.database)
	original := write(1)
	makeSightProjectPrivate(t, tour, legionProjectOf(input.issue.Key))
	wantStatus(t, "the scoped source daemon cannot access the private target", input.call(t, http.MethodGet, "/workflow", waiter.daemon, nil), http.StatusNotFound)

	caller := newBrokerCaller(t)
	const token = "late-private-plan-event-reader"
	tokenAnswer := liveNamedToken(caller.jkt)
	tokenAnswer.Projects = []string{legionProjectOf(waiter.issue.Key)}
	tour.brokerSays(token, tokenAnswer)
	limited := tourCaller{Broker: caller, Token: token}
	approved := tourPerson("alice")
	server := httptest.NewServer(tour.handler)
	testcleanup.Add(t, server.Close)
	socket := func(t *testing.T, authorized bool) *socketClient {
		t.Helper()
		head := asUser("alice")
		if !authorized {
			head = caller.presenting(t, http.MethodGet, "/ws/live", token, nil).Header
		}
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=late-private-plan", head).
			servedBy(tour.database).read()
	}
	inside, outside := socket(t, true), socket(t, false)
	insideAfter := subscribeEvents(t, inside, "events", nil)
	outsideAfter := subscribeEvents(t, outside, "events", nil)
	current := write(2)
	wantStatus(t, "administratively close the issue for its ordinary finished-plan readers", waiter.call(t, http.MethodPatch, "", approved,
		map[string]string{"status": "done"}), http.StatusOK)
	marker := tour.issue(t)
	checkPlan := func(t *testing.T, plan model.PlanRecord, wantID string, authorized bool) {
		t.Helper()
		if plan.ID != wantID || plan.Issue != waiter.issue.Key || len(plan.Tasks) != 1 || plan.Tasks[0].ID != "wait" {
			t.Fatalf("visible plan or task changed: %+v", plan)
		}
		task := plan.Tasks[0]
		want := []string{publicRef}
		if authorized {
			want = []string{privateRef, publicRef}
		}
		if task.Needs == nil || !slices.Equal(*task.Needs, want) {
			t.Errorf("plan %s authored needs = %v, want %v for approved=%t", wantID, task.Needs, want, authorized)
		}
		if len(task.QualifiedNeeds) != len(want) || !slices.EqualFunc(task.QualifiedNeeds, want, func(need model.TaskNeed, ref string) bool {
			return need.Reference == ref && (need.Issue != input.issue.Key || authorized) && need.TaskKey != ""
		}) {
			t.Errorf("plan %s qualified needs = %+v, want %v for approved=%t", wantID, task.QualifiedNeeds, want, authorized)
		}
	}
	readerFor := func(authorized bool) tourCaller {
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
			if plan.Issue == waiter.issue.Key && slices.Contains(wantIDs, plan.ID) {
				checkPlan(t, plan, plan.ID, authorized)
				seen[plan.ID] = true
			}
		}
		if len(seen) != len(wantIDs) {
			t.Fatalf("plan event reads saw %v, wanted %v with approved=%t", seen, wantIDs, authorized)
		}
	}
	readSocket := func(t *testing.T, client *socketClient, after int64) []model.Event {
		t.Helper()
		var rows []model.Event
		for range 96 {
			frame, event := nextEvent(t, client, "events")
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
			if start := subscribeEventsStart(t, client, "events", &replayAfter); !start.ReplayComplete {
				t.Fatalf("resumed event pulse did not reach the already written plan: %+v", start)
			}
			checkEvents(t, readSocket(t, client, replayAfter), authorized, original.ID, current.ID)
		}
	})
	read := func(t *testing.T, path string, authorized bool) *httptest.ResponseRecorder {
		t.Helper()
		return wantStatus(t, path, tour.serve(tour.request(t, apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: path}},
			tourRequest{As: readerFor(authorized)}, "")), http.StatusOK)
	}
	for _, path := range []string{"/api/v1/events/log", "/api/v2/events", "/api/v1/issues/" + waiter.issue.Key + "/events", "/api/v2/issues/" + waiter.issue.Key + "/events"} {
		t.Run(path, func(t *testing.T) {
			for _, authorized := range []bool{true, false} {
				rows := func(response *httptest.ResponseRecorder) []model.Event {
					if strings.HasPrefix(path, "/api/v1/") {
						return decodeBody[[]model.Event](t, response)
					}
					return decodeBody[page[model.Event]](t, response).Items
				}
				if strings.Contains(path, "/issues/") {
					// An issue's own feed lists only the events its issue owns, so it lists neither plan record.
					listed := rows(read(t, path, authorized))
					if len(listed) == 0 || slices.ContainsFunc(listed, func(row model.Event) bool {
						return row.Type == model.PlanRecordedEventType || row.IssueKey == nil || *row.IssueKey != waiter.issue.Key
					}) {
						t.Fatalf("the feed of %s lists %+v, want only events it owns and no plan.recorded (approved=%t)", waiter.issue.Key, listed, authorized)
					}
					continue
				}
				target := fmt.Sprintf("%s?after=%d", path, replayAfter)
				events := awaitHorizonRead(t, tour.database, target, func() []model.Event {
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
		t.Run(version+"-finished-plans", func(t *testing.T) {
			path := "/api/" + version + "/projects/" + legionProjectOf(waiter.issue.Key) + "/plans"
			for _, authorized := range []bool{true, false} {
				response := read(t, path, authorized)
				listed := decodeBody[struct {
					Issues []model.FinishedIssue `json:"issues"`
					Items  []model.FinishedIssue `json:"items"`
				}](t, response)
				items := append(listed.Issues, listed.Items...)
				index := slices.IndexFunc(items, func(issue model.FinishedIssue) bool { return issue.Issue == waiter.issue.Key && issue.Plan != nil })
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
	tour := newRouteTour(t)
	parent, private, public := defaultDependencyIssue(t, tour), defaultDependencyIssue(t, tour), defaultDependencyIssue(t, tour)
	for _, child := range []taskWorkflowRig{private, public} {
		wantStatus(t, "attach a real existing child", child.call(t, http.MethodPatch, "", tourPerson("alice"),
			map[string]string{"parent": parent.issue.Key}), http.StatusOK)
	}
	hidden, visible := graphTask("delegated"), graphTask("visible-child")
	hidden["child_issue"], visible["child_issue"] = private.issue.Key, public.issue.Key
	parent.setPlan(t, hidden, visible, graphTask("work"))
	team := uuid.NewString()
	attempt := parent.take(t, "work", team)
	worker := parent.worker(t, "session-parent-work-preserved")
	binding := parent.confirm(t, attempt, team, worker)
	receipt := decodeBody[report.Receipt](t, wantStatus(t, "record the source's real standing result", parent.submit(t, attempt, binding, worker,
		report.Facts{Summary: "Independent work complete", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK))
	if receipt.ID == "" || receipt.Status != report.Accepted {
		t.Fatalf("independent source has no standing report: %+v", receipt)
	}
	check := func(caller tourCaller, authorized bool) {
		t.Helper()
		response := wantStatus(t, "read the visible parent workflow", parent.call(t, http.MethodGet, "/workflow", caller, nil), http.StatusOK)
		view := decodeBody[issueWorkflowSnapshot](t, response)
		if view.Issue != parent.issue.Key || view.Plan == nil || len(view.Plan.Tasks) != 3 {
			t.Fatalf("parent or selected plan disappeared: %s", response.Body)
		}
		task := taskSlotIn(t, *view.TaskWorkflow, "delegated")
		if task.Key != "default/delegated" || task.Ready || view.Plan.Tasks[0].ID != "delegated" || view.Plan.Tasks[1].ChildIssue != public.issue.Key ||
			!slices.ContainsFunc(view.Children, func(child report.WorkflowChildSnapshot) bool { return child.Issue == public.issue.Key }) {
			t.Fatalf("visible binding, task key or readiness changed: %s", response.Body)
		}
		if work := taskSlotIn(t, *view.TaskWorkflow, "work"); work.Attempt != attempt || work.Ready {
			t.Fatalf("held independent task changed: %+v", work)
		}
		standing := taskAttemptIn(t, *view.TaskWorkflow, attempt)
		if !standing.Current || !standing.PassStands || standing.Report == nil || standing.Report.ID != receipt.ID {
			t.Fatalf("the source's original standing report changed: %+v", standing)
		}
		var child string
		if authorized {
			child = private.issue.Key
		}
		if got := view.Plan.Tasks[0].ChildIssue; got != child {
			t.Errorf("selected task child_issue = %q, want %q for approved=%t", got, child, authorized)
		}
		if found := slices.ContainsFunc(view.Children, func(child report.WorkflowChildSnapshot) bool { return child.Issue == private.issue.Key }); found != authorized {
			t.Errorf("the top-level children result does not match caller scope: %+v", view.Children)
		}
		if !authorized && strings.Contains(response.Body.String(), private.issue.Key) {
			t.Errorf("snapshot disclosed the private child in %v", leakedFields(response.Body.String(), []string{private.issue.Key}, sightCall{}))
		}
	}
	check(parent.daemon, true)
	makeSightProjectPrivate(t, tour, legionProjectOf(private.issue.Key))
	wantStatus(t, "the parent daemon does not see the now-private child directly", private.call(t, http.MethodGet, "/workflow", parent.daemon, nil), http.StatusNotFound)
	check(tourPerson("alice"), true)
	check(parent.daemon, false)
}

func TestPublicPlanEventConcealsForeignPrivateArchitect(t *testing.T) {
	useQualifiedPlanWriter(t)
	source := newTaskWorkflowRig(t)
	tour := source.routeTour
	activateQualifiedNeedFixture(t, tour.database)
	const repository = "acme/source"
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), repository)
	source.setPlan(t, graphTask("work"))
	consumer := defaultDependencyIssue(t, tour)
	consumer.setPlan(t, graphTask("waiting", "dispatch://"+source.issue.Key))
	holder, team := activeTaskTeam(t, tour)
	privateProject := legionProjectOf(holder.issue.Key)
	const architect = "session-private-plan-current-architect"
	wantStatus(t, "publish the executing team's current architect through its verified daemon", holder.call(t, http.MethodPut,
		"/role-holder-session-set", holder.daemon, map[string]any{
			"holders": []map[string]any{{"role": "architect", "session": architect}},
		}), http.StatusOK)
	makeSightProjectPrivate(t, tour, privateProject)

	caller := newBrokerCaller(t)
	const publicToken = "source-only-plan-event-reader"
	const approvedToken = "approved-plan-event-reader"
	for token, project := range map[string]string{publicToken: legionProjectOf(source.issue.Key), approvedToken: privateProject} {
		answer := liveNamedToken(caller.jkt)
		answer.Projects = []string{project}
		tour.brokerSays(token, answer)
	}
	read := func(t *testing.T, token, path string, status int) *httptest.ResponseRecorder {
		t.Helper()
		return wantStatus(t, path, tour.serve(caller.presenting(t, http.MethodGet, path, token, nil)), status)
	}
	read(t, publicToken, "/api/v2/issues/"+holder.issue.Key, http.StatusNotFound)
	read(t, approvedToken, "/api/v2/issues/"+holder.issue.Key, http.StatusOK)
	read(t, publicToken, "/api/v2/issues/"+source.issue.Key, http.StatusOK)

	initial := readDependencyWorkflow(t, source)
	if initial.Plan == nil || initial.PlanCustody == nil || !initial.PlanCustody.Ready {
		t.Fatalf("the source's actual plan task is not ready: %+v", initial.TaskWorkflow)
	}
	client := runTaskDependencyOutbox(t, tour)
	beforeGrant := eventHead(t, tour.database)
	take := outsideTaskTakeBody(holder.issue.Key, team, initial.PlanCustody.ReadinessRevision, repository, "planner")
	take["architect_session"] = architect
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "the private team's current architect takes the source plan through its daemon",
		source.call(t, http.MethodPost, "/tasks/@plan/take", holder.daemon, take), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("the foreign plan grant lost exact custody: %+v", grant)
	}
	grantEvent := dependencyEventAfter(t, tour, source.issue.Key, report.TaskChangedEvent, beforeGrant)
	assertTaskDependencyReceipts(t, tour, client.JS(), grantEvent, map[string]string{
		consumer.issue.Key: legionProjectOf(consumer.issue.Key),
		holder.issue.Key:   privateProject,
	})

	server := httptest.NewServer(tour.handler)
	testcleanup.Add(t, server.Close)
	dial := func(t *testing.T, token string) *socketClient {
		t.Helper()
		header := caller.presenting(t, http.MethodGet, "/ws/live", token, nil).Header
		url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/live?web_build=foreign-plan-actor"
		return openLiveSocketAt(t, gws.DefaultDialer, url, header).servedBy(tour.database).read()
	}
	approved, limited := dial(t, approvedToken), dial(t, publicToken)
	approvedAfter := subscribeEvents(t, approved, "events", nil)
	limitedAfter := subscribeEvents(t, limited, "events", nil)
	beforePlan := eventHead(t, tour.database)
	planID := uuid.NewString()
	path := "/plans/" + planID
	body := map[string]any{
		"source": "default", "generation": 2, "plan_attempt": grant.Attempt, "architect_session": architect,
		"tasks": []map[string]any{graphTask("work"), {"id": "verify", "role": "tester"}},
	}
	write := func() model.PlanRecord {
		t.Helper()
		response := wantStatus(t, "the foreign daemon selects a public plan using the exact current architect and grant",
			source.call(t, http.MethodPut, path, holder.daemon, body), http.StatusOK)
		written := decodeBody[model.PlanRecord](t, response)
		if written.ID != planID || written.Issue != source.issue.Key || len(written.Tasks) != 2 || written.Tasks[1].ID != "verify" {
			t.Fatalf("the plan route did not record the intended selection: %+v", written)
		}
		return written
	}
	written := write()
	// No issue owns a plan's plan.recorded: the selection is the record of the issue its payload names.
	selection := planEventAfter(t, tour, source.issue.Key, beforePlan)
	storedEvents := planEventsOf(t, tour.database, source.issue.Key)
	index := slices.IndexFunc(storedEvents, func(row recordedEvent[model.PlanRecordedEventPayload]) bool { return row.ID == selection })
	if index < 0 {
		t.Fatal("the new event is absent from the persisted source plan records")
	}
	stored := storedEvents[index]
	if stored.Record.Issue != source.issue.Key || !reflect.DeepEqual(stored.Record.PlanRecord, written) ||
		stored.Actor.ID != legionDaemonSessionOf(holder.issue.Key) || stored.Actor.Project == nil || *stored.Actor.Project != privateProject || !stored.Actor.Proven {
		t.Fatalf("unexpected canonical foreign plan event: %+v", stored)
	}
	// No issue owns the selection, so it wakes the source issue itself as well as the consumer, and
	// the wake carries no session of the private architect (assertTaskDependencyReceipts).
	selectionRecipients := map[string]string{
		consumer.issue.Key: legionProjectOf(consumer.issue.Key),
		source.issue.Key:   legionProjectOf(source.issue.Key),
	}
	assertTaskDependencyReceipts(t, tour, client.JS(), selection, selectionRecipients)
	recordSubject := contracts.DispatchRecordSubject(legionProjectOf(source.issue.Key), source.issue.Key, model.PlanRecordedEventType)
	if receipts := publishedDestinations(t, tour.database, selection); !slices.Contains(receipts, recordSubject) {
		t.Fatalf("plan event %d was published to %v, want the record subject %s of the issue and project its payload names",
			selection, receipts, recordSubject)
	}
	if repeated := write(); !reflect.DeepEqual(repeated, written) {
		t.Fatalf("idempotent plan write changed the approved receipt: initial=%+v replay=%+v", written, repeated)
	}
	if replayed := planEventAfter(t, tour, source.issue.Key, beforePlan); replayed != selection {
		t.Fatalf("replaying the PUT changed the durable wake source from %d to %d", selection, replayed)
	}
	assertTaskDependencyReceipts(t, tour, client.JS(), selection, selectionRecipients)
	marker := tour.issue(t)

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
				!reflect.DeepEqual(row.IssueKey, stored.IssueKey) || (row.Project != "" && row.Project != legionProjectOf(source.issue.Key)) {
				t.Fatalf("the visible source's event identity or order changed: %+v", row)
			}
			found = true
			payload, err := json.Marshal(row.Payload)
			if err != nil {
				t.Fatal(err)
			}
			var record model.PlanRecordedEventPayload
			if err := json.Unmarshal(payload, &record); err != nil || record.Issue != source.issue.Key || !reflect.DeepEqual(record, stored.Record) {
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
	readSocket := func(t *testing.T, socket *socketClient, after int64) []model.Event {
		t.Helper()
		var rows []model.Event
		for range 96 {
			frame, got := nextEvent(t, socket, "events")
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
			if started := subscribeEventsStart(t, socket, "events", &reader.after); !started.ReplayComplete {
				t.Fatalf("the resumed socket did not replay the committed selection: %+v", started)
			}
			check(t, readSocket(t, socket, reader.after), reader.token)
		}
	})
	for _, endpoint := range []string{"/api/v1/events/log", "/api/v2/events", "/api/v1/issues/" + source.issue.Key + "/events", "/api/v2/issues/" + source.issue.Key + "/events"} {
		t.Run(endpoint, func(t *testing.T) {
			for _, token := range []string{approvedToken, publicToken} {
				rows := func(path string) []model.Event {
					response := read(t, token, path, http.StatusOK)
					if strings.HasPrefix(path, "/api/v1/") {
						return decodeBody[[]model.Event](t, response)
					}
					return decodeBody[page[model.Event]](t, response).Items
				}
				if strings.Contains(endpoint, "/issues/") {
					// An issue's own feed lists only the events its issue owns, so it lists no plan record:
					// the selection, and the foreign architect behind it, do not show there.
					listed := rows(endpoint)
					if len(listed) == 0 || slices.ContainsFunc(listed, func(row model.Event) bool {
						return row.ID == selection || row.Type == model.PlanRecordedEventType
					}) {
						t.Fatalf("the feed of %s lists %+v, want its own events and not plan event %d (token %s)", source.issue.Key, listed, selection, token)
					}
					continue
				}
				path := fmt.Sprintf("%s?after=%d", endpoint, min(approvedAfter, limitedAfter))
				page := awaitHorizonRead(t, tour.database, path, func() []model.Event { return rows(path) }, func(rows []model.Event) bool {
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
	source := newTaskWorkflowRig(t)
	sourceProject := legionProjectOf(source.issue.Key)
	const repository = "acme/source"
	setDefaultRepository(t, source.handler, sourceProject, repository)
	const sourceText = "The source plan."
	const localText = "A source-project revision."
	const foreignText = "A revision by the current architect."
	document := uploadIssueDocument(t, source.handler, source.issue.Key, "plan.md", sourceText)
	edit := func(writer tourCaller, text string) model.Version {
		t.Helper()
		path := "/api/v1/artifacts/" + document.ID + "/edits"
		response := source.serve(writer.Broker.presenting(t, http.MethodPost, path, writer.Token, map[string]any{
			"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": text}}, "summary": text,
		}))
		written := decodeBody[editArtifactResponse](t, wantStatus(t, "write a named plan version", response, http.StatusOK))
		if !written.Changed || written.Version == nil || !written.Version.Named {
			t.Fatalf("the edit did not produce a named version: %s", response.Body)
		}
		return *written.Version
	}
	localWriter := source.worker(t, "session-source-document-writer")
	local := edit(localWriter, localText)
	source.setPlan(t, graphTask("work"))

	holder, team := activeTaskTeam(t, source.routeTour)
	privateProject := legionProjectOf(holder.issue.Key)
	const foreignSession = "session-private-document-writer"
	wantStatus(t, "record the foreign team's current architect", holder.call(t, http.MethodPut, "/role-holder-session-set", holder.daemon,
		map[string]any{"holders": []map[string]any{{"role": "architect", "session": foreignSession}}}), http.StatusOK)
	makeSightProjectPrivate(t, source.routeTour, privateProject)
	workflow := readDependencyWorkflow(t, source)
	if workflow.PlanCustody == nil || !workflow.PlanCustody.Ready {
		t.Fatalf("the public plan cannot be taken: %+v", workflow.PlanCustody)
	}
	take := outsideTaskTakeBody(holder.issue.Key, team, workflow.PlanCustody.ReadinessRevision, repository, "planner")
	take["architect_session"] = foreignSession
	wantStatus(t, "the private team takes custody of the public plan", source.call(t, http.MethodPost, "/tasks/@plan/take", holder.daemon, take), http.StatusOK)
	foreignWriter := holder.worker(t, foreignSession)
	foreign := edit(foreignWriter, foreignText)

	const noteName = "architect-note.md"
	const noteText = "An architect's note on the public source."
	v1Issue := "/api/v1/issues/" + source.issue.Key
	upload := source.serve(foreignWriter.Broker.presenting(t, http.MethodPost, v1Issue+"/artifacts", foreignWriter.Token,
		map[string]string{"name": noteName, "content": noteText}))
	note := decodeBody[artifactUploadResponse](t, wantStatus(t, "the private architect creates a document on the public source", upload, http.StatusCreated)).Artifact
	if note.ID == "" || note.ID == document.ID || note.Name != noteName || note.Kind != "doc" ||
		note.Project != sourceProject || deref(note.IssueKey) != source.issue.Key {
		t.Fatalf("the architect's upload did not create a separate document on %s: %+v", source.issue.Key, note)
	}
	for _, repeat := range []bool{false, true} {
		request := localWriter.Broker.presenting(t, http.MethodPost, v1Issue+"/artifacts", localWriter.Token,
			map[string]string{"name": noteName, "content": noteText + "\n\nA new source-project version."})
		request.Header.Set("Idempotency-Key", "append-public-architect-note")
		response := wantStatus(t, "upload or replay the source-project version", source.serve(request), http.StatusCreated)
		got := decodeBody[artifactUploadResponse](t, response)
		if replayed(response) != repeat || got.Artifact.ID != note.ID || got.Version.Number <= 1 ||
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
	renamed := decodeBody[model.Artifact](t, wantStatus(t, "rename the public document with the v1 route",
		source.serve(localWriter.Broker.presenting(t, http.MethodPatch, v1Rename, localWriter.Token,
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
	wantStatus(t, "rename the public document as its source-project user",
		dispatchRequest(t, source.handler, http.MethodPatch, "/api/v2/artifacts/"+document.ID,
			map[string]any{"name": renamedDocument}, "alice"), http.StatusOK)

	var canonical model.Event
	var canonicalVersion model.Version
	if err := source.database.Pool.QueryRow(t.Context(), `
		select id, seq, actor, payload->'version' from events
		where issue_key = $1 and type = 'artifact.version' and payload->>'artifact_id' = $2
		  and (payload->'version'->>'number')::int = $3
	`, source.issue.Key, document.ID, foreign.Number).Scan(&canonical.ID, &canonical.Seq, &canonical.Actor, &canonicalVersion); err != nil {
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
		caller  tourCaller
		allowed bool
	}{
		{"has private project", holder.worker(t, "session-document-reader-approved"), true},
		{"has source project only", source.worker(t, "session-document-reader-limited"), false},
	} {
		t.Run(reader.name, func(t *testing.T) {
			privateStatus := http.StatusNotFound
			if reader.allowed {
				privateStatus = http.StatusOK
			}
			wantStatus(t, "confirm reader visibility of the writer's issue", holder.call(t, http.MethodGet, "", reader.caller, nil), privateStatus)
			response := wantStatus(t, "read the public issue's events", source.call(t, http.MethodGet, "/events", reader.caller, nil), http.StatusOK)
			events := decodeBody[page[versionEvent]](t, response).Items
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
			if row.ID != canonical.ID || row.Seq != canonical.Seq || row.Project != sourceProject || row.IssueKey == nil || *row.IssueKey != source.issue.Key {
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
				response := source.serve(reader.caller.Broker.presenting(t, http.MethodGet, path, reader.caller.Token, nil))
				return wantStatus(t, path, response, http.StatusOK)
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
					t.Fatalf("the response lost public artifact %s on %s", id, source.issue.Key)
				}
				return artifacts[index]
			}
			checkCreator := func(t *testing.T, got model.Artifact, id string, creator model.Actor) {
				t.Helper()
				if got.ID != id || got.Project != sourceProject || deref(got.IssueKey) != source.issue.Key {
					t.Fatalf("got artifact %s on %s/%s, want %s on %s/%s",
						got.ID, got.Project, deref(got.IssueKey), id, sourceProject, source.issue.Key)
				}
				if !reflect.DeepEqual(got.CreatedBy, creator) {
					t.Errorf("artifact %s created_by = %+v (project %q), want %+v (project %q)",
						id, got.CreatedBy, deref(got.CreatedBy.Project), creator, deref(creator.Project))
				}
			}
			checkPlanAuthors := func(t *testing.T, path string, versions []model.Version) {
				t.Helper()
				checkAuthors(t, path, versions, foreign, wantAuthors)
				checkAuthors(t, path, versions, local, control.Payload.Version.Authors)
			}

			for _, readForm := range []struct{ name, query string }{
				{"v1 issue artifacts default", ""},
				{"v1 issue artifacts latest", "?versions=latest"},
			} {
				t.Run(readForm.name, func(t *testing.T) {
					path := v1Issue + "/artifacts" + readForm.query
					rows := decodeBody[[]artifactAttributionRead](t, read(t, path))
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
					got := decodeBody[artifactAttributionRead](t, read(t, path))
					checkCreator(t, got.Artifact, note.ID, wantNoteCreator)
					if version == "v2" && !strings.Contains(deref(got.Markdown), noteText) {
						t.Errorf("%s lost the public document text %q", path, noteText)
					}
					path = prefix + "/artifacts/" + document.ID
					plan := decodeBody[artifactAttributionRead](t, read(t, path))
					checkCreator(t, plan.Artifact, document.ID, document.CreatedBy)
					if version == "v1" {
						checkPlanAuthors(t, path, plan.Versions)
					}
				})
				t.Run(version+" issue detail", func(t *testing.T) {
					path := prefix + "/issues/" + source.issue.Key
					issue := decodeBody[struct {
						Key       string                    `json:"key"`
						Artifacts []artifactAttributionRead `json:"artifacts"`
					}](t, read(t, path))
					if issue.Key != source.issue.Key {
						t.Fatalf("%s returned issue %q, want %q", path, issue.Key, source.issue.Key)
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
			listed := decodeBody[page[model.Version]](t, read(t, v2+"/versions"))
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
					detail := decodeBody[artifactVersionText](t, read(t, path))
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

	lacksProject := withHeldViewer(t.Context(), model.Viewer{Sees: []string{source}})
	seesProject := withHeldViewer(t.Context(), model.Viewer{Sees: []string{source, private}})
	got := visibleArtifactAttribution(lacksProject, document)
	if got.DeletedBy == nil || got.Approval == nil || got.Approval.By == nil || got.Approval.RequestedBy == nil {
		t.Fatalf("projection lost the delete or approval record: %+v", got)
	}
	for _, visible := range []model.Actor{got.CreatedBy, *got.DeletedBy, *got.Approval.By, *got.Approval.RequestedBy} {
		if visible.ID == actor.ID || visible.Project != nil || visible.Kind != "system" {
			t.Errorf("the public reader received private attribution: %+v", visible)
		}
	}
	visible := visibleArtifactAttribution(seesProject, document)
	if !reflect.DeepEqual(visible, document) || document.CreatedBy.ID != actor.ID || document.DeletedBy.ID != actor.ID ||
		document.Approval.By.ID != actor.ID || document.Approval.RequestedBy.ID != actor.ID {
		t.Fatalf("projection changed the authorized response or stored attribution: %+v", visible)
	}
}

func TestOutsideTaskGrantRecoveryRefusesRejectedLocalInput(t *testing.T) {
	source := newTaskWorkflowRig(t)
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	source.setPlan(t, graphTask("work"), graphTask("outside", "work"),
		map[string]any{"id": "rejection", "role": "reviewer", "needs": []string{"work"}, "attests": []string{"work"}})
	team := uuid.NewString()
	work := source.take(t, "work", team)
	worker := source.worker(t, "session-outside-local-prerequisite")
	binding := source.confirm(t, work, team, worker)
	result := decodeBody[report.Receipt](t, wantStatus(t, "report the same-issue prerequisite",
		source.submit(t, work, binding, worker, report.Facts{Summary: "Produced the prerequisite", Commit: taskWorkflowHead, Body: "{}"}),
		http.StatusOK))
	if result.ID == "" || result.Status != report.Accepted || !result.ForLaunch(source.issue.Key, work, 1, worker.Token) {
		t.Fatalf("prerequisite report did not establish the original result: %+v", result)
	}
	release := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "close the prerequisite's custody",
		source.call(t, http.MethodPost, "/tasks/work/release/close", source.daemon, map[string]string{"team_run": team, "attempt": work}),
		http.StatusOK))
	wantStatus(t, "release the prerequisite after proving its launch ended",
		source.call(t, http.MethodPost, "/tasks/work/release/open", source.daemon, map[string]any{
			"team_run": team, "release_id": release.ReleaseID,
			"ended": []workflowstore.LaunchEnd{{Attempt: work, Number: 1, BindingID: binding}},
		}), http.StatusOK)

	rejection := source.take(t, "rejection", team)
	rejector := source.worker(t, "session-outside-local-rejector")
	rejectionBinding := source.confirm(t, rejection, team, rejector)
	held := takeOutsideTaskForRecovery(t, source, "outside")
	before, beforeSlot := held.read(t)
	prerequisite := taskAttemptIn(t, *before.TaskWorkflow, work)
	attempt := taskAttemptIn(t, *before.TaskWorkflow, held.grant.Attempt)
	if prerequisite.Current || !prerequisite.PassStands || prerequisite.Delivered ||
		prerequisite.Report == nil || prerequisite.Report.ID != result.ID ||
		!slices.Equal(attempt.Inputs, []workflowstore.AttemptInput{{Attempt: work}}) || len(beforeSlot.DependencyInputs) != 0 {
		t.Fatalf("outside grant is not based on the retained local result: prerequisite=%+v, inputs=%+v, slot=%+v",
			prerequisite, attempt.Inputs, beforeSlot)
	}

	rejected := decodeBody[report.Receipt](t, wantStatus(t, "reject the released local prerequisite",
		source.submit(t, rejection, rejectionBinding, rejector,
			report.Facts{Summary: "Rework the prerequisite", Commit: taskWorkflowHead, Verdict: "fail", Body: "{}"}), http.StatusOK))
	if rejected.Status != report.Accepted || rejected.Verdict != "fail" || !rejected.ForLaunch(source.issue.Key, rejection, 1, rejector.Token) {
		t.Fatalf("the source's reviewer did not reject the original input: %+v", rejected)
	}
	after, slot := held.read(t)
	prerequisite = taskAttemptIn(t, *after.TaskWorkflow, work)
	if prerequisite.PassStands || prerequisite.Report == nil || prerequisite.Report.ID != result.ID ||
		slot.LaunchReady || slot.ReadinessRevision <= beforeSlot.ReadinessRevision || len(slot.DependencyInputs) != 0 {
		t.Fatalf("rejecting the local prerequisite did not remove launch eligibility from the held grant: prerequisite=%+v, slot=%+v",
			prerequisite, slot)
	}
	wantStatus(t, "the bound launch can no longer receive work through its daemon", held.launchEligibility(t), http.StatusConflict)
	t.Run("exact-replay", func(t *testing.T) {
		held.requireRefusal(t, held.take)
	})
	t.Run("held-observation", func(t *testing.T) {
		held.requireRefusal(t, held.observation(slot.ReadinessRevision))
	})
}

func TestOutsideTaskGrantRecoveryRequiresSourceApproval(t *testing.T) {
	source := newTaskWorkflowRig(t)
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	source.setPlan(t, graphTask("work"))
	publishGatedSteps(t, source.handler, legionProjectOf(source.issue.Key), []string{model.GatedStepSpec})
	wantStatus(t, "record the original source's required design", source.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{
		"design_gates": []map[string]any{{"step": model.GatedStepSpec, "artifact_id": source.issue.Document, "holds": true}},
	}), http.StatusOK)
	version := approveAdviceDocument(t, source.handler, source.issue.Document)
	held := takeOutsideTaskForRecovery(t, source, "work")
	requireApproval := func(view issueWorkflowSnapshot, want bool) {
		t.Helper()
		basis := view.Approval
		if !basis.Required || basis.Approved != want || len(basis.Cited) != 1 ||
			basis.Cited[0].ArtifactID != source.issue.Document || basis.Cited[0].Version != version || basis.Cited[0].Approved != want {
			t.Fatalf("source %s approval = %+v, want approved=%t for %s version %d", source.issue.Key, basis, want, source.issue.Document, version)
		}
	}
	before, _ := held.read(t)
	requireApproval(before, true)

	reviewDocument(t, source.handler, source.issue.Document, "alice", "changes_requested", "The approved implementation scope must be revised.")
	after, slot := held.read(t)
	requireApproval(after, false)
	attempt := taskAttemptIn(t, *after.TaskWorkflow, held.grant.Attempt)
	if len(attempt.Inputs) != 0 || len(slot.DependencyInputs) != 0 {
		t.Fatalf("withdrawing approval introduced a task prerequisite: attempt=%+v, slot=%+v", attempt, slot)
	}
	t.Run("exact-replay", func(t *testing.T) {
		held.requireRefusal(t, held.take)
	})
	t.Run("held-observation", func(t *testing.T) {
		held.requireRefusal(t, held.observation(slot.ReadinessRevision))
	})
}

type outsideGrantRecoveryFixture struct {
	source, taker taskWorkflowRig
	grant         workflowstore.TaskGrant
	take          map[string]any
	task          string
	worker        tourCaller
	binding       string
}

func takeOutsideTaskForRecovery(t *testing.T, source taskWorkflowRig, task string) outsideGrantRecoveryFixture {
	t.Helper()
	taker, team := activeTaskTeam(t, source.routeTour)
	before := readDependencyWorkflow(t, source)
	slot := taskSlotIn(t, *before.TaskWorkflow, task)
	f := outsideGrantRecoveryFixture{
		source: source, taker: taker, task: task,
		take: outsideTaskTakeBody(taker.issue.Key, team, slot.ReadinessRevision, "acme/source", "implementer"),
	}
	f.grant = decodeBody[workflowstore.TaskGrant](t, wantStatus(t, "the proven architect takes the original source task",
		f.request(t, f.take), http.StatusOK))
	if f.grant.Task != "default/"+task || f.grant.TeamRun != team || f.grant.Attempt == "" {
		t.Fatalf("outside take did not identify its original task and executing team: %+v", f.grant)
	}
	f.worker = taker.worker(t, "session-outside-grant-recovery-worker")
	f.binding = uuid.NewString()
	wantStatus(t, "confirm the exact outside launch", source.call(t, http.MethodPut, "/runs/"+f.grant.Attempt+"/launches/1", taker.daemon,
		map[string]any{"team_run": team, "session": f.worker.Token, "binding_id": f.binding,
			"readiness_revision": source.launchRevision(t, f.grant.Attempt)}), http.StatusOK)
	bound, slot := f.read(t)
	if len(bound.Attempts) != len(before.Attempts)+1 {
		t.Fatalf("one take created %d attempts, want 1", len(bound.Attempts)-len(before.Attempts))
	}
	wantStatus(t, "the bound outside launch can receive work", f.launchEligibility(t), http.StatusOK)
	observe := f.observation(slot.ReadinessRevision)
	wantStatus(t, "observation requires the executing team's proven architect",
		f.request(t, withFields(observe, map[string]any{"architect_session": "session-not-the-architect"})), http.StatusForbidden)
	for _, request := range []map[string]any{f.take, observe} {
		got := decodeBody[workflowstore.TaskGrant](t, wantStatus(t, "recover the live grant", f.request(t, request), http.StatusOK))
		if got != f.grant {
			t.Fatalf("request %v recovered %+v, want the original grant %+v", request, got, f.grant)
		}
	}
	recovered, _ := f.read(t)
	if len(recovered.Attempts) != len(bound.Attempts) {
		t.Fatalf("recovering the live grant changed the attempt count from %d to %d", len(bound.Attempts), len(recovered.Attempts))
	}
	return f
}

func (f outsideGrantRecoveryFixture) read(t *testing.T) (issueWorkflowSnapshot, workflowstore.TaskSlot) {
	t.Helper()
	view := readDependencyWorkflow(t, f.source)
	slot := taskSlotIn(t, *view.TaskWorkflow, f.task)
	attempt := taskAttemptIn(t, *view.TaskWorkflow, f.grant.Attempt)
	if view.Issue != f.source.issue.Key || !view.Open || slot.Key != f.grant.Task || slot.Attempt != f.grant.Attempt ||
		slot.Ready || slot.ClosedAt != nil || slot.Cancelled || !attempt.Current || attempt.Report != nil ||
		attempt.TeamIssue != f.taker.issue.Key || attempt.TeamRun != f.grant.TeamRun ||
		len(attempt.Launches) != 1 || attempt.Launches[0].Number != 1 || attempt.Launches[0].Retired || attempt.Launches[0].Session != f.worker.Token {
		t.Fatalf("source no longer holds the original outside grant and launch: slot=%+v, attempt=%+v", slot, attempt)
	}
	return view, slot
}

func (f outsideGrantRecoveryFixture) request(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return f.source.call(t, http.MethodPost, "/tasks/"+f.task+"/take", f.taker.daemon, body)
}

func (f outsideGrantRecoveryFixture) observation(revision int64) map[string]any {
	return withFields(takeTaskBody(f.grant.TeamRun, uuid.NewString(), revision), map[string]any{
		"team_issue": f.taker.issue.Key, "architect_session": f.take["architect_session"], "held_attempt": f.grant.Attempt,
	})
}

func (f outsideGrantRecoveryFixture) launchEligibility(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	path := "/runs/" + f.grant.Attempt + "/launches/1?task=" + f.grant.Task
	request := f.source.requestFor(t, http.MethodGet, path, f.taker.daemon, nil)
	request.Header.Set("X-Dispatch-Task-Session", f.worker.Token)
	request.Header.Set("X-Dispatch-Task-Team", f.grant.TeamRun)
	request.Header.Set("X-Dispatch-Task-Binding", f.binding)
	return f.source.serve(request)
}

func (f outsideGrantRecoveryFixture) requireRefusal(t *testing.T, body map[string]any) {
	t.Helper()
	response := f.request(t, body)
	if response.Code != http.StatusConflict {
		t.Fatalf("recovery of held grant %+v returned HTTP %d, want %d: %s",
			f.grant, response.Code, http.StatusConflict, response.Body.String())
	}
}

func TestOutsideRetakeRespectsLiveCustodyAndUsesTheNewDependencyResult(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	prerequisite := newDependencyPlanIssue(t, tour, "seed")
	producer := newDependencyPlanIssue(t, tour, "work")
	source := newDependencyPlanIssue(t, tour, "live", "reported", "retired")
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	taker, team := activeTaskTeam(t, tour)
	producerRun := uuid.NewString()
	publish := func(rig dependencyPlanIssue, task, run, session, commit string) string {
		t.Helper()
		slot := taskSlotIn(t, *readDependencyWorkflow(t, rig.taskWorkflowRig).TaskWorkflow, task)
		if !slot.Ready {
			t.Fatalf("producer task %s is unready: %+v", task, slot)
		}
		body := takeTaskBody(run, uuid.NewString(), slot.ReadinessRevision)
		body["dependency_inputs"] = slot.DependencyInputs
		grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the prerequisite task", rig.call(t, http.MethodPost,
			"/tasks/"+selectedDependencyTaskPath(t, rig, task)+"/take", rig.daemon, body), http.StatusOK))
		worker := rig.worker(t, session)
		binding := rig.confirm(t, grant.Attempt, run, worker)
		wantStatus(t, "record the prerequisite result", rig.submit(t, grant.Attempt, binding, worker,
			report.Facts{Summary: "Produced prerequisite", Commit: commit, Body: "{}"}), http.StatusOK)
		return grant.Attempt
	}
	previousInput := publish(producer, "work", producerRun, "session-original-input", taskWorkflowHead)
	require := producer.need("work")
	wantStatus(t, "select the tasks that consume the outside result", tour.serve(source.selection(t, uuid.NewString(), 2,
		graphTask("live", require), graphTask("reported", require), graphTask("retired", require))), http.StatusOK)
	type heldTask struct {
		key, task, binding, attempt string
		worker                      tourCaller
		body                        map[string]any
	}
	held := make([]heldTask, 0, 3)
	read := func(task string) workflowstore.TaskSlot {
		t.Helper()
		return taskSlotIn(t, *readDependencyWorkflow(t, source.taskWorkflowRig).TaskWorkflow, task)
	}
	bodyFor := func(slot workflowstore.TaskSlot) map[string]any {
		body := outsideTaskTakeBody(taker.issue.Key, team, slot.ReadinessRevision, "acme/source", "implementer")
		body["dependency_inputs"] = slot.DependencyInputs
		return body
	}
	for _, task := range []string{"live", "reported", "retired"} {
		slot := read(task)
		if !slot.Ready || len(slot.DependencyInputs) != 1 || slot.DependencyInputs[0].Attempt != previousInput {
			t.Fatalf("%s did not see the original prerequisite: %+v", task, slot)
		}
		key := selectedDependencyTaskPath(t, source, task)
		body := bodyFor(slot)
		grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the original outside task", source.call(t,
			http.MethodPost, "/tasks/"+key+"/take", taker.daemon, body), http.StatusOK))
		worker := taker.worker(t, "session-original-"+task)
		binding := uuid.NewString()
		wantStatus(t, "confirm the outside launch", source.call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1"+durableReportBind, taker.daemon,
			map[string]any{"team_run": team, "session": worker.Token, "binding_id": binding, "readiness_revision": source.launchRevision(t, grant.Attempt)}), http.StatusOK)
		if task == "reported" {
			wantStatus(t, "consume the original launch's result", source.submit(t, grant.Attempt, binding, worker,
				report.Facts{Summary: "Used the original input", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK)
		}
		if task == "retired" {
			wantStatus(t, "record that the unreported worker's launch retired", source.call(t, http.MethodDelete,
				"/runs/"+grant.Attempt+"/launches/1", taker.daemon, nil), http.StatusOK)
		}
		held = append(held, heldTask{key: key, task: task, binding: binding, attempt: grant.Attempt, worker: worker, body: body})
	}

	publish(prerequisite, "seed", uuid.NewString(), "session-upstream-seed", taskWorkflowHead)
	wantStatus(t, "change the producer's input without editing the consuming plan", tour.serve(producer.selection(t, uuid.NewString(), 2,
		graphTask("work", prerequisite.need("seed")))), http.StatusOK)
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
		wantStatus(t, "refuse original request replay after its exact inputs change", source.call(t,
			http.MethodPost, path+"/take", taker.daemon, old.body), http.StatusConflict)
		observe := withFields(bodyFor(slot), map[string]any{"held_attempt": old.attempt})
		wantStatus(t, "refuse observation as a usable grant after the input changes", source.call(t,
			http.MethodPost, path+"/take", taker.daemon, observe), http.StatusConflict)
		if old.task != "retired" {
			if slot.Ready {
				t.Fatalf("%s can retake while the original confirmed launch is unretired: %+v", old.task, slot)
			}
			wantStatus(t, "a new input does not displace a confirmed launch", source.call(t,
				http.MethodPost, path+"/take", taker.daemon, bodyFor(slot)), http.StatusConflict)
			closed := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "close the exact original grant", source.call(t,
				http.MethodPost, path+"/release/close", taker.daemon, map[string]string{"team_run": team, "attempt": old.attempt}), http.StatusOK))
			if closed.ReleaseID == "" || len(closed.Launches) != 1 || closed.Launches[0].Attempt != old.attempt || closed.Launches[0].Number != 1 {
				t.Fatalf("release did not census the original launch of %s: %+v", old.task, closed)
			}
			reopen := map[string]any{"team_run": team, "release_id": closed.ReleaseID, "ended": []workflowstore.LaunchEnd{}}
			wantStatus(t, "a missing launch proof cannot open the task", source.call(t, http.MethodPost,
				path+"/release/open", taker.daemon, reopen), http.StatusConflict)
			reopen["ended"] = []workflowstore.LaunchEnd{{Attempt: old.attempt, Number: 1, BindingID: old.binding}}
			wantStatus(t, "a binding cannot open an outside launch before its end is recorded", source.call(t, http.MethodPost,
				path+"/release/open", taker.daemon, reopen), http.StatusConflict)
			endedAt := time.Now()
			wantStatus(t, "record the original launch end", source.call(t, http.MethodPut,
				"/runs/"+old.attempt+"/launches/1/execution", taker.daemon,
				stoppedOutsideExecution(team, old.binding, old.worker.Token, endedAt)), http.StatusOK)
			wantStatus(t, "open after exact launch end proof", source.call(t, http.MethodPost,
				path+"/release/open", taker.daemon, reopen), http.StatusOK)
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
		next := decodeBody[taskTakeResult](t, wantStatus(t, "take with the replacement exact basis", source.call(t,
			http.MethodPost, path+"/take", taker.daemon, fresh), http.StatusOK))
		if next.Attempt == "" || next.Attempt == old.attempt || next.TeamRun != team {
			t.Fatalf("retake returned %+v for the old %s attempt %s", next, old.task, old.attempt)
		}
		replayed := decodeBody[taskTakeResult](t, wantStatus(t, "replay the new exact request without minting another grant", source.call(t,
			http.MethodPost, path+"/take", taker.daemon, fresh), http.StatusOK))
		if replayed != next {
			t.Fatalf("retry changed grant from %+v to %+v", next, replayed)
		}
		wantStatus(t, "the old worker cannot receive work again", source.call(t, http.MethodGet,
			"/runs/"+old.attempt+"/launches/1?task="+old.key, old.worker, nil), http.StatusConflict)
		view := *readDependencyWorkflow(t, source.taskWorkflowRig).TaskWorkflow
		attempt := taskAttemptIn(t, view, next.Attempt)
		if !attempt.Current || !taskSlotIn(t, view, old.task).LaunchReady || attempt.Previous != old.attempt ||
			len(attempt.Definition.DependencyInputs) != 1 || attempt.Definition.DependencyInputs[0].Attempt != nextInput {
			t.Fatalf("new attempt does not bind the original task to the new result: %+v", attempt)
		}
		worker := taker.worker(t, "session-replacement-"+old.task)
		binding := uuid.NewString()
		launch := "/runs/" + next.Attempt + "/launches/1"
		confirmation := map[string]any{"team_run": team, "session": worker.Token, "binding_id": binding,
			"readiness_revision": source.launchRevision(t, next.Attempt)}
		for range 2 {
			wantStatus(t, "confirm the same replacement launch", source.call(t, http.MethodPut, launch+durableReportBind, taker.daemon, confirmation), http.StatusOK)
		}
		work := source.requestFor(t, http.MethodGet, launch+"?task="+old.key, taker.daemon, nil)
		work.Header.Set("X-Dispatch-Task-Session", worker.Token)
		work.Header.Set("X-Dispatch-Task-Team", team)
		work.Header.Set("X-Dispatch-Task-Binding", binding)
		wantStatus(t, "receive work for the new exact launch", source.serve(work), http.StatusOK)
		receipt := decodeBody[report.Receipt](t, wantStatus(t, "accept work on the replacement basis", source.submit(t, next.Attempt, binding, worker,
			report.Facts{Summary: "Used the replacement input", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK))
		after := *readDependencyWorkflow(t, source.taskWorkflowRig).TaskWorkflow
		replacement := taskAttemptIn(t, after, next.Attempt)
		if receipt.Status != report.Accepted || !receipt.ForLaunch(source.issue.Key, next.Attempt, 1, worker.Token) ||
			len(replacement.Launches) != 1 || replacement.Report == nil || replacement.Report.ID != receipt.ID {
			t.Fatalf("replacement did not retain a single authored launch receipt: %+v, %+v", receipt, replacement)
		}
		if old.task == "retired" {
			endedAt := time.Now()
			wantStatus(t, "record the successor's exact execution end", source.call(t, http.MethodPut,
				launch+"/execution", taker.daemon, stoppedOutsideExecution(team, binding, worker.Token, endedAt)), http.StatusOK)
			wantStatus(t, "retire the successor after its exact end", source.call(t,
				http.MethodDelete, launch+"?cancel=true", taker.daemon, nil), http.StatusOK)
			requireOutsidePredecessorEnd(t, source.taskWorkflowRig, taker.daemon, team, path, next.Attempt, old.attempt, old.binding)
		}
	}
	if got := readDependencyWorkflow(t, source.taskWorkflowRig); len(got.Attempts) != 6 {
		t.Fatalf("expected exactly one replacement per original task, got %+v", got.Attempts)
	}
}

func TestOutsideLaunchPlacementDoesNotAuthorizeAnotherHolder(t *testing.T) {
	source := newTaskWorkflowRig(t)
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "acme/source")
	source.setPlan(t, graphTask("work"))
	held := takeOutsideTaskForRecovery(t, source, "work")
	other, otherRun := activeTaskTeam(t, source.routeTour)
	if other.issue.Key == held.taker.issue.Key || otherRun == held.grant.TeamRun {
		t.Fatal("the test did not create a second holder")
	}

	view, slot := held.read(t)
	before := taskAttemptIn(t, *view.TaskWorkflow, held.grant.Attempt)
	launch := "/runs/" + held.grant.Attempt + "/launches/1"
	binding := report.Binding{
		TeamRun: held.grant.TeamRun, Session: held.worker.Token, BindingID: held.binding,
		ReadinessRevision: slot.ReadinessRevision, Repository: "acme/source",
	}
	wantStatus(t, "the source issue's daemon cannot confirm the executing team's launch",
		source.call(t, http.MethodPut, launch, source.daemon, binding), http.StatusForbidden)
	wantStatus(t, "an unrelated daemon cannot confirm the executing team's launch",
		source.call(t, http.MethodPut, launch, other.daemon, binding), http.StatusForbidden)
	confirm := func() report.Placement {
		t.Helper()
		answer := decodeBody[report.Confirmation](t, wantStatus(t, "confirm the placed outside launch as its actual holder",
			source.call(t, http.MethodPut, launch, held.taker.daemon, binding), http.StatusOK))
		if answer.Placement == nil || answer.Placement.Repository != binding.Repository ||
			answer.Placement.Workspace != "issue" || answer.Placement.PlaceKey != source.issue.Key {
			t.Fatalf("confirmation returned a different placement: %+v", answer.Placement)
		}
		return *answer.Placement
	}
	placement := confirm()

	request := func(team string, daemon tourCaller) *httptest.ResponseRecorder {
		t.Helper()
		q := source.requestFor(t, http.MethodGet, launch+"?task="+held.grant.Task, daemon, nil)
		q.Header.Set("X-Dispatch-Task-Session", binding.Session)
		q.Header.Set("X-Dispatch-Task-Team", team)
		q.Header.Set("X-Dispatch-Task-Binding", binding.BindingID)
		return source.serve(q)
	}
	wantStatus(t, "the same placed launch refuses a different holder run", request(otherRun, held.taker.daemon), http.StatusForbidden)
	wantStatus(t, "the other project's daemon cannot receive the same placed launch", request(held.grant.TeamRun, other.daemon), http.StatusForbidden)
	wantStatus(t, "the real holder can still receive the same placed launch", request(held.grant.TeamRun, held.taker.daemon), http.StatusOK)

	wrong := binding
	wrong.TeamRun = otherRun
	wantStatus(t, "the same physical placement cannot confirm the wrong outside holder",
		source.call(t, http.MethodPut, launch, held.taker.daemon, wrong), http.StatusConflict)
	wrong = binding
	wrong.Repository = "acme/other"
	wantStatus(t, "the right holder cannot confirm a different repository",
		source.call(t, http.MethodPut, launch, held.taker.daemon, wrong), http.StatusConflict)

	after, _ := held.read(t)
	if got := taskAttemptIn(t, *after.TaskWorkflow, held.grant.Attempt); len(after.Attempts) != len(view.Attempts) ||
		got.TeamRun != before.TeamRun || !reflect.DeepEqual(got.Launches, before.Launches) || !reflect.DeepEqual(confirm(), placement) {
		t.Fatal("a refused holder or placement changed the original attempt or launch")
	}
}
