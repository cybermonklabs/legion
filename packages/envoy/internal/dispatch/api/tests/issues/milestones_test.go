//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const milestonePath = "/milestones/first-eval"

var milestonePerson = testserver.TourPerson("alice")

type readMilestone struct {
	ID           string       `json:"id"`
	Name         string       `json:"name"`
	Order        int          `json:"order"`
	Tasks        []string     `json:"tasks"`
	MissingTasks []string     `json:"missing_tasks"`
	Created      *bool        `json:"created"`
	DroppedTasks []string     `json:"dropped_tasks"`
	DoneAt       *time.Time   `json:"done_at"`
	DueDate      *string      `json:"due_date"`
	DueDateBy    *model.Actor `json:"due_date_by"`
	UpdatedAt    time.Time    `json:"updated_at"`
	UpdatedBy    model.Actor  `json:"updated_by"`
}

func milestoneResponse(t *testing.T, rig testserver.TaskWorkflowRig, method, path string, who testserver.TourCaller, body any) readMilestone {
	t.Helper()
	response := rig.Call(t, method, path, who, body)
	return apitest.DecodeBody[readMilestone](t, apitest.WantStatus(t, method+" "+path, response, http.StatusOK))
}

func TestMilestoneSessionCreatesChangesAndRemoves(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	writer := testserver.PeopleSession(t, rig.RouteTour, rig.Issue, "session-writer")
	created := milestoneResponse(t, rig, http.MethodPut, milestonePath, writer, map[string]any{"name": "First evaluation", "order": 2})
	if created.Created == nil || !*created.Created || created.ID != "first-eval" || created.Name != "First evaluation" || created.Order != 2 || created.DoneAt != nil || created.DueDate != nil || created.Tasks == nil || created.UpdatedBy.ID != "session-writer" {
		t.Fatalf("created milestone = %+v", created)
	}
	changed := milestoneResponse(t, rig, http.MethodPut, milestonePath, writer, map[string]any{"order": 0, "done": true})
	if changed.Created == nil || *changed.Created || changed.Name != created.Name || changed.Order != 0 || changed.DoneAt == nil {
		t.Fatalf("partially changed milestone = %+v", changed)
	}
	list := apitest.DecodeBody[struct {
		Milestones []readMilestone `json:"milestones"`
	}](t,
		apitest.WantStatus(t, "list the milestones", rig.Call(t, http.MethodGet, "/milestones", writer, nil), http.StatusOK))
	if len(list.Milestones) != 1 || list.Milestones[0].ID != created.ID {
		t.Fatalf("list = %+v", list)
	}
	removed := milestoneResponse(t, rig, http.MethodDelete, milestonePath, writer, nil)
	if removed.ID != created.ID {
		t.Fatalf("removed milestone = %+v", removed)
	}
	apitest.WantStatus(t, "read removed milestone", rig.Call(t, http.MethodGet, milestonePath, writer, nil), http.StatusNotFound)
	var writes, notify int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where notify)
		from events where payload ->> 'issue' = $1 and type = 'milestone.recorded'`, rig.Issue.Key).Scan(&writes, &notify); err != nil ||
		writes != 3 || notify != 0 {
		t.Fatalf("issue reader signals = %d, unread notifications = %d, error = %v", writes, notify, err)
	}
}

func TestMilestoneLegionCustodyAndDueDateRights(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	plan := rig.IssueDocument(t, rig.Issue.Key, "plan.md", ":::plan_task{#evaluate}\nPublish the evaluation.\n:::\n")
	worker := testserver.PeopleSession(t, rig.RouteTour, rig.Issue, "session-worker")
	architect := testserver.PeopleSession(t, rig.RouteTour, rig.Issue, "session-architect")
	team := testserver.ActivateTaskTeam(t, rig)
	apitest.ApproveVersion(t, rig.Handler, plan.ID, "alice", 1)
	for _, tc := range []struct {
		field string
		value any
	}{{"name", "Wrong writer"}, {"order", 3}, {"tasks", []string{}}, {"done", true}} {
		t.Run(tc.field, func(t *testing.T) {
			for _, caller := range []testserver.TourCaller{worker, milestonePerson} {
				response := rig.Call(t, http.MethodPut, milestonePath, caller, map[string]any{tc.field: tc.value})
				apitest.WantStatus(t, "refuse a non-architect's "+tc.field, response, http.StatusForbidden)
				if !strings.Contains(response.Body.String(), tc.field) {
					t.Fatalf("refusal did not name %s: %s", tc.field, response.Body)
				}
				for _, detail := range []string{"Legion's architect of this issue", "dispatch milestone due", "whoever may set the issue's due date"} {
					if !strings.Contains(response.Body.String(), detail) {
						t.Errorf("refusal omitted %q: %s", detail, response.Body)
					}
				}
			}
		})
	}
	apitest.WantStatus(t, "a due date by itself cannot create a milestone", rig.Call(t, http.MethodPut, milestonePath, worker, map[string]any{"due_date": "2030-04-05"}), http.StatusNotFound)
	original := milestoneResponse(t, rig, http.MethodPut, milestonePath, architect, map[string]any{
		"name": "First evaluation", "order": 1, "tasks": []string{"evaluate"}, "done": true, "due_date": "2030-04-04",
	})
	if original.Name != "First evaluation" || original.Order != 1 || !slices.Equal(original.Tasks, []string{"evaluate"}) || original.DoneAt == nil || original.DueDate == nil || *original.DueDate != "2030-04-04" {
		t.Fatalf("architect's milestone = %+v", original)
	}
	reopen := rig.Call(t, http.MethodPut, milestonePath, worker, map[string]any{"done": false})
	apitest.WantStatus(t, "refuse a worker's reopen", reopen, http.StatusForbidden)
	if text := reopen.Body.String(); !strings.Contains(text, "cannot reopen") || strings.Contains(text, "cannot write done") {
		t.Errorf("the refusal does not name the attempted reopen: %s", text)
	}
	forbidden := rig.Call(t, http.MethodPut, milestonePath, worker, map[string]any{
		"name": "Wrong writer", "order": 3, "tasks": []string{}, "done": false, "due_date": "2030-04-06",
	})
	apitest.WantStatus(t, "refuse the mixed update", forbidden, http.StatusForbidden)
	for _, field := range []string{"name", "order", "tasks", "reopen"} {
		if !strings.Contains(forbidden.Body.String(), field) {
			t.Fatalf("mixed refusal did not name %s: %s", field, forbidden.Body)
		}
	}
	after := milestoneResponse(t, rig, http.MethodGet, milestonePath, worker, nil)
	if after.DueDate == nil || *after.DueDate != "2030-04-04" || !after.UpdatedAt.Equal(original.UpdatedAt) {
		t.Fatalf("mixed refusal changed the milestone: %+v", after)
	}
	apitest.WantStatus(t, "worker cannot delete the milestone", rig.Call(t, http.MethodDelete, milestonePath, worker, nil), http.StatusForbidden)
	workerDue := milestoneResponse(t, rig, http.MethodPut, milestonePath, worker, map[string]any{"due_date": "2030-04-05"})
	if workerDue.DueDateBy == nil || workerDue.DueDateBy.ID != "session-worker" {
		t.Fatalf("worker's deadline = %+v", workerDue)
	}
	personDue := milestoneResponse(t, rig, http.MethodPut, milestonePath, milestonePerson, map[string]any{"due_date": "2030-04-07"})
	if personDue.DueDate == nil || *personDue.DueDate != "2030-04-07" || personDue.DueDateBy == nil || personDue.DueDateBy.Kind != "user" {
		t.Fatalf("person's deadline = %+v", personDue)
	}
	var latest, approved int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select max(v.number), count(*) filter (where r.state = 'approved')
		from artifact_versions v left join artifact_reviews r on r.artifact_id = v.artifact_id and r.version = v.number
		where v.artifact_id = $1`, plan.ID).Scan(&latest, &approved); err != nil || latest != 1 || approved != 1 {
		t.Fatalf("plan after milestone writes = version %d, %d approvals, error %v", latest, approved, err)
	}
	held, err := core.ReadTaskPlanHolder(t.Context(), rig.Database.Pool, rig.Issue.Key)
	if err != nil || !held.Current {
		t.Fatalf("plan before release = %+v, %v", held, err)
	}
	release := apitest.DecodeBody[struct {
		ID string `json:"release_id"`
	}](t, apitest.WantStatus(t, "close the plan attempt",
		rig.Call(t, http.MethodPost, "/tasks/@plan/release/close", milestonePerson, map[string]any{"team_run": team, "attempt": held.Attempt}), http.StatusOK))
	apitest.WantStatus(t, "release the plan without planner launches", rig.Call(t, http.MethodPost, "/tasks/@plan/release/open", milestonePerson,
		map[string]any{"team_run": team, "release_id": release.ID, "ended": []any{}, "verified_team_stop": true}), http.StatusOK)
	rename := map[string]any{"name": "Evaluation after Legion retakes the plan"}
	stale := rig.Call(t, http.MethodPut, milestonePath, architect, rename)
	apitest.WantStatus(t, "keep the stale plan conflict", stale, http.StatusConflict)
	for _, text := range []string{"RUN_REPORT_CONFLICT", "takes the plan task again"} {
		if !strings.Contains(stale.Body.String(), text) {
			t.Fatalf("stale plan refusal did not include %q: %s", text, stale.Body)
		}
	}
	workflow := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the released plan task",
		rig.Call(t, http.MethodGet, "/workflow", milestonePerson, nil), http.StatusOK))
	if workflow.PlanCustody == nil || !workflow.PlanCustody.Ready {
		t.Fatalf("released plan task is not ready to take: %+v", workflow.PlanCustody)
	}
	retaken := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the plan task again",
		rig.Call(t, http.MethodPost, "/tasks/@plan/take", rig.Daemon,
			apitest.TakeTaskBody(team, uuid.NewString(), workflow.PlanCustody.ReadinessRevision)), http.StatusOK))
	if retaken.Attempt == "" || retaken.Attempt == held.Attempt {
		t.Fatalf("retaking the plan did not make a new attempt: before %s, after %+v", held.Attempt, retaken)
	}
	retried := milestoneResponse(t, rig, http.MethodPut, milestonePath, architect, rename)
	if retried.Name != rename["name"] {
		t.Fatalf("retry after retaking the plan: %+v", retried)
	}
}

