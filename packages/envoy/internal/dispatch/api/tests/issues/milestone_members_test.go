//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

type milestoneIssueFields struct {
	Issues       []string `json:"issues"`
	IssueDetails []struct {
		Key      string     `json:"key"`
		Title    string     `json:"title"`
		Status   string     `json:"status"`
		ClosedAt *time.Time `json:"closed_at"`
		DueDate  *string    `json:"due_date"`
	} `json:"issue_details"`
	OmittedIssues int      `json:"omitted_issues"`
	DroppedIssues []string `json:"dropped_issues"`
	WaitsFor      struct {
		Milestones    []string `json:"milestones"`
		Issues        []string `json:"issues"`
		OmittedIssues int      `json:"omitted_issues"`
	} `json:"waits_for"`
	HoursLeft *struct {
		From float64 `json:"from"`
		To   float64 `json:"to"`
	} `json:"hours_left"`
	HoursLeftAt *time.Time `json:"hours_left_at"`
}

func TestMilestoneIssueMembersKeepCrossProjectOrderAndMoveTogether(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	parent, first, second := tour.Issue(t), tour.Issue(t), tour.Issue(t)
	path := "/api/v2/issues/" + parent.Key
	patch := func(milestones map[string]any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, path, map[string]any{"milestones": milestones}, "alice")
	}
	keys := []string{second.Key, first.Key}
	change := milestoneChange(t, patch(map[string]any{
		firstMilestone: map[string]any{"name": "Evaluation", "issues": keys},
	}), firstMilestone)
	if !slices.Equal(change.Issues, keys) || len(change.IssueDetails) != 2 || change.IssueDetails[0].Key != second.Key ||
		change.IssueDetails[1].Key != first.Key || change.IssueDetails[0].Title == "" || change.IssueDetails[0].Status == "" {
		t.Fatalf("write did not return the ordered member summaries: %+v", change)
	}
	const due = "2030-04-05"
	const title = "Publish the report from the other project"
	memberPath := "/api/v2/issues/" + second.Key
	apitest.WantStatus(t, "update the member issue", apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, memberPath,
		map[string]any{"title": title, "status": "in_progress", "due_date": due}, "alice"), http.StatusOK)
	apitest.WantStatus(t, "close the member issue", apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, memberPath,
		map[string]any{"status": "done"}, "alice"), http.StatusOK)
	read := milestoneInIssue(t, apitest.DispatchRequest(t, tour.Handler, http.MethodGet, path+milestoneInclude, nil, "alice"), firstMilestone)
	if len(read.IssueDetails) != 2 {
		t.Fatalf("read did not return both member issues: %+v", read)
	}
	summary := read.IssueDetails[0]
	if summary.Key != second.Key || summary.Title != title || summary.Status != "done" ||
		summary.ClosedAt == nil || summary.DueDate == nil || *summary.DueDate != due {
		t.Fatalf("the milestone did not return the member's new state: %+v", summary)
	}
	var updated, closed int
	if err := tour.Database.Pool.QueryRow(t.Context(), `select
		count(*) filter (where type = 'issue.updated' and payload->'changed' ? 'status'),
		count(*) filter (where type = 'issue.closed') from events where issue_key = $1`, second.Key).Scan(&updated, &closed); err != nil || updated != 1 || closed != 1 {
		t.Fatalf("the member status events were update=%d close=%d: %v", updated, closed, err)
	}
	apitest.RequireRefused(t, patch(map[string]any{
		"handoff": map[string]any{"name": "Handoff", "issues": []string{first.Key}},
	}), http.StatusConflict, "MILESTONE_ISSUE_CONFLICT")
	apitest.RequireRefused(t, patch(map[string]any{
		"handoff": map[string]any{"name": "Handoff", "issues": []string{parent.Key}},
	}), http.StatusBadRequest, "MILESTONE_INPUT")
	moved := milestoneAnswer(t, "move one member in the same write", patch(map[string]any{
		firstMilestone: map[string]any{"issues": []string{second.Key}},
		"handoff":      map[string]any{"name": "Handoff", "issues": []string{first.Key}},
	}))
	if got := moved.Change[firstMilestone]; !slices.Equal(got.Issues, []string{second.Key}) || !slices.Equal(got.DroppedIssues, []string{first.Key}) {
		t.Fatalf("the first milestone did not release the moved issue: %+v", got)
	}
	if got := moved.Change["handoff"]; !slices.Equal(got.Issues, []string{first.Key}) {
		t.Fatalf("the other milestone did not take the moved issue: %+v", got)
	}
	change = milestoneChange(t, patch(map[string]any{firstMilestone: map[string]any{"issues": []string{}}}), firstMilestone)
	if change.Issues == nil || len(change.Issues) != 0 || change.IssueDetails == nil || len(change.IssueDetails) != 0 {
		t.Fatalf("cleared issue list or details did not return empty arrays: %+v", change)
	}
}

