//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	issueKeyTakeRoute   = "POST /api/v2/issues/{key}/tasks/{task}/take"
	issueKeyImportRoute = "PUT /api/v2/issues/{key}/workflow/import"
)

var _ = apitest.AddRows(storedTextReads, "storedTextReads", map[string]storedTextRead{
	apitest.WorkflowStoredTextRead: {
		also: []string{"/api/v2/issues/$plannedIssue/workflow"},
		why:  "the drive's plan is the default steps, whose tasks have no words of a document",
	},
})

var _ = apitest.AddRows(issueKeyPathAnswers, "issueKeyPathAnswers", map[string]issueKeyPathAnswer{
	"PUT /api/v2/issues/{key}/runs/{run}/launches/{number}":             {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"DELETE /api/v2/issues/{key}/runs/{run}/launches/{number}":          {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"PUT /api/v2/issues/{key}/runs/{run}/reports":                       {http.StatusNotFound, "ISSUE_NOT_FOUND"},
	"PUT /api/v2/issues/{key}/runs/{run}/report-returns/{receipt}":      {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"PUT /api/v2/issues/{key}/runs/{run}/report-applications/{receipt}": {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"PUT /api/v2/issues/{key}/runs/{run}/launches/{number}/execution":   {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	issueKeyTakeRoute: {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"POST /api/v2/issues/{key}/tasks/{task}/release/close":   {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"POST /api/v2/issues/{key}/tasks/{task}/release/open":    {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"POST /api/v2/issues/{key}/workflow/prepared-pull-check": {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	issueKeyImportRoute:                                                     {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	issueKeyImportRoute + "/continuation":                                   {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"PUT /api/v2/issues/{key}/workflow/waits/{id}":                          {http.StatusNotFound, "ISSUE_NOT_FOUND"},
	"PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement":          {http.StatusNotFound, "ISSUE_NOT_FOUND"},
	"POST /api/internal/issues/{key}/runs/{run}/launches/{number}/end":      {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"PUT /api/internal/issues/{key}/runs/{run}/launches/{number}/execution": {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"POST /api/internal/issues/{key}/runs/{run}/reports/{receipt}/settle":   {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"POST /api/internal/issues/{key}/tasks/{task}/release":                  {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"POST /api/internal/issues/{key}/tasks/{task}/hand-back":                {http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
	"PUT /api/internal/issues/{key}/plan":                                   {http.StatusNotFound, "ISSUE_NOT_FOUND"},
	"POST /api/internal/issues/{key}/waits/{id}/end":                        {http.StatusNotFound, "ISSUE_NOT_FOUND"},
})

var _ = issueKeyBodyRowsByModule.Add("issueKeyBodyRowsByModule", map[string][]issueKeyRow{
	"legion": {
		issueKeyAnswered("POST /api/v2/issues/{key}/parent-approvals", "divides", http.StatusConflict, "PARENT_APPROVAL_NEEDS_PERSON", fromStep("", pathIssueProject), setting(map[string]any{
			"divides": map[string]any{"r1": "dispatch://$/spec#b-r1"},
		})),
		issueKeyAnswered("POST /api/v2/issues/{key}/parent-approvals", "carries", http.StatusConflict, "PARENT_APPROVAL_NEEDS_PERSON", withVerification(fromStep("", pathIssueProject)), setting(map[string]any{
			"verification_version": 1, "carries": map[string]any{"c1": "dispatch://$/verification-md#b-c1"},
		})),
		issueKeyRefused("PUT /api/v2/issues/{key}/plans/{id}", "tasks[].child_issue", http.StatusBadRequest, "PLAN_INPUT", taskPlanBase, issueKeyPlanTask("tasks", map[string]any{"child_issue": "$"})),
		issueKeyRefused("PUT /api/v2/issues/{key}/plans/{id}", "tasks[].needs[]", http.StatusBadRequest, "PLAN_INPUT", taskPlanBase, issueKeyPlanTask("tasks", map[string]any{"needs": []any{"dispatch://$"}})),
		issueKeyRefused("PUT /api/internal/issues/{key}/plan", "tasks[].child_issue", http.StatusBadRequest, "PLAN_INPUT", planSelectionBase, issueKeyPlanTask("tasks", map[string]any{"child_issue": "$"})),
		issueKeyRefused("PUT /api/internal/issues/{key}/plan", "tasks[].needs[]", http.StatusBadRequest, "PLAN_INPUT", planSelectionBase, issueKeyPlanTask("tasks", map[string]any{"needs": []any{"dispatch://$"}})),
		issueKeyValid(issueKeyAnswered(issueKeyTakeRoute, "team_issue", http.StatusForbidden, "RUN_REPORT_FORBIDDEN", outsideTakeBase, setting(map[string]any{"team_issue": "$"}))),
		issueKeyValid(issueKeyAnswered(issueKeyTakeRoute, "dependency_inputs[].issue", http.StatusConflict, "RUN_REPORT_CONFLICT", fromStep("", pathIssueProject), setting(map[string]any{"dependency_inputs": []any{
			map[string]any{"issue": "$", "task_key": "work", "attempt": uuid.NewString()}}}))),
		issueKeyValid(issueKeyAnswered(issueKeyImportRoute, "plan.issue", http.StatusConflict, "RUN_REPORT_CONFLICT", taskImportBase, setting(map[string]any{"plan.issue": "$"}))),
		issueKeyValid(issueKeyRefused(issueKeyImportRoute, "plan.tasks[].child_issue", http.StatusBadRequest, "PLAN_INPUT", taskImportBase, setting(map[string]any{"plan.tasks.0.child_issue": "$"}))),
		issueKeyValid(issueKeyRefused(issueKeyImportRoute, "plan.tasks[].needs[]", http.StatusBadRequest, "PLAN_INPUT", taskImportBase, setting(map[string]any{"plan.tasks.0.needs": []any{"dispatch://$/tasks/default/work"}}))),
		issueKeyValid(issueKeyAnswered(issueKeyImportRoute, "plan.tasks[].qualified_needs[].issue", http.StatusBadRequest, "PLAN_INPUT", taskImportBase, setting(map[string]any{"plan.tasks.0.qualified_needs.0.issue": "$"}))),
		issueKeyValid(issueKeyAnswered(issueKeyImportRoute, "plan.tasks[].qualified_needs[].reference", http.StatusBadRequest, "PLAN_INPUT", taskImportBase,
			setting(map[string]any{"plan.tasks.0.qualified_needs.0.reference": "dispatch://$/tasks/default/work"}))),
		issueKeyValid(issueKeyRefused(issueKeyImportRoute, "plan.tasks[].dependency_inputs[].issue", http.StatusBadRequest, "PLAN_INPUT", taskImportBase, setting(map[string]any{"plan.tasks.0.dependency_inputs.0.issue": "$"}))),
		issueKeyValid(issueKeyAnswered(issueKeyImportRoute, "attempts[].report.issue", http.StatusConflict, "RUN_REPORT_CONFLICT", taskImportBase, setting(map[string]any{"attempts.0.report.issue": "$"}))),
		issueKeyValid(issueKeyAnswered(issueKeyImportRoute, "attempts[].launches[].placement.place_key", http.StatusConflict, "RUN_REPORT_CONFLICT", taskImportBase,
			setting(map[string]any{"attempts.0.launches.0.placement.place_key": "legion/$"}))),
		issueKeyValid(issueKeyAnswered(issueKeyImportRoute, "plan.tasks[].block_id", http.StatusConflict, "RUN_REPORT_CONFLICT", taskImportOfWorkAlone,
			setting(map[string]any{"plan.tasks.0.block_id": "legion/$", "attempts.0.launches.0.placement.place_key": "legion/$"}))),
		issueKeyValid(issueKeyAnswered(issueKeyImportRoute, "attempts[].prepared_placement.place_key", http.StatusConflict, "RUN_REPORT_CONFLICT", taskImportBase, setting(map[string]any{"attempts.1.prepared_placement.place_key": "$"}))),
		issueKeyValid(issueKeyAnswered(issueKeyImportRoute+"/continuation", "attempt.report.issue", http.StatusConflict, "RUN_REPORT_CONFLICT", taskContinuationBase,
			setting(map[string]any{"attempt.report.issue": "$"}))),
		issueKeyValid(issueKeyAnswered(issueKeyImportRoute+"/continuation", "attempt.launches[].placement.place_key", http.StatusConflict, "RUN_REPORT_CONFLICT", taskContinuationBase,
			setting(map[string]any{"attempt.launches.0.placement.place_key": "legion/$"}))),
		{route: "POST /api/v2/issues/{key}/workflow/prepared-pull-check", field: "branch", status: http.StatusOK, reason: "branch_not_owned",
			base: preparedPullBranchBase, mutate: setting(map[string]any{"branch": "legion/$.d"})},
	},
})

var _ = issueKeyPathRowsByModule.Add("issueKeyPathRowsByModule", map[string][]issueKeyRow{
	"legion": {
		issueKeyPathRowOnBase(issueKeyImportRoute, http.StatusForbidden, "PROJECT_SCOPE", taskImportBase),
		issueKeyPathRowOnBase(issueKeyImportRoute+"/continuation", http.StatusForbidden, "PROJECT_SCOPE", taskContinuationBase),
		issueKeyPathRowOnBase(issueKeyTakeRoute, http.StatusForbidden, "PROJECT_SCOPE", fromStep("", pathIssueProject)),
		issueKeySentBy("another project's daemon", issueKeyPathRowOnBase(issueKeyTakeRoute, http.StatusForbidden, "PROJECT_SCOPE", outsideTakeSourceBase)),
		issueKeyPathRowOnBase("POST /api/v2/issues/{key}/tasks/{task}/release/close", http.StatusNotFound, "ISSUE_NOT_FOUND", byAFullMember(nil)),
		issueKeyPathRowOnBase("POST /api/v2/issues/{key}/tasks/{task}/release/open", http.StatusNotFound, "ISSUE_NOT_FOUND", byAFullMember(map[string]any{"verified_team_stop": true})),
		issueKeyPathRowOnBase("PUT /api/v2/issues/{key}/workflow/waits/{id}", http.StatusForbidden, "PROJECT_SCOPE", waitBase),
		issueKeyPathRowOnBase("PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement", http.StatusForbidden, "PROJECT_SCOPE", waitAcknowledgementBase),
	},
})

func issueKeyPathRowOnBase(route string, status int, code string, base func(*testing.T, *testserver.RouteTour, core.ApiRouteForTest) (string, testserver.TourRequest)) issueKeyRow {
	return issueKeyRow{route: route, field: "{key}", status: status, code: code, base: base, valid: true}
}

func issueKeySentBy(sender string, row issueKeyRow) issueKeyRow {
	row.sender = sender
	return row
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

func planSelectionBase(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) (string, testserver.TourRequest) {
	t.Helper()
	project, request := taskPlanBase(t, tour, route)
	request.Body = apitest.WithFields(tourBodyMap(t, request.Body), map[string]any{"id": request.Path["id"]})
	delete(request.Path, "id")
	return project, request
}
