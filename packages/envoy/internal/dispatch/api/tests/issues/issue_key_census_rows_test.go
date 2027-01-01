//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func fromStep(name string, project func(request testserver.TourRequest) string) func(*testing.T, *testserver.RouteTour, core.ApiRouteForTest) (string, testserver.TourRequest) {
	return func(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) (string, testserver.TourRequest) {
		t.Helper()
		method, pattern := route.Method, strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v2"), "/api/v1")
		if route.Version == core.ApiV1ForTest && route.Successor.Pattern != "" {
			method, pattern = route.Successor.Method, route.Successor.Pattern
		}
		for _, step := range testserver.TourSteps() {
			if step.Method == method && step.Pattern == pattern && step.Name == name {
				request := step.Setup(t, tour)
				return project(request), request
			}
		}
		t.Fatalf("the route tour has no step %s %s %q", method, pattern, name)
		return "", testserver.TourRequest{}
	}
}

func pathIssueProject(request testserver.TourRequest) string {
	key := request.Path["key"]
	return key[:strings.LastIndex(key, "-")]
}

func pathProject(request testserver.TourRequest) string { return request.Path["key"] }

func setting(fields map[string]any) func(map[string]any, string) {
	return func(body map[string]any, unborn string) {
		for path, value := range fields {
			setJSONPath(body, path, value, unborn)
		}
	}
}

func setJSONPath(body map[string]any, path string, value any, unborn string) {
	value = withKey(value, unborn)
	parts := strings.Split(path, ".")
	for index := 0; index < len(parts)-1; index++ {
		switch held := body[parts[index]].(type) {
		case []any:
			index++
			at, err := strconv.Atoi(parts[index])
			if err != nil {
				panic(fmt.Sprintf("%s names no index of its list: %v", path, err))
			}
			body = held[at].(map[string]any)
		case map[string]any:
			body = held
		default:
			next := map[string]any{}
			body[parts[index]] = next
			body = next
		}
	}
	body[parts[len(parts)-1]] = value
}

func withKey(value any, unborn string) any {
	switch value := value.(type) {
	case string:
		return strings.ReplaceAll(value, "$", unborn)
	case []any:
		out := make([]any, len(value))
		for index, item := range value {
			out[index] = withKey(item, unborn)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(value))
		for name, item := range value {
			out[name] = withKey(item, unborn)
		}
		return out
	}
	return value
}

