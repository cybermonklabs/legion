//go:build testhooks

package projects_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type priorityIssue struct {
	Key      string `json:"key"`
	Priority *int   `json:"priority"`
}

func TestIssuePriorityCreatePatchClearAndEvent(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}

	createdResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Priority issue", "priority": 2,
	}, "alice")
	if createdResponse.Code != http.StatusCreated {
		t.Fatalf("create priority issue: status=%d body=%s", createdResponse.Code, createdResponse.Body.String())
	}
	created := apitest.DecodeBody[priorityIssue](t, createdResponse)
	expectPriority(t, created.Priority, 2)

	updatedResponse := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{
		"priority": 0,
	}, "alice")
	if updatedResponse.Code != http.StatusOK {
		t.Fatalf("set priority: status=%d body=%s", updatedResponse.Code, updatedResponse.Body.String())
	}
	updated := apitest.DecodeBody[priorityIssue](t, updatedResponse)
	expectPriority(t, updated.Priority, 0)

	eventsResponse := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+created.Key+"/events", nil, "alice")
	if eventsResponse.Code != http.StatusOK {
		t.Fatalf("list issue events: status=%d body=%s", eventsResponse.Code, eventsResponse.Body.String())
	}
	var events []struct {
		Type    string `json:"type"`
		Payload struct {
			Priority *int `json:"priority"`
		} `json:"payload"`
	}
	if err := json.NewDecoder(eventsResponse.Body).Decode(&events); err != nil {
		t.Fatalf("decode issue events: %v", err)
	}
	foundPriorityUpdate := false
	for _, event := range events {
		if event.Type == "issue.updated" {
			foundPriorityUpdate = true
			expectPriority(t, event.Payload.Priority, 0)
		}
	}
	if !foundPriorityUpdate {
		t.Fatal("priority update did not emit issue.updated")
	}

	clearedResponse := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{
		"priority": nil,
	}, "alice")
	if clearedResponse.Code != http.StatusOK {
		t.Fatalf("clear priority: status=%d body=%s", clearedResponse.Code, clearedResponse.Body.String())
	}
	cleared := apitest.DecodeBody[priorityIssue](t, clearedResponse)
	if cleared.Priority != nil {
		t.Fatalf("cleared priority = %d, want null", *cleared.Priority)
	}
}

func TestIssuePriorityRejectsInvalidInputsOnCreateAndPatch(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	createdResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Existing issue",
	}, "alice")
	if createdResponse.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", createdResponse.Code, createdResponse.Body.String())
	}
	created := apitest.DecodeBody[model.Issue](t, createdResponse)

	for _, priority := range []any{-1, 4, 1.5, "P0"} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "CORE", "title": "Invalid priority", "priority": priority,
		}, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_PRIORITY"`) {
			t.Fatalf("create priority %#v: status=%d body=%s", priority, response.Code, response.Body.String())
		}

		response = apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{
			"priority": priority,
		}, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_PRIORITY"`) {
			t.Fatalf("patch priority %#v: status=%d body=%s", priority, response.Code, response.Body.String())
		}
	}
}

func TestListIssuesOrdersByRankRegardlessOfPriority(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	create := func(title string, priority any) priorityIssue {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "CORE", "title": title, "priority": priority,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		issue := apitest.DecodeBody[priorityIssue](t, response)
		if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{
			"status": "todo",
		}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("set %s todo: status=%d body=%s", issue.Key, response.Code, response.Body.String())
		}
		return issue
	}
	p0 := create("P0 todo", 0)
	unset := create("Unset todo", nil)
	p3 := create("P3 todo", 3)
	for _, move := range []struct {
		key   string
		input map[string]string
	}{
		{p3.Key, map[string]string{"before": p0.Key}},
		{p0.Key, map[string]string{"after": unset.Key}},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+move.key, map[string]any{
			"rank": move.input,
		}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("rank %s: status=%d body=%s", move.key, response.Code, response.Body.String())
		}
	}

	listedResponse := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=CORE", nil, "alice")
	if listedResponse.Code != http.StatusOK {
		t.Fatalf("list issues: status=%d body=%s", listedResponse.Code, listedResponse.Body.String())
	}
	assertPriorityIssueOrder(t, apitest.DecodeBody[[]priorityIssue](t, listedResponse), p3.Key, unset.Key, p0.Key)

	for _, issue := range []priorityIssue{p0, unset, p3} {
		response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state", map[string]bool{"pinned": true}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("pin %s: status=%d body=%s", issue.Key, response.Code, response.Body.String())
		}
	}
	pinnedResponse := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?pinned=true", nil, "alice")
	if pinnedResponse.Code != http.StatusOK {
		t.Fatalf("list pinned issues: status=%d body=%s", pinnedResponse.Code, pinnedResponse.Body.String())
	}
	assertPriorityIssueOrder(t, apitest.DecodeBody[[]priorityIssue](t, pinnedResponse), p3.Key, unset.Key, p0.Key)
}

