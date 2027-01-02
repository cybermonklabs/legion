//go:build testhooks

package issues_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	firstMilestone   = "first-eval"
	milestoneInclude = "?include=milestones"
)

var milestonePerson = testserver.TourPerson("alice")

type readMilestone struct {
	milestoneIssueFields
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
	Status       *string      `json:"status"`
	StatusNote   *string      `json:"status_note"`
	StatusSetAt  *time.Time   `json:"status_set_at"`
	StatusSetBy  *model.Actor `json:"status_set_by"`
}

type issueMilestonesAnswer struct {
	Key        string                   `json:"key"`
	Milestones []readMilestone          `json:"milestones"`
	Change     map[string]readMilestone `json:"milestones_change"`
}

func milestonePatch(id string, fields any) map[string]any {
	return map[string]any{"milestones": map[string]any{id: fields}}
}

func milestoneAnswer(t *testing.T, action string, response *httptest.ResponseRecorder) issueMilestonesAnswer {
	t.Helper()
	return apitest.DecodeBody[issueMilestonesAnswer](t, apitest.WantStatus(t, action, response, http.StatusOK))
}

func milestoneChange(t *testing.T, response *httptest.ResponseRecorder, id string) readMilestone {
	t.Helper()
	answer := milestoneAnswer(t, "patch milestone "+id, response)
	change, ok := answer.Change[id]
	if !ok || change.ID != id {
		t.Fatalf("milestones_change[%q] = %+v in %+v", id, change, answer)
	}
	return change
}

func milestoneInIssue(t *testing.T, response *httptest.ResponseRecorder, id string) readMilestone {
	t.Helper()
	answer := milestoneAnswer(t, "read issue with milestones", response)
	for _, milestone := range answer.Milestones {
		if milestone.ID == id {
			return milestone
		}
	}
	t.Fatalf("milestone %q is missing from %+v", id, answer.Milestones)
	return readMilestone{}
}

func TestMilestoneIssuePartReadsOnlyWhenIncluded(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	read := func(query string) map[string]json.RawMessage {
		t.Helper()
		reply := rig.Call(t, http.MethodGet, query, milestonePerson, nil)
		return apitest.DecodeBody[map[string]json.RawMessage](t, apitest.WantStatus(t, "read the issue", reply, http.StatusOK))
	}
	if _, present := read("")["milestones"]; present {
		t.Error("the unrequested milestone list is present")
	}
	if got := string(read(milestoneInclude)["milestones"]); got != "[]" {
		t.Errorf("the requested empty milestone list = %s, want []", got)
	}
}

func TestMilestoneIssuePartHasNoSeparateAddresses(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	itemPath := "/milestones/" + firstMilestone
	for _, old := range []struct{ method, path string }{
		{http.MethodGet, "/milestones"}, {http.MethodGet, itemPath},
		{http.MethodPut, itemPath}, {http.MethodDelete, itemPath},
	} {
		reply := rig.Call(t, old.method, old.path, milestonePerson, nil)
		absent := rig.Call(t, old.method, "/no-such-issue-part", milestonePerson, nil)
		if reply.Code != http.StatusNotFound || reply.Body.String() != absent.Body.String() {
			t.Errorf("%s %s answered %d %s, want the router's 404 %s", old.method, old.path, reply.Code, reply.Body, absent.Body)
		}
	}
}