func TestMilestoneMemberAndWaitIssuesRespectSightInBothWorlds(t *testing.T) {
	for _, private := range []bool{true, false} {
		name := "two public projects and a limited member"
		if private {
			name = "a private project and a full member outside it"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tour := testserver.NewRouteTour(t)
			visibleProject, otherProject := tour.Project(t), tour.Project(t)
			parent, visible, hidden := tour.IssueIn(t, visibleProject), tour.IssueIn(t, visibleProject), tour.IssueIn(t, otherProject)
			person, kind := apitest.SightRestricted, "restricted"
			if private {
				person, kind = apitest.SightOutsider, "full"
				testserver.MakeDependencyNoticeProjectPrivate(t, tour, otherProject)
			}
			testserver.SeedMember(t, tour.Database, *api.ServerDepsForTest(tour.Served), person, kind, visibleProject)
			path := "/api/v2/issues/" + parent.Key
			patch := func(who, id string, fields map[string]any) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, path, milestonePatch(id, fields), who)
			}
			milestoneChange(t, patch("alice", firstMilestone, map[string]any{
				"name": "Evaluation", "issues": []string{hidden.Key, visible.Key},
				"waits_for": map[string]any{"milestones": []string{}, "issues": []string{hidden.Key, visible.Key}},
			}), firstMilestone)
			response := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, path+milestoneInclude, nil, person)
			got := milestoneInIssue(t, response, firstMilestone)
			if !slices.Equal(got.Issues, []string{visible.Key}) || got.OmittedIssues != 1 ||
				len(got.IssueDetails) != 1 || got.IssueDetails[0].Key != visible.Key ||
				!slices.Equal(got.WaitsFor.Issues, []string{visible.Key}) || got.WaitsFor.OmittedIssues != 1 ||
				strings.Contains(response.Body.String(), hidden.Key) {
				t.Fatalf("hidden member or wait was exposed: %s", response.Body)
			}
			const missing = "ABSENT-999"
			for _, field := range []string{"issues", "waits_for"} {
				refuse := func(key string) *httptest.ResponseRecorder {
					var value any = []string{key}
					if field == "waits_for" {
						value = map[string]any{"milestones": []string{}, "issues": value}
					}
					return patch(person, "other", map[string]any{"name": "Other", field: value})
				}
				held, absent := refuse(hidden.Key), refuse(missing)
				for _, response := range []*httptest.ResponseRecorder{held, absent} {
					apitest.RequireRefused(t, response, http.StatusNotFound, "ISSUE_NOT_FOUND")
				}
				if strings.ReplaceAll(held.Body.String(), hidden.Key, missing) != absent.Body.String() {
					t.Errorf("%s distinguishes a hidden member from a missing one: %s vs %s", field, held.Body, absent.Body)
				}
			}
		})
	}
}

func TestMilestoneWaitsAndHoursUseTheFinalRecord(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	patch := func(milestones map[string]any) *httptest.ResponseRecorder {
		return rig.Call(t, http.MethodPatch, "", milestonePerson, map[string]any{"milestones": milestones})
	}
	wait := func(ids ...string) map[string]any {
		return map[string]any{"milestones": append([]string{}, ids...), "issues": []string{}}
	}
	created := milestoneChange(t, patch(map[string]any{
		firstMilestone: map[string]any{"name": "Evaluation", "waits_for": wait("handoff"), "hours_left": map[string]any{"from": 2.5, "to": 4}},
		"handoff":      map[string]any{"name": "Handoff"},
	}), firstMilestone)
	if !slices.Equal(created.WaitsFor.Milestones, []string{"handoff"}) || created.HoursLeft == nil ||
		created.HoursLeft.From != 2.5 || created.HoursLeft.To != 4 || created.HoursLeftAt == nil || !created.HoursLeftAt.Equal(created.UpdatedAt) {
		t.Fatalf("the wait or estimate was not recorded with its own time: %+v", created)
	}
	cycle := patch(map[string]any{
		firstMilestone: map[string]any{"name": "Unstored name"},
		"handoff":      map[string]any{"waits_for": wait(firstMilestone)},
	})
	apitest.RequireRefused(t, cycle, http.StatusConflict, "ISSUE_CYCLE")
	if !strings.Contains(cycle.Body.String(), firstMilestone) || !strings.Contains(cycle.Body.String(), "handoff") {
		t.Fatalf("the refusal did not name the cycle: %s", cycle.Body)
	}
	kept := milestoneInIssue(t, rig.Call(t, http.MethodGet, milestoneInclude, milestonePerson, nil), firstMilestone)
	if kept.Name != "Evaluation" {
		t.Fatalf("the refused cycle stored a change: %+v", kept)
	}
	changed := milestoneChange(t, patch(map[string]any{firstMilestone: map[string]any{"name": "Evaluation again"}}), firstMilestone)
	if changed.HoursLeftAt == nil || !changed.HoursLeftAt.Equal(*created.HoursLeftAt) {
		t.Fatalf("an unrelated write changed the estimate clock: %+v", changed)
	}
	cleared := milestoneChange(t, patch(map[string]any{
		firstMilestone: map[string]any{"waits_for": wait(), "hours_left": nil},
		"handoff":      nil,
	}), firstMilestone)
	if cleared.WaitsFor.Milestones == nil || len(cleared.WaitsFor.Milestones) != 0 || cleared.HoursLeft != nil || cleared.HoursLeftAt != nil {
		t.Fatalf("the waits and estimate did not clear: %+v", cleared)
	}
}