func issueKeyBodyRows() []issueKeyRow {
	only := func(fields map[string]any) func(map[string]any, string) {
		return func(body map[string]any, unborn string) {
			clear(body)
			setting(fields)(body, unborn)
		}
	}
	refused := func(route, field string, status int, code string, base func(*testing.T, *testserver.RouteTour, core.ApiRouteForTest) (string, testserver.TourRequest), mutate func(map[string]any, string)) issueKeyRow {
		return issueKeyRow{route: route, field: field, status: status, code: code, namesKey: true, base: base, mutate: mutate}
	}
	answered := func(route, field string, status int, code string, base func(*testing.T, *testserver.RouteTour, core.ApiRouteForTest) (string, testserver.TourRequest), mutate func(map[string]any, string)) issueKeyRow {
		return issueKeyRow{route: route, field: field, status: status, code: code, base: base, mutate: mutate}
	}
	writing := func(row issueKeyRow, tables ...string) issueKeyRow {
		row.writes = tables
		return row
	}
	valid := func(row issueKeyRow) issueKeyRow {
		row.valid = true
		return row
	}
	check := "dispatch://$/artifact/verification-md#b-k1"
	block := "dispatch://$/verification-md#b-k1"
	var rows []issueKeyRow
	for _, version := range []string{"v1", "v2"} {
		create := "POST /api/" + version + "/issues"
		patch := "PATCH /api/" + version + "/issues/{key}"
		inAnother := fromStep("", noProject)
		rows = append(rows,
			refused(create, "parent", http.StatusBadRequest, "PARENT_INPUT", inAnother, setting(map[string]any{"parent": "$"})),
			refused(create, "needs", http.StatusBadRequest, "NEEDS_INPUT", inAnother, setting(map[string]any{"needs": []any{"$"}})),
			refused(create, "blocked_by", http.StatusBadRequest, "BLOCKED_BY_INPUT", inAnother, setting(map[string]any{"blocked_by": []any{"$"}})),
			refused(patch, "parent", http.StatusBadRequest, "PARENT_INPUT", fromStep("", pathIssueProject), only(map[string]any{"parent": "$"})),
			answered(patch, "rank.after", http.StatusBadRequest, "RANK_INPUT", fromStep("", pathIssueProject), only(map[string]any{"rank": map[string]any{"after": "$"}})),
			answered(patch, "rank.before", http.StatusBadRequest, "RANK_INPUT", fromStep("", pathIssueProject), only(map[string]any{"rank": map[string]any{"before": "$"}})),
			refused(patch, "needs", http.StatusBadRequest, "NEEDS_INPUT", fromStep("", pathIssueProject), only(map[string]any{"needs": []any{"$"}})),
			refused(patch, "blocked_by", http.StatusBadRequest, "BLOCKED_BY_INPUT", fromStep("", pathIssueProject), only(map[string]any{"blocked_by": []any{"$"}})),
			refused(patch, "needs_add[]", http.StatusBadRequest, "BLOCKED_BY_INPUT", fromStep("", pathIssueProject), only(map[string]any{"needs_add": []any{"$"}})),
			answered(patch, "needs_remove[]", http.StatusOK, "", fromStep("", pathIssueProject), only(map[string]any{"needs_remove": []any{"$"}})),
			answered(patch, "folded_into", http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED", fromStep("", pathIssueProject), only(map[string]any{
				"status": "done", "folded_into": "$", "fold_reason": "The other issue holds this work.", "expected_sequence": 1,
			})),
			valid(refused(patch, "folded_into", http.StatusBadRequest, "INVALID_ISSUE", foldTargetBase, setting(map[string]any{"folded_into": "$"}))),
			refused("POST /api/"+version+"/issues/{key}/results", "check", http.StatusBadRequest, "UNKNOWN_CHECK", fromStep("", pathIssueProject), setting(map[string]any{"check": check})),
			refused("POST /api/"+version+"/issues/{key}/results/dry-run", "check", http.StatusBadRequest, "UNKNOWN_CHECK", fromStep("", pathIssueProject), setting(map[string]any{"check": check})),
			answered("POST /api/"+version+"/issues/{key}/lenses", "on", http.StatusNotFound, "NOT_FOUND", fromStep("", pathIssueProject), setting(map[string]any{"on": "dispatch://$/spec"})),
			answered("POST /api/"+version+"/issues/{key}/lenses", "triggered_by", http.StatusNotFound, "NOT_FOUND", fromStep("", pathIssueProject), setting(map[string]any{"triggered_by": "dispatch://$"})),
			answered("POST /api/"+version+"/issues/{key}/risks", "lens", http.StatusNotFound, "NOT_FOUND", issueBase, setting(map[string]any{
				"lens": "dispatch://$", "heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard.",
			})),
			refused("POST /api/"+version+"/issues/{key}/risks", "prevented_by", http.StatusNotFound, "NOT_FOUND", lensBase(func(lens string) map[string]any {
				return map[string]any{"lens": lens}
			}), setting(map[string]any{
				"heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard.", "prevented_by": block,
			})),
			refused("POST /api/"+version+"/issues/{key}/nodes/{id}/pointers", "to", http.StatusNotFound, "NOT_FOUND", lensBase(func(string) map[string]any {
				return map[string]any{}
			}), setting(map[string]any{
				"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerAppendForTest, "to": block,
			})),
			refused("POST /api/"+version+"/issues/{key}/nodes/{id}/pointers", "from", http.StatusNotFound, "NOT_FOUND", lensBase(func(lens string) map[string]any {
				return map[string]any{"to": lens}
			}), setting(map[string]any{
				"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerRetargetForTest, "from": block,
			})),
			refused("POST /api/"+version+"/issues/{key}/results", "screenshots[]", http.StatusBadRequest, "RESULT_INPUT", fromStep("", pathIssueProject),
				setting(map[string]any{"screenshots": []any{"dispatch://$/artifact/shot-png"}})),
			answered("POST /api/"+version+"/issues/{key}/results/dry-run", "screenshots[]", http.StatusOK, "", fromStep("", pathIssueProject),
				setting(map[string]any{"screenshots": []any{"dispatch://$/artifact/shot-png"}})),
			refused("POST /api/"+version+"/issues/{key}/result-carries", "check", http.StatusBadRequest, "UNKNOWN_CHECK", fromStep("", pathIssueProject), setting(map[string]any{"check": check})),
			refused("POST /api/"+version+"/issues/{key}/result-carries/dry-run", "check", http.StatusBadRequest, "UNKNOWN_CHECK", fromStep("", pathIssueProject), setting(map[string]any{"check": check})),
			refused("POST /api/"+version+"/issues/{key}/result-carries", "screenshots[]", http.StatusBadRequest, "RESULT_INPUT", fromStep("", pathIssueProject),
				setting(map[string]any{"screenshots": []any{"dispatch://$/artifact/shot-png"}})),
			answered("POST /api/"+version+"/issues/{key}/result-carries/dry-run", "screenshots[]", http.StatusOK, "", fromStep("", pathIssueProject),
				setting(map[string]any{"screenshots": []any{"dispatch://$/artifact/shot-png"}})),
			answered("POST /api/"+version+"/projects/{key}/delivery-rank", "returned[]", http.StatusOK, "", fromStep("", pathProject), setting(map[string]any{"returned": []any{"$"}})),
			answered("POST /api/"+version+"/projects/{key}/delivery-rank", "starting[]", http.StatusOK, "", fromStep("", pathProject), setting(map[string]any{"starting": []any{"$"}, "waiting": []any{"$"}})),
			answered("POST /api/"+version+"/projects/{key}/delivery-rank", "holding[]", http.StatusOK, "", fromStep("", pathProject), setting(map[string]any{"holding": []any{"$"}})),
			answered("POST /api/"+version+"/projects/{key}/delivery-rank", "waiting[]", http.StatusOK, "", fromStep("", pathProject), setting(map[string]any{"starting": []any{"$"}, "waiting": []any{"$"}})),
			answered("POST /api/"+version+"/delivery-rank", "issues[]", http.StatusOK, "", fromStep("", noProject), setting(map[string]any{"issues": []any{"$"}})),
			answered("POST /api/"+version+"/search-records/{id}/opened-hits", "id", http.StatusConflict, "OPENED_HIT_NOT_AT_RANK", fromStep("", noProject),
				setting(map[string]any{"kind": "issue", "id": "$"})),
			answered("POST /api/"+version+"/issues/{key}/asks", "under", http.StatusBadRequest, "UNDER_INPUT", fromStep("", pathIssueProject),
				setting(map[string]any{"under": "dispatch://$"})),
			answered("POST /api/"+version+"/issues/{key}/comments", "under", http.StatusBadRequest, "UNDER_INPUT", fromStep("", pathIssueProject),
				setting(map[string]any{"under": "dispatch://$"})),
			answered("POST /api/"+version+"/artifacts/{id}/asks", "under", http.StatusBadRequest, "INVALID_ASK", fromStep("", noProject),
				setting(map[string]any{"under": "dispatch://$"})),
			answered("POST /api/"+version+"/artifacts/{id}/comments", "under", http.StatusBadRequest, "INVALID_COMMENT", fromStep("", noProject),
				setting(map[string]any{"under": "dispatch://$"})),
			answered("POST /api/"+version+"/issues/{key}/asks", "responds_to", http.StatusBadRequest, "UNDER_INPUT", fromStep("", pathIssueProject),
				setting(map[string]any{"responds_to": "dispatch://$"})),
			answered("POST /api/"+version+"/issues/{key}/comments", "responds_to", http.StatusBadRequest, "UNDER_INPUT", fromStep("", pathIssueProject),
				setting(map[string]any{"responds_to": "dispatch://$"})),
			answered("POST /api/"+version+"/artifacts/{id}/asks", "responds_to", http.StatusBadRequest, "INVALID_ASK", fromStep("", noProject),
				setting(map[string]any{"responds_to": "dispatch://$"})),
			answered("POST /api/"+version+"/artifacts/{id}/comments", "responds_to", http.StatusBadRequest, "INVALID_COMMENT", fromStep("", noProject),
				setting(map[string]any{"responds_to": "dispatch://$"})),
			answered("POST /api/"+version+"/issues/{key}/asks", "after", http.StatusBadRequest, "INVALID_ASK", fromStep("", pathIssueProject),
				setting(map[string]any{"after": "dispatch://$"})),
			answered("POST /api/"+version+"/issues/{key}/comments", "after", http.StatusBadRequest, "INVALID_COMMENT", fromStep("", pathIssueProject),
				setting(map[string]any{"after": "dispatch://$"})),
			answered("POST /api/"+version+"/artifacts/{id}/asks", "after", http.StatusBadRequest, "INVALID_ASK", fromStep("", noProject),
				setting(map[string]any{"after": "dispatch://$"})),
			answered("POST /api/"+version+"/artifacts/{id}/comments", "after", http.StatusBadRequest, "INVALID_COMMENT", fromStep("", noProject),
				setting(map[string]any{"after": "dispatch://$"})),
		)
	}
	for _, route := range []string{"POST /api/v1/projects/{key}/related", "POST /api/v2/projects/{key}/related-searches"} {
		rows = append(rows,
			refused(route, "exclude_issue", http.StatusBadRequest, "EXCLUDE_ISSUE_INPUT", fromStep("", pathProject), setting(map[string]any{"exclude_issue": "$"})),
			refused(route, "exclude_issues[]", http.StatusBadRequest, "EXCLUDE_ISSUE_INPUT", fromStep("", pathProject), setting(map[string]any{"exclude_issues": []any{"$"}})),
		)
	}
	const take, taskImport = "POST /api/v2/issues/{key}/tasks/{task}/take", "PUT /api/v2/issues/{key}/workflow/import"
	selected := func(fields map[string]any) func(map[string]any, string) {
		return setting(map[string]any{"tasks": []any{apitest.WithFields(map[string]any{"id": "check", "role": "tester", "merges": false}, fields)}})
	}
	for _, version := range []string{"v1", "v2"} {
		plans := "PUT /api/" + version + "/issues/{key}/plans/{id}"
		rows = append(rows,
			refused(plans, "tasks[].child_issue", http.StatusBadRequest, "PLAN_INPUT", taskPlanBase, selected(map[string]any{"child_issue": "$"})),
			refused(plans, "tasks[].needs[]", http.StatusBadRequest, "PLAN_INPUT", taskPlanBase, selected(map[string]any{"needs": []any{"dispatch://$"}})),
		)
	}
	rows = append(rows,
		valid(answered(take, "team_issue", http.StatusForbidden, "RUN_REPORT_FORBIDDEN", outsideTakeBase, setting(map[string]any{"team_issue": "$"}))),
		valid(answered(take, "dependency_inputs[].issue", http.StatusConflict, "RUN_REPORT_CONFLICT", fromStep("", pathIssueProject), setting(map[string]any{"dependency_inputs": []any{map[string]any{"issue": "$", "task_key": "work", "attempt": uuid.NewString()}}}))),
		valid(answered(taskImport, "plan.issue", http.StatusConflict, "RUN_REPORT_CONFLICT", taskImportBase, setting(map[string]any{"plan.issue": "$"}))),
		valid(refused(taskImport, "plan.tasks[].child_issue", http.StatusBadRequest, "PLAN_INPUT", taskImportBase, setting(map[string]any{"plan.tasks.0.child_issue": "$"}))),
		valid(refused(taskImport, "plan.tasks[].needs[]", http.StatusBadRequest, "PLAN_INPUT", taskImportBase, setting(map[string]any{"plan.tasks.0.needs": []any{"dispatch://$/tasks/default/work"}}))),
		valid(answered(taskImport, "plan.tasks[].qualified_needs[].issue", http.StatusBadRequest, "PLAN_INPUT", taskImportBase, setting(map[string]any{"plan.tasks.0.qualified_needs.0.issue": "$"}))),
		valid(answered(taskImport, "plan.tasks[].qualified_needs[].reference", http.StatusBadRequest, "PLAN_INPUT", taskImportBase,
			setting(map[string]any{"plan.tasks.0.qualified_needs.0.reference": "dispatch://$/tasks/default/work"}))),
		valid(refused(taskImport, "plan.tasks[].dependency_inputs[].issue", http.StatusBadRequest, "PLAN_INPUT", taskImportBase, setting(map[string]any{"plan.tasks.0.dependency_inputs.0.issue": "$"}))),
		valid(answered(taskImport, "attempts[].report.issue", http.StatusConflict, "RUN_REPORT_CONFLICT", taskImportBase, setting(map[string]any{"attempts.0.report.issue": "$"}))),
		valid(answered(taskImport, "attempts[].launches[].placement.place_key", http.StatusConflict, "RUN_REPORT_CONFLICT", taskImportBase,
			setting(map[string]any{"attempts.0.launches.0.placement.place_key": "legion/$"}))),
		valid(answered(taskImport, "plan.tasks[].block_id", http.StatusConflict, "RUN_REPORT_CONFLICT", taskImportOfWorkAlone,
			setting(map[string]any{"plan.tasks.0.block_id": "legion/$", "attempts.0.launches.0.placement.place_key": "legion/$"}))),
		valid(answered(taskImport, "attempts[].prepared_placement.place_key", http.StatusConflict, "RUN_REPORT_CONFLICT", taskImportBase, setting(map[string]any{"attempts.1.prepared_placement.place_key": "$"}))),
		valid(answered(taskImport+"/continuation", "attempt.report.issue", http.StatusConflict, "RUN_REPORT_CONFLICT", taskContinuationBase, setting(map[string]any{"attempt.report.issue": "$"}))),
		valid(answered(taskImport+"/continuation", "attempt.launches[].placement.place_key", http.StatusConflict, "RUN_REPORT_CONFLICT", taskContinuationBase,
			setting(map[string]any{"attempt.launches.0.placement.place_key": "legion/$"}))),
		issueKeyRow{route: "POST /api/v2/issues/{key}/workflow/prepared-pull-check", field: "branch", status: http.StatusOK, reason: "branch_not_owned",
			base: preparedPullBranchBase, mutate: setting(map[string]any{"branch": "legion/$.d"})},
	)
	now := time.Now().UTC().Format(time.RFC3339)
	for route, through := range map[string]string{
		"POST /api/v1/me/inbox/read": "read_through", "POST /api/v1/me/inbox/read-by-type": "read_through",
		"POST /api/v1/me/inbox/dismiss": "dismiss_through", "POST /api/v1/me/inbox/dismiss-by-type": "dismiss_through",
	} {
		fields := map[string]any{"issue": "$", through: now}
		if strings.HasSuffix(route, "-by-type") {
			fields["type"] = []any{"comment"}
		}
		rows = append(rows, answered(route, "issue", http.StatusOK, "", inboxBase, setting(fields)))
	}
	rows = append(rows,
		issueKeyRow{route: "PUT /api/v2/issues/{key}/role-holder-session-set", field: "holders[].claim", status: http.StatusBadRequest, code: "INVALID_ROLE_HOLDER", base: fromStep("", pathIssueProject), mutate: func(body map[string]any, unborn string) {
			holders, _ := body["holders"].([]any)
			if len(holders) > 0 {
				holder, _ := holders[0].(map[string]any)
				holder["claim"] = testserver.ClaimTokenOf(unborn, "implementer")
			}
		}},
		answered("PATCH /api/v2/me/marks", "items[].id", http.StatusNotFound, "ISSUE_NOT_FOUND", fromStep("named marks of several kinds", noProject),
			only(map[string]any{"items": []any{map[string]any{"kind": "issue", "id": "$", "pinned": true}}})),
		answered("PATCH /api/v2/me/marks", "filter.issue", http.StatusOK, "", fromStep("the narrowing read", noProject), setting(map[string]any{"filter.issue": "$"})),
		answered("POST /api/v2/me/capability-checks", "targets{}", http.StatusOK, "", fromStep("", noProject), only(map[string]any{"command": "dispatch_comment", "targets": map[string]any{"issue": "$"}})),
		answered("POST /api/v2/me/capability-checks", "policy{}", http.StatusOK, "", fromStep("", noProject), setting(map[string]any{"policy.parent": "$"})),
		answered("POST /api/v2/issues/{key}/parent-approvals", "divides", http.StatusConflict, "PARENT_APPROVAL_NEEDS_PERSON", fromStep("", pathIssueProject), setting(map[string]any{
			"divides": map[string]any{"r1": "dispatch://$/spec#b-r1"},
		})),
		answered("POST /api/v2/issues/{key}/parent-approvals", "carries", http.StatusConflict, "PARENT_APPROVAL_NEEDS_PERSON", withVerification(fromStep("", pathIssueProject)), setting(map[string]any{
			"verification_version": 1, "carries": map[string]any{"c1": "dispatch://$/verification-md#b-c1"},
		})),
		answered("POST /api/v1/issues/{key}/status-change", "parent", http.StatusOK, "", withVerification(fromStep("", pathIssueProject)), setting(map[string]any{
			"status": "done", "dry_run": true, "parent": "$",
		})),
		refused("POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert", "prevented_by", http.StatusBadRequest, "ARTIFACT_INPUT", premortemBase, setting(map[string]any{
			"dry_run": true, "prevented_by": []any{map[string]any{"risk": 1, "checks": []any{block}, "reason": "It holds."}},
		})),
		writing(answered("POST /api/v2/going-runs", "context.issue", http.StatusCreated, "", fromStep("", noProject), setting(map[string]any{"context.issue": "$"})),
			"going_runs", "going_run_grants", "graph_nodes", "graph_tuples", "backlink_pending"),
		answered("POST /api/v2/going-lines", "context.issue", http.StatusOK, "", fromStep("", noProject), setting(map[string]any{"context.issue": "$"})),
		writing(answered("POST /api/v2/going-requests", "context.issue", http.StatusCreated, "", fromStep("", noProject), setting(map[string]any{"context.issue": "$"})),
			"going_requests", "going_events", "graph_nodes", "graph_tuples", "backlink_pending", "text_trees"),
		writing(answered("POST /api/v2/going-runs", "context.issues[]", http.StatusCreated, "", fromStep("", noProject), setting(map[string]any{"context.issues": []any{"$"}})),
			"going_runs", "going_run_grants", "graph_nodes", "graph_tuples", "backlink_pending"),
		answered("POST /api/v2/going-lines", "context.issues[]", http.StatusOK, "", fromStep("", noProject), setting(map[string]any{"context.issues": []any{"$"}})),
		writing(answered("POST /api/v2/going-requests", "context.issues[]", http.StatusCreated, "", fromStep("", noProject), setting(map[string]any{"context.issues": []any{"$"}})),
			"going_requests", "going_events", "graph_nodes", "graph_tuples", "backlink_pending", "text_trees"),
		refused("POST /api/v2/issues/{key}/node-operations", "ops[].under", http.StatusBadRequest, "NODE_NEEDS_SOURCE", fromStep("", pathIssueProject),
			only(map[string]any{"ops": []any{map[string]any{
				"op": "create", "kind": "requirement", "text": "A rule.", "under": "dispatch://$/message/0b6f0b7e-3c1d-4a43-9d7e-4c56a8d1e2f3",
			}}})),
		answered("POST /api/v2/issues/{key}/node-operations", "ops[].after", http.StatusBadRequest, "NODE_NEEDS_SOURCE", fromStep("", pathIssueProject),
			only(map[string]any{"ops": []any{map[string]any{
				"op": "create", "kind": "requirement", "text": "A rule.", "under": "dispatch://$/message/0b6f0b7e-3c1d-4a43-9d7e-4c56a8d1e2f3",
				"after": "dispatch://$/message/5d0c8a3e-9b1f-4e7a-8c2d-6f3a1b9e7d40",
			}}})),
		answered("POST /api/v2/issues/{key}/node-operations", "ops[].informed_by[]", http.StatusBadRequest, "NODE_NEEDS_SOURCE", fromStep("", pathIssueProject),
			only(map[string]any{"ops": []any{map[string]any{
				"op": "create", "kind": "requirement", "text": "A rule.", "under": "dispatch://$/message/0b6f0b7e-3c1d-4a43-9d7e-4c56a8d1e2f3",
				"informed_by": []any{"dispatch://$/message/5d0c8a3e-9b1f-4e7a-8c2d-6f3a1b9e7d40"},
			}}})),
	)
	return rows
}

