//go:build testhooks

package workflow_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type claimStepView struct {
	Name      string     `json:"name"`
	State     string     `json:"state"`
	StartedAt *time.Time `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
}

type claimStepReceipt struct {
	Task            string        `json:"task"`
	Step            claimStepView `json:"step"`
	UnfinishedNeeds []string      `json:"unfinished_needs"`
}

func TestClaimStepsUseTheServerClockWithoutMakingLegionRuns(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	person := testserver.TourPerson("alice")
	holder := rig.Worker(t, "claim-work-worker")
	other := rig.Worker(t, "claim-work-other")
	apitest.WantStatus(t, "take the ordinary claim", rig.Call(t, http.MethodPut, "/claim", holder, map[string]any{}), http.StatusOK)
	planID := uuid.NewString()
	plan := func(version int, tasks ...map[string]any) map[string]any {
		return map[string]any{"id": planID, "previous_version": version - 1, "version": version, "tasks": tasks}
	}
	prepare := map[string]any{"id": "prepare"}
	deliver := map[string]any{"id": "deliver", "needs": []string{"prepare"}}
	verify := map[string]any{"id": "verify", "steps": []string{"tester", "reviewer"}}
	apitest.WantStatus(t, "write a plan with and without named steps",
		rig.Call(t, http.MethodPut, claimPlanPath, holder, plan(1, prepare, deliver, verify)), http.StatusOK)

	path := func(task string) string { return "/claim-steps/" + task + "/state" }
	change := func(task, action, named string) claimStepReceipt {
		t.Helper()
		body := map[string]any{"action": action}
		if named != "" {
			body["step"] = named
		}
		return apitest.DecodeBody[claimStepReceipt](t, apitest.WantStatus(t, action+" "+task,
			rig.Call(t, http.MethodPut, path(task), holder, body), http.StatusOK))
	}
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path("deliver"), other, map[string]any{"action": "start"}),
		http.StatusForbidden, "STEP_WRITER", "ordinary claim")
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path("deliver"), holder, map[string]any{"action": "start", "step": "unknown"}),
		http.StatusBadRequest, "PLAN_INPUT", "unknown")
	before := apitest.DatabaseCut(t, rig.Database).Time()
	started := apitest.DecodeBody[claimStepReceipt](t, apitest.WantStatus(t, "start with a client timestamp",
		rig.Call(t, http.MethodPut, path("deliver"), holder, map[string]any{"action": "start", "started_at": "2000-01-01T00:00:00Z"}), http.StatusOK))
	after := apitest.DatabaseCut(t, rig.Database).Time()
	if started.Task != "deliver" || started.Step.Name != "deliver" || started.Step.State != "running" ||
		started.Step.StartedAt == nil || started.Step.StartedAt.Before(before) || started.Step.StartedAt.After(after) ||
		started.Step.EndedAt != nil || !slices.Equal(started.UnfinishedNeeds, []string{"prepare"}) {
		t.Fatalf("start should record the task name and the server time, with one unfinished need: %+v", started)
	}
	prepared := change("prepare", "done", "")
	if prepared.Step.State != "done" || prepared.Step.StartedAt != nil || prepared.Step.EndedAt == nil {
		t.Fatalf("done without start should leave the start unknown: %+v", prepared)
	}
	finished := change("deliver", "done", "")
	if finished.Step.State != "done" || finished.Step.StartedAt == nil || !finished.Step.StartedAt.Equal(*started.Step.StartedAt) ||
		finished.Step.EndedAt == nil || finished.Step.EndedAt.Before(*started.Step.StartedAt) {
		t.Fatalf("done should keep the recorded start and add an end: %+v", finished)
	}
	reopened := change("deliver", "start", "")
	if reopened.Step.State != "running" || reopened.Step.StartedAt == nil || reopened.Step.StartedAt.Before(*finished.Step.EndedAt) ||
		reopened.Step.EndedAt != nil || len(reopened.UnfinishedNeeds) != 0 {
		t.Fatalf("start after done should reopen the task with a new start and no warning: %+v", reopened)
	}
	dropped := change("verify", "drop", "tester")
	if dropped.Step.Name != "tester" || dropped.Step.State != "dropped" || dropped.Step.StartedAt != nil || dropped.Step.EndedAt == nil {
		t.Fatalf("drop should record the named step's end: %+v", dropped)
	}

	apitest.WantStatus(t, "revise the outline without changing work already recorded",
		rig.Call(t, http.MethodPut, claimPlanPath, holder, plan(2, deliver, prepare, verify)), http.StatusOK)
	type taskView struct {
		Task       string          `json:"task"`
		ClaimSteps []claimStepView `json:"claim_steps"`
	}
	read := apitest.DecodeBody[struct {
		ClaimTasks []taskView         `json:"claim_tasks"`
		Runs       []model.StepRecord `json:"runs"`
	}](t, apitest.WantStatus(t, "read the claim states and historical runs",
		rig.Call(t, http.MethodGet, "/runs", person, nil), http.StatusOK))
	if len(read.Runs) != 0 || len(read.ClaimTasks) != 3 || read.ClaimTasks[0].Task != "deliver" ||
		len(read.ClaimTasks[0].ClaimSteps) != 1 || read.ClaimTasks[0].ClaimSteps[0].State != "running" ||
		len(read.ClaimTasks[1].ClaimSteps) != 1 || read.ClaimTasks[1].ClaimSteps[0].State != "done" ||
		len(read.ClaimTasks[2].ClaimSteps) != 2 || read.ClaimTasks[2].ClaimSteps[0].State != "dropped" ||
		read.ClaimTasks[2].ClaimSteps[1].State != "not started" {
		t.Fatalf("expected the revised claim outline with each recorded state, and no run: %+v", read)
	}
	type taskPage struct {
		Items      []model.StepTask `json:"items"`
		ClaimTasks []taskView       `json:"claim_tasks"`
		Total      int              `json:"total"`
		Limit      int              `json:"limit"`
		Offset     int              `json:"offset"`
	}
	first := apitest.DecodeBody[taskPage](t, apitest.WantStatus(t, "read the first task page",
		rig.Call(t, http.MethodGet, "/step-tasks?limit=1", person, nil), http.StatusOK))
	if first.Total != 0 || first.Limit != 1 || first.Offset != 0 || len(first.Items) != 0 ||
		len(first.ClaimTasks) != 3 || first.ClaimTasks[0].Task != "deliver" ||
		len(first.ClaimTasks[0].ClaimSteps) != 1 || first.ClaimTasks[0].ClaimSteps[0].StartedAt == nil ||
		!first.ClaimTasks[0].ClaimSteps[0].StartedAt.Equal(*reopened.Step.StartedAt) {
		t.Fatalf("only the first page should carry the claim outline, outside the item count: %+v", first)
	}
	next := apitest.DecodeBody[taskPage](t, apitest.WantStatus(t, "read a later task page",
		rig.Call(t, http.MethodGet, "/step-tasks?limit=1&offset=1", person, nil), http.StatusOK))
	if next.Total != 0 || next.Limit != 1 || len(next.Items) != 0 || next.ClaimTasks != nil {
		t.Fatalf("a later page should keep the old item count and omit the claim outline: %+v", next)
	}
	workflow := apitest.DecodeBody[struct {
		Plan     *model.PlanRecord
		Attempts []json.RawMessage
	}](t, apitest.WantStatus(t, "read Legion workflow after claim step writes",
		rig.Call(t, http.MethodGet, "/workflow", person, nil), http.StatusOK))
	if workflow.Plan != nil || len(workflow.Attempts) != 0 {
		t.Fatalf("claim actions made runnable work: %+v", workflow)
	}

	events := apitest.DecodeBody[struct{ Items []apitest.FeedEvent }](t,
		apitest.WantStatus(t, "read the history of step changes", rig.Call(t, http.MethodGet, "/events", person, nil), http.StatusOK))
	var oldEndFound bool
	for _, event := range events.Items {
		if event.Type != "issue.claim_step_changed" {
			continue
		}
		var payload claimStepReceipt
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Task == "deliver" && payload.Step.State == "done" && payload.Step.EndedAt != nil && payload.Step.EndedAt.Equal(*finished.Step.EndedAt) {
			oldEndFound = true
		}
	}
	if !oldEndFound {
		t.Fatal("the old end time disappeared from the issue events after reopening the task")
	}
	apitest.WantStatus(t, "release the claim", rig.Call(t, http.MethodDelete, "/claim", holder, map[string]any{}), http.StatusOK)
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path("deliver"), holder, map[string]any{"action": "done"}),
		http.StatusForbidden, "STEP_WRITER", "ordinary claim")
}

func TestClaimStepsFeedProgressTimelineAndMilestones(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	person := testserver.TourPerson("alice")
	holder := rig.Worker(t, "claim-milestone-worker")
	apitest.WantStatus(t, "take the ordinary claim", rig.Call(t, http.MethodPut, "/claim", holder, map[string]any{}), http.StatusOK)
	apitest.WantStatus(t, "save claim steps", rig.Call(t, http.MethodPut, claimPlanPath, holder, map[string]any{
		"id": uuid.NewString(), "previous_version": 0, "version": 1,
		"tasks": []map[string]any{
			{"id": "prepare", "steps": []string{"tester"}},
			{"id": "deliver", "needs": []string{"prepare"}},
			{"id": "obsolete"},
		},
	}), http.StatusOK)
	done := apitest.DecodeBody[claimStepReceipt](t, apitest.WantStatus(t, "record a direct completion",
		rig.Call(t, http.MethodPut, "/claim-steps/prepare/state", holder, map[string]string{"action": "done", "step": "tester"}), http.StatusOK))
	apitest.WantStatus(t, "start the delivery", rig.Call(t, http.MethodPut, "/claim-steps/deliver/state", holder, map[string]string{"action": "start"}), http.StatusOK)
	apitest.WantStatus(t, "drop the obsolete step", rig.Call(t, http.MethodPut, "/claim-steps/obsolete/state", holder, map[string]string{"action": "drop"}), http.StatusOK)
	issue := apitest.DecodeBody[struct {
		Progress *struct {
			ClaimSteps *model.ProgressCount `json:"claim_steps"`
			Tasks      *model.ProgressCount `json:"tasks"`
		} `json:"progress"`
		Timeline *struct {
			Tasks []struct {
				Key    string             `json:"key"`
				Label  string             `json:"label"`
				Needs  []string           `json:"needs"`
				Done   *bool              `json:"done"`
				DoneAt *time.Time         `json:"done_at"`
				Runs   []model.StepRecord `json:"runs"`
				Claim  *struct {
					TaskID    string          `json:"task_id"`
					State     string          `json:"state"`
					StartedAt json.RawMessage `json:"started_at"`
					Steps     []claimStepView `json:"steps"`
				} `json:"claim"`
			} `json:"tasks"`
		} `json:"timeline"`
	}](t, apitest.WantStatus(t, "read progress and timeline", rig.Call(t, http.MethodGet, "?include=timeline,progress", person, nil), http.StatusOK))
	if issue.Progress == nil || issue.Progress.Tasks != nil || issue.Progress.ClaimSteps == nil ||
		*issue.Progress.ClaimSteps != (model.ProgressCount{Done: 1, Total: 2}) {
		t.Errorf("claim progress should count one done, one remaining, and no spec tasks: %+v", issue.Progress)
	}
	if issue.Timeline == nil || len(issue.Timeline.Tasks) != 3 {
		t.Fatalf("timeline should show the three claim tasks: %+v", issue.Timeline)
	}
	prepare, deliver, obsolete := issue.Timeline.Tasks[0], issue.Timeline.Tasks[1], issue.Timeline.Tasks[2]
	if prepare.Claim == nil || prepare.Label != "prepare" || prepare.Claim.TaskID != "prepare" || prepare.Claim.State != "done" ||
		string(prepare.Claim.StartedAt) != "null" || prepare.Done == nil || !*prepare.Done ||
		prepare.DoneAt == nil || !prepare.DoneAt.Equal(*done.Step.EndedAt) || len(prepare.Runs) != 0 ||
		len(prepare.Claim.Steps) != 1 || prepare.Claim.Steps[0].Name != "tester" || prepare.Claim.Steps[0].StartedAt != nil {
		t.Errorf("timeline should preserve the completed claim task and its unknown start: %+v", prepare)
	}
	if deliver.Claim == nil || deliver.Claim.State != "under_way" || len(deliver.Runs) != 0 ||
		!slices.Equal(deliver.Needs, []string{prepare.Key}) || deliver.Key == deliver.Claim.TaskID {
		t.Errorf("timeline should join the running task to its claim dependency: %+v", deliver)
	}
	if obsolete.Claim == nil || obsolete.Claim.State != "dropped" || obsolete.DoneAt != nil {
		t.Errorf("timeline should keep dropped distinct from done: %+v", obsolete)
	}
	milestone := map[string]any{"milestones": map[string]any{
		"delivery": map[string]any{"name": "Delivery", "tasks": []string{"prepare", "deliver"}},
	}}
	reply := rig.Call(t, http.MethodPatch, "", person, milestone)
	if reply.Code != http.StatusOK {
		t.Errorf("milestone should accept the ordinary claim tasks: %d %s", reply.Code, reply.Body)
	}
}

func TestTakingAnIssueIntoLegionStopsUsingItsClaimPlan(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	person := testserver.TourPerson("alice")
	holder := rig.Worker(t, "claim-before-legion")
	parent := apitest.CreateIssue(t, rig.Handler, map[string]any{
		"project": rig.ProjectOf(t, rig.Issue), "title": "Parent of the issue being transferred", "force": true,
	}, "alice").Key
	apitest.WantStatus(t, "attach the issue under its parent", rig.Call(t, http.MethodPatch, "", person, map[string]any{"parent": parent}), http.StatusOK)
	rig.IssueDocument(t, rig.Issue.Key, "plan.md", ":::plan_task{#document-task}\nWork from the plan document.\n:::\n\n"+
		":::plan_task{#shared-task needs=\"dispatch://"+rig.Issue.Key+"/artifact/plan-md#b-document-task\"}\nWork from both sources.\n:::\n")

	type taskRead struct {
		Key   string   `json:"key"`
		Needs []string `json:"needs"`
	}
	findTask := func(tasks []taskRead, key string) int {
		return slices.IndexFunc(tasks, func(task taskRead) bool { return task.Key == key })
	}
	sameTasks := func(a, b []taskRead) bool {
		return slices.EqualFunc(a, b, func(left, right taskRead) bool {
			return left.Key == right.Key && slices.Equal(left.Needs, right.Needs)
		})
	}
	type issueRead struct {
		Progress model.IssueProgressV2 `json:"progress"`
		Timeline struct {
			Tasks []taskRead `json:"tasks"`
		} `json:"timeline"`
		Milestones []struct {
			ID           string   `json:"id"`
			MissingTasks []string `json:"missing_tasks"`
		} `json:"milestones"`
	}
	readIssue := func(key string) issueRead {
		t.Helper()
		response := apitest.WantStatus(t, "read the issue", apitest.DispatchRequest(t, rig.Handler, http.MethodGet,
			"/api/v2/issues/"+key+"?include=progress,timeline,milestones", nil, "alice"), http.StatusOK)
		return apitest.DecodeBody[issueRead](t, response)
	}
	type listedIssue struct {
		Key      string                `json:"key"`
		Progress model.IssueProgressV2 `json:"progress"`
	}
	requireListedProgress := func(want model.IssueProgressV2) {
		t.Helper()
		project := rig.ProjectOf(t, rig.Issue)
		for _, target := range []string{
			"/api/v2/issues?project=" + project,
			"/api/v2/issues?key=" + rig.Issue.Key,
			"/api/v2/issues?ancestor=" + parent,
			"/api/v2/issues?ancestor=" + parent + "&changed_after=0",
			"/api/v2/issues?key=" + rig.Issue.Key + "&changed_after=0",
			"/api/v2/projects/" + project + "/issues",
		} {
			listed := apitest.DecodeBody[struct {
				Items []listedIssue `json:"items"`
			}](t, apitest.WantStatus(t, "read "+target,
				apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, "alice"), http.StatusOK))
			index := slices.IndexFunc(listed.Items, func(item listedIssue) bool { return item.Key == rig.Issue.Key })
			if index == -1 {
				t.Errorf("%s omitted %s", target, rig.Issue.Key)
				continue
			}
			if got := listed.Items[index].Progress; !reflect.DeepEqual(got, want) {
				t.Errorf("%s: progress = %+v, want %+v", target, got, want)
			}
		}
	}
	withoutClaim := readIssue(rig.Issue.Key)
	if len(withoutClaim.Timeline.Tasks) != 2 || findTask(withoutClaim.Timeline.Tasks, "document-task") == -1 {
		t.Fatalf("fixture should show the plan document before saving a claim plan: %+v", withoutClaim.Timeline)
	}
	apitest.WantStatus(t, "take the ordinary claim", rig.Call(t, http.MethodPut, "/claim", holder, map[string]any{}), http.StatusOK)
	apitest.WantStatus(t, "save the claim plan", rig.Call(t, http.MethodPut, claimPlanPath, holder, map[string]any{
		"id": uuid.NewString(), "version": 1, "previous_version": 0,
		"tasks": []map[string]any{
			{"id": "claim-task", "steps": []string{"tester"}},
			{"id": "shared-task", "needs": []string{"claim-task"}},
		},
	}), http.StatusOK)
	apitest.WantStatus(t, "complete the claim step", rig.Call(t, http.MethodPut, "/claim-steps/claim-task/state", holder,
		map[string]string{"action": "done", "step": "tester"}), http.StatusOK)
	milestone := func(tasks ...string) map[string]any {
		return map[string]any{"milestones": map[string]any{"delivery": map[string]any{"name": "Delivery", "tasks": tasks}}}
	}
	apitest.WantStatus(t, "put the active claim task in a milestone", rig.Call(t, http.MethodPatch, "", person, milestone("claim-task")), http.StatusOK)
	withClaim := readIssue(rig.Issue.Key)
	if withClaim.Progress.ClaimSteps == nil || *withClaim.Progress.ClaimSteps != (model.ProgressCount{Done: 1, Total: 2}) ||
		len(withClaim.Timeline.Tasks) != 3 ||
		findTask(withClaim.Timeline.Tasks, "document-task") == -1 ||
		findTask(withClaim.Timeline.Tasks, "claim/claim-task") == -1 ||
		findTask(withClaim.Timeline.Tasks, "claim/shared-task") == -1 {
		t.Errorf("timeline should retain document tasks and use the claim for a shared task: %+v", withClaim)
	}
	requireListedProgress(withClaim.Progress)
	if i := findTask(withClaim.Timeline.Tasks, "claim/shared-task"); i != -1 {
		if needs := withClaim.Timeline.Tasks[i].Needs; !slices.Equal(needs, []string{"claim/claim-task", "document-task"}) {
			t.Errorf("the shared task should keep dependencies from both sources: %v", needs)
		}
	}
	if parentTimeline := readIssue(parent).Timeline.Tasks; !sameTasks(parentTimeline, withClaim.Timeline.Tasks) {
		t.Errorf("the parent's timeline should list both task sources for the child: %+v", parentTimeline)
	}
	if reply := rig.Call(t, http.MethodPatch, "", person, milestone("document-task", "claim-task", "shared-task")); reply.Code != http.StatusOK {
		t.Errorf("the milestone should accept tasks from both sources: %d %s", reply.Code, reply.Body)
	}
	apitest.WantStatus(t, "give the issue to Legion through its parent", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch,
		"/api/v2/issues/"+parent, map[string]any{"labels_add": []string{"legion"}}, "alice"), http.StatusOK)
	after := readIssue(rig.Issue.Key)
	if after.Progress.ClaimSteps != nil || !sameTasks(after.Timeline.Tasks, withoutClaim.Timeline.Tasks) {
		t.Errorf("the transfer should show the plan document and stop counting claim steps: %+v", after)
	}
	requireListedProgress(after.Progress)
	if parentTimeline := readIssue(parent).Timeline.Tasks; !sameTasks(parentTimeline, withoutClaim.Timeline.Tasks) {
		t.Errorf("the parent's timeline should list only the child's plan document after the transfer: %+v", parentTimeline)
	}
	if len(after.Milestones) != 1 || !slices.Equal(after.Milestones[0].MissingTasks, []string{"claim-task"}) {
		t.Errorf("the old claim task should be marked missing from the milestone: %+v", after.Milestones)
	}
	if reply := rig.Call(t, http.MethodPatch, "", person, milestone("document-task")); reply.Code != http.StatusOK {
		t.Errorf("the milestone should accept the plan document task: %d %s", reply.Code, reply.Body)
	}
	for _, path := range []string{"/step-tasks", "/runs"} {
		reply := apitest.DecodeBody[struct {
			ClaimTasks []model.StepTask `json:"claim_tasks"`
		}](t, apitest.WantStatus(t, "read "+path, rig.Call(t, http.MethodGet, path, person, nil), http.StatusOK))
		if len(reply.ClaimTasks) != 0 {
			t.Errorf("%s still presents the old claim plan: %+v", path, reply.ClaimTasks)
		}
	}
	history := apitest.DecodeBody[struct {
		Items []apitest.FeedEvent `json:"items"`
	}](t, apitest.WantStatus(t, "read step history", rig.Call(t, http.MethodGet, "/events", person, nil), http.StatusOK))
	if !slices.ContainsFunc(history.Items, func(event apitest.FeedEvent) bool {
		return event.Type == "issue.claim_step_changed"
	}) {
		t.Fatal("the transfer hid the recorded claim step event")
	}
}

func TestClaimStepEndUsesTheClockAfterTheOwnerLock(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	holder := rig.Worker(t, "claim-step-lock-holder")
	apitest.WantStatus(t, "take the ordinary claim", rig.Call(t, http.MethodPut, "/claim", holder, map[string]any{}), http.StatusOK)
	apitest.WantStatus(t, "save the claim plan", rig.Call(t, http.MethodPut, claimPlanPath, holder, oneClaimTask(uuid.NewString(), "deliver", 0)), http.StatusOK)
	const path = "/claim-steps/deliver/state"
	apitest.WantStatus(t, "start the step", rig.Call(t, http.MethodPut, path, holder, map[string]string{"action": "start", "step": "tester"}), http.StatusOK)

	held := apitest.BeginGateHold(t, rig.Database, "the issue's owner lock")
	if err := store.LockOwner(t.Context(), held.Tx, store.IssueOwner(rig.Issue.Key)); err != nil {
		t.Fatal(err)
	}
	request := rig.RequestFor(t, http.MethodPut, path, holder, map[string]string{"action": "done", "step": "tester"})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.Serve(request) }()
	apitest.WaitForDatabaseLocks(t, held.Tx, 1)
	var beforeRelease time.Time
	if err := held.Tx.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&beforeRelease); err != nil {
		t.Fatal(err)
	}
	held.Release()
	ended := apitest.DecodeBody[claimStepReceipt](t, apitest.WantStatus(t, "finish after taking the issue lock", apitest.AwaitResponse(t, answered), http.StatusOK))
	if ended.Step.EndedAt == nil || ended.Step.EndedAt.Before(beforeRelease) {
		t.Fatalf("ended at %v before the lock was released after %v", ended.Step.EndedAt, beforeRelease)
	}
}
