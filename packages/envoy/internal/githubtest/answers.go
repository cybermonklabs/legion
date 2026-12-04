package githubtest

import "net/http"

// Answer describes one distinct HTTP answer shape written by the harness fake GitHub server
// (Fake): the id of its row in testdata/answer-inventory.tsv, the route as GitHub names it, its
// status and what its body holds. TestEveryAnswerOfTheFakeHasARow holds this table and that file
// to each other, and every row's id to the test that brings the answer about: a contract row's to
// TestDispatchsGitHubClientReadsEachAnswerOfTheFake (contract_test.go), a fake-only row's to
// fake_test.go.
type Answer struct {
	ID          string
	Route       string
	Status      int
	Description string
}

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
	{"control-put-repos", routePutRepos, http.StatusOK, "{ok: true}"},
	{"control-get-requests", routeGetRequests, http.StatusOK, `{check_runs: {"<owner>/<repo>": {"<sha>": <count>}}}; {check_runs: {}} after a seed`},
	{"repo-installation-not-found", routeRepoInstallation, http.StatusNotFound, `{message: "Not Found"}: the repository was not seeded, or was seeded with installation_missing: true`},
	{"repo-installation-full-permissions", routeRepoInstallation, http.StatusOK, "{app_id, app_slug: dispatch-e2e, id, permissions {actions, contents, pull_requests}}"},
	{"repo-installation-partial-permissions", routeRepoInstallation, http.StatusOK, "the same with permissions.actions or permissions.pull_requests absent (not seeded)"},
	{"installation-access-token", routeAccessTokens, http.StatusCreated, "{expires_at (now + 1 h), token: ghs_fake_<installation_id>}"},
	{"app-installations-empty", routeAppInstallations, http.StatusOK, "[] (no repository seeded)"},
	{"app-installations-rows", routeAppInstallations, http.StatusOK, "[{account: {login: acme}, app_id, app_slug, id, permissions}], one item per distinct installation_id"},
	{"installation-repositories-empty", routeInstallationRepositories, http.StatusOK, "{repositories: [], total_count: 0}: the token names no seeded installation"},
	{"installation-repositories", routeInstallationRepositories, http.StatusOK, "{repositories: [{full_name}], total_count} for the installation the token names"},
	{"graphql-search-empty", routeGraphQL, http.StatusOK, "{data: {search: {issueCount: 0, nodes: [], pageInfo: {endCursor: null, hasNextPage: false}}}} for any query"},
	{"workflow-runs-not-found", routeWorkflowRuns, http.StatusNotFound, `{message: "Not Found"} (repository not seeded)`},
	{"workflow-runs-empty", routeWorkflowRuns, http.StatusOK, "{total_count: 0, workflow_runs: []}, always"},
	{"actions-runs-not-found", routeActionsRuns, http.StatusNotFound, `{message: "Not Found"} (repository not seeded)`},
	{"actions-runs-empty", routeActionsRuns, http.StatusOK, "{total_count: 0, workflow_runs: []} (no run seeded for ?head_sha=)"},
	{"actions-runs", routeActionsRuns, http.StatusOK, "{total_count, workflow_runs: [{check_suite_id, event, id, name, head_sha}]}, paged"},
	{"pull-unseeded-500", routePull, http.StatusInternalServerError, `{message: "fixture has no pull request"} (number not seeded)`},
	{"pull-open", routePull, http.StatusOK, "an open pull request: {base {ref}, body, head {ref, repo {full_name}, sha}, merged: false, merge_commit_sha: null, merged_at: null, number, state, title, updated_at}"},
	{"pull-merged", routePull, http.StatusOK, "a merged pull request: merged: true, merge_commit_sha and merged_at with values"},
	{"check-runs-not-found", routeCheckRuns, http.StatusNotFound, `{message: "Not Found"} (repository not seeded)`},
	{"check-runs-fault", routeCheckRuns, http.StatusInternalServerError, `the seeded status (500 in acceptance/ci-check.sh), {message: "Server Error"} (check_run_faults {status})`},
	{"check-runs-empty", routeCheckRuns, http.StatusOK, "{check_runs: [], total_count: 0}"},
	{"check-runs-in-progress", routeCheckRuns, http.StatusOK, "a run not completed: {app {id, slug}, check_suite {id}, completed_at: null, conclusion: null, html_url, id, name, output {summary: null, title: null}, status}, paged; a held read (check_run_faults {hold: true}) answers the same rows once released"},
	{"check-runs-completed", routeCheckRuns, http.StatusOK, "a completed run: completed_at and conclusion with values"},
	{"check-runs-output", routeCheckRuns, http.StatusOK, "a run with a seeded output: output {title, summary} with values"},
	{"commit-pulls-not-found", routeCommitPulls, http.StatusNotFound, `{message: "Not Found"} (repository not seeded)`},
	{"commit-pulls-empty", routeCommitPulls, http.StatusOK, "[]: commit_pulls names no seeded pull request for the commit"},
	{"commit-pulls-open", routeCommitPulls, http.StatusOK, "[pull], an open pull request: the members of the pull read plus html_url"},
	{"commit-pulls-merged", routeCommitPulls, http.StatusOK, "[pull], a merged pull request"},
	{"compare-not-found", routeCompare, http.StatusNotFound, `{message: "Not Found"}: the repository was not seeded, or the basehead has no ...`},
	{"compare-status", routeCompare, http.StatusOK, "{status} alone: diverged, identical or behind"},
	{"branch-ref-not-found", routeBranchRef, http.StatusNotFound, `{message: "Not Found"}: the repository was not seeded, or the branch is not in branches`},
	{"branch-ref", routeBranchRef, http.StatusOK, "{object {sha, type: commit}, ref: refs/heads/<branch>}"},
	{"commit-not-found", routeCommit, http.StatusNotFound, `{message: "Not Found"} (repository not seeded)`},
	{"commit-unknown-sha", routeCommit, http.StatusUnprocessableEntity, `{message: "No commit found for SHA: <sha>"}: a 40-hex ref the repository does not hold`},
	{"commit-sha-media-type", routeCommit, http.StatusOK, "the bare sha as text, Content-Type: application/vnd.github.sha"},
	{"commit", routeCommit, http.StatusOK, "{sha} alone"},
	{"tree-not-found", routeTree, http.StatusNotFound, `{message: "Not Found"}: the repository was not seeded, or the path is not the architecture directory`},
	{"tree-empty", routeTree, http.StatusOK, "{sha: tree-<commit>, truncated: false, tree: []} (no files seeded)"},
	{"tree", routeTree, http.StatusOK, "the same with tree: [{path, mode: 100644, type: blob, sha: blob-<name>, size}]"},
	{"blob-not-found", routeBlob, http.StatusNotFound, `{message: "Not Found"} (no such seeded file)`},
	{"blob", routeBlob, http.StatusOK, "{content (base64), encoding: base64}"},
	{"repository-unauthenticated", routeRepository, http.StatusUnauthorized, `{message: "Requires authentication"}: no Bearer ghs_fake_ token`},
	{"repository-not-found", routeRepository, http.StatusNotFound, `{message: "Not Found"} (repository not seeded)`},
	{"repository", routeRepository, http.StatusOK, "{default_branch (main unless seeded), full_name}"},
	{"healthz", "/healthz (any method)", http.StatusOK, "{ok: true}"},
	{"catch-all-404", "any other method and path", http.StatusNotFound, "plain text not found"},
	{"control-invalid-body", routePutRepos, http.StatusBadRequest, "{code: invalid_fixture, error}: a seed that does not decode, or a check_run_faults entry that names neither or both of status and hold, the error naming an unknown member (hold_ms among them)"},
}