func TestListIssuesFiltersByPriority(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for _, project := range []string{"CORE", "OTHER"} {
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
			"key": project, "name": project,
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
	}
	create := func(project, title string, priority any) string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": title, "priority": priority,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[priorityIssue](t, response).Key
	}
	p0 := create("CORE", "P0", 0)
	p1 := create("CORE", "P1", 1)
	p2 := create("CORE", "P2", 2)
	p3 := create("CORE", "P3", 3)
	unset := create("CORE", "Unset", nil)
	create("OTHER", "Other project P1", 1)

	list := func(query string) []priorityIssue {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?"+query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("list %s: status=%d body=%s", query, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[[]priorityIssue](t, response)
	}
	assertPriorityIssueOrder(t, list("project=CORE&priority=0&priority=1"), p0, p1)
	assertPriorityIssueOrder(t, list("project=CORE&priority=2"), p2)
	assertPriorityIssueOrder(t, list("project=CORE&priority=none"), unset)
	assertPriorityIssueOrder(t, list("project=CORE&priority=3&priority=none"), p3, unset)
	assertPriorityIssueOrder(t, list("project=CORE"), p0, p1, p2, p3, unset)

	for _, key := range []string{p0, p2} {
		response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+key+"/state", map[string]bool{"pinned": true}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("pin %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
	}
	assertPriorityIssueOrder(t, list("pinned=true&priority=0&priority=1"), p0)

	for _, value := range []string{"4", "-1", "P0", "1.5", ""} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=CORE&priority="+value, nil, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_PRIORITY"`) {
			t.Fatalf("priority filter %q: status=%d body=%s", value, response.Code, response.Body.String())
		}
	}
}

func TestInboxOrdersOpenAsksByIssuePriority(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	create := func(title string, priority int) priorityIssue {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "CORE", "title": title, "priority": priority,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[priorityIssue](t, response)
	}
	p2 := create("P2 issue", 2)
	p0 := create("P0 issue", 0)
	for _, issue := range []priorityIssue{p2, p0} {
		response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": "Should this ship?", "actor": apitest.SessionActor(),
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("create ask for %s: status=%d body=%s", issue.Key, response.Code, response.Body.String())
		}
	}

	inboxResponse := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
	if inboxResponse.Code != http.StatusOK {
		t.Fatalf("list inbox: status=%d body=%s", inboxResponse.Code, inboxResponse.Body.String())
	}
	rows := apitest.DecodeBody[[]struct {
		Issue struct {
			Key string `json:"key"`
		} `json:"issue"`
		Priority *int `json:"priority"`
	}](t, inboxResponse)
	if len(rows) != 2 {
		t.Fatalf("inbox rows = %#v, want two", rows)
	}
	if rows[0].Issue.Key != p0.Key || rows[1].Issue.Key != p2.Key {
		t.Fatalf("inbox order = %#v, want P0 %s before P2 %s", rows, p0.Key, p2.Key)
	}
	expectPriority(t, rows[0].Priority, 0)
	expectPriority(t, rows[1].Priority, 2)
}

func expectPriority(t *testing.T, got *int, want int) {
	t.Helper()
	if got == nil || *got != want {
		t.Fatalf("priority = %v, want %d", got, want)
	}
}

func assertPriorityIssueOrder(t *testing.T, got []priorityIssue, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("listed issues = %#v, want %d rows", got, len(want))
	}
	for index, key := range want {
		if got[index].Key != key {
			t.Fatalf("listed issue %d = %s, want %s (%#v)", index, got[index].Key, key, got)
		}
	}
}
