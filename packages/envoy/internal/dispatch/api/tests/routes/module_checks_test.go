//go:build testhooks

package routes_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(postCalls, "postCalls", map[string]postCall{
	"POST /api/v1/issues/{key}/result-carries":         noObject,
	"POST /api/v1/issues/{key}/result-carries/dry-run": noObject,
})

var _ = routeProbeQueriesByModule.Add("routeProbeQueriesByModule", map[string]func(owned crossProject) map[string]string{
	"checks": func(owned crossProject) map[string]string {
		stampQuery := url.Values{
			"issue": {owned.issue}, "owner": {"acme"}, "repo": {"widgets"},
			"number": {"17"}, "sha": {strings.Repeat("a", 40)},
		}.Encode()
		return map[string]string{
			"GET /api/v2/ci-verification": stampQuery,
		}
	},
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/issues/{key}/result-carries":         {postCall: noObject},
	"POST /api/v2/issues/{key}/result-carries/dry-run": {postCall: noObject},
	"POST /api/v2/issues/{key}/results":                {postCall: noObject},
	"POST /api/v2/issues/{key}/results/dry-run":        {postCall: noObject},
	"POST /api/v2/projects/{key}/spec-check-results":   {postCall: noObject},
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"GET /api/v2/issues/{key}/checks": {
		{Name: "an at that is no commit", Change: refusalQuery("at", "not-a-commit"), Code: apicode.InvalidQuery},
		{Name: "an empty check", Change: refusalQuery("check", ""), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/projects/{key}/spec-check-results": {
		{Name: "a commit that is no commit", Change: refusalQueryReplaced("commit", "main"), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/projects/{key}/spec-check-run-reads": {
		{Name: "a commit that is no commit", Change: refusalQueryReplaced("commit", "main"), Code: apicode.InvalidQuery},
	},
	"POST /api/v2/projects/{key}/spec-check-results": {
		{Name: "a person", Change: refusalByAlice, Code: apicode.ResultsScopeRequired},
		{Name: "a verdict that is no verdict", Change: refusalBody("verdict", "maybe"), Code: apicode.ResultInput},
		{Name: "a commit that is not the run's", Change: refusalBody("commit", apitest.ShaOne), Code: apicode.CommitNotTheRuns},
		{Name: "a run of another repository", Change: refusalRunOfAnotherRepository, Code: apicode.RepositoryNotTheProjects},
		{Name: "a check the spec files do not hold", Change: refusalBody("check", "no-such-check"), Code: apicode.CheckNotInFiles},
		{Name: "a check of another job", Change: refusalBody("check", "second-probe-passes"), Code: apicode.CheckNotThisJobs},
		{Name: "a check run at another commit", Change: refusalSpecRun(func(github *apitest.SpecGitHub) {
			github.CheckRuns[apitest.SpecResultsCheckRun] = apitest.SpecCheckRunAnswer{Name: "go-checks", HeadSHA: apitest.ShaOne}
		}), Code: apicode.CheckRunNotTheRuns},
		{Name: "a check run GitHub does not show", Change: refusalSpecRun(func(github *apitest.SpecGitHub) { github.CheckRunStatus = http.StatusNotFound }), Code: apicode.CheckRunNotShown},
		{Name: "spec files GitHub does not answer", Change: refusalSpecRun(func(github *apitest.SpecGitHub) { github.FilesStatus = http.StatusBadGateway }), Code: apicode.GitHubUnreadable},
		{Name: "spec files with a problem", Change: refusalSpecRun(func(github *apitest.SpecGitHub) {
			github.Files[apitest.SpecResultsCommit] = map[string]string{"broken.yaml": "---\ntype: requirement\n"}
		}), Code: apicode.SpecFilesRefused},
		{Name: "a workflow file GitHub does not show", Change: refusalSpecRun(func(github *apitest.SpecGitHub) { github.WorkflowStatus = http.StatusNotFound }), Code: apicode.WorkflowNotShown},
	},
})

func refusalByAlice(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	request.As = testserver.TourPerson("alice")
	return request
}

func refusalRunOfAnotherRepository(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	apitest.SeedExec(t, tour.Database, "another default repository", `update projects set default_repo = 'tour/another' where key = $1`, request.Path["key"])
	return request
}

func refusalSpecRun(change func(*apitest.SpecGitHub)) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, _ testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		github := apitest.NewSpecGitHub()
		change(github)
		return tour.SpecRun(t, github)
	}
}

var _ = callerWriteRows.Add("callerWriteRows", map[string]callerWrite{
	"POST /api/v2/projects/{key}/spec-check-results": func(t *testing.T, tour *testserver.RouteTour) callerSend {
		key := tour.ProjectOf(t, tour.Issue(t))
		return callerSend{target: "/api/v2/projects/" + key + "/spec-check-results", body: callerPassingResult(t, tour, key)}
	},
})
