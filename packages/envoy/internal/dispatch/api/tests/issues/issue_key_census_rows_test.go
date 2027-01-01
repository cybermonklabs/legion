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

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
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

// bodyProject is the project that a tour request names in its body.
func bodyProject(request testserver.TourRequest) string {
	body, _ := request.Body.(map[string]any)
	project, _ := body["project"].(string)
	return project
}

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
	check := "dispatch://$/artifact/verification-md#b-k1"
	block := "dispatch://$/verification-md#b-k1"
	var rows []issueKeyRow
	rows = append(rows,
		issueKeyRefused("POST /api/v1/issues", "parent", http.StatusBadRequest, "PARENT_INPUT", fromStep("", noProject), setting(map[string]any{"parent": "$"})),
		issueKeyRefused("POST /api/v1/issues", "needs", http.StatusBadRequest, "NEEDS_INPUT", fromStep("", noProject), setting(map[string]any{"needs": []any{"$"}})),
		issueKeyRefused("POST /api/v1/issues", "blocked_by", http.StatusBadRequest, "BLOCKED_BY_INPUT", fromStep("", noProject), setting(map[string]any{"blocked_by": []any{"$"}})),
		issueKeyRefused("PATCH /api/v1/issues/{key}", "parent", http.StatusBadRequest, "PARENT_INPUT", fromStep("", pathIssueProject), issueKeyOnly(map[string]any{"parent": "$"})),
		issueKeyAnswered("PATCH /api/v1/issues/{key}", "rank.after", http.StatusBadRequest, "RANK_INPUT", fromStep("", pathIssueProject), issueKeyOnly(map[string]any{"rank": map[string]any{"after": "$"}})),
		issueKeyAnswered("PATCH /api/v1/issues/{key}", "rank.before", http.StatusBadRequest, "RANK_INPUT", fromStep("", pathIssueProject), issueKeyOnly(map[string]any{"rank": map[string]any{"before": "$"}})),
		issueKeyRefused("PATCH /api/v1/issues/{key}", "needs", http.StatusBadRequest, "NEEDS_INPUT", fromStep("", pathIssueProject), issueKeyOnly(map[string]any{"needs": []any{"$"}})),
		issueKeyRefused("PATCH /api/v1/issues/{key}", "blocked_by", http.StatusBadRequest, "BLOCKED_BY_INPUT", fromStep("", pathIssueProject), issueKeyOnly(map[string]any{"blocked_by": []any{"$"}})),
		issueKeyRefused("PATCH /api/v1/issues/{key}", "needs_add[]", http.StatusBadRequest, "BLOCKED_BY_INPUT", fromStep("", pathIssueProject), issueKeyOnly(map[string]any{"needs_add": []any{"$"}})),
		issueKeyAnswered("PATCH /api/v1/issues/{key}", "needs_remove[]", http.StatusOK, "", fromStep("", pathIssueProject), issueKeyOnly(map[string]any{"needs_remove": []any{"$"}})),
		issueKeyAnswered("PATCH /api/v1/issues/{key}", "folded_into", http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED", fromStep("", pathIssueProject), issueKeyOnly(map[string]any{
			"status": "done", "folded_into": "$", "fold_reason": "The other issue holds this work.", "expected_sequence": 1,
		})),
		issueKeyValid(issueKeyRefused("PATCH /api/v1/issues/{key}", "folded_into", http.StatusBadRequest, "INVALID_ISSUE", foldTargetBase, setting(map[string]any{"folded_into": "$"}))),
		issueKeyRefused("POST /api/v1/issues/{key}/results", "check", http.StatusBadRequest, "UNKNOWN_CHECK", fromStep("", pathIssueProject), setting(map[string]any{"check": check})),
		issueKeyRefused("POST /api/v1/issues/{key}/results/dry-run", "check", http.StatusBadRequest, "UNKNOWN_CHECK", fromStep("", pathIssueProject), setting(map[string]any{"check": check})),
		issueKeyAnswered("POST /api/v1/issues/{key}/lenses", "on", http.StatusNotFound, "NOT_FOUND", fromStep("", pathIssueProject), setting(map[string]any{"on": "dispatch://$/spec"})),
		issueKeyAnswered("POST /api/v1/issues/{key}/lenses", "triggered_by", http.StatusNotFound, "NOT_FOUND", fromStep("", pathIssueProject), setting(map[string]any{"triggered_by": "dispatch://$"})),
		issueKeyRefused("POST /api/v1/issues/{key}/results", "screenshots[]", http.StatusBadRequest, "RESULT_INPUT", fromStep("", pathIssueProject),
			setting(map[string]any{"screenshots": []any{"dispatch://$/artifact/shot-png"}})),
		issueKeyAnswered("POST /api/v1/issues/{key}/results/dry-run", "screenshots[]", http.StatusOK, "", fromStep("", pathIssueProject),
			setting(map[string]any{"screenshots": []any{"dispatch://$/artifact/shot-png"}})),
		issueKeyAnswered("POST /api/v1/issues/{key}/asks", "under", http.StatusBadRequest, "UNDER_INPUT", fromStep("", pathIssueProject),
			setting(map[string]any{"under": "dispatch://$"})),
		issueKeyAnswered("POST /api/v1/issues/{key}/comments", "under", http.StatusBadRequest, "UNDER_INPUT", fromStep("", pathIssueProject),
			setting(map[string]any{"under": "dispatch://$"})),
		issueKeyAnswered("POST /api/v1/artifacts/{id}/asks", "under", http.StatusBadRequest, "INVALID_ASK", fromStep("", noProject),
			setting(map[string]any{"under": "dispatch://$"})),
		issueKeyAnswered("POST /api/v1/artifacts/{id}/comments", "under", http.StatusBadRequest, "INVALID_COMMENT", fromStep("", noProject),
			setting(map[string]any{"under": "dispatch://$"})),
		issueKeyAnswered("POST /api/v1/issues/{key}/asks", "responds_to", http.StatusBadRequest, "UNDER_INPUT", fromStep("", pathIssueProject),
			setting(map[string]any{"responds_to": "dispatch://$"})),
		issueKeyAnswered("POST /api/v1/issues/{key}/comments", "responds_to", http.StatusBadRequest, "UNDER_INPUT", fromStep("", pathIssueProject),
			setting(map[string]any{"responds_to": "dispatch://$"})),
		issueKeyAnswered("POST /api/v1/artifacts/{id}/asks", "responds_to", http.StatusBadRequest, "INVALID_ASK", fromStep("", noProject),
			setting(map[string]any{"responds_to": "dispatch://$"})),
		issueKeyAnswered("POST /api/v1/artifacts/{id}/comments", "responds_to", http.StatusBadRequest, "INVALID_COMMENT", fromStep("", noProject),
			setting(map[string]any{"responds_to": "dispatch://$"})),
		issueKeyAnswered("POST /api/v1/issues/{key}/asks", "after", http.StatusBadRequest, "INVALID_ASK", fromStep("", pathIssueProject),
			setting(map[string]any{"after": "dispatch://$"})),
		issueKeyAnswered("POST /api/v1/issues/{key}/comments", "after", http.StatusBadRequest, "INVALID_COMMENT", fromStep("", pathIssueProject),
			setting(map[string]any{"after": "dispatch://$"})),
		issueKeyAnswered("POST /api/v1/artifacts/{id}/asks", "after", http.StatusBadRequest, "INVALID_ASK", fromStep("", noProject),
			setting(map[string]any{"after": "dispatch://$"})),
		issueKeyAnswered("POST /api/v1/artifacts/{id}/comments", "after", http.StatusBadRequest, "INVALID_COMMENT", fromStep("", noProject),
			setting(map[string]any{"after": "dispatch://$"})),
	)
	rows = append(rows,
		issueKeyRefused("POST /api/v1/projects/{key}/related", "exclude_issue", http.StatusBadRequest, "EXCLUDE_ISSUE_INPUT", fromStep("", pathProject), setting(map[string]any{"exclude_issue": "$"})),
		issueKeyRefused("POST /api/v1/projects/{key}/related", "exclude_issues[]", http.StatusBadRequest, "EXCLUDE_ISSUE_INPUT", fromStep("", pathProject), setting(map[string]any{"exclude_issues": []any{"$"}})),
		issueKeyRefused("PUT /api/v1/issues/{key}/plans/{id}", "tasks[].child_issue", http.StatusBadRequest, "PLAN_INPUT", taskPlanBase, issueKeyPlanTask("tasks", map[string]any{"child_issue": "$"})),
		issueKeyRefused("PUT /api/v1/issues/{key}/plans/{id}", "tasks[].needs[]", http.StatusBadRequest, "PLAN_INPUT", taskPlanBase, issueKeyPlanTask("tasks", map[string]any{"needs": []any{"dispatch://$"}})),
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
		rows = append(rows, issueKeyAnswered(route, "issue", http.StatusOK, "", inboxBase, setting(fields)))
	}
	rows = append(rows,
		issueKeyAnswered("POST /api/v1/issues/{key}/risks", "lens", http.StatusNotFound, "NOT_FOUND", issueBase, setting(map[string]any{
			"lens": "dispatch://$", "heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard.",
		})),
		issueKeyAnswered("POST /api/v1/issues/{key}/status-change", "parent", http.StatusOK, "", withVerification(fromStep("", pathIssueProject)), setting(map[string]any{
			"status": "done", "dry_run": true, "parent": "$",
		})),
		issueKeyRefused("POST /api/v1/issues/{key}/risks", "prevented_by", http.StatusNotFound, "NOT_FOUND", lensBase(func(lens string) map[string]any {
			return map[string]any{"lens": lens}
		}), setting(map[string]any{
			"heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard.", "prevented_by": block,
		})),
		issueKeyRefused("POST /api/v1/issues/{key}/nodes/{id}/pointers", "to", http.StatusNotFound, "NOT_FOUND", lensBase(func(string) map[string]any {
			return map[string]any{}
		}), setting(map[string]any{
			"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerAppendForTest, "to": block,
		})),
		issueKeyRefused("POST /api/v1/issues/{key}/nodes/{id}/pointers", "from", http.StatusNotFound, "NOT_FOUND", lensBase(func(lens string) map[string]any {
			return map[string]any{"to": lens}
		}), setting(map[string]any{
			"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerRetargetForTest, "from": block,
		})),
		issueKeyRefused("POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert", "prevented_by", http.StatusBadRequest, "ARTIFACT_INPUT", premortemBase, setting(map[string]any{
			"dry_run": true, "prevented_by": []any{map[string]any{"risk": 1, "checks": []any{block}, "reason": "It holds."}},
		})),
	)
	return apitest.JoinRows("issueKeyBodyRows", issueKeyRow.caseName, rows, issueKeyBodyRowsByModule.Values()...)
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
	lens, check := "dispatch://lens/"+uuid.NewString(), "dispatch://lens/"+uuid.NewString()
	return apitest.JoinRows("issueKeyPathRows", issueKeyRow.caseName, []issueKeyRow{
		issueKeyPathRow("PATCH /api/v1/issues/{key}", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(person, issueKeyPath, issueKeyFixedBody(map[string]any{"title": "A title for an issue not yet created"}))),
		issueKeyPathRow("POST /api/v1/issues/{key}/comments", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(person, issueKeyPath, issueKeyFixedBody(map[string]any{"body": "A remark on an issue not yet created."}))),
		issueKeyPathRow("POST /api/v1/issues/{key}/asks", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(person, issueKeyPath, issueKeyFixedBody(map[string]any{"question": "Which store do we use?"}))),
		issueKeyPathRow("POST /api/v1/issues/{key}/handoffs/{phase}", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(agent, issueKeyPathAnd("phase", "test"),
			issueKeyFixedBody(map[string]any{"body": `{"tested":"H1"}`, "actor": apitest.SessionActor()}))),
		issueKeyPathRow("POST /api/v1/issues/{key}/messages", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(person, issueKeyPath, issueKeyFixedBody(map[string]any{"body": "A note on an issue not yet created."}))),
		issueKeyPathRow("PUT /api/v1/issues/{key}/design-gates", http.StatusNotFound, "ISSUE_NOT_FOUND", issueKeyRequest(person, issueKeyPath, issueKeyFixedBody(map[string]any{"gates": []any{}}))),
		issueKeyPathRow("PUT /api/v1/issues/{key}/steps/{id}", http.StatusNotFound, "ISSUE_NOT_FOUND", issueKeyRequest(person, issueKeyPathAnd("id", uuid.NewString()), issueKeyFixedBody(map[string]any{}))),
		issueKeyPathRow("PUT /api/v1/issues/{key}/steps/{id}/rating", http.StatusNotFound, "ISSUE_NOT_FOUND", issueKeyRequest(agent, issueKeyPathAnd("id", uuid.NewString()), func(unborn string) any {
			return map[string]any{"rating": 3, "rating_reason": "It held.", "actor": issueKeyDaemon(unborn)}
		})),
		issueKeyPathRow("PUT /api/v1/issues/{key}/steps/{id}/experiment", http.StatusNotFound, "ISSUE_NOT_FOUND", issueKeyRequest(agent, issueKeyPathAnd("id", uuid.NewString()), func(unborn string) any {
			return map[string]any{"experiment": "e1", "variant": "v1", "actor": issueKeyDaemon(unborn)}
		})),
		issueKeyPathRow("PUT /api/v1/issues/{key}/plans/{id}", http.StatusNotFound, "ISSUE_NOT_FOUND", issueKeyRequest(agent, issueKeyPathAnd("id", uuid.NewString()), func(unborn string) any {
			return map[string]any{"generation": 1, "source": "default", "tasks": []any{}, "actor": issueKeyDaemon(unborn)}
		})),
		issueKeyPathRow("POST /api/v1/issues/{key}/constraints", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(person, issueKeyPath, issueKeyFixedBody(map[string]any{"standard": "A standard", "reference": "Its notes"}))),
		issueKeyPathRow("POST /api/v1/issues/{key}/risks", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(person, issueKeyPath, issueKeyFixedBody(map[string]any{
			"lens": lens, "heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard.", "prevented_by": check,
		}))),
		issueKeyPathRow("POST /api/v1/issues/{key}/nodes/{id}/pointers", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(person, issueKeyPathAnd("id", lens),
			issueKeyFixedBody(map[string]any{"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerAppendForTest, "to": check}))),
		issueKeyPathRow("POST /api/v1/issues/{key}/nodes/{id}/findings", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(person, issueKeyPathAnd("id", lens),
			issueKeyFixedBody(map[string]any{"text": "A finding on an issue not yet created."}))),
		issueKeyPathRow("POST /api/v1/issues/{key}/nodes/{id}/state", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(person, issueKeyPathAnd("id", lens),
			issueKeyFixedBody(map[string]any{"state": graphstore.StateOvertaken}))),
		issueKeyPathRow("POST /api/v1/issues/{key}/nodes/{id}/settle", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(person, issueKeyPathAnd("id", lens), issueKeyFixedBody(map[string]any{}))),
		issueKeyNodeRow("POST /api/v1/issues/{key}/nodes/{id}/findings", map[string]any{"text": "A finding under a node not yet created."}),
		issueKeyNodeRow("POST /api/v1/issues/{key}/nodes/{id}/pointers", map[string]any{"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerAppendForTest, "to": check}),
		issueKeyNodeRow("POST /api/v1/issues/{key}/nodes/{id}/state", map[string]any{"state": graphstore.StateOvertaken}),
		issueKeyNodeRow("POST /api/v1/issues/{key}/nodes/{id}/settle", map[string]any{}),
		issueKeyPathRow("POST /api/v1/issues/{key}/lenses", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(person, issueKeyPath, func(unborn string) any {
			return map[string]any{"on": "dispatch://" + unborn + "/spec", "kind": "trade-off"}
		})),
		issueKeyPathRow("POST /api/v1/issues/{key}/artifacts", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(person, issueKeyPath,
			issueKeyFixedBody(map[string]any{"name": "notes.md", "content": "A note on an issue not yet created."}))),
		issueKeyPathRow("POST /api/v1/issues/{key}/artifacts/{slug}/edits", http.StatusNotFound, "ARTIFACT_NOT_FOUND", issueKeyRequest(person, issueKeyPathAnd("slug", "spec"),
			issueKeyFixedBody(map[string]any{"ops": []map[string]any{{"op": "replace", "find": "A", "with": "B"}}}))),
		issueKeyPathRow("POST /api/v1/issues/{key}/artifacts/{slug}/versions", http.StatusNotFound, "ARTIFACT_NOT_FOUND", issueKeyRequest(person, issueKeyPathAnd("slug", "spec"),
			issueKeyFixedBody(map[string]any{"summary": "A version of a document of an issue not yet created."}))),
		issueKeyPathRow("POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert", http.StatusNotFound, "ARTIFACT_NOT_FOUND", issueKeyRequest(person, issueKeyPathAnd("slug", "premortem"),
			issueKeyFixedBody(map[string]any{"prevented_by": []any{}, "dry_run": true}))),
		issueKeyPathRow("POST /api/v1/issues/{key}/claim", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(agent, issueKeyPath, issueKeyFixedBody(map[string]any{"actor": apitest.SessionActor()}))),
		issueKeyPathRow("DELETE /api/v1/issues/{key}/claim", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(agent, issueKeyPath, issueKeyFixedBody(map[string]any{"actor": apitest.SessionActor()}))),
		issueKeyPathRow("POST /api/v1/issues/{key}/results", http.StatusBadRequest, "UNKNOWN_CHECK", issueKeyRequest(agent, issueKeyPath,
			issueKeyFixedBody(apitest.ResultBody("k1", "pass", apitest.NewHeadCommit, map[string]any{"actor": apitest.SessionActor()})))),
		issueKeyPathRow("POST /api/v1/issues/{key}/results/dry-run", http.StatusBadRequest, "UNKNOWN_CHECK", issueKeyRequest(agent, issueKeyPath,
			issueKeyFixedBody(apitest.ResultBody("k1", "pass", apitest.NewHeadCommit, map[string]any{"actor": apitest.SessionActor()})))),
		issueKeyPathRow("POST /api/v1/issues/{key}/status-change", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(person, issueKeyPath, issueKeyFixedBody(map[string]any{"status": "in_progress"}))),
		issueKeyPathRow("PUT /api/v1/me/issues/{key}/state", http.StatusNotFound, "NOT_FOUND", issueKeyRequest(person, issueKeyPath, issueKeyFixedBody(map[string]any{"pinned": true}))),
	}, issueKeyPathRowsByModule.Values()...)
}
