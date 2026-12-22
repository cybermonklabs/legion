package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const testReportPattern = "/projects/{key}/test-reports"

func init() {
	addTourSteps("test-reports", func() []tourStep {
		return []tourStep{{
			Method: http.MethodPost, Pattern: testReportPattern, Status: http.StatusCreated,
			Setup: setupTestReportTour, UndeclaredMember: apicode.ResultInput,
			Missing: []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.ProjectScope}},
		}}
	})
	tourRefusals["POST /api/v2"+testReportPattern] = []tourRefusal{
		{Name: "an undeclared body member", Code: apicode.ResultInput, Change: func(t *testing.T, _ *routeTour, request tourRequest) tourRequest {
			request.Body = withUndeclaredMember(t, request.Body)
			return request
		}},
		{Name: "a person signed in", Code: apicode.ResultsScopeRequired, Change: func(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
			request.As = tourPerson("alice")
			return request
		}},
		{Name: "a different checkout commit", Code: apicode.CommitNotTheRuns, Change: changeTestReportInput(func(input *testReportInput) {
			input.Commit = testReportMerge
		})},
		{Name: "another repository", Code: apicode.RepositoryNotTheProjects, Change: changeTestReportInput(func(input *testReportInput) {
			input.Repository = "acme/other"
		})},
		{Name: "another workflow attempt", Code: apicode.CheckRunNotTheRuns, Change: changeTestReportInput(func(input *testReportInput) {
			input.RunAttempt++
		})},
	}
}

func changeTestReportInput(change func(*testReportInput)) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
		input := request.Body.(testReportInput)
		change(&input)
		request.Body = input
		return request
	}
}

func setupTestReportTour(t *testing.T, tour *routeTour) tourRequest {
	t.Helper()
	project := tour.project(t)
	if response := dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/projects/"+project+"/default-repository", map[string]string{"repo": "acme/widgets"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("set %s's default repository: %d %s", project, response.Code, response.Body.String())
	}
	run := testReportRunFixture{Commit: testReportHead, RunID: 78, RunAttempt: 3, RunKind: "pull_request", Branch: "topic", checkRunID: 97}
	github := &testReportGitHub{}
	github.run.Store(&run)
	mux := github.mux(t)
	for _, path := range []string{
		"/repos/acme/widgets/installation", "/repos/acme/widgets", "/repos/acme/widgets/check-runs/97",
		"/repos/acme/widgets/actions/jobs/97", "/repos/acme/widgets/actions/runs/78/attempts/3",
	} {
		tour.github.answer(http.MethodGet, path, mux.ServeHTTP)
	}
	tour.github.answer(http.MethodPost, "/app/installations/77/access_tokens", mux.ServeHTTP)
	caller := newBrokerCaller(t)
	token := "tour-test-report-" + project
	tour.brokerTokens.Says(token, run.token(caller.jkt, project))
	return tourRequest{
		Path: map[string]string{"key": project},
		As:   tourCaller{Token: token, Broker: caller},
		Body: testReportInput{Repository: "acme/widgets", Commit: run.Commit, RunID: run.RunID, RunAttempt: run.RunAttempt,
			RunKind: run.RunKind, Tests: []testReportTest{}},
	}
}
