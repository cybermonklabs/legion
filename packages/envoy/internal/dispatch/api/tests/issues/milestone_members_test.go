//go:build testhooks

package issues_test

import (
	"encoding/json"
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
	OmittedIssues int                  `json:"omitted_issues"`
	DroppedIssues []string             `json:"dropped_issues"`
	AskDetails    []milestoneAskDetail `json:"ask_details"`
	WaitsFor      struct {
		Milestones    []string `json:"milestones"`
		Issues        []string `json:"issues"`
		OmittedIssues int      `json:"omitted_issues"`
		Asks          []string `json:"asks"`
		OmittedAsks   int      `json:"omitted_asks"`
	} `json:"waits_for"`
	ExpectedAt      *time.Time `json:"expected_at"`
	ExpectedFirstAt *time.Time `json:"expected_first_at"`
	ExpectedSetAt   *time.Time `json:"expected_set_at"`
	ExpectedSetBy   *struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"expected_set_by"`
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
	apitest.RequireRefused(t, patch(map[string]any{
		firstMilestone: map[string]any{"waits_for": map[string]any{"milestones": []string{}, "issues": []string{parent.Key}}},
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
			replaced := patch(person, firstMilestone, map[string]any{
				"issues":    []string{},
				"waits_for": map[string]any{"milestones": []string{}, "issues": []string{}},
			})
			got = milestoneChange(t, replaced, firstMilestone)
			if len(got.Issues) != 0 || got.OmittedIssues != 1 || len(got.WaitsFor.Issues) != 0 ||
				got.WaitsFor.OmittedIssues != 1 || !slices.Equal(got.DroppedIssues, []string{visible.Key}) ||
				strings.Contains(replaced.Body.String(), hidden.Key) {
				t.Errorf("replacing lists lost or exposed unreadable issues: %s", replaced.Body)
			}
			held := milestoneInIssue(t, apitest.DispatchRequest(t, tour.Handler, http.MethodGet, path+milestoneInclude, nil, "alice"), firstMilestone)
			if !slices.Equal(held.Issues, []string{hidden.Key}) || !slices.Equal(held.WaitsFor.Issues, []string{hidden.Key}) {
				t.Errorf("the authorized read lost the retained member or wait: %+v", held)
			}
		})
	}
}

func TestMilestoneWaitsUseTheFinalRecord(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	patch := func(milestones map[string]any) *httptest.ResponseRecorder {
		return rig.Call(t, http.MethodPatch, "", milestonePerson, map[string]any{"milestones": milestones})
	}
	wait := func(ids ...string) map[string]any {
		return map[string]any{"milestones": append([]string{}, ids...), "issues": []string{}}
	}
	created := milestoneChange(t, patch(map[string]any{
		firstMilestone: map[string]any{"name": "Evaluation", "waits_for": wait("handoff")},
		"handoff":      map[string]any{"name": "Handoff"},
	}), firstMilestone)
	if !slices.Equal(created.WaitsFor.Milestones, []string{"handoff"}) {
		t.Fatalf("the wait for a milestone created in the same write was not stored: %+v", created)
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
	cleared := milestoneChange(t, patch(map[string]any{
		firstMilestone: map[string]any{"waits_for": wait()},
		"handoff":      nil,
	}), firstMilestone)
	if cleared.WaitsFor.Milestones == nil || len(cleared.WaitsFor.Milestones) != 0 {
		t.Fatalf("the waits did not clear: %+v", cleared)
	}
}

func TestMilestoneRemovalDropsWaitsBeforeRecreatingTheTarget(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	patch := func(milestones map[string]any) *httptest.ResponseRecorder {
		return rig.Call(t, http.MethodPatch, "", milestonePerson, map[string]any{"milestones": milestones})
	}
	waits := map[string]any{"milestones": []string{"handoff"}, "issues": []string{}}
	milestoneAnswer(t, "create the milestone and its prerequisite", patch(map[string]any{
		firstMilestone: map[string]any{"name": "Evaluation", "waits_for": waits},
		"handoff":      map[string]any{"name": "Handoff"},
		"publish":      map[string]any{"name": "Publish"},
	}))
	apitest.WantStatus(t, "remove a waited-on milestone", patch(map[string]any{"handoff": nil}), http.StatusOK)
	changed := milestoneChange(t, patch(map[string]any{"publish": map[string]any{"due_date": "2030-04-08"}}), "publish")
	if changed.DueDate == nil {
		t.Fatalf("the unrelated deadline was not stored: %+v", changed)
	}
	read := func() readMilestone {
		return milestoneInIssue(t, rig.Call(t, http.MethodGet, milestoneInclude, milestonePerson, nil), firstMilestone)
	}
	if got := read(); len(got.WaitsFor.Milestones) != 0 {
		t.Fatalf("read includes the missing prerequisite: %+v", got)
	}
	apitest.RequireRefused(t, patch(map[string]any{
		firstMilestone: map[string]any{"waits_for": waits},
	}), http.StatusBadRequest, "MILESTONE_INPUT")
	milestoneChange(t, patch(map[string]any{"handoff": map[string]any{"name": "New handoff"}}), "handoff")
	if got := read(); len(got.WaitsFor.Milestones) != 0 {
		t.Fatalf("recreating a milestone revived the removed wait: %+v", got)
	}
	apitest.WantStatus(t, "remove the recreated milestone", patch(map[string]any{"handoff": nil}), http.StatusOK)
	milestoneChange(t, patch(map[string]any{"handoff": map[string]any{
		"name":      "Wait for evaluation",
		"waits_for": map[string]any{"milestones": []string{firstMilestone}, "issues": []string{}},
	}}), "handoff")
}

func TestMilestoneExpectedTimeMovesAndClearsIndependentlyOfDueDate(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.IssueDocument(t, rig.Issue.Key, "plan.md", ":::plan_task{#write size=\"45\"}\nWrite it.\n:::\n")
	patch := func(fields map[string]any) *httptest.ResponseRecorder {
		return rig.Call(t, http.MethodPatch, "", milestonePerson, milestonePatch(firstMilestone, fields))
	}
	const first = "2030-04-05T12:00:00Z"
	const slipped = "2030-04-07T14:00:00Z"
	const due = "2030-04-08"
	want := func(stored *time.Time, text string) bool {
		return stored != nil && stored.Format(time.RFC3339) == text
	}
	initial := milestoneChange(t, patch(map[string]any{
		"name": "Write the guide", "tasks": []string{"write"}, "expected_at": first, "due_date": due,
	}), firstMilestone)
	if !want(initial.ExpectedAt, first) || !want(initial.ExpectedFirstAt, first) ||
		initial.ExpectedSetAt == nil || !initial.ExpectedSetAt.Equal(initial.UpdatedAt) ||
		initial.ExpectedSetBy == nil || initial.ExpectedSetBy.Kind != "user" || initial.ExpectedSetBy.ID != "alice" ||
		initial.DueDate == nil || *initial.DueDate != due {
		t.Fatalf("initial estimate, writer, or independent deadline was missing: %+v", initial)
	}
	apitest.RequireRefused(t, patch(map[string]any{"expected_at": "2030-04-06"}), http.StatusBadRequest, "MILESTONE_INPUT")
	moved := milestoneChange(t, patch(map[string]any{"expected_at": slipped}), firstMilestone)
	if !want(moved.ExpectedAt, slipped) || !want(moved.ExpectedFirstAt, first) ||
		moved.ExpectedSetAt == nil || !moved.ExpectedSetAt.After(*initial.ExpectedSetAt) {
		t.Fatalf("the estimate move lost its history: %+v", moved)
	}
	renamed := milestoneChange(t, patch(map[string]any{"name": "Publish the guide"}), firstMilestone)
	if renamed.ExpectedSetAt == nil || !renamed.ExpectedSetAt.Equal(*moved.ExpectedSetAt) || !want(renamed.ExpectedFirstAt, first) {
		t.Fatalf("an unrelated write changed estimate history: %+v", renamed)
	}
	cleared := milestoneChange(t, patch(map[string]any{"expected_at": nil}), firstMilestone)
	if cleared.ExpectedAt != nil || cleared.ExpectedFirstAt != nil || cleared.ExpectedSetBy != nil ||
		cleared.ExpectedSetAt != nil || cleared.DueDate == nil || *cleared.DueDate != due {
		t.Fatalf("clearing the estimate affected the deadline or kept estimate history: %+v", cleared)
	}
	recreated := milestoneChange(t, patch(map[string]any{"expected_at": slipped}), firstMilestone)
	if !want(recreated.ExpectedFirstAt, slipped) {
		t.Fatalf("the new estimate did not start fresh after clear: %+v", recreated)
	}
	var raw []byte
	if err := rig.Database.Pool.QueryRow(t.Context(), `select jsonb_agg(payload->'expected_change' order by id)
		from events where type = 'milestone.recorded' and payload->>'issue' = $1 and payload ? 'expected_change'`, rig.Issue.Key).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var events []struct {
		Before *string `json:"before"`
		After  *string `json:"after"`
	}
	if err := json.Unmarshal(raw, &events); err != nil {
		t.Fatal(err)
	}
	if len(events) != 4 || events[0].Before != nil || events[0].After == nil || *events[0].After != first ||
		events[1].Before == nil || *events[1].Before != first || events[1].After == nil || *events[1].After != slipped ||
		events[2].Before == nil || *events[2].Before != slipped || events[2].After != nil ||
		events[3].Before != nil || events[3].After == nil || *events[3].After != slipped {
		t.Fatalf("estimate events did not give previous and new values: %s", raw)
	}
}

func TestMilestoneExpectedTimeRefusesYearsOutsideItsUTCRange(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	patch := func(expected string) *httptest.ResponseRecorder {
		body := milestonePatch(firstMilestone, map[string]any{"name": "Evaluation", "expected_at": expected})
		return rig.Call(t, http.MethodPatch, "", milestonePerson, body)
	}
	for _, invalid := range []string{
		"0000-01-01T00:00:00+14:00",
		"9999-12-31T23:00:00-05:00",
		"0001-01-01T00:00:00+00:01",
	} {
		t.Run(invalid, func(t *testing.T) {
			apitest.RequireRefused(t, patch(invalid), http.StatusBadRequest, "MILESTONE_INPUT", "expected_at")
		})
	}
	got := milestoneChange(t, patch("0001-01-01T00:01:00+00:01"), firstMilestone)
	if got.ExpectedAt == nil || got.ExpectedAt.Format(time.RFC3339) != "0001-01-01T00:00:00Z" {
		t.Fatalf("an estimate in the first valid UTC year did not survive: %+v", got)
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
	apitest.SeedExec(t, tour.Database, "keep the reply without the new wait details",
		`update request_keys set response = convert_to(replace(convert_from(response, 'UTF8'), ',"milestone_details":[]', ''), 'UTF8')
		where idempotency_key = $1`, "write-member-before-privacy-change")
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, hiddenProject)
	response := send()
	answer := milestoneAnswer(t, "replay after the member became hidden", response)
	if !apitest.Replayed(response) || strings.Contains(response.Body.String(), hidden.Key) || len(answer.Milestones) != 1 {
		t.Fatalf("the replay exposed a hidden issue or failed to replay: %s", response.Body)
	}
	if count := strings.Count(response.Body.String(), `"milestone_details":[]`); count != 2 {
		t.Errorf("expected empty wait detail arrays in both replayed rows: %s", response.Body)
	}
	for _, got := range []readMilestone{answer.Milestones[0], answer.Change[firstMilestone]} {
		if got.OmittedIssues != 1 || got.WaitsFor.OmittedIssues != 1 || len(got.Issues) != 0 || len(got.IssueDetails) != 0 || len(got.WaitsFor.Issues) != 0 {
			t.Errorf("the replay did not account for the hidden issue: %+v", got)
		}
	}
}
