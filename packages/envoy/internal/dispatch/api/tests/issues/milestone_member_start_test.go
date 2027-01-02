//go:build testhooks

package issues_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestMilestoneMemberStartedAtKeepsTheFirstWorkState(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	parent, active, never := tour.Issue(t), tour.Issue(t), tour.Issue(t)
	setStatus := func(key, status string) {
		t.Helper()
		apitest.WantStatus(t, "move member to "+status, apitest.DispatchRequest(t, tour.Handler, http.MethodPatch,
			"/api/v2/issues/"+key, map[string]any{"status": status}, "alice"), http.StatusOK)
	}
	setStatus(active.Key, "testing")
	var first time.Time
	if err := tour.Database.Pool.QueryRow(t.Context(), `select created_at from events where issue_key = $1
		and type = 'issue.updated' and payload->>'status' = 'testing'`, active.Key).Scan(&first); err != nil {
		t.Fatal(err)
	}
	setStatus(active.Key, "done")
	setStatus(active.Key, "todo")
	setStatus(active.Key, "in_progress")
	setStatus(never.Key, "todo")
	setStatus(never.Key, "done")
	bornStarted := apitest.CreateIssue(t, tour.Handler, map[string]any{
		"project": tour.Project(t), "title": "Imported while in progress", "force": true,
	}, "alice")
	apitest.SeedExec(t, tour.Database, "import a member created in progress", `
		with made as (update issues set status = 'in_progress' where key = $1 returning key)
		update events set payload = jsonb_set(payload, '{status}', '"in_progress"')
		where type = 'issue.created' and issue_key in (select key from made)`, bornStarted.Key)
	path := "/api/v2/issues/" + parent.Key
	response := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, path, milestonePatch(firstMilestone,
		map[string]any{"name": "Evaluation", "issues": []string{active.Key, never.Key, bornStarted.Key}}), "alice")
	apitest.WantStatus(t, "set the milestone members", response, http.StatusOK)
	response = apitest.DispatchRequest(t, tour.Handler, http.MethodGet, path+milestoneInclude, nil, "alice")
	apitest.WantStatus(t, "read the milestone members", response, http.StatusOK)
	answer := apitest.DecodeBody[struct {
		Milestones []struct {
			IssueDetails []struct {
				Key       string     `json:"key"`
				StartedAt *time.Time `json:"started_at"`
			} `json:"issue_details"`
		} `json:"milestones"`
	}](t, response)
	if len(answer.Milestones) != 1 || len(answer.Milestones[0].IssueDetails) != 3 {
		t.Fatalf("expected all three members: %s", response.Body)
	}
	details := answer.Milestones[0].IssueDetails
	if details[0].Key != active.Key || details[0].StartedAt == nil || !details[0].StartedAt.Equal(first) {
		t.Errorf("first entry into testing was %v, got %+v", first, details[0])
	}
	if details[1].Key != never.Key || details[1].StartedAt != nil {
		t.Errorf("member closed from todo never started: %+v", details[1])
	}
	if details[2].Key != bornStarted.Key || details[2].StartedAt == nil || !details[2].StartedAt.Equal(bornStarted.CreatedAt) {
		t.Errorf("member created working at %v, got %+v", bornStarted.CreatedAt, details[2])
	}
}
