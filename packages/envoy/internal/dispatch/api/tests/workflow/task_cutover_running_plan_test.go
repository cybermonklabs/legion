//go:build testhooks

package workflow_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestAnImportedAttemptCycleKeepsItsLivePredecessorOnce(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	worker := rig.Worker(t, "session-cyclic-predecessor")
	unrelated := rig.Worker(t, "session-cyclic-unrelated")
	importID, planID, team := uuid.NewString(), uuid.NewString(), uuid.NewString()
	a, b, binding := uuid.NewString(), uuid.NewString(), uuid.NewString()
	shipped, checked, receipt := uuid.NewString(), uuid.NewString(), uuid.NewString()
	kept := []map[string]any{
		{"id": "shipped", "role": "implementer", "merges": false},
		apitest.GraphTester("check", "shipped"),
	}
	repair := map[string]any{"id": "work", "role": "reviewer"}
	marked := apitest.WithFields(repair, map[string]any{"fixes_defect": receipt})
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": importID, "team_run": team,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": append(slices.Clone(kept), marked)},
		"attempts": []map[string]any{
			{"id": a, "task": "work", "team_run": team, "previous_attempt": b, "launches": []map[string]any{
				{"number": 1, "session": worker.Token, "binding_id": binding,
					"placement": map[string]any{"workspace": "issue", "place_key": "default/work"}},
			}},
			{"id": b, "task": "work", "team_run": team, "current": true, "previous_attempt": a},
			{"id": shipped, "task": "shipped", "team_run": team},
			{"id": checked, "task": "check", "team_run": team, "inputs": []report.AttemptInput{{Attempt: shipped, Attests: true}},
				"launches": []map[string]any{{"number": 1, "session": unrelated.Token, "binding_id": uuid.NewString(),
					"retired": true, "placement": map[string]any{"workspace": "issue", "place_key": "default/check"}}},
				"report": report.Receipt{ID: receipt, Issue: rig.Issue.Key, Run: checked, Launch: 1, Session: unrelated.Token,
					Status: report.Historical, Facts: report.Facts{Summary: "The shipped work failed", Verdict: "fail", Commit: apitest.TaskWorkflowHead}}},
		},
	}), importID, planID, 1)
	apitest.SeedExec(t, rig.Database, "the imported repair's existing defect",
		`insert into workflow_task_defects (issue_key, attempt, receipt) values ($1, $2, $3)`, rig.Issue.Key, shipped, receipt)

	selectPlan := func(id string, generation int, tasks []map[string]any, cancellations ...report.PlanTaskCancellation) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Call(t, http.MethodPut, "/plans/"+id, rig.Daemon, map[string]any{
			"source": "default", "generation": generation, "tasks": tasks, "cancellations": cancellations,
		})
	}
	untagged, cancelled := uuid.NewString(), uuid.NewString()
	apitest.WantStatus(t, "remove just the selected definition's repair marker",
		selectPlan(untagged, 2, append(slices.Clone(kept), repair)), http.StatusOK)
	read := func() (*workflowstore.TaskWorkflow, workflowstore.RunLaunch) {
		t.Helper()
		workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue.Key)
		if err != nil {
			t.Fatal(err)
		}
		launch, err := workflowstore.ReadRunLaunch(t.Context(), rig.Database.Pool, rig.Issue.Key, a, 1)
		if err != nil {
			t.Fatal(err)
		}
		return workflow, launch
	}
	workflow, bindingBefore := read()
	slot := apitest.TaskSlotIn(t, *workflow, "work")
	selectedTask := workflow.Plan.TaskByKey(slot.Key)
	held, earlier := workflow.Attempt(b), workflow.Attempt(a)
	if workflow.Plan == nil || workflow.Plan.ID != untagged || selectedTask == nil || selectedTask.FixesDefect != "" ||
		!slices.Equal(workflow.Defects, []report.TaskDefect{{Attempt: shipped, Receipt: receipt}}) ||
		slot.Attempt != b || held == nil || earlier == nil || held.Previous != a || earlier.Previous != b ||
		len(held.Launches) != 0 || earlier.Definition.FixesDefect != receipt ||
		len(earlier.Launches) != 1 || earlier.Launches[0].EndedAt != nil ||
		bindingBefore.Session != worker.Token || bindingBefore.BindingID != binding || bindingBefore.Retired {
		t.Fatal("the unmarked plan did not retain the imported cycle, the original live binding and its defect")
	}
	count := 0
	for attempt, launch := range workflow.UnendedTaskLaunches(held) {
		if count != 0 || attempt.ID != a || launch.Number != 1 || launch.Session != worker.Token {
			t.Fatalf("unexpected launch in the imported custody: attempt %s, launch %d", attempt.ID, launch.Number)
		}
		count++
	}
	if count != 1 {
		t.Fatal("the launch census skipped the imported live predecessor")
	}

	const reason = "Stop this repair without stopping the other work."
	const prefix = "Task `work` was cancelled."
	const body = prefix + " Reason: " + reason
	noticeID := func(want int) string {
		t.Helper()
		var id string
		var count, addressed int
		err := rig.Database.Pool.QueryRow(t.Context(), `
			select coalesce(min(m.id::text), ''), count(*),
				count(*) filter (where m.body = $1 and m.target = 'session:' || $2 and i.addressee = $2 and i.delivery = 'aside')
			from messages m left join delivery_intents i on i.post_kind = 'message' and i.post_id = m.id
			where left(m.body, length($3::text)) = $3`, body, worker.Token, prefix).Scan(&id, &count, &addressed)
		if err != nil || count != want || addressed != want {
			t.Fatalf("cancellation notices: total %d, for original worker %d, want %d: %v", count, addressed, want, err)
		}
		return id
	}
	apitest.RequireRefused(t, selectPlan(cancelled, 3, kept), http.StatusBadRequest, apicode.PlanInput.Name(), "running defect repair task work")
	afterRefusal, bindingAfter := read()
	if afterRefusal.Plan.ID != untagged || afterRefusal.Revision != workflow.Revision ||
		!reflect.DeepEqual(apitest.TaskSlotIn(t, *afterRefusal, "work"), slot) ||
		!reflect.DeepEqual(afterRefusal.Attempt(a), earlier) || !reflect.DeepEqual(bindingAfter, bindingBefore) {
		t.Fatal("a reasonless omission changed the selected plan, the retry's custody or the live predecessor")
	}
	noticeID(0)

	disposition := report.PlanTaskCancellation{Task: "work", Reason: reason}
	first := apitest.WantStatus(t, "cancel the original repair with a reason", selectPlan(cancelled, 3, kept, disposition), http.StatusOK)
	id := noticeID(1)
	replay := apitest.WantStatus(t, "replay the cancellation", selectPlan(cancelled, 3, kept, disposition), http.StatusOK)
	if noticeID(1) != id || replay.Body.String() != first.Body.String() {
		t.Fatal("the cancellation replay changed the reply or the original worker's notice")
	}
	afterCancel, _ := read()
	removed := apitest.TaskSlotIn(t, *afterCancel, "work")
	if afterCancel.Plan.ID != cancelled || removed.Attempt != b || !removed.Cancelled || removed.CancelReason == nil || *removed.CancelReason != reason {
		t.Fatalf("explicit cancellation did not record the reason against the selected retry: %+v", removed)
	}
	route := rig.RequireMounted(t, http.MethodGet, "/messages/{id}")
	getNotice := func(caller testserver.TourCaller) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Serve(rig.Request(t, route, testserver.TourRequest{
			Path: map[string]string{"id": id}, Query: url.Values{"session": {caller.Token}}, As: caller,
		}, ""))
	}
	message := apitest.DecodeBody[model.Message](t, apitest.WantStatus(t, "read the reason as the original worker", getNotice(worker), http.StatusOK))
	if message.ID != id || message.Target == nil || *message.Target != "session:"+worker.Token || message.Body != body {
		t.Fatalf("the original worker did not read the exact cancellation notice: %+v", message)
	}
	if response := getNotice(unrelated); response.Code != http.StatusNotFound && response.Code != http.StatusForbidden {
		t.Fatalf("an unrelated authenticated worker read the reason: HTTP %d", response.Code)
	}
	t.Log("cyclic repair: omission refused with no notice; cancellation and replay kept one authenticated reason for the original worker")
}