func TestMilestoneIssuePatchWritesAllOrNone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	patch := func(changes map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Call(t, http.MethodPatch, "", milestonePerson, map[string]any{"milestones": changes})
	}
	for _, test := range []struct {
		name, member, detail string
		value                any
	}{
		{"title beside milestones", "title", "title", "Also unstored"},
		{"malformed title beside milestones", "title", "title", 42},
		{"milestones twice in different case", "Milestones", "milestones twice",
			map[string]any{"last": map[string]any{"name": "Also unstored"}}},
		{"check-in beside milestones", "check_in", "check_in", map[string]any{"prompt": "Also unstored"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := milestonePatch(firstMilestone, map[string]any{"name": "Unstored"})
			body[test.member] = test.value
			refused := rig.Call(t, http.MethodPatch, "", milestonePerson, body)
			apitest.RequireRefused(t, refused, http.StatusBadRequest, "INVALID_BODY")
			if !strings.Contains(refused.Body.String(), test.detail) {
				t.Errorf("refusal = %s, want it to name %q", refused.Body, test.detail)
			}
		})
	}

	refused := patch(map[string]any{"first-eval": map[string]any{"name": "Unstored"}, "last": nil})
	if refused.Code != http.StatusNotFound || !strings.Contains(refused.Body.String(), "MILESTONE_NOT_FOUND") {
		t.Errorf("batch containing a missing removal = %d %s", refused.Code, refused.Body)
	}
	if held, err := workflowstore.IssueMilestones(t.Context(), rig.Database.Pool, rig.Issue.Key, nil); err != nil || len(held) != 0 {
		t.Fatalf("refused batch left milestones %+v, %v", held, err)
	}
	var events int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from events
		where type = 'milestone.recorded' and payload->>'issue' = $1`, rig.Issue.Key).Scan(&events); err != nil || events != 0 {
		t.Fatalf("refused batch left %d events, %v", events, err)
	}

	accepted := patch(map[string]any{
		"first-eval": map[string]any{"name": "Evaluation", "order": 2},
		"last":       map[string]any{"name": "Handoff", "order": 1},
	})
	answer := milestoneAnswer(t, "patch two milestones", accepted)
	if answer.Key != rig.Issue.Key || len(answer.Milestones) != 2 || answer.Milestones[0].ID != "last" ||
		len(answer.Change) != 2 || answer.Change["first-eval"].Created == nil || !*answer.Change["first-eval"].Created {
		t.Errorf("batch answer = %+v", answer)
	}
}

func TestMilestoneIssuePatchHidesTheIssueBeforeReadingEachBody(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	testserver.MakeDependencyNoticeProjectPrivate(t, rig.RouteTour, strings.SplitN(rig.Issue.Key, "-", 2)[0])
	stranger := testserver.TourPerson("bob")
	for _, body := range []string{
		`{"milestones":{"first-eval":{"name":"Evaluation"}}}`,
		`{"milestones":{"first-eval":null},"title":"Extra field"}`,
		`{"milestones":null}`, `{"milestones":{"first-eval":2}}`, `{"milestones":`,
	} {
		request := rig.RequestFor(t, http.MethodPatch, "", stranger, map[string]any{"title": "Unread"})
		request.Body, request.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
		reply := rig.Serve(request)
		if reply.Code != http.StatusNotFound || !strings.Contains(reply.Body.String(), "ISSUE_NOT_FOUND") {
			t.Errorf("hidden issue with %s = %d %s", body, reply.Code, reply.Body)
		}
	}
}

func TestMilestoneIssuePatchReplaysOnlyWhileTheIssueIsVisible(t *testing.T) {
	t.Parallel()
	gate := newStatementGate("insert into request_keys")
	tour := testserver.NewRouteTourTracing(t, gate)
	issue := tour.Issue(t)
	const key = "create-milestone"
	send := func(requestKey string) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, tour.Handler, http.MethodPatch, "/api/v2/issues/"+issue.Key,
			milestonePatch(firstMilestone, map[string]any{"name": "First evaluation"}), "bob", requestKey)
	}
	first := milestoneChange(t, send(key), firstMilestone)
	replay := send(key)
	got := milestoneChange(t, replay, firstMilestone)
	if !apitest.Replayed(replay) || got.Created == nil || !*got.Created || !got.UpdatedAt.Equal(first.UpdatedAt) {
		t.Fatalf("the repeat did not replay the creation: %s", replay.Body)
	}
	hidden := apitest.WantStatus(t, "a replay whose issue became hidden after admission",
		milestoneReplyAfterProjectBecomesPrivate(t, tour, issue.Key, gate, func() *httptest.ResponseRecorder { return send(key) }),
		http.StatusNotFound)
	fresh := apitest.WantStatus(t, "a fresh write to the hidden issue", send("new-create"), http.StatusNotFound)
	if !apitest.Replayed(hidden) || apitest.Replayed(fresh) || hidden.Body.String() != fresh.Body.String() ||
		!strings.Contains(hidden.Body.String(), "ISSUE_NOT_FOUND") {
		t.Fatalf("repeat and fresh refusals (replayed=%t/%t): %s / %s",
			apitest.Replayed(hidden), apitest.Replayed(fresh), hidden.Body, fresh.Body)
	}
}

func TestMilestoneIssuePatchRechecksSightAfterAdmission(t *testing.T) {
	t.Parallel()
	gate := newStatementGate("begin")
	tour := testserver.NewRouteTourTracing(t, gate)
	issue := tour.Issue(t)
	target := "/api/v2/issues/" + issue.Key
	seed := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, target,
		milestonePatch(firstMilestone, map[string]any{"name": "First evaluation"}), "alice")
	milestoneChange(t, seed, firstMilestone)
	sent := milestonePatch(firstMilestone, map[string]any{"due_date": "2030-04-05"})
	reply := milestoneReplyAfterProjectBecomesPrivate(t, tour, issue.Key, gate, func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, target, sent, "bob")
	})
	apitest.RequireRefused(t, reply, http.StatusNotFound, "ISSUE_NOT_FOUND")
	stored, err := workflowstore.IssueMilestones(t.Context(), tour.Database.Pool, issue.Key, nil)
	if err != nil || len(stored) != 1 || stored[0].DueDate != nil {
		t.Fatalf("the refused deadline left milestones %+v, %v", stored, err)
	}
}

func milestoneReplyAfterProjectBecomesPrivate(t *testing.T, tour *testserver.RouteTour, issue string, gate *statementGate, send func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	release := sync.OnceFunc(func() { close(gate.release) })
	defer release()
	answered := make(chan *httptest.ResponseRecorder, 1)
	gate.armed.Store(true)
	go func() { answered <- send() }()
	testwait.Receive(t, "the admitted request at its held statement", gate.started)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, strings.SplitN(issue, "-", 2)[0])
	release()
	return testwait.Receive(t, "the admitted request after the access change", answered)
}

func TestMilestoneSessionCreatesChangesAndRemoves(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	writer := testserver.PeopleSession(t, rig.RouteTour, rig.Issue, "session-writer")
	created := milestoneChange(t, rig.Call(t, http.MethodPatch, "", writer, milestonePatch(firstMilestone, map[string]any{
		"name": "First evaluation", "order": 2,
	})), firstMilestone)
	if created.Created == nil || !*created.Created || created.ID != "first-eval" || created.Name != "First evaluation" || created.Order != 2 || created.DoneAt != nil || created.DueDate != nil || created.Tasks == nil || created.UpdatedBy.ID != "session-writer" {
		t.Fatalf("created milestone = %+v", created)
	}
	changed := milestoneChange(t, rig.Call(t, http.MethodPatch, "", writer, milestonePatch(firstMilestone, map[string]any{
		"order": 0, "done": true,
	})), firstMilestone)
	if changed.Created == nil || *changed.Created || changed.Name != created.Name || changed.Order != 0 || changed.DoneAt == nil {
		t.Fatalf("partially changed milestone = %+v", changed)
	}
	repeated := milestoneChange(t, rig.Call(t, http.MethodPatch, "", writer, milestonePatch(firstMilestone, map[string]any{
		"order": 0, "done": true,
	})), firstMilestone)
	if !repeated.UpdatedAt.Equal(changed.UpdatedAt) || repeated.DoneAt == nil || !repeated.DoneAt.Equal(*changed.DoneAt) {
		t.Fatalf("repeating the write moved the milestone: %+v", repeated)
	}
	list := milestoneAnswer(t, "read the issue's milestones", rig.Call(t, http.MethodGet, milestoneInclude, writer, nil))
	if len(list.Milestones) != 1 || list.Milestones[0].ID != created.ID {
		t.Fatalf("list = %+v", list)
	}
	removal := rig.Call(t, http.MethodPatch, "", writer, milestonePatch(firstMilestone, nil))
	removed := milestoneAnswer(t, "remove the milestone", removal)
	if item, ok := removed.Change[firstMilestone]; !ok || item.ID != created.ID || item.Created != nil || len(removed.Milestones) != 0 {
		t.Fatalf("milestone removal = %+v", removed)
	}
	rawRemoval := apitest.DecodeBody[struct {
		Change map[string]map[string]json.RawMessage `json:"milestones_change"`
	}](t, removal)
	if _, present := rawRemoval.Change[firstMilestone]["created"]; present {
		t.Fatalf("milestone removal included created: %s", removal.Body)
	}
	after := milestoneAnswer(t, "read the issue after removal", rig.Call(t, http.MethodGet, milestoneInclude, writer, nil))
	if len(after.Milestones) != 0 {
		t.Fatalf("removed milestone still appears: %+v", after.Milestones)
	}
	const handoff = "handoff"
	person := milestoneChange(t, rig.Call(t, http.MethodPatch, "", milestonePerson,
		milestonePatch(handoff, map[string]any{"name": "Evaluation handoff"})), handoff)
	if person.UpdatedBy.Kind != "user" {
		t.Fatalf("person's milestone writer = %+v", person.UpdatedBy)
	}
	var writes, personWrites, notify int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*),
		count(*) filter (where actor->>'kind' = 'user'), count(*) filter (where notify)
		from events where payload ->> 'issue' = $1 and type = 'milestone.recorded'`, rig.Issue.Key).Scan(&writes, &personWrites, &notify); err != nil ||
		writes != 4 || personWrites != 1 || notify != 0 {
		t.Fatalf("issue reader signals = %d (%d by a person), unread notifications = %d, error = %v", writes, personWrites, notify, err)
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
	member := rig.RouteTour.Issue(t)
	waits := map[string]any{"milestones": []string{"last"}, "issues": []string{}}
	const expected = "2030-04-05T12:00:00Z"
	for _, tc := range []struct {
		field string
		value any
	}{
		{"name", "Wrong writer"}, {"order", 3}, {"tasks", []string{}}, {"done", true},
		{"issues", []string{member.Key}}, {"waits_for", waits}, {"expected_at", expected},
		{"status", "under_way"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			for _, caller := range []testserver.TourCaller{worker, milestonePerson} {
				response := rig.Call(t, http.MethodPatch, "", caller, milestonePatch(firstMilestone, map[string]any{tc.field: tc.value}))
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
	apitest.WantStatus(t, "a due date by itself cannot create a milestone", rig.Call(t, http.MethodPatch, "", worker,
		milestonePatch(firstMilestone, map[string]any{"due_date": "2030-04-05"})), http.StatusNotFound)
	original := milestoneChange(t, rig.Call(t, http.MethodPatch, "", architect, map[string]any{"milestones": map[string]any{
		firstMilestone: map[string]any{
			"name": "First evaluation", "order": 1, "tasks": []string{"evaluate"}, "done": true, "due_date": "2030-04-04",
			"issues": []string{member.Key}, "waits_for": waits, "expected_at": expected,
		},
		"last": map[string]any{"name": "Handoff"},
	}}), firstMilestone)
	if original.Name != "First evaluation" || original.Order != 1 || !slices.Equal(original.Tasks, []string{"evaluate"}) || original.DoneAt == nil || original.DueDate == nil || *original.DueDate != "2030-04-04" {
		t.Fatalf("architect's milestone = %+v", original)
	}
	if !slices.Equal(original.Issues, []string{member.Key}) || !slices.Equal(original.WaitsFor.Milestones, []string{"last"}) ||
		original.ExpectedAt == nil || original.ExpectedAt.Format(time.RFC3339) != expected ||
		original.ExpectedSetBy == nil || original.ExpectedSetBy.ID != "session-architect" {
		t.Fatalf("architect's membership, waits and delivery estimate = %+v", original)
	}
	architectStatus := milestoneChange(t, rig.Call(t, http.MethodPatch, "", architect,
		milestonePatch("last", map[string]any{"status": "under_way"})), "last")
	if architectStatus.Status == nil || *architectStatus.Status != "under_way" ||
		architectStatus.StatusSetBy == nil || architectStatus.StatusSetBy.ID != "session-architect" {
		t.Fatalf("architect's milestone status = %+v", architectStatus)
	}
	reopen := rig.Call(t, http.MethodPatch, "", worker, milestonePatch(firstMilestone, map[string]any{"done": false}))
	apitest.WantStatus(t, "refuse a worker's reopen", reopen, http.StatusForbidden)
	if text := reopen.Body.String(); !strings.Contains(text, "cannot reopen") || strings.Contains(text, "cannot write done") {
		t.Errorf("the refusal does not name the attempted reopen: %s", text)
	}
	forbidden := rig.Call(t, http.MethodPatch, "", worker, milestonePatch(firstMilestone, map[string]any{
		"name": "Wrong writer", "order": 3, "tasks": []string{}, "done": false, "due_date": "2030-04-06",
	}))
	apitest.WantStatus(t, "refuse the mixed update", forbidden, http.StatusForbidden)
	for _, field := range []string{"name", "order", "tasks", "reopen"} {
		if !strings.Contains(forbidden.Body.String(), field) {
			t.Fatalf("mixed refusal did not name %s: %s", field, forbidden.Body)
		}
	}
	after := milestoneInIssue(t, rig.Call(t, http.MethodGet, milestoneInclude, worker, nil), firstMilestone)
	if after.DueDate == nil || *after.DueDate != "2030-04-04" || !after.UpdatedAt.Equal(original.UpdatedAt) {
		t.Fatalf("mixed refusal changed the milestone: %+v", after)
	}
	refusedBatch := rig.Call(t, http.MethodPatch, "", worker, map[string]any{"milestones": map[string]any{
		firstMilestone: map[string]any{"due_date": "2030-04-06"},
		"last":         map[string]any{"name": "Wrong writer"},
	}})
	apitest.WantStatus(t, "refuse a worker's batch with a plan change", refusedBatch, http.StatusForbidden)
	afterBatch := milestoneInIssue(t, rig.Call(t, http.MethodGet, milestoneInclude, worker, nil), firstMilestone)
	if afterBatch.DueDate == nil || *afterBatch.DueDate != "2030-04-04" || !afterBatch.UpdatedAt.Equal(original.UpdatedAt) {
		t.Fatalf("refused batch changed the first milestone's due date: %+v", afterBatch)
	}
	apitest.WantStatus(t, "worker cannot delete the milestone", rig.Call(t, http.MethodPatch, "", worker,
		milestonePatch(firstMilestone, nil)), http.StatusForbidden)
	workerDue := milestoneChange(t, rig.Call(t, http.MethodPatch, "", worker,
		milestonePatch(firstMilestone, map[string]any{"due_date": "2030-04-05"})), firstMilestone)
	if workerDue.DueDateBy == nil || workerDue.DueDateBy.ID != "session-worker" {
		t.Fatalf("worker's deadline = %+v", workerDue)
	}
	personDue := milestoneChange(t, rig.Call(t, http.MethodPatch, "", milestonePerson,
		milestonePatch(firstMilestone, map[string]any{"due_date": "2030-04-07"})), firstMilestone)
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
	stale := rig.Call(t, http.MethodPatch, "", architect, milestonePatch(firstMilestone, rename))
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
	retried := milestoneChange(t, rig.Call(t, http.MethodPatch, "", architect, milestonePatch(firstMilestone, rename)), firstMilestone)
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
			refused := rig.Call(t, http.MethodPatch, "", milestonePerson, milestonePatch(firstMilestone, tc.body))
			if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest ||
				code != "MILESTONE_INPUT" || !strings.Contains(refused.Body.String(), tc.want) {
				t.Errorf("want 400 MILESTONE_INPUT naming %q, got %d %s", tc.want, refused.Code, refused.Body)
			}
		})
	}
	afterRefusals := milestoneAnswer(t, "read the issue after malformed writes", rig.Call(t, http.MethodGet, milestoneInclude, milestonePerson, nil))
	if len(afterRefusals.Milestones) != 0 {
		t.Fatalf("malformed writes created milestones: %+v", afterRefusals.Milestones)
	}
	milestoneChange(t, rig.Call(t, http.MethodPatch, "", milestonePerson, milestonePatch(firstMilestone,
		map[string]any{"name": "First evaluation"})), firstMilestone)
	remove := rig.Call(t, http.MethodPatch, "", milestonePerson, milestonePatch("first-eva", nil))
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
	competing := rig.Call(t, http.MethodPatch, "", milestonePerson, map[string]any{"milestones": map[string]any{
		firstMilestone: map[string]any{"name": "Evaluation", "tasks": []string{"first"}},
		"handoff":      map[string]any{"name": "Handoff", "tasks": []string{"first"}},
	}})
	apitest.RequireRefused(t, competing, http.StatusConflict, "MILESTONE_TASK_CONFLICT")
	empty := milestoneAnswer(t, "read after a batch where two milestones named one task",
		rig.Call(t, http.MethodGet, milestoneInclude, milestonePerson, nil))
	if len(empty.Milestones) != 0 {
		t.Fatalf("a conflicting batch left milestones %+v", empty.Milestones)
	}
	claimed := milestoneChange(t, rig.Call(t, http.MethodPatch, "", milestonePerson, milestonePatch(firstMilestone, map[string]any{
		"name": "First evaluation", "tasks": []string{"second", "first"},
	})), firstMilestone)
	if !slices.Equal(claimed.Tasks, []string{"second", "first"}) || claimed.MissingTasks == nil || len(claimed.MissingTasks) != 0 {
		t.Fatalf("task keys or order = %+v", claimed)
	}
	duplicate := rig.Call(t, http.MethodPatch, "", milestonePerson, milestonePatch("handoff",
		map[string]any{"name": "Handoff", "tasks": []string{"first"}}))
	apitest.WantStatus(t, "refuse a task assigned twice", duplicate, http.StatusConflict)
	for _, detail := range []string{"first-eval", "--task", "without it"} {
		if !strings.Contains(duplicate.Body.String(), detail) {
			t.Errorf("conflict lacks %q in its remedy: %s", detail, duplicate.Body)
		}
	}
	unknown := rig.Call(t, http.MethodPatch, "", milestonePerson, milestonePatch("handoff",
		map[string]any{"name": "Handoff", "tasks": []string{"missing"}}))
	apitest.WantStatus(t, "refuse an unknown plan key", unknown, http.StatusBadRequest)
	for _, text := range []string{"missing", "first", "second"} {
		if !strings.Contains(unknown.Body.String(), text) {
			t.Fatalf("unknown task refusal did not name %q: %s", text, unknown.Body)
		}
	}
	transferred := milestoneAnswer(t, "transfer first to handoff", rig.Call(t, http.MethodPatch, "", milestonePerson,
		map[string]any{"milestones": map[string]any{
			firstMilestone: map[string]any{"tasks": []string{"second"}},
			"handoff":      map[string]any{"name": "Handoff", "tasks": []string{"first"}},
		}}))
	if !slices.Equal(transferred.Change[firstMilestone].Tasks, []string{"second"}) ||
		!slices.Equal(transferred.Change["handoff"].Tasks, []string{"first"}) {
		t.Fatalf("transfer to handoff = %+v", transferred)
	}
	returned := milestoneAnswer(t, "transfer first back to first-eval", rig.Call(t, http.MethodPatch, "", milestonePerson,
		map[string]any{"milestones": map[string]any{
			firstMilestone: map[string]any{"tasks": []string{"second", "first"}},
			"handoff":      map[string]any{"tasks": []string{}},
		}}))
	if !slices.Equal(returned.Change[firstMilestone].Tasks, []string{"second", "first"}) ||
		returned.Change["handoff"].Tasks == nil || len(returned.Change["handoff"].Tasks) != 0 {
		t.Fatalf("transfer back to first-eval = %+v", returned)
	}
	base := apitest.UploadBase(t, rig.Handler, uploaded.Artifact.ID)
	apitest.EditToVersionFrom(t, rig.Handler, uploaded.Artifact.ID, 2, base, map[string]any{"op": "delete", "block": "first"})
	stale := milestoneInIssue(t, rig.Call(t, http.MethodGet, milestoneInclude, milestonePerson, nil), firstMilestone)
	if !slices.Equal(stale.Tasks, []string{"second", "first"}) || !slices.Equal(stale.MissingTasks, []string{"first"}) {
		t.Fatalf("task removed from the plan disappeared from the milestone: %+v", stale)
	}
	replaced := milestoneChange(t, rig.Call(t, http.MethodPatch, "", milestonePerson,
		milestonePatch(firstMilestone, map[string]any{"tasks": []string{"second"}})), firstMilestone)
	if !slices.Equal(replaced.Tasks, []string{"second"}) || !slices.Equal(replaced.DroppedTasks, []string{"first"}) {
		t.Fatalf("task replacement answered %+v, want to retain second and report that it dropped first", replaced)
	}
	kept := milestoneInIssue(t, rig.Call(t, http.MethodGet, milestoneInclude, milestonePerson, nil), firstMilestone)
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
	milestoneChange(t, rig.Call(t, http.MethodPatch, "", milestonePerson, milestonePatch(firstMilestone, map[string]any{
		"name": "First evaluation", "tasks": []string{"evaluate"},
	})), firstMilestone)
	stored := milestoneInIssue(t, rig.Call(t, http.MethodGet, milestoneInclude, milestonePerson, nil), firstMilestone)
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
	written := milestoneChange(t, rig.Call(t, http.MethodPatch, "", milestonePerson, milestonePatch(firstMilestone, map[string]any{
		"name": "First evaluation", "tasks": []string{"work", "check"},
	})), firstMilestone)
	if !slices.Equal(written.Tasks, []string{"work", "check"}) || len(written.MissingTasks) != 0 {
		t.Fatalf("tasks in the selected plan = %+v", written)
	}
}