func TestMilestoneWriteRefusalsNameTheInputAndExistingMilestones(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	for _, tc := range []struct {
		name string
		body map[string]any
		want string
	}{
		{"unknown field", map[string]any{"name": "First evaluation", "order_by": 2}, "order_by"},
		{"null tasks", map[string]any{"name": "First evaluation", "tasks": nil}, "tasks must be an array"},
		{"no fields", map[string]any{}, "give at least one field to change"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refused := rig.Call(t, http.MethodPut, milestonePath, milestonePerson, tc.body)
			if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest ||
				code != "MILESTONE_INPUT" || !strings.Contains(refused.Body.String(), tc.want) {
				t.Errorf("want 400 MILESTONE_INPUT naming %q, got %d %s", tc.want, refused.Code, refused.Body)
			}
		})
	}
	apitest.WantStatus(t, "malformed writes created no milestone",
		rig.Call(t, http.MethodGet, milestonePath, milestonePerson, nil), http.StatusNotFound)
	milestoneResponse(t, rig, http.MethodPut, milestonePath, milestonePerson, map[string]any{"name": "First evaluation"})
	remove := rig.Call(t, http.MethodDelete, "/milestones/first-eva", milestonePerson, nil)
	apitest.WantStatus(t, "refuse removal of an unknown milestone", remove, http.StatusNotFound)
	if text := remove.Body.String(); !strings.Contains(text, "Existing milestone IDs: first-eval") || strings.Contains(text, "--name") {
		t.Errorf("the remove refusal should name the existing milestone: %s", text)
	}
}