func withVerification(base func(*testing.T, *testserver.RouteTour, core.ApiRouteForTest) (string, testserver.TourRequest)) func(*testing.T, *testserver.RouteTour, core.ApiRouteForTest) (string, testserver.TourRequest) {
	return func(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) (string, testserver.TourRequest) {
		t.Helper()
		project, request := base(t, tour, route)
		tour.IssueDocument(t, request.Path["key"], "verification.md", apitest.TourChecks)
		return project, request
	}
}

func noProject(testserver.TourRequest) string { return "" }

func foldTargetBase(t *testing.T, tour *testserver.RouteTour, _ core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	const architect = "ses-the-census-fold-architect"
	project := tour.Project(t)
	create := func(body map[string]any) string {
		t.Helper()
		created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues", body, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create %v: %d %s", body, created.Code, created.Body.String())
		}
		issue := apitest.DecodeBody[apitest.TourIssue](t, created)
		testserver.AwaitSettled(t, tour.Database, issue.Document)
		return issue.Key
	}
	parent := create(map[string]any{"project": project, "title": "A parent that manages a child",
		"spec": "# Spec\n\nA passage the fold reads.", "labels": []any{"legion"}})
	child := create(map[string]any{"project": project, "title": "A child the census folds",
		"spec": "# Spec\n\nA passage the fold reads.", "parent": parent})
	published := tour.Send(t, tour.MountedRoute(t, "PUT /api/v2/issues/{key}/role-holder-set"), testserver.TourRequest{
		Path: map[string]string{"key": parent}, As: testserver.OutageByItsDaemon(t, tour, project, nil).As,
		Body: map[string]any{"holders": []any{map[string]any{"role": "architect", "session": architect}}},
	}, "")
	if published.Code != http.StatusOK {
		t.Fatalf("publish %s's architect: %d %s", parent, published.Code, published.Body.String())
	}
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session, answer.Projects = architect, []string{project}
	token := "a-tour-fold-architect-token-" + child
	tour.BrokerSays(token, answer)
	return project, testserver.TourRequest{
		Path: map[string]string{"key": child}, As: testserver.TourCaller{Token: token, Broker: caller},
		Body: map[string]any{"status": "done", "folded_into": parent, "fold_reason": "The other issue holds this work.",
			"expected_sequence": apitest.IssueLastSeq(t, tour.Database, child)},
	}
}

