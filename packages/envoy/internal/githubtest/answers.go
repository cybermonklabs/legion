package githubtest

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/fakeanswers"
)

// Answer describes one distinct HTTP answer shape written by the harness fake GitHub server
// (Fake): the id of its row in testdata/answer-inventory.tsv, the route as GitHub names it, its
// status and what its body holds. TestEveryAnswerOfTheFakeHasARow holds this table and that file
// to each other, and every row's id to the test that brings the answer about: a contract row's to
// TestDispatchsGitHubClientReadsEachAnswerOfTheFake (contract_test.go), a fake-only row's to
// fake_test.go.
type Answer = fakeanswers.Answer

// The routes of the rows below, as GitHub names them.
const (
	routeRepoInstallation         = "GET /repos/{owner}/{repo}/installation"
	routeAccessTokens             = "POST /app/installations/{installation_id}/access_tokens"
	routeAppInstallations         = "GET /app/installations"
	routeInstallationRepositories = "GET /installation/repositories"
	routeGraphQL                  = "POST /graphql"
	routeWorkflowRuns             = "GET /repos/{owner}/{repo}/actions/workflows/{workflow_id}/runs"
	routeActionsRuns              = "GET /repos/{owner}/{repo}/actions/runs"
	routePull                     = "GET /repos/{owner}/{repo}/pulls/{pull_number}"
	routeCheckRuns                = "GET /repos/{owner}/{repo}/commits/{ref}/check-runs"
	routeCommitPulls              = "GET /repos/{owner}/{repo}/commits/{commit_sha}/pulls"
	routeCompare                  = "GET /repos/{owner}/{repo}/compare/{basehead}"
	routeBranchRef                = "GET /repos/{owner}/{repo}/git/ref/heads/{branch}"
	routeCommit                   = "GET /repos/{owner}/{repo}/commits/{ref}"
	routeTree                     = "GET /repos/{owner}/{repo}/git/trees/{tree_sha}"
	routeBlob                     = "GET /repos/{owner}/{repo}/git/blobs/{file_sha}"
	routeRepository               = "GET /repos/{owner}/{repo}"
	routePutRepos                 = "PUT /__fixture/repos"
	routeGetRequests              = "GET /__fixture/requests"
)