func TestMilestoneTasksAreExclusiveAndMustBeInThePlan(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const firstTask = ":::plan_task{#first}\nFirst task.\n:::\n"
	response := rig.Call(t, http.MethodPost, "/artifacts", milestonePerson, map[string]any{
		"name": "plan.md", "content": ":::plan_task{#second}\nSecond task.\n:::\n\n" + firstTask,
	})
	uploaded := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, apitest.WantStatus(t, "create a plan document", response, http.StatusCreated))
	testserver.AwaitSettled(t, rig.Database, uploaded.Artifact.ID)
	claimed := milestoneResponse(t, rig, http.MethodPut, milestonePath, milestonePerson, map[string]any{"name": "First evaluation", "tasks": []string{"second", "first"}})
	if !slices.Equal(claimed.Tasks, []string{"second", "first"}) || claimed.MissingTasks == nil || len(claimed.MissingTasks) != 0 {
		t.Fatalf("task keys or order = %+v", claimed)
	}
	duplicate := rig.Call(t, http.MethodPut, "/milestones/handoff", milestonePerson, map[string]any{"name": "Handoff", "tasks": []string{"first"}})
	apitest.WantStatus(t, "refuse a task assigned twice", duplicate, http.StatusConflict)
	for _, detail := range []string{"first-eval", "--task", "without it"} {
		if !strings.Contains(duplicate.Body.String(), detail) {
			t.Errorf("conflict lacks %q in its remedy: %s", detail, duplicate.Body)
		}
	}
	unknown := rig.Call(t, http.MethodPut, "/milestones/handoff", milestonePerson, map[string]any{"name": "Handoff", "tasks": []string{"missing"}})
	apitest.WantStatus(t, "refuse an unknown plan key", unknown, http.StatusBadRequest)
	for _, text := range []string{"missing", "first", "second"} {
		if !strings.Contains(unknown.Body.String(), text) {
			t.Fatalf("unknown task refusal did not name %q: %s", text, unknown.Body)
		}
	}
	apitest.EditToVersion(t, rig.Handler, uploaded.Artifact.ID, 2, map[string]any{"op": "delete", "block": "first"})
	stale := milestoneResponse(t, rig, http.MethodGet, milestonePath, milestonePerson, nil)
	if !slices.Equal(stale.Tasks, []string{"second", "first"}) || !slices.Equal(stale.MissingTasks, []string{"first"}) {
		t.Fatalf("task removed from the plan disappeared from the milestone: %+v", stale)
	}
	replaced := milestoneResponse(t, rig, http.MethodPut, milestonePath, milestonePerson, map[string]any{"tasks": []string{"second"}})
	if !slices.Equal(replaced.Tasks, []string{"second"}) || !slices.Equal(replaced.DroppedTasks, []string{"first"}) {
		t.Fatalf("task replacement answered %+v, want to retain second and report that it dropped first", replaced)
	}
	kept := milestoneResponse(t, rig, http.MethodGet, milestonePath, milestonePerson, nil)
	if !slices.Equal(kept.Tasks, []string{"second"}) || len(kept.DroppedTasks) != 0 {
		t.Fatalf("milestone after replacement = %+v, want only the retained task", kept)
	}
}