func taskPlanBase(t *testing.T, tour *testserver.RouteTour, _ core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	issue := tour.Issue(t)
	project := projectOfKey(t, issue.Key)
	request := testserver.OutageByItsDaemon(t, tour, project, map[string]any{"source": "default", "generation": 1})
	request.Path = map[string]string{"key": issue.Key, "id": uuid.NewString()}
	return project, request
}

func taskImportBase(t *testing.T, tour *testserver.RouteTour, _ core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	issue := tour.Issue(t)
	project := projectOfKey(t, issue.Key)
	testserver.SetDefaultRepository(t, tour.Handler, project, apitest.PreparedFixtureRepo)
	const session, pull = "session-imported", 47
	work, team := uuid.NewString(), uuid.NewString()
	need := map[string]any{"reference": "dispatch://" + issue.Key + "/tasks/default/work", "issue": issue.Key, "task_key": "default/work"}
	request := testserver.OutageByItsDaemon(t, tour, project, map[string]any{
		"import_id": uuid.NewString(),
		"plan": map[string]any{"id": uuid.NewString(), "issue": issue.Key, "source": "default", "generation": 1, "tasks": []any{
			map[string]any{"id": "check", "role": "tester", "merges": false, "needs": []any{need["reference"]}, "qualified_needs": []any{need},
				"dependency_inputs": []any{map[string]any{"issue": issue.Key, "task_key": "default/work", "attempt": work}}},
			map[string]any{"id": "work", "role": "implementer", "merges": false},
			map[string]any{"id": "review", "role": "reviewer", "merges": false, "needs": []any{"work"},
				"repository": apitest.PreparedFixtureRepo, "pull_request": pull},
		}},
		"attempts": []any{
			map[string]any{"id": work, "task": "work", "team_run": team, "current": true, "decision": "pass",
				"launches": []any{map[string]any{"number": 1, "session": session, "retired": true, "binding_id": uuid.NewString(),
					"placement": map[string]any{"workspace": "issue", "place_key": "legion/" + issue.Key, "repository": apitest.PreparedFixtureRepo}}},
				"report": map[string]any{"id": uuid.NewString(), "issue": issue.Key, "run": work, "launch": 1, "session": session,
					"status": report.Applied, "summary": "Did the work.", "commit": apitest.PreparedFixtureI}},
			map[string]any{"id": uuid.NewString(), "task": "review", "team_run": team, "current": true,
				"inputs": []any{map[string]any{"attempt": work, "attests": false}},
				"prepared_placement": map[string]any{"workspace": "issue", "place_key": issue.Key, "repository": apitest.PreparedFixtureRepo,
					"revision": apitest.PreparedFixtureR, "pull_request": pull}},
		},
	})
	request.Path = map[string]string{"key": issue.Key}
	return project, request
}