func TestTaskCutoverImportedPlanKeepsRunningWhenAnEquivalentSelectionIsRefused(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	team := uuid.NewString()
	worker := rig.Worker(t, "session-running-implementer")
	importID, planID, running := uuid.NewString(), uuid.NewString(), uuid.NewString()
	tasks := []map[string]any{
		{"id": "build", "role": "implementer", "merges": false},
		{"id": "docs", "role": "implementer", "merges": false},
	}
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": importID,
		"plan":      map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": tasks},
		"attempts": []map[string]any{{"id": running, "task": "build", "team_run": team, "current": true,
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": uuid.NewString(),
				"placement": map[string]any{"workspace": "issue", "place_key": "default/build"}}}}},
	}), importID, planID, 1)
	testserver.ActivateTaskTeamRun(t, rig, team)
	type workflow struct {
		Plan     model.PlanRecord  `json:"plan"`
		Attempts []json.RawMessage `json:"attempts"`
		Slots    []json.RawMessage `json:"tasks"`
		Revision int64             `json:"revision"`
	}
	read := func() workflow {
		t.Helper()
		return apitest.DecodeBody[workflow](t, apitest.WantStatus(t, "read the imported workflow",
			rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	before := read()
	if before.Plan.ID != planID || len(before.Plan.Tasks) != 2 {
		t.Fatalf("the fixture did not keep the imported plan %s: %+v", planID, before.Plan)
	}
	fresh := uuid.NewString()
	selection := map[string]any{"source": "default", "generation": 1, "tasks": tasks}
	apitest.WantStatus(t, "the daemon's equivalent new plan once the plan task has a holder",
		rig.Call(t, http.MethodPut, "/plans/"+fresh, rig.Daemon, selection), http.StatusForbidden)
	if after := read(); !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused selection changed the imported workflow: before %+v, after %+v", before, after)
	}
	var stored bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select exists (select from workflow_nodes where kind = 'plan' and id = $1)`,
		fresh).Scan(&stored); err != nil || stored {
		t.Fatalf("the refused selection stored plan %s: %t, %v", fresh, stored, err)
	}
	next := rig.Take(t, "docs", team)
	now := testserver.TaskSettlementFixture{TaskWorkflowRig: rig}.Workflow(t)
	if build, docs := apitest.TaskSlotIn(t, now, "build"), apitest.TaskSlotIn(t, now, "docs"); build.Attempt != running || docs.Attempt != next ||
		len(apitest.TaskAttemptIn(t, now, running).Launches) != 1 {
		t.Fatalf("the imported plan did not keep its running attempt %s beside the next task %s: %+v, %+v", running, next, build, docs)
	}
	holder := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the plan holder",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)).PlanCustody
	if holder == nil || holder.Attempt == "" {
		t.Fatalf("the plan task has no holder: %+v", holder)
	}
	relay := apitest.WithFields(selection, map[string]any{"plan_attempt": holder.Attempt, "architect_session": "session-architect"})
	apitest.WantStatus(t, "the plan holder replays the existing imported plan",
		rig.Call(t, http.MethodPut, "/plans/"+planID, rig.Daemon, relay), http.StatusOK)
	apitest.WantStatus(t, "the plan holder selects the tasks with an attestation",
		rig.Call(t, http.MethodPut, "/plans/"+fresh, rig.Daemon,
			apitest.WithFields(relay, map[string]any{"tasks": append(tasks, apitest.GraphTester("check", "build", "docs"))})), http.StatusOK)
}

func TestTaskCutoverCancellationRequiresAnArchiveForABoundPullBeforeTheFirstAttempt(t *testing.T) {
	t.Parallel()
	const repo, pull = "acme/widgets", 73
	rig := testserver.NewTaskWorkflowRig(t)
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	pullReads := testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
	const work = ":::plan_task{#work role=\"implementer\"}\nImplement the original work.\n:::\n"
	doc := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", work)
	testserver.UploadIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", work+"\nBind the existing pull request.\n")
	testserver.UploadIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", "No task remains.\n")
	testserver.AwaitSettled(t, rig.Database, doc.ID)
	plan, importID := uuid.NewString(), uuid.NewString()
	task := map[string]any{"id": "work", "block_id": doc.RefKey + "#work@1", "role": "implementer", "merges": false}
	input := func(version int, tasks []map[string]any) map[string]any {
		return map[string]any{"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": version, "tasks": tasks}
	}
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": importID, "plan": apitest.WithFields(input(1, []map[string]any{task}), map[string]any{"id": plan}),
	}), importID, plan, 1)
	put := func(body map[string]any) *httptest.ResponseRecorder {
		return rig.Call(t, http.MethodPut, "/plans/"+plan, rig.Daemon, body)
	}
	bound := apitest.WithFields(task, map[string]any{"pull_request": pull})
	apitest.WantStatus(t, "bind the open pull to the imported task", put(input(2, []map[string]any{bound})), http.StatusOK)
	testserver.ActivateTaskTeam(t, rig)
	read := func() legionkit.IssueWorkflowSnapshotForTest {
		t.Helper()
		return apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the imported plan and bound pull",
			rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	before := read()
	slot := apitest.TaskSlotIn(t, *before.TaskWorkflow, "work")
	if before.Plan == nil || before.Plan.ID != plan || len(before.Plan.Tasks) != 1 || before.PlanCustody == nil ||
		before.PlanCustody.Attempt == "" || slot.Attempt != "" || slot.Cancelled ||
		slices.ContainsFunc(before.Attempts, func(a workflowstore.TaskAttempt) bool { return a.TaskKey == slot.Key }) {
		t.Fatalf("want the imported one-task plan with custody and no task attempt: plan %+v slot %+v attempts %+v", before.Plan, slot, before.Attempts)
	}
	repositoryID, pullID := apitest.TestPullIDs(repo, pull)
	var taskKey, head, state string
	var gotRepositoryID, gotPullID int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select p.task_key, p.original_repository_id, p.original_pull_request_id, h.head_sha, h.state
		from workflow_task_pull_requests p join pull_request_heads h using (repo, number)
		where p.issue_key = $1 and p.repo = $2 and p.number = $3`, rig.Issue.Key, repo, pull).
		Scan(&taskKey, &gotRepositoryID, &gotPullID, &head, &state); err != nil || pullReads.Load() == 0 ||
		taskKey != slot.Key || gotRepositoryID != repositoryID || gotPullID != pullID || head != apitest.TaskWorkflowHead || state != "open" {
		t.Fatalf("binding = %q, repository %d, pull %d, %s at %s (provider reads %d, error %v), want %q, %d, %d, open at %s",
			taskKey, gotRepositoryID, gotPullID, state, head, pullReads.Load(), err, slot.Key, repositoryID, pullID, apitest.TaskWorkflowHead)
	}
	const reason = "Retire the task and keep the pushed revision."
	cancel := apitest.WithFields(input(3, []map[string]any{}), map[string]any{
		"plan_attempt": before.PlanCustody.Attempt, "architect_session": "session-architect",
		"cancellations": []map[string]string{{"task": "work", "reason": reason}},
	})
	apitest.RequireRefused(t, put(cancel), http.StatusBadRequest, apicode.PlanInput.Name(), "needs its verified remote archive")
	if after := read(); !reflect.DeepEqual(before, after) {
		t.Fatalf("cancellation without an archive changed the imported workflow: plan %+v attempts %+v", after.Plan, after.Attempts)
	}
}