func TestMilestoneTasksFollowRenamedPlanDocument(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	uploaded := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, apitest.WantStatus(t, "upload the plan", rig.Call(t, http.MethodPost, "/artifacts", milestonePerson, map[string]any{
		"name": "plan.md", "content": ":::plan_task{#evaluate}\nRun the evaluation.\n:::\n",
	}), http.StatusCreated))
	plan := apitest.CorrectedTitle(t, rig.Handler, uploaded.Artifact.ID, "Evaluation plan")
	if plan.Name != "Evaluation plan" || plan.Role != model.ArtifactRolePlan {
		t.Fatalf("renamed plan = %+v, want the new title and the plan role", plan)
	}
	milestoneResponse(t, rig, http.MethodPut, milestonePath, milestonePerson, map[string]any{
		"name": "First evaluation", "tasks": []string{"evaluate"},
	})
	stored := milestoneResponse(t, rig, http.MethodGet, milestonePath, milestonePerson, nil)
	if !slices.Equal(stored.Tasks, []string{"evaluate"}) || len(stored.MissingTasks) != 0 {
		t.Fatalf("task in renamed plan = %+v, want evaluate present", stored)
	}
}

func TestMilestoneTasksFollowNewestVersionOfSelectedPlanDocument(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), "acme/source")
	rig.IssueDocument(t, rig.Issue.Key, "plan.md", "# Plan\n\nNo tasks here.\n")
	selected := rig.IssueDocument(t, rig.Issue.Key, "workflow.md", ":::plan_task{#work}\nDo the work.\n:::\n")
	apitest.WantStatus(t, "select workflow.md", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon,
		map[string]any{"source": "owner", "artifact_id": selected.ID, "version": 1, "generation": 1,
			"tasks": []map[string]any{apitest.GraphTask("work")}}), http.StatusOK)
	apitest.EditToVersion(t, rig.Handler, selected.ID, 2, map[string]any{
		"op": "insert", "after": "end", "markdown": ":::plan_task{#check}\nCheck the work.\n:::\n",
	})
	written := milestoneResponse(t, rig, http.MethodPut, milestonePath, milestonePerson, map[string]any{
		"name": "First evaluation", "tasks": []string{"work", "check"},
	})
	if !slices.Equal(written.Tasks, []string{"work", "check"}) || len(written.MissingTasks) != 0 {
		t.Fatalf("tasks in the selected plan = %+v", written)
	}
}

func TestMilestoneNamesHaveACharacterLimit(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	name := strings.Repeat("é", 200)
	milestoneResponse(t, rig, http.MethodPut, milestonePath, milestonePerson, map[string]any{"name": name})
	tooLong := rig.Call(t, http.MethodPut, milestonePath, milestonePerson, map[string]any{"name": name + "é"})
	apitest.WantStatus(t, "refuse a name longer than 200 characters", tooLong, http.StatusBadRequest)
	stored := milestoneResponse(t, rig, http.MethodGet, milestonePath, milestonePerson, nil)
	if stored.Name != name {
		t.Fatalf("overlong name changed the stored milestone: %+v", stored)
	}
}

