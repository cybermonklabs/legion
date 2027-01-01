//go:build testhooks

package checks_test

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	dispatchgithub "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/github"
	githubrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/github/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githuboauth"
)

const (
	snippetRoute = "POST /graphql"
	tokenRoute   = "POST /login/oauth/access_token"
	commitRoute  = "GET /repos/" + failedReadRepo + "/commits/{sha}"
	objectRoute  = "GET /repos/" + failedReadRepo + "/git/{object...}"
)

// Each row's request answers as it does without the read that fails. The failed read's error holds
// a credential, which reaches neither the answer nor a log line of the request.
//
//nolint:paralleltest // it swaps the default logger (CaptureDebugLog).
func TestAFailedReadARequestGoesOnWithoutLogsItsFieldsAndNotItsText(t *testing.T) {
	const unreadDefaultRepository = "dispatch: read a project's default repository from GitHub"
	snippet := apitest.SnippetTarget(failedReadRepo, apitest.SnippetCommit, "main.go", 1, 1)
	for _, row := range []struct {
		name, logs   string
		setup        func(*testing.T, failedReadRig)
		plant        failedReadPlant
		method, path string
		body         any
		status       int
		answers      string
	}{
		{"the stored answer of the Envoy listener", "dispatch: routes read unknown",
			storeAListenerAnswerForARoutedIssue, plantFailedRead("route_roster", "left join route_roster r on true"),
			http.MethodGet, "/api/v1/issues/LOGR-1", nil,
			http.StatusOK, `"route_status":"unknown"`},
		{"the file of a snippet", "dispatch: the file of a GitHub snippet could not be read",
			nil, failGitHub(snippetRoute, http.StatusServiceUnavailable),
			http.MethodGet, snippet, nil,
			http.StatusOK, `{"snippet":null}`},
		{"the refresh of a linked account's token", "dispatch: a linked GitHub account's token was not refreshed",
			linkAnExpiredGitHubToken, failGitHub(tokenRoute, http.StatusServiceUnavailable),
			http.MethodGet, snippet, nil,
			http.StatusOK, `"lines":["line 1"]`},
		{"a project's default repository on /api/v1", unreadDefaultRepository,
			createBareProject, failGitHub(repositoryRoute, http.StatusInternalServerError),
			http.MethodPut, "/api/v1/projects/BARE/default-repository", map[string]any{"repo": failedReadRepo},
			http.StatusOK, `"repo":"` + failedReadRepo + `"`},
		{"a project's default repository on /api/v2", unreadDefaultRepository,
			createBareProject, failGitHub(repositoryRoute, http.StatusInternalServerError),
			http.MethodPatch, "/api/v2/projects/BARE", map[string]any{"default_repository": failedReadRepo},
			http.StatusOK, `"default_repository":"` + failedReadRepo + `"`},
		{"the default branch that the CI checks map is read at", "dispatch: read no default branch for the CI checks map",
			addArchitectureSource, failGitHub(repositoryRoute, http.StatusServiceUnavailable),
			http.MethodPost, apitest.SourceSyncPath("LOGR", failedReadRepo), nil,
			http.StatusOK, `"last_commit":"` + apitest.ShaArch + `"`},
		{"the pull requests of a recorded result's commit", "dispatch: GitHub named no pull request for a recorded result's commit",
			writeVerification, failGitHub(commitPullsRoute, http.StatusInternalServerError),
			http.MethodPost, "/api/v1/issues/LOGR-1/results", apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil),
			http.StatusCreated, `"verdict":"pass"`},
		{"the commit of a deploy", "dispatch: GitHub could not prove a deploy's commit",
			nil, failGitHub(commitRoute, http.StatusInternalServerError),
			http.MethodPost, "/api/v2/deploys", apitest.DeployBody("renderer", apitest.HeadCommit),
			http.StatusCreated, `"commit":"` + apitest.HeadCommit + `"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := apitest.CaptureDebugLog(t)
			rig, settle := newRequestReadRig(t)
			if row.setup != nil {
				row.setup(t, rig)
			}
			settle()
			before := logged.Len()
			plant := row.plant(t, rig)

			response := apitest.DispatchRequest(t, rig.handler, row.method, row.path, row.body, "alice")
			requireFieldsLoggedAndNotText(t, plant, logged.String()[before:], row.logs, response.Body.String())
			if response.Code != row.status || !strings.Contains(response.Body.String(), row.answers) {
				t.Errorf("%s %s: status=%d body=%s, want %d holding %s", row.method, row.path, response.Code, response.Body, row.status, row.answers)
			}
		})
	}
}

func newRequestReadRig(t *testing.T) (rig failedReadRig, settle func()) {
	t.Helper()
	gitHub := new(failingGitHub)
	snippets := &apitest.SnippetGitHub{Files: map[string]string{
		failedReadRepo + "@" + apitest.SnippetCommit + ":main.go": apitest.SnippetLines(1),
	}}
	source := (&apitest.FakeGitHubApp{
		Installations: map[string]string{failedReadRepo: "read"},
		Repos:         map[string]*apitest.FakeArchitectureRepo{failedReadRepo: {Commit: apitest.ShaArch, Files: apitest.ArchFiles()}},
	}).Handler(t)
	options := testserver.ResultsGitHubOptions(t, map[string]bool{failedReadRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		append(gitHub.routes(),
			gitHub.Route(snippetRoute, snippets.Serve(t).ServeHTTP),
			gitHub.Route(tokenRoute, http.NotFound),
			gitHub.Route(commitRoute, source.ServeHTTP),
			gitHub.Route(objectRoute, source.ServeHTTP))...)
	reader := &apitest.OnePrincipalIdentity{LoginField: "alice", PrincipalField: apitest.DrivePrincipal}
	options.Identity = reader
	options.GithubOAuth = githuboauth.New("Iv1.test", "not-a-secret", options.GithubAPIBase, options.GithubAPIBase)
	options.EnvoyURL = testserver.RosterListenerURL(t, &apitest.FakeRoster{})
	options.Logger = slog.Default()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	reader.Header = apitest.HeaderIdentity(database)
	issue := testserver.IssueInRepository(t, handler, "LOGR", failedReadRepo, "Go on without a read that fails")
	return failedReadRig{handler: handler, database: database, issue: issue.Key, gitHub: gitHub},
		func() {
			apitest.FinishTestServerCleanup(t, "wait for the setup's background work", func(context.Context) error {
				api.ServerWaitBackgroundForTest(served)
				return nil
			})
		}
}

func storeAListenerAnswerForARoutedIssue(t *testing.T, rig failedReadRig) {
	t.Helper()
	apitest.WantStatus(t, "route the issue", apitest.DispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+rig.issue,
		map[string]string{"route": "role:sre"}, "alice"), http.StatusOK)
	apitest.WantStatus(t, "read the routed issue", apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.issue, nil, "alice"), http.StatusOK)
}

func linkAnExpiredGitHubToken(t *testing.T, rig failedReadRig) {
	t.Helper()
	githubrows.Link(t, dispatchgithub.NewConnections(rig.database.Pool, apitest.TestSigningKey), apitest.DrivePrincipal,
		githuboauth.User{ID: 10, Login: "alice"},
		githuboauth.Tokens{AccessToken: "ghu_expired", RefreshToken: "ghr_first", AccessExpiresIn: time.Hour, RefreshExpiresIn: apitest.PastTheRun})
	githubrows.ExpireAccessToken(t, rig.database.Pool, apitest.DrivePrincipal.Issuer, apitest.DrivePrincipal.Subject)
}

func createBareProject(t *testing.T, rig failedReadRig) {
	t.Helper()
	apitest.CreateTestProject(t, rig.handler, "BARE")
}

func addArchitectureSource(t *testing.T, rig failedReadRig) {
	t.Helper()
	testserver.PutSource(t, rig.handler, "LOGR", failedReadRepo, "main")
}

func writeVerification(t *testing.T, rig failedReadRig) {
	t.Helper()
	apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "verification.md", failedReadBeforeMerge)
}