func TestMilestoneIssueKeysAreRecheckedWhenAWriteIsReplayed(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	parent, hiddenProject := tour.Issue(t), tour.Project(t)
	hidden := tour.IssueIn(t, hiddenProject)
	path := "/api/v2/issues/" + parent.Key
	body := milestonePatch(firstMilestone, map[string]any{
		"name": "Evaluation", "issues": []string{hidden.Key},
		"waits_for": map[string]any{"milestones": []string{}, "issues": []string{hidden.Key}},
	})
	send := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, tour.Handler, http.MethodPatch, path, body, "bob", "write-member-before-privacy-change")
	}
	first := milestoneChange(t, send(), firstMilestone)
	if !slices.Equal(first.Issues, []string{hidden.Key}) || !slices.Equal(first.WaitsFor.Issues, []string{hidden.Key}) {
		t.Fatalf("the issue must be visible in the saved write first: %+v", first)
	}
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, hiddenProject)
	response := send()
	answer := milestoneAnswer(t, "replay after the member became hidden", response)
	if !apitest.Replayed(response) || strings.Contains(response.Body.String(), hidden.Key) || len(answer.Milestones) != 1 {
		t.Fatalf("the replay exposed a hidden issue or failed to replay: %s", response.Body)
	}
	for _, got := range []readMilestone{answer.Milestones[0], answer.Change[firstMilestone]} {
		if got.OmittedIssues != 1 || got.WaitsFor.OmittedIssues != 1 || len(got.Issues) != 0 || len(got.IssueDetails) != 0 || len(got.WaitsFor.Issues) != 0 {
			t.Errorf("the replay did not account for the hidden issue: %+v", got)
		}
	}
}

func TestMilestoneHoursLeftGivesWayToTaskEstimates(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	plan := rig.IssueDocument(t, rig.Issue.Key, "plan.md", ":::plan_task{#write}\nWrite it.\n:::\n")
	patch := func(fields map[string]any) *httptest.ResponseRecorder {
		return rig.Call(t, http.MethodPatch, "", milestonePerson, milestonePatch(firstMilestone, fields))
	}
	rangeOf := map[string]any{"from": 1, "to": 2}
	initial := milestoneChange(t, patch(map[string]any{
		"name": "Write the guide", "tasks": []string{"write"}, "hours_left": rangeOf,
	}), firstMilestone)
	if initial.HoursLeft == nil || initial.HoursLeftAt == nil {
		t.Fatalf("a task without an estimate should allow the fallback: %+v", initial)
	}
	token := apitest.ReadDocumentPrecondition(t, rig.Handler, plan.ID).Token
	apitest.WantStatus(t, "add an estimate to the plan task", rig.Call(t, http.MethodPost, "/artifacts", milestonePerson, map[string]any{
		"name": "plan.md", "content": ":::plan_task{#write size=\"45\"}\nWrite it.\n:::\n",
		"precondition": map[string]any{"document": token},
	}), http.StatusCreated)
	testserver.AwaitSettled(t, rig.Database, plan.ID)
	got := milestoneInIssue(t, rig.Call(t, http.MethodGet, milestoneInclude, milestonePerson, nil), firstMilestone)
	if got.HoursLeft != nil || got.HoursLeftAt != nil {
		t.Fatalf("an estimated task did not suppress the milestone's fallback: %+v", got)
	}
	refusal := patch(map[string]any{"hours_left": rangeOf})
	apitest.RequireRefused(t, refusal, http.StatusBadRequest, "MILESTONE_INPUT")
	if !strings.Contains(refusal.Body.String(), "already has an estimate") {
		t.Fatalf("the estimate refusal did not explain the task's precedence: %s", refusal.Body)
	}
}