func taskImportOfWorkAlone(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	project, request := taskImportBase(t, tour, route)
	body := tourBodyMap(t, request.Body)
	plan := body["plan"].(map[string]any)
	plan["tasks"] = plan["tasks"].([]any)[1:2]
	body["attempts"] = body["attempts"].([]any)[:1]
	request.Body = body
	return project, request
}

func architectWaits(t *testing.T, tour *testserver.RouteTour) (string, testserver.PeopleReviewFixture) {
	t.Helper()
	issue := tour.Issue(t)
	session := "session-architect-of-" + issue.Key
	return projectOfKey(t, issue.Key), testserver.PeopleReviewFixtureFor(t, tour, issue, session, testserver.PeopleSession(t, tour, issue, session))
}

func waitBase(t *testing.T, tour *testserver.RouteTour, _ core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	project, people := architectWaits(t, tour)
	ask := people.Open(t)
	return project, testserver.TourRequest{
		Path: map[string]string{"key": people.Issue.Key, "id": uuid.NewString()}, As: people.Architect,
		Body: map[string]any{"ask_id": ask.ID, "ask_revision": testserver.PeopleAskEvent(t, tour, people.Issue.Key, ask.ID, "ask.opened").Seq},
	}
}

func waitAcknowledgementBase(t *testing.T, tour *testserver.RouteTour, _ core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	project, people := architectWaits(t, tour)
	ask, wait := people.Wait(t)
	people.Answer(t, ask, people.Person, "The release branch.", nil)
	return project, testserver.TourRequest{
		Path: map[string]string{"key": people.Issue.Key, "id": wait}, As: people.Architect,
		Body: map[string]any{"answer_event_id": testserver.PeopleAskEvent(t, tour, people.Issue.Key, ask.ID, "ask.answered").ID, "disposition": "received"},
	}
}