func TestMilestoneConcurrentPartialWritesKeepBothFields(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	milestoneResponse(t, rig, http.MethodPut, milestonePath, milestonePerson, map[string]any{"name": "First evaluation"})
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	for _, body := range []map[string]any{{"order": 4}, {"due_date": "2030-04-05"}} {
		request := rig.RequestFor(t, http.MethodPut, milestonePath, milestonePerson, body)
		go func() {
			<-start
			results <- rig.Serve(request)
		}()
	}
	close(start)
	for range 2 {
		apitest.WantStatus(t, "concurrent partial write", <-results, http.StatusOK)
	}
	got := milestoneResponse(t, rig, http.MethodGet, milestonePath, milestonePerson, nil)
	if got.Order != 4 || got.DueDate == nil || *got.DueDate != "2030-04-05" {
		t.Fatalf("one concurrent field was lost: %+v", got)
	}
}

func TestMilestoneReaderWithoutIssueSightGetsTheIssueRefusal(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	milestoneResponse(t, rig, http.MethodPut, milestonePath, milestonePerson, map[string]any{"name": "First evaluation"})
	testserver.MakeDependencyNoticeProjectPrivate(t, rig.RouteTour, strings.SplitN(rig.Issue.Key, "-", 2)[0])
	stranger := testserver.TourPerson("bob")
	issue := rig.Call(t, http.MethodGet, "", stranger, nil)
	apitest.WantStatus(t, "the stranger cannot see the issue", issue, http.StatusNotFound)
	for _, path := range []string{"/milestones", milestonePath} {
		response := rig.Call(t, http.MethodGet, path, stranger, nil)
		apitest.WantStatus(t, "the stranger cannot see the milestone", response, issue.Code)
		if !strings.Contains(response.Body.String(), "ISSUE_NOT_FOUND") {
			t.Fatalf("unexpected sight refusal: %s", response.Body)
		}
	}
}

func TestMilestoneHistoryKeepsPriorValuesAndWritersAfterRemoval(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.IssueDocument(t, rig.Issue.Key, "plan.md", ":::plan_task{#evaluate}\nPublish the evaluation.\n:::\n")
	first := milestoneResponse(t, rig, http.MethodPut, milestonePath, milestonePerson, map[string]any{
		"name": "First evaluation", "due_date": "2030-04-05", "tasks": []string{"evaluate"},
	})
	worker := testserver.PeopleSession(t, rig.RouteTour, rig.Issue, "session-writer")
	changed := milestoneResponse(t, rig, http.MethodPut, milestonePath, worker, map[string]any{
		"name": "Revised evaluation", "due_date": nil, "done": true, "tasks": []string{},
	})
	removed := milestoneResponse(t, rig, http.MethodDelete, milestonePath, worker, nil)
	before := first.UpdatedAt.Add(-time.Microsecond)
	empty, err := workflowstore.IssueMilestones(t.Context(), rig.Database.Pool, rig.Issue.Key, &before)
	if err != nil || len(empty) != 0 {
		t.Fatalf("prior to creation got %+v, %v", empty, err)
	}
	earlier, err := workflowstore.IssueMilestones(t.Context(), rig.Database.Pool, rig.Issue.Key, &first.UpdatedAt)
	if err != nil || len(earlier) != 1 {
		t.Fatalf("earlier milestone missing after removal: %+v, %v", earlier, err)
	}
	past := earlier[0]
	if past.Name != first.Name || !slices.Equal(past.Tasks, []string{"evaluate"}) || past.DueDate == nil || *past.DueDate != "2030-04-05" || past.DueDateBy == nil || past.DueDateBy.ID != first.UpdatedBy.ID || past.UpdatedBy.ID != first.UpdatedBy.ID || !past.UpdatedAt.Equal(first.UpdatedAt) || past.DoneAt != nil {
		t.Fatalf("the earlier record was overwritten: %+v", past)
	}
	later, err := workflowstore.IssueMilestones(t.Context(), rig.Database.Pool, rig.Issue.Key, &changed.UpdatedAt)
	if err != nil || len(later) != 1 || later[0].DoneAt == nil || later[0].DueDate != nil || len(later[0].Tasks) != 0 || later[0].Name != "Revised evaluation" {
		t.Fatalf("the later record was overwritten: %+v, %v", later, err)
	}
	for _, at := range []time.Time{removed.UpdatedAt, removed.UpdatedAt.Add(time.Microsecond)} {
		milestones, err := workflowstore.IssueMilestones(t.Context(), rig.Database.Pool, rig.Issue.Key, &at)
		if err != nil || len(milestones) != 0 {
			t.Fatalf("milestones at or after removal: %+v, %v", milestones, err)
		}
	}
}