func TestTaskCutoverUnattestedImportsGainNoCheckerAndAnAddedReviewerHoldsDelivery(t *testing.T) {
	requireNoChecker := func(t *testing.T, rig testserver.TaskWorkflowRig, imported ...string) {
		t.Helper()
		w := apitest.DecodeBody[struct {
			Plan  model.PlanRecord         `json:"plan"`
			Tasks []workflowstore.TaskSlot `json:"tasks"`
		}](t, apitest.WantStatus(t, "read the imported workflow", rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
		if len(w.Plan.Tasks) != len(imported) {
			t.Fatalf("the import selected tasks %+v, want exactly %v", w.Plan.Tasks, imported)
		}
		for _, task := range w.Plan.Tasks {
			if len(task.Attests) != 0 || !slices.Contains(imported, task.ID) {
				t.Fatalf("the import added or changed checking task %+v, want only %v with no attestation", task, imported)
			}
		}
		for _, slot := range w.Tasks {
			if !slices.Contains(imported, slot.ID) && slot.Role != "merger" && slot.Role != "retro" {
				t.Fatalf("the import added task %s with role %s beside %v", slot.ID, slot.Role, imported)
			}
		}
	}

	positional := testserver.NewTaskWorkflowRig(t)
	var reviewID string
	if err := positional.Database.Pool.QueryRow(t.Context(), `select 'converted-' || md5(jsonb_build_array($1::text, 1, 'build', 2)::text)`,
		positional.Issue.Key).Scan(&reviewID); err != nil {
		t.Fatalf("derive the converted review task: %v", err)
	}
	reviewer := positional.Worker(t, "session-converted-reviewer")
	importID, planID, reviewing := uuid.NewString(), uuid.NewString(), uuid.NewString()
	apitest.CheckImportReceipt(t, positional.Call(t, http.MethodPut, "/workflow/import", positional.Daemon, map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{
			{"id": "build", "role": "implementer", "type": "implementation", "merges": false},
			{"id": reviewID, "role": "reviewer", "type": "review", "needs": []string{"build"}, "merges": false},
		}},
		"attempts": []map[string]any{{"id": reviewing, "task": reviewID, "legacy_task": "build", "legacy_place": 2,
			"team_run": uuid.NewString(), "current": true, "launches": []map[string]any{{"number": 1, "session": reviewer.Token,
				"binding_id": uuid.NewString(), "placement": map[string]any{"workspace": "issue", "place_key": "default/" + reviewID}}}}},
	}), importID, planID, 1)
	requireNoChecker(t, positional, "build", reviewID)

	f := testserver.NewTaskSettlementFixture(t)
	const work = ":::plan_task{#work}\nImplement the change.\n:::\n"
	doc := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "plan.md", work)
	implementer := f.Worker(t, "session-imported-implementer")
	importID, planID, implementing, binding := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	apitest.CheckImportReceipt(t, f.Call(t, http.MethodPut, "/workflow/import", f.Daemon, map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 1,
			"tasks": []map[string]any{{"id": "work", "block_id": doc.RefKey + "#work@1", "role": "implementer", "merges": true}}},
		"attempts": []map[string]any{{"id": implementing, "task": "work", "team_run": f.Team, "current": true,
			"launches": []map[string]any{{"number": 1, "session": implementer.Token, "agent_key": implementer.Token, "binding_id": binding,
				"placement": map[string]any{"workspace": "issue", "place_key": f.Issue.Key, "repository": apitest.SettlementRepo,
					"pull_request": apitest.SettlementPull, "revision": apitest.TaskWorkflowHead}}}}},
	}), importID, planID, 1)
	requireNoChecker(t, f.TaskWorkflowRig, "work")

	if uploaded := testserver.UploadIssueDocument(t, f.Handler, f.Issue.Key, "plan.md", work+"\n:::plan_task{#review}\nReview the change.\n:::\n"); uploaded.ID != doc.ID {
		t.Fatalf("the review went to document %s, want %s", uploaded.ID, doc.ID)
	}
	testserver.AwaitSettled(t, f.Database, doc.ID)
	revised := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "a later version adds an independent reviewer",
		f.Call(t, http.MethodPut, "/plans/"+planID, f.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 2, "tasks": []map[string]any{
				{"id": "work", "role": "implementer", "merges": true},
				{"id": "review", "role": "reviewer", "attests": []string{"work"}},
			}}), http.StatusOK))
	if len(revised.Tasks) != 2 || revised.Tasks[0].BlockID != doc.RefKey+"#work@1" || !slices.Equal(revised.Tasks[1].Attests, []string{"work"}) {
		t.Fatalf("the later version did not keep the imported work and add its reviewer: %+v", revised)
	}
	if _, err := f.Database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key); err != nil {
		t.Fatal(err)
	}
	f.ReportFor(t, implementing, binding, implementer, report.Facts{Summary: "The change is ready", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	reported := f.Workflow(t)
	if !apitest.TaskSlotIn(t, reported, "review").Ready {
		t.Fatalf("the implementer's pass did not open the added review: %+v", reported.Tasks)
	}
	for _, slot := range generatedRoleSlots(reported, "work", "review") {
		if slot.Ready {
			t.Fatalf("generated task %s became ready before the added review", slot.Key)
		}
	}
	review := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), "review"))
	added := f.Worker(t, "session-added-reviewer")
	f.ReportReview(t, review, f.ConfirmAt(t, review, added, apitest.TaskWorkflowHead), added, "pass")
	standing := f.Workflow(t)
	if pass := apitest.TaskAttemptIn(t, standing, review); !pass.PassStands || !slices.Contains(pass.Independent, apitest.TaskSlotIn(t, standing, "work").Key) {
		t.Fatalf("the added review did not stand as the imported work's independent pass: %+v", pass)
	}
	merger := slices.IndexFunc(generatedRoleSlots(standing, "work", "review"), func(slot workflowstore.TaskSlot) bool {
		return slot.Role == "merger" && slot.Ready
	})
	if merger < 0 {
		t.Fatalf("the standing review left no ready merger: %+v", generatedRoleSlots(standing, "work", "review"))
	}
}