func taskContinuationBase(t *testing.T, tour *testserver.RouteTour, _ core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	issue := tour.Issue(t)
	project := projectOfKey(t, issue.Key)
	request := testserver.OutageByItsDaemon(t, tour, project, nil)
	continuation := testserver.PrepareTaskContinuation(t, testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: request.As}, "session-earlier-tester", testserver.TesterPassed)
	request.Path, request.Body = map[string]string{"key": issue.Key}, continuation.Body(continuation.Attempt)
	return project, request
}

func preparedPullBranchBase(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	project, request := fromStep("", pathIssueProject)(t, tour, route)
	key := request.Path["key"]
	rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: apitest.TourIssue{Key: key}, Daemon: request.As}
	rig.ServeRepositoryRead(apitest.PreparedFixtureRepo)
	testserver.SetDefaultRepository(t, tour.Handler, project, apitest.PreparedFixtureRepo)
	tour.Github.Answer(http.MethodGet, "/repos/"+apitest.PreparedFixtureRepo+"/pulls", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "[]")
	})
	plan := testserver.CreateIssueDocument(t, tour.Handler, key, "plan.md", "A legacy plan.")
	testserver.AwaitSettled(t, tour.Database, plan.ID)
	apitest.WantStatus(t, "select a legacy plan with the task of the branch", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
		"source": "owner", "artifact_id": plan.ID, "version": 1, "generation": 1,
		"tasks": []map[string]any{{"id": "d", "steps": []string{"implementer"}}},
	}), http.StatusOK)
	checked := apitest.DecodeBody[legion.PreparedPullCheckResultForTest](t, apitest.WantStatus(t, "check the branch of the existing issue",
		tour.Send(t, route, request, ""), http.StatusOK))
	if checked.Reason != "pull_missing" {
		t.Fatalf("the branch of the existing issue should pass its owner check and reach the pull lookup, got %+v", checked)
	}
	return project, request
}

func outsideTakeBase(t *testing.T, tour *testserver.RouteTour, _ core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	issue := tour.Issue(t)
	project := projectOfKey(t, issue.Key)
	source := testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: testserver.OutageByItsDaemon(t, tour, project, nil).As}
	source.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	testserver.SetDefaultRepository(t, tour.Handler, project, "acme/source")
	apitest.SetIssueStatus(t, tour.Handler, issue.Key, "backlog")
	taker, team := testserver.ActiveTaskTeam(t, tour)
	return projectOfKey(t, taker.Issue.Key), testserver.TourRequest{
		Path: map[string]string{"key": issue.Key, "task": "work"}, As: taker.Daemon,
		Body: apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, "work"), "acme/source", "implementer"),
	}
}

func outsideTakeSourceBase(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	_, request := outsideTakeBase(t, tour, route)
	return pathIssueProject(request), request
}

// byAFullMember is the tour's own request of a task release, sent by a signed-in person who is a full
// member while no project is private, so nothing hides the path's issue from them.
func byAFullMember(fields map[string]any) func(*testing.T, *testserver.RouteTour, core.ApiRouteForTest) (string, testserver.TourRequest) {
	return func(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) (string, testserver.TourRequest) {
		t.Helper()
		const login = "alice"
		project, request := fromStep("", pathIssueProject)(t, tour, route)
		var private int
		if err := tour.Database.Pool.QueryRow(t.Context(), `select count(*) from projects where visibility = 'private'`).Scan(&private); err != nil {
			t.Fatalf("count the private projects: %v", err)
		}
		member, err := access.MemberKind(t.Context(), tour.Database.Pool, login)
		if err != nil {
			t.Fatal(err)
		}
		if private != 0 || member != model.MemberFull {
			t.Fatalf("%s is a %q member and %d projects are private, want a full member and none", login, member, private)
		}
		body := tourBodyMap(t, request.Body)
		setting(fields)(body, "")
		request.As, request.Body = testserver.TourPerson(login), body
		return project, request
	}
}

func inboxBase(t *testing.T, tour *testserver.RouteTour, _ core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	return tour.Project(t), testserver.TourRequest{Body: map[string]any{}, As: testserver.TourPerson("alice")}
}

func issueBase(t *testing.T, tour *testserver.RouteTour, _ core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	issue := tour.Issue(t)
	return projectOfKey(t, issue.Key), testserver.TourRequest{Path: map[string]string{"key": issue.Key}, Body: map[string]any{}, As: testserver.TourPerson("alice")}
}

