//go:build testhooks

package routes_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AppendRows(&callerWholeMounts, "callerWholeMounts", apitest.Itself, []string{
	// It admits a token that reports results, and no other caller.
	"POST /api/v1/projects/{key}/results",
	"POST /api/v2/projects/{key}/spec-check-results",
})

var _ = apitest.AddRows(postCalls, "postCalls", map[string]postCall{
	"POST /api/v1/issues/{key}/result-carries":         noObject,
	"POST /api/v1/issues/{key}/result-carries/dry-run": noObject,
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/issues/{key}/result-carries":         {postCall: noObject},
	"POST /api/v2/issues/{key}/result-carries/dry-run": {postCall: noObject},
	"POST /api/v2/issues/{key}/results":                {postCall: noObject},
	"POST /api/v2/issues/{key}/results/dry-run":        {postCall: noObject},
	"POST /api/v2/projects/{key}/spec-check-results":   {postCall: noObject},
	"POST /api/v2/results":                             {postCall: noObject},
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"GET /api/v2/issues/{key}/checks": {
		{Name: "an at that is no commit", Change: refusalQuery("at", "not-a-commit"), Code: apicode.InvalidQuery},
		{Name: "an empty check", Change: refusalQuery("check", ""), Code: apicode.InvalidQuery},
	},
	"POST /api/v2/results": {
		{Name: "a verdict that is no verdict", Change: refusalBody("verdict", "maybe"), Code: apicode.ResultInput},
		{Name: "a pass with a failed case", Change: refusalBody("failed", 1), Code: apicode.ResultContradicts},
		{Name: "a pass with no negative control", Change: refusalBody("negative_control", " "), Code: apicode.NegativeControlRequired},
		{Name: "a check that the document does not hold", Change: refusalBody("check", "k9"), Code: apicode.UnknownCheck},
	},
	"GET /api/v2/results": {
		{Name: "an empty check", Change: refusalQuery("check", ""), Code: apicode.InvalidInput},
		{Name: "a commit that is no commit", Change: refusalQuery("commit", "not-a-commit"), Code: apicode.InvalidInput},
	},
	"GET /api/v2/projects/{key}/spec-check-results": {
		{Name: "a commit that is no commit", Change: refusalQueryReplaced("commit", "main"), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/projects/{key}/spec-check-run-reads": {
		{Name: "a commit that is no commit", Change: refusalQueryReplaced("commit", "main"), Code: apicode.InvalidQuery},
	},
	"DELETE /api/v2/projects/{key}/spec-sources/{owner}/{repo}": {
		{Name: "a repo that is no GitHub name", Change: refusalPath("repo", "bad repo"), Code: apicode.SourceInput},
	},
	"PUT /api/v2/projects/{key}/spec-sources/{owner}/{repo}": {
		{Name: "a blank branch", Change: refusalBody("branch", "  "), Code: apicode.SourceInput},
	},
	"POST /api/v2/projects/{key}/spec-check-results": {
		{Name: "a person", Change: refusalByAlice, Code: apicode.ResultsScopeRequired},
		{Name: "a verdict that is no verdict", Change: refusalBody("verdict", "maybe"), Code: apicode.ResultInput},
		{Name: "a commit that is not the run's", Change: refusalBody("commit", apitest.ShaOne), Code: apicode.CommitNotTheRuns},
		{Name: "a run of another repository", Change: refusalRunOfAnotherRepository, Code: apicode.RepositoryNotTheProjects},
		{Name: "a check the spec files do not hold", Change: refusalBody("check", "no-such-check"), Code: apicode.CheckNotInFiles},
		{Name: "a check of another job", Change: refusalBody("check", "second-probe-passes"), Code: apicode.CheckNotThisJobs},
		{Name: "a check run recorded at another commit", Change: refusalSpecRunRecordedAt(apitest.ShaOne), Code: apicode.CheckRunNotTheRuns},
		{Name: "a check run with no record", Change: refusalSpecRunRecordedAt(""), Code: apicode.CheckRunUnreadable},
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
		return tour.SpecRun(t, github, apitest.SpecResultsCommit)
	}
}

func refusalSpecRunRecordedAt(commit string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, _ testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		return tour.SpecRun(t, apitest.NewSpecGitHub(), commit)
	}
}

var _ = controllerSettingsWritesByModule.Add("controllerSettingsWritesByModule", map[string]func(project string) []controllerSettingsWrite{
	"checks": func(project string) []controllerSettingsWrite {
		v2 := "/api/v2/projects/" + project
		branch := map[string]any{"branch": "main"}
		const v2SpecSource = "/api/v2/projects/{key}/spec-sources/{owner}/{repo}"
		return []controllerSettingsWrite{
			{settingsWrite{"v2 spec source", http.MethodPut, v2 + "/spec-sources/legion/arch", branch, http.StatusOK}, controllerNoSource(v2 + "/spec-sources/legion/arch"), "PUT " + v2SpecSource},
			{settingsWrite{"v2 spec source removal", http.MethodDelete, v2 + "/spec-sources/legion/arch", nil, http.StatusNoContent}, controllerPersonSetup(http.MethodPut, v2+"/spec-sources/legion/arch", branch, http.StatusOK), "DELETE " + v2SpecSource},
		}
	},
})

var _ = everySettingsWriteByModule.Add("everySettingsWriteByModule", map[string]func(project string) []settingsWrite{
	"checks": func(project string) []settingsWrite {
		actor := settingsActor()
		v2 := "/api/v2/projects/" + project
		session := "?session=" + settingsTokenSession
		return []settingsWrite{
			{"v2 spec source", http.MethodPut, v2 + "/spec-sources/legion/arch", map[string]any{"branch": "main", "actor": actor}, http.StatusOK},
			{"v2 spec source removal", http.MethodDelete, v2 + "/spec-sources/legion/arch" + session, nil, http.StatusNoContent},
		}
	},
})