func TestMilestoneNamesHaveACharacterLimit(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	name := strings.Repeat("é", 200)
	milestoneChange(t, rig.Call(t, http.MethodPatch, "", milestonePerson,
		milestonePatch(firstMilestone, map[string]any{"name": name})), firstMilestone)
	tooLong := rig.Call(t, http.MethodPatch, "", milestonePerson, milestonePatch(firstMilestone, map[string]any{"name": name + "é"}))
	apitest.WantStatus(t, "refuse a name longer than 200 characters", tooLong, http.StatusBadRequest)
	stored := milestoneInIssue(t, rig.Call(t, http.MethodGet, milestoneInclude, milestonePerson, nil), firstMilestone)
	if stored.Name != name {
		t.Fatalf("overlong name changed the stored milestone: %+v", stored)
	}
}

func TestMilestoneConcurrentPartialWritesKeepBothFields(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	milestoneChange(t, rig.Call(t, http.MethodPatch, "", milestonePerson,
		milestonePatch(firstMilestone, map[string]any{"name": "First evaluation"})), firstMilestone)
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	for _, body := range []map[string]any{{"order": 4}, {"due_date": "2030-04-05"}} {
		request := rig.RequestFor(t, http.MethodPatch, "", milestonePerson, milestonePatch(firstMilestone, body))
		go func() {
			<-start
			results <- rig.Serve(request)
		}()
	}
	close(start)
	for range 2 {
		apitest.WantStatus(t, "concurrent partial write", <-results, http.StatusOK)
	}
	got := milestoneInIssue(t, rig.Call(t, http.MethodGet, milestoneInclude, milestonePerson, nil), firstMilestone)
	if got.Order != 4 || got.DueDate == nil || *got.DueDate != "2030-04-05" {
		t.Fatalf("one concurrent field was lost: %+v", got)
	}
}

