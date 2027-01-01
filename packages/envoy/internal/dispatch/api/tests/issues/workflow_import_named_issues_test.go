//go:build testhooks

package issues_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func TestATaskImportChecksTheIssuesItsTasksName(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	hidden, foreign := tour.Issue(t).Key, tour.Issue(t).Key
	apitest.SeedExec(t, tour.Database, "make the other project private", `update projects set visibility = 'private' where key = $1`, core.LegionProjectOfForTest(hidden))
	binds := func(id, child string) map[string]any {
		return map[string]any{"id": id, "role": "tester", "merges": false, "child_issue": child}
	}
	holds := func(id string, issues ...string) map[string]any {
		inputs := make([]any, len(issues))
		for index, issue := range issues {
			inputs[index] = map[string]any{"issue": issue, "task_key": "work", "attempt": uuid.NewString()}
		}
		return map[string]any{"id": id, "role": "tester", "merges": false, "dependency_inputs": inputs}
	}
	const absent = "ABSENT-1"
	for _, test := range []struct {
		name   string
		tasks  func(child string) []any
		refuse func(child string) string
	}{
		{"its own child", func(child string) []any { return []any{binds("check", child)} }, nil},
		{"a hidden child", func(string) []any { return []any{binds("check", hidden)} },
			func(string) string { return "missing or inaccessible child issue " + hidden }},
		{"an issue that is not its child", func(string) []any { return []any{binds("check", foreign)} },
			func(string) string { return "can bind " + foreign + " only if it is already a child" }},
		{"one child for two tasks", func(child string) []any { return []any{binds("check", child), binds("again", child)} },
			func(child string) string { return "binds child " + child + " more than once" }},
		{"a dependency result of a hidden issue", func(string) []any { return []any{holds("check", hidden)} },
			func(string) string {
				return "task check holds a dependency result of missing or inaccessible issue " + hidden
			}},
		{"a hidden issue's result before a missing one's", func(child string) []any { return []any{holds("check", child, hidden, absent)} },
			func(string) string {
				return "task check holds a dependency result of missing or inaccessible issue " + hidden
			}},
		{"a missing issue's result in a task before a hidden one's", func(child string) []any {
			return []any{holds("check", child, absent), holds("again", hidden)}
		}, func(string) string {
			return "task check holds a dependency result of missing or inaccessible issue " + absent
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, request := taskImportBase(t, tour, core.ApiRouteForTest{})
			parent := request.Path["key"]
			child := apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create the child", apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": core.LegionProjectOfForTest(parent), "title": "The delegated work", "parent": parent}, "alice"), http.StatusCreated)).Key
			body := request.Body.(map[string]any)
			body["plan"].(map[string]any)["tasks"], body["attempts"] = test.tasks(child), []any{}
			answer := tour.Send(t, tour.MountedRoute(t, "PUT /api/v2/issues/{key}/workflow/import"), request, "")
			if test.refuse == nil {
				apitest.WantStatus(t, "import the task of the issue's own child", answer, http.StatusOK)
				plan, err := workflowstore.NewestPlan(t.Context(), tour.Database.Pool, parent)
				if err != nil || plan == nil || len(plan.Tasks) != 1 || plan.Tasks[0].ChildIssue != child {
					t.Fatalf("the imported plan is %+v (%v), want its one task bound to child %s", plan, err, child)
				}
				return
			}
			apitest.RequireRefused(t, answer, http.StatusBadRequest, "PLAN_INPUT")
			if want := test.refuse(child); !strings.Contains(answer.Body.String(), want) {
				t.Errorf("the refusal is %s, want %q", answer.Body, want)
			}
		})
	}
}