func lensBase(body func(lens string) map[string]any) func(*testing.T, *testserver.RouteTour, core.ApiRouteForTest) (string, testserver.TourRequest) {
	return func(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) (string, testserver.TourRequest) {
		t.Helper()
		project, request := issueBase(t, tour, route)
		key := request.Path["key"]
		invoked := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+key+"/lenses",
			map[string]any{"on": "dispatch://" + key, "kind": graphstore.LensKindPreMortem}, "alice")
		if invoked.Code != http.StatusCreated {
			t.Fatalf("invoke a pre-mortem on %s: %d %s", key, invoked.Code, invoked.Body.String())
		}
		lens := apitest.DecodeBody[apiissues.LensInvokedForTest](t, invoked).Address
		if strings.Contains(route.Pattern, "{id}") {
			request.Path["id"] = lens
		}
		request.Body = body(lens)
		return project, request
	}
}

func premortemBase(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	project, request := issueBase(t, tour, route)
	document := tour.IssueDocument(t, request.Path["key"], "premortem.md", apitest.ReadPremortemCapture(t).Document.Markdown)
	request.Path["slug"] = document.Slug
	return project, request
}

func issueKeyPathRows() []issueKeyRow {
	person, agent := testserver.TourPerson("alice"), testserver.TourBearer("agent-token")
	on := func(as testserver.TourCaller, path func(unborn string) map[string]string, body func(unborn string) any) func(*testing.T, *testserver.RouteTour, string) testserver.TourRequest {
		return func(_ *testing.T, _ *testserver.RouteTour, unborn string) testserver.TourRequest {
			return testserver.TourRequest{Path: path(unborn), Body: body(unborn), As: as}
		}
	}
	key := func(unborn string) map[string]string { return map[string]string{"key": unborn} }
	keyAnd := func(name, value string) func(string) map[string]string {
		return func(unborn string) map[string]string { return map[string]string{"key": unborn, name: value} }
	}
	fixed := func(body any) func(string) any { return func(string) any { return body } }
	daemon := func(unborn string) map[string]any {
		return apitest.DaemonSessionOf(unborn[:strings.LastIndex(unborn, "-")])
	}
	lens, check := "dispatch://lens/"+uuid.NewString(), "dispatch://lens/"+uuid.NewString()
	row := func(route string, status int, code string, setup func(*testing.T, *testserver.RouteTour, string) testserver.TourRequest) issueKeyRow {
		return issueKeyRow{route: route, field: "{key}", status: status, code: code, setup: setup}
	}
	onBase := func(route string, status int, code string, base func(*testing.T, *testserver.RouteTour, core.ApiRouteForTest) (string, testserver.TourRequest)) issueKeyRow {
		return issueKeyRow{route: route, field: "{key}", status: status, code: code, base: base, valid: true}
	}
	node := func(route string, body map[string]any) issueKeyRow {
		return issueKeyRow{route: route, field: "{id}", status: http.StatusNotFound, code: "NOT_FOUND", setup: func(t *testing.T, tour *testserver.RouteTour, unborn string) testserver.TourRequest {
			return testserver.TourRequest{Path: map[string]string{"key": tour.Issue(t).Key, "id": "dispatch://" + unborn}, Body: body, As: person}
		}}
	}
	return []issueKeyRow{
		row("PATCH /api/v1/issues/{key}", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{"title": "A title for an issue not yet created"}))),
		row("POST /api/v1/issues/{key}/comments", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{"body": "A remark on an issue not yet created."}))),
		row("POST /api/v1/issues/{key}/asks", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{"question": "Which store do we use?"}))),
		row("POST /api/v1/issues/{key}/handoffs/{phase}", http.StatusNotFound, "NOT_FOUND", on(agent, keyAnd("phase", "test"),
			fixed(map[string]any{"body": `{"tested":"H1"}`, "actor": apitest.SessionActor()}))),
		row("POST /api/v1/issues/{key}/messages", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{"body": "A note on an issue not yet created."}))),
		row("POST /api/v2/issues/{key}/notice-comments", http.StatusForbidden, "PROJECT_SCOPE", func(t *testing.T, tour *testserver.RouteTour, unborn string) testserver.TourRequest {
			request := testserver.OutageByItsDaemon(t, tour, projectOfKey(t, unborn), map[string]any{
				"body": "A notice on an issue not yet created.\n\n<!-- legion-outbox:7 -->", "actor": daemon(unborn),
			})
			request.Path = key(unborn)
			return request
		}),
		onBase("PUT /api/v2/issues/{key}/workflow/import", http.StatusForbidden, "PROJECT_SCOPE", taskImportBase),
		onBase("PUT /api/v2/issues/{key}/workflow/import/continuation", http.StatusForbidden, "PROJECT_SCOPE", taskContinuationBase),
		onBase("POST /api/v2/issues/{key}/tasks/{task}/take", http.StatusForbidden, "PROJECT_SCOPE", fromStep("", pathIssueProject)),
		onBase("POST /api/v2/issues/{key}/tasks/{task}/take", http.StatusForbidden, "PROJECT_SCOPE", outsideTakeSourceBase),
		onBase("POST /api/v2/issues/{key}/tasks/{task}/release/close", http.StatusNotFound, "ISSUE_NOT_FOUND", byAFullMember(nil)),
		onBase("POST /api/v2/issues/{key}/tasks/{task}/release/open", http.StatusNotFound, "ISSUE_NOT_FOUND", byAFullMember(map[string]any{"verified_team_stop": true})),
		onBase("PUT /api/v2/issues/{key}/workflow/waits/{id}", http.StatusForbidden, "PROJECT_SCOPE", waitBase),
		onBase("PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement", http.StatusForbidden, "PROJECT_SCOPE", waitAcknowledgementBase),
		row("PUT /api/v1/issues/{key}/design-gates", http.StatusNotFound, "ISSUE_NOT_FOUND", on(person, key, fixed(map[string]any{"gates": []any{}}))),
		row("PUT /api/v1/issues/{key}/steps/{id}", http.StatusNotFound, "ISSUE_NOT_FOUND", on(person, keyAnd("id", uuid.NewString()), fixed(map[string]any{}))),
		row("PUT /api/v1/issues/{key}/steps/{id}/rating", http.StatusNotFound, "ISSUE_NOT_FOUND", on(agent, keyAnd("id", uuid.NewString()), func(unborn string) any {
			return map[string]any{"rating": 3, "rating_reason": "It held.", "actor": daemon(unborn)}
		})),
		row("PUT /api/v1/issues/{key}/steps/{id}/experiment", http.StatusNotFound, "ISSUE_NOT_FOUND", on(agent, keyAnd("id", uuid.NewString()), func(unborn string) any {
			return map[string]any{"experiment": "e1", "variant": "v1", "actor": daemon(unborn)}
		})),
		row("PUT /api/v1/issues/{key}/plans/{id}", http.StatusNotFound, "ISSUE_NOT_FOUND", on(agent, keyAnd("id", uuid.NewString()), func(unborn string) any {
			return map[string]any{"generation": 1, "source": "default", "tasks": []any{}, "actor": daemon(unborn)}
		})),
		row("POST /api/v1/issues/{key}/constraints", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{"standard": "A standard", "reference": "Its notes"}))),
		row("POST /api/v1/issues/{key}/risks", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{
			"lens": lens, "heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard.", "prevented_by": check,
		}))),
		row("POST /api/v1/issues/{key}/nodes/{id}/pointers", http.StatusNotFound, "NOT_FOUND", on(person, keyAnd("id", lens),
			fixed(map[string]any{"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerAppendForTest, "to": check}))),
		row("POST /api/v1/issues/{key}/nodes/{id}/findings", http.StatusNotFound, "NOT_FOUND", on(person, keyAnd("id", lens),
			fixed(map[string]any{"text": "A finding on an issue not yet created."}))),
		row("POST /api/v1/issues/{key}/nodes/{id}/state", http.StatusNotFound, "NOT_FOUND", on(person, keyAnd("id", lens),
			fixed(map[string]any{"state": graphstore.StateOvertaken}))),
		row("POST /api/v1/issues/{key}/nodes/{id}/settle", http.StatusNotFound, "NOT_FOUND", on(person, keyAnd("id", lens), fixed(map[string]any{}))),
		node("POST /api/v1/issues/{key}/nodes/{id}/findings", map[string]any{"text": "A finding under a node not yet created."}),
		node("POST /api/v1/issues/{key}/nodes/{id}/pointers", map[string]any{"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerAppendForTest, "to": check}),
		node("POST /api/v1/issues/{key}/nodes/{id}/state", map[string]any{"state": graphstore.StateOvertaken}),
		node("POST /api/v1/issues/{key}/nodes/{id}/settle", map[string]any{}),
		node("POST /api/v2/issues/{key}/nodes/{id}/findings", map[string]any{"text": "A finding under a node not yet created."}),
		node("POST /api/v2/issues/{key}/nodes/{id}/pointers", map[string]any{"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerAppendForTest, "to": check}),
		node("PUT /api/v2/issues/{key}/nodes/{id}/state", map[string]any{"state": graphstore.StateOvertaken}),
		node("PUT /api/v2/issues/{key}/nodes/{id}/state", map[string]any{"state": graphstore.StateSettled}),
		row("POST /api/v1/issues/{key}/lenses", http.StatusNotFound, "NOT_FOUND", on(person, key, func(unborn string) any {
			return map[string]any{"on": "dispatch://" + unborn + "/spec", "kind": "trade-off"}
		})),
		row("POST /api/v1/issues/{key}/artifacts", http.StatusNotFound, "NOT_FOUND", on(person, key,
			fixed(map[string]any{"name": "notes.md", "content": "A note on an issue not yet created."}))),
		row("POST /api/v1/issues/{key}/artifacts/{slug}/edits", http.StatusNotFound, "ARTIFACT_NOT_FOUND", on(person, keyAnd("slug", "spec"),
			fixed(map[string]any{"ops": []map[string]any{{"op": "replace", "find": "A", "with": "B"}}}))),
		row("POST /api/v1/issues/{key}/artifacts/{slug}/versions", http.StatusNotFound, "ARTIFACT_NOT_FOUND", on(person, keyAnd("slug", "spec"),
			fixed(map[string]any{"summary": "A version of a document of an issue not yet created."}))),
		row("POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert", http.StatusNotFound, "ARTIFACT_NOT_FOUND", on(person, keyAnd("slug", "premortem"),
			fixed(map[string]any{"prevented_by": []any{}, "dry_run": true}))),
		row("POST /api/v1/issues/{key}/claim", http.StatusNotFound, "NOT_FOUND", on(agent, key, fixed(map[string]any{"actor": apitest.SessionActor()}))),
		row("DELETE /api/v1/issues/{key}/claim", http.StatusNotFound, "NOT_FOUND", on(agent, key, fixed(map[string]any{"actor": apitest.SessionActor()}))),
		row("POST /api/v1/issues/{key}/results", http.StatusBadRequest, "UNKNOWN_CHECK", on(agent, key,
			fixed(apitest.ResultBody("k1", "pass", apitest.NewHeadCommit, map[string]any{"actor": apitest.SessionActor()})))),
		row("POST /api/v1/issues/{key}/results/dry-run", http.StatusBadRequest, "UNKNOWN_CHECK", on(agent, key,
			fixed(apitest.ResultBody("k1", "pass", apitest.NewHeadCommit, map[string]any{"actor": apitest.SessionActor()})))),
		row("POST /api/v1/issues/{key}/status-change", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{"status": "in_progress"}))),
		row("PUT /api/v1/me/issues/{key}/state", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(map[string]any{"pinned": true}))),
		row("POST /api/v1/issues/{key}/_test/ask-repair", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(nil))),
		row("POST /api/v2/_test/issues/{key}/ask-repair", http.StatusNotFound, "NOT_FOUND", on(person, key, fixed(nil))),
		row("POST /api/v1/issues/{key}/_test/events", http.StatusNotFound, "ISSUE_NOT_FOUND", on(person, key, fixed(map[string]any{"type": model.ArtifactRemoved.Type()}))),
		row("POST /api/v2/_test/issues/{key}/events", http.StatusNotFound, "ISSUE_NOT_FOUND", on(person, key, fixed(map[string]any{"type": model.ArtifactRemoved.Type()}))),
	}
}