func TestMilestoneReaderWithoutIssueSightGetsTheIssueRefusal(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	milestoneChange(t, rig.Call(t, http.MethodPatch, "", milestonePerson,
		milestonePatch(firstMilestone, map[string]any{"name": "First evaluation"})), firstMilestone)
	testserver.MakeDependencyNoticeProjectPrivate(t, rig.RouteTour, strings.SplitN(rig.Issue.Key, "-", 2)[0])
	stranger := testserver.TourPerson("bob")
	issue := rig.Call(t, http.MethodGet, "", stranger, nil)
	apitest.WantStatus(t, "the stranger cannot see the issue", issue, http.StatusNotFound)
	response := rig.Call(t, http.MethodGet, milestoneInclude, stranger, nil)
	apitest.WantStatus(t, "the stranger cannot see the issue with milestones", response, issue.Code)
	if code, _ := testserver.RefusalOf(t, response); code != "ISSUE_NOT_FOUND" {
		t.Fatalf("unexpected sight refusal: %s", response.Body)
	}
}

func TestMilestoneHistoryKeepsPriorValuesAndWritersAfterRemoval(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.IssueDocument(t, rig.Issue.Key, "plan.md", ":::plan_task{#evaluate}\nPublish the evaluation.\n:::\n")
	first := milestoneChange(t, rig.Call(t, http.MethodPatch, "", milestonePerson, milestonePatch(firstMilestone, map[string]any{
		"name": "First evaluation", "due_date": "2030-04-05", "tasks": []string{"evaluate"},
	})), firstMilestone)
	worker := testserver.PeopleSession(t, rig.RouteTour, rig.Issue, "session-writer")
	changed := milestoneChange(t, rig.Call(t, http.MethodPatch, "", worker, milestonePatch(firstMilestone, map[string]any{
		"name": "Revised evaluation", "due_date": nil, "done": true, "tasks": []string{},
	})), firstMilestone)
	removed := milestoneChange(t, rig.Call(t, http.MethodPatch, "", worker, milestonePatch(firstMilestone, nil)), firstMilestone)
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