// fakeAnswers is every answer the fake writes, in the order of testdata/answer-inventory.tsv.
var fakeAnswers = []Answer{
	{ID: "control-put-repos", Route: routePutRepos, Status: http.StatusOK, Description: "{ok: true}"},
	{ID: "control-get-requests", Route: routeGetRequests, Status: http.StatusOK, Description: `{check_runs: {"<owner>/<repo>": {"<sha>": <count>}}}; {check_runs: {}} after a seed`},
	{ID: "repo-installation-not-found", Route: routeRepoInstallation, Status: http.StatusNotFound, Description: `{message: "Not Found"}: the repository was not seeded, or was seeded with installation_missing: true`},
	{ID: "repo-installation-full-permissions", Route: routeRepoInstallation, Status: http.StatusOK, Description: "{app_id, app_slug: dispatch-e2e, id, permissions {actions, contents, pull_requests}}"},
	{ID: "repo-installation-partial-permissions", Route: routeRepoInstallation, Status: http.StatusOK, Description: "the same with permissions.actions or permissions.pull_requests absent (not seeded)"},
	{ID: "installation-access-token", Route: routeAccessTokens, Status: http.StatusCreated, Description: "{expires_at (now + 1 h), token: ghs_fake_<installation_id>}"},
	{ID: "app-installations-empty", Route: routeAppInstallations, Status: http.StatusOK, Description: "[] (no repository seeded)"},
	{ID: "app-installations-rows", Route: routeAppInstallations, Status: http.StatusOK, Description: "[{account: {login: acme}, app_id, app_slug, id, permissions}], one item per distinct installation_id"},
	{ID: "installation-repositories-empty", Route: routeInstallationRepositories, Status: http.StatusOK, Description: "{repositories: [], total_count: 0}: the token names no seeded installation"},
	{ID: "installation-repositories", Route: routeInstallationRepositories, Status: http.StatusOK, Description: "{repositories: [{full_name}], total_count} for the installation the token names"},
	{ID: "graphql-search-empty", Route: routeGraphQL, Status: http.StatusOK, Description: "{data: {search: {issueCount: 0, nodes: [], pageInfo: {endCursor: null, hasNextPage: false}}}} for any query"},
	{ID: "workflow-runs-not-found", Route: routeWorkflowRuns, Status: http.StatusNotFound, Description: `{message: "Not Found"} (repository not seeded)`},
	{ID: "workflow-runs-empty", Route: routeWorkflowRuns, Status: http.StatusOK, Description: "{total_count: 0, workflow_runs: []}, always"},
	{ID: "actions-runs-not-found", Route: routeActionsRuns, Status: http.StatusNotFound, Description: `{message: "Not Found"} (repository not seeded)`},
	{ID: "actions-runs-empty", Route: routeActionsRuns, Status: http.StatusOK, Description: "{total_count: 0, workflow_runs: []} (no run seeded for ?head_sha=)"},
	{ID: "actions-runs", Route: routeActionsRuns, Status: http.StatusOK, Description: "{total_count, workflow_runs: [{check_suite_id, event, id, name, head_sha}]}, paged"},
	{ID: "pull-unseeded-500", Route: routePull, Status: http.StatusInternalServerError, Description: `{message: "fixture has no pull request"} (number not seeded)`},
	{ID: "pull-open", Route: routePull, Status: http.StatusOK, Description: "an open pull request: {base {ref}, body, head {ref, repo {full_name}, sha}, merged: false, merge_commit_sha: null, merged_at: null, number, state, title, updated_at}"},
	{ID: "pull-merged", Route: routePull, Status: http.StatusOK, Description: "a merged pull request: merged: true, merge_commit_sha and merged_at with values"},
	{ID: "check-runs-not-found", Route: routeCheckRuns, Status: http.StatusNotFound, Description: `{message: "Not Found"} (repository not seeded)`},
	{ID: "check-runs-fault", Route: routeCheckRuns, Status: http.StatusInternalServerError, Description: `the seeded status (500 in acceptance/ci-check.sh), {message: "Server Error"} (check_run_faults {status})`},
	{ID: "check-runs-empty", Route: routeCheckRuns, Status: http.StatusOK, Description: "{check_runs: [], total_count: 0}"},
	{ID: "check-runs-in-progress", Route: routeCheckRuns, Status: http.StatusOK, Description: "a run not completed: {app {id, slug}, check_suite {id}, completed_at: null, conclusion: null, html_url, id, name, output {summary: null, title: null}, status}, paged; a held read (check_run_faults {hold: true}) answers the same rows once released"},
	{ID: "check-runs-completed", Route: routeCheckRuns, Status: http.StatusOK, Description: "a completed run: completed_at and conclusion with values"},
	{ID: "check-runs-output", Route: routeCheckRuns, Status: http.StatusOK, Description: "a run with a seeded output: output {title, summary} with values"},
	{ID: "commit-pulls-not-found", Route: routeCommitPulls, Status: http.StatusNotFound, Description: `{message: "Not Found"} (repository not seeded)`},
	{ID: "commit-pulls-empty", Route: routeCommitPulls, Status: http.StatusOK, Description: "[]: commit_pulls names no seeded pull request for the commit"},
	{ID: "commit-pulls-open", Route: routeCommitPulls, Status: http.StatusOK, Description: "[pull], an open pull request: the members of the pull read plus html_url"},
	{ID: "commit-pulls-merged", Route: routeCommitPulls, Status: http.StatusOK, Description: "[pull], a merged pull request"},
	{ID: "compare-not-found", Route: routeCompare, Status: http.StatusNotFound, Description: `{message: "Not Found"}: the repository was not seeded, or the basehead has no ...`},
	{ID: "compare-status", Route: routeCompare, Status: http.StatusOK, Description: "{status} alone: diverged, identical or behind"},
	{ID: "branch-ref-not-found", Route: routeBranchRef, Status: http.StatusNotFound, Description: `{message: "Not Found"}: the repository was not seeded, or the branch is not in branches`},
	{ID: "branch-ref", Route: routeBranchRef, Status: http.StatusOK, Description: "{object {sha, type: commit}, ref: refs/heads/<branch>}"},
	{ID: "commit-not-found", Route: routeCommit, Status: http.StatusNotFound, Description: `{message: "Not Found"} (repository not seeded)`},
	{ID: "commit-unknown-sha", Route: routeCommit, Status: http.StatusUnprocessableEntity, Description: `{message: "No commit found for SHA: <sha>"}: a 40-hex ref the repository does not hold`},
	{ID: "commit-sha-media-type", Route: routeCommit, Status: http.StatusOK, Description: "the bare sha as text, Content-Type: application/vnd.github.sha"},
	{ID: "commit", Route: routeCommit, Status: http.StatusOK, Description: "{sha} alone"},
	{ID: "tree-not-found", Route: routeTree, Status: http.StatusNotFound, Description: `{message: "Not Found"}: the repository was not seeded, or the path is not the architecture directory`},
	{ID: "tree-empty", Route: routeTree, Status: http.StatusOK, Description: "{sha: tree-<commit>, truncated: false, tree: []} (no files seeded)"},
	{ID: "tree", Route: routeTree, Status: http.StatusOK, Description: "the same with tree: [{path, mode: 100644, type: blob, sha: blob-<name>, size}]"},
	{ID: "blob-not-found", Route: routeBlob, Status: http.StatusNotFound, Description: `{message: "Not Found"} (no such seeded file)`},
	{ID: "blob", Route: routeBlob, Status: http.StatusOK, Description: "{content (base64), encoding: base64}"},
	{ID: "repository-unauthenticated", Route: routeRepository, Status: http.StatusUnauthorized, Description: `{message: "Requires authentication"}: no Bearer ghs_fake_ token`},
	{ID: "repository-not-found", Route: routeRepository, Status: http.StatusNotFound, Description: `{message: "Not Found"} (repository not seeded)`},
	{ID: "repository", Route: routeRepository, Status: http.StatusOK, Description: "{default_branch (main unless seeded), full_name}"},
	{ID: "healthz", Route: "/healthz (any method)", Status: http.StatusOK, Description: "{ok: true}"},
	{ID: "catch-all-404", Route: "any other method and path", Status: http.StatusNotFound, Description: "plain text not found"},
	{ID: "control-invalid-body", Route: routePutRepos, Status: http.StatusBadRequest, Description: "{code: invalid_fixture, error}: a seed that does not decode, or a check_run_faults entry that names neither or both of status and hold, the error naming an unknown member (hold_ms among them)"},
}
