//go:build testhooks

package routes_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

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
		{route: "POST /api/v1/issues/{key}/status-writes", marked: true},
		{route: "POST /api/v2/issues/{key}/status-writes", marked: true},
	} {
		stores := map[string]int{"comments": 1}
		if endpoint.marked {
			stores["event_write_ids"] = 1
		}
		fixtures = append(fixtures, createProofFixture{
			Route:   endpoint.route,
			Variant: "reopen-closed-parent-comment",
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				tour, rig := open(t)
				parent := rig.File(t, "Parent reopened with its child", "in_progress", "")
				child := rig.File(t, "Closed child reopened under its closed parent", "done", parent)
				apitest.SetIssueStatus(t, rig.Handler, parent, "done")
				body := map[string]any{"status": "todo"}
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
			fixtures = append(fixtures, createProofFixture{
				Route:   route,
				Variant: variant.name,
				Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
					tour, rig := open(t)
					parent := rig.File(t, "Parent changed with its open child", variant.parentStatus, "")
					rig.File(t, "Open child changed with its parent", variant.childStatus, parent)
					return tour, request(parent, map[string]any{"status": variant.status, variant.option: true})
				},
				Status: http.StatusOK,
				Stores: map[string]int{"comments": 2},
			})
		}
	}
	return fixtures
}
