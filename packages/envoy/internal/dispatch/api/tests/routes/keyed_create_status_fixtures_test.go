//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const createProofStateRoute = "PUT /api/v2/issues/{key}/state"

// createProofStatusBody names the status as the body of the route does, with the form of the body where the route has several.
func createProofStatusBody(route, status string) (body map[string]any, arm string) {
	if route == createProofStateRoute {
		return map[string]any{"state": status}, status
	}
	return map[string]any{"status": status}, ""
}

func statusCreateProofFixtures() []createProofFixture {
	open := func(t *testing.T) (*testserver.RouteTour, testserver.RuleRig) {
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
			ParentStatusRuleProjects: []string{apitest.RuleProject}, DocumentClock: clocktest.New(time.Now()),
		})
		apitest.CreateTestProject(t, handler, apitest.RuleProject)
		return &testserver.RouteTour{Handler: handler, Database: database, Served: served}, testserver.RuleRig{Handler: handler, Database: database}
	}
	request := func(key string, body map[string]any) testserver.TourRequest {
		return testserver.TourRequest{Path: map[string]string{"key": key}, Body: body, As: testserver.TourPerson("alice")}
	}
	var fixtures []createProofFixture
	for _, endpoint := range []struct {
		route  string
		marked bool
	}{
		{route: "PATCH /api/v1/issues/{key}"},
		{route: "PATCH /api/v2/issues/{key}"},
		{route: "POST /api/v1/issues/{key}/status-change"},
		{route: createProofStateRoute},
		{route: "POST /api/v1/issues/{key}/status-writes", marked: true},
		{route: "POST /api/v2/issues/{key}/status-writes", marked: true},
	} {
		stores := map[string]int{"comments": 1}
		if endpoint.marked {
			stores["event_write_ids"] = 1
		}
		body, arm := createProofStatusBody(endpoint.route, "todo")
		fixtures = append(fixtures, createProofFixture{
			Route:   endpoint.route,
			Variant: "reopen-closed-parent-comment",
			Arm:     arm,
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				tour, rig := open(t)
				parent := rig.File(t, "Parent reopened with its child", "in_progress", "")
				child := rig.File(t, "Closed child reopened under its closed parent", "done", parent)
				apitest.SetIssueStatus(t, rig.Handler, parent, "done")
				if endpoint.marked {
					body["expected_sequence"] = apitest.IssueLastSeq(t, rig.Database, child)
					body["write_id"] = uuid.NewString()
				}
				return tour, request(child, body)
			},
			Status: http.StatusOK,
			Stores: stores,
		})
	}
	for _, route := range []string{
		"PATCH /api/v2/issues/{key}",
		"POST /api/v1/issues/{key}/status-change",
		createProofStateRoute,
	} {
		for _, variant := range []struct {
			name         string
			parentStatus string
			childStatus  string
			status       string
			option       string
		}{
			{
				name: "cascade-into-work-comments-and-summary", parentStatus: "backlog", childStatus: "backlog",
				status: "todo", option: core.OptionIncludeChildrenForTest,
			},
			{
				name: "cascade-close-comments-and-summary", parentStatus: "in_progress", childStatus: "todo",
				status: "done", option: core.OptionIncludeChildrenForTest,
			},
			{
				name: "unlink-child-comment-and-summary", parentStatus: "in_progress", childStatus: "todo",
				status: "done", option: core.OptionUnlinkChildrenForTest,
			},
		} {
			body, arm := createProofStatusBody(route, variant.status)
			body[variant.option] = true
			fixtures = append(fixtures, createProofFixture{
				Route:   route,
				Variant: variant.name,
				Arm:     arm,
				Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
					tour, rig := open(t)
					parent := rig.File(t, "Parent changed with its open child", variant.parentStatus, "")
					rig.File(t, "Open child changed with its parent", variant.childStatus, parent)
					return tour, request(parent, body)
				},
				Status: http.StatusOK,
				Stores: map[string]int{"comments": 2},
			})
		}
	}
	return append(fixtures, stateReasonCreateProofFixtures()...)
}

// The state route also takes a reason, which it stores as a message of the issue.
func stateReasonCreateProofFixtures() []createProofFixture {
	var fixtures []createProofFixture
	for _, state := range model.IssueStatuses {
		before, reason := "todo", "The reason for "+state+"."
		if state == before {
			before = "backlog"
		}
		body, arm := createProofStatusBody(createProofStateRoute, state)
		body["reason"] = reason
		fixtures = append(fixtures, createProofFixture{
			Route: createProofStateRoute, Variant: "with-a-reason-" + state, Arm: arm, Status: http.StatusOK, Stores: map[string]int{"messages": 1},
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				issue := tour.Issue(t)
				apitest.SetIssueStatus(t, tour.Handler, issue.Key, before)
				return tour, testserver.TourRequest{Path: map[string]string{"key": issue.Key}, Body: body, As: testserver.TourPerson("alice")}
			},
			ExpectEvents: func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
				t.Helper()
				issue, err := api.ServerLoadIssueForTest(createProofEventServer(t, tour), t.Context(), tour.Database.Pool, request.Path["key"])
				if err != nil {
					t.Fatal(err)
				}
				owner, revision := "issue:"+issue.Key, createProofRankRevision(t, tour, issue.Project)
				return func(t *testing.T, _ *httptest.ResponseRecorder, created []createProofRow) []createProofExpectedEvent {
					t.Helper()
					moved := map[string]any{"key": issue.Key, "status": state, "reason": reason, "changed": []string{"status"}, "last_seq": issue.LastSeq + 1}
					expected := []createProofExpectedEvent{createProofEventFields("issue.updated", owner, moved)}
					if state == "done" {
						moved["changed"], moved["closed_by_person"] = []string{"status", "closed_at"}, true
						// A close with a reason also stores the issue as it stands with its final close time.
						expected = []createProofExpectedEvent{
							createProofEventFields("issue.closed", owner, moved),
							createProofEventFields("issue.updated", owner, map[string]any{"key": issue.Key, "status": state, "reason": reason, "changed": []string{}}),
						}
					}
					expected = append(expected, createProofEventFields("message.created", owner, map[string]any{
						"id": createProofCreatedID(created, "messages"), "issue_key": issue.Key, "target": nil, "in_reply_to": nil,
						"body": reason, "author.kind": "user", "author.id": "alice",
					}))
					ranked := func(status string) bool {
						return !slices.Contains([]string{"done", "triage", "icebox", "backlog"}, status)
					}
					if ranked(before) != ranked(state) {
						expected = append(expected, createProofRankOrderEvent(issue.Project, revision, createProofWaitingIssues(t, tour, issue.Project)))
					}
					return expected
				}
			},
		})
	}
	return fixtures
}
