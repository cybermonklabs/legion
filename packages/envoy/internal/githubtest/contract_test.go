package githubtest

import (
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The fake's contract is Dispatch's own GitHub readers: GitHub has no Go type in the repository
// but the types those readers decode its answers into (plan.md, decision 3). Each contract row of
// testdata/answer-inventory.tsv is a subtest of TestDispatchsGitHubClientReadsEachAnswerOfTheFake
// below, named by the row's id, which seeds the fake and reads its answer through the reader
// Dispatch reads it with - githubapp.Client, signed with a key githubapptest.Key made, against
// the fake's URL; delivery.FetchPullRequest, ListWorkflowRuns and SearchMergedPullRequests; or
// githubapi.ProxyREST - and fails naming the JSON member it read where the reader read otherwise
// than the fake answered. TestTheFakeAnswersEachRouteInGitHubsShape (fake_test.go) sends the same
// rows' requests to the fake and holds each answer to GitHub's own, captured under
// testdata/captured.

// The repository, installation and commits the rows seed, as a harness row seeds them.
const (
	contractOwner        = "acme"
	contractName         = "widgets"
	contractRepo         = contractOwner + "/" + contractName
	contractInstallation = 690
	contractToken        = "ghs_fake_690"
	shaHead              = "1a2b3c4d5e6f708192a3b4c5d6e7f80910a1b2c3"
	shaBase              = "2b3c4d5e6f708192a3b4c5d6e7f80910a1b2c3d4"
	shaMerge             = "3c4d5e6f708192a3b4c5d6e7f80910a1b2c3d4e5"
	shaUnknown           = "0000000000000000000000000000000000000001"
	// overviewFile is the one note the rows that seed files seed, and overviewCommit the commit
	// fake-github.ts derived from it (Bun's SHA-1 of JSON.stringify({"overview.md": overviewFile})),
	// noFilesCommit the one it derived from no files (of "{}").
	overviewFile   = "# Overview\n"
	overviewCommit = "61dbea3b3cc3cb212e8bbe64e278175eb52bad6c"
	noFilesCommit  = "bf21a9e8fbc5a3846fb05b4fa0859e0917b2202f"
	workflowPath   = ".github/workflows/ci.yaml"
)

// call is one request to the fake: its method, its path with its query as the client sends it,
// percent-encoding kept, its Accept header and its body. Every call carries the installation
// token the fake mints for contractInstallation, but an anonymous one.
type call struct {
	method, path, accept, body string
	anonymous                  bool
}

func get(path string) call { return call{method: http.MethodGet, path: path} }

// contractRow is one contract row of testdata/answer-inventory.tsv.
type contractRow struct {
	id string
	// route is the GitHub route the row's answer is of (answers.go).
	route string
	// before, when set, is a read Dispatch's client made under an earlier seed, whose cached
	// installation token or grant the row's own read then spends: the only way a reader that
	// mints its token first reaches a route's 404 for a repository the fake does not hold.
	before func(t *testing.T, r *readerRig)
	// seed is the fake's state for the row, PUT /__fixture/repos's body.
	seed map[string]any
	// call is the request the row's reader sends, which TestTheFakeAnswersEachRouteInGitHubsShape
	// sends the fake.
	call call
	// read drives Dispatch's reader over the row's state and fails naming the member it read
	// otherwise than the fake answered it.
	read func(t *testing.T, r *readerRig)
}

// repos is a seed of one repository.
func repos(name string, repo map[string]any) map[string]any { return map[string]any{name: repo} }

// installed is a repository of contractInstallation whose installation grants every read the
// rows make, with extra's members beside them.
func installed(extra map[string]any) map[string]any {
	return installedAs(contractInstallation, extra)
}

func installedAs(installationID int64, extra map[string]any) map[string]any {
	repo := map[string]any{"contents": "read", "actions": "read", "pull_requests": "read", "installation_id": installationID}
	for member, value := range extra {
		repo[member] = value
	}
	return repo
}

// withFiles is installed with the one architecture note the rows read.
func withFiles() map[string]any {
	return installed(map[string]any{"files": map[string]any{"overview.md": overviewFile}})
}

// searchCall is the GraphQL request SearchMergedPullRequests sends for one window.
var searchCall = call{method: http.MethodPost, path: "/graphql",
	body: `{"query":"query($q: String!, $after: String) { search(query: $q, type: ISSUE, first: 100, after: $after) { issueCount } }","variables":{"q":"repo:acme/widgets is:pr is:merged","after":null}}`}

// The window the search and workflow-run rows read.
var (
	windowSince = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	windowUntil = windowSince.Add(24 * time.Hour)
)

// workflowRunsCall is ListWorkflowRuns's first page of windowSince..windowUntil.
var workflowRunsCall = get("/repos/acme/widgets/actions/workflows/" + url.PathEscape(workflowPath) + "/runs?created=" +
	url.QueryEscape(windowSince.Format(time.RFC3339)+".."+windowUntil.Format(time.RFC3339)) + "&per_page=10&page=1")

func checkRunsCall(sha string) call {
	return get("/repos/acme/widgets/commits/" + sha + "/check-runs?filter=all&per_page=100&page=1")
}

// openPull and mergedPull are the two pull requests the pull rows seed.
var (
	openPull = map[string]any{"head_sha": shaHead, "state": "open", "title": "ACME-1 the widget", "body": "Closes ACME-1.", "head_ref": "legion/ACME-1"}
	// closedPull closed without a merge.
	closedPull = map[string]any{"head_sha": shaBase, "state": "closed", "title": "an abandoned widget"}
	mergedPull = map[string]any{"head_sha": shaBase, "state": "closed", "merged": true, "title": "ACME-2 the gadget",
		"merge_commit_sha": shaMerge, "merged_at": "2026-11-12T10:00:00Z", "base_ref": "main"}
)

// checkRunsSeed is contractRepo holding runs, and no other, as shaHead's check runs.
func checkRunsSeed(runs ...map[string]any) map[string]any {
	return repos(contractRepo, installed(map[string]any{"check_runs": map[string]any{shaHead: append([]map[string]any{}, runs...)}}))
}

// contractRows is one row per contract row of testdata/answer-inventory.tsv, in its order.
func contractRows() []contractRow {
	return []contractRow{
		{id: "installation-repositories-empty", route: routeInstallationRepositories,
			// The client lists the App's installations, which keeps each installation's grant,
			// so a token of installation 690 mints after the seed below names it no more.
			before: func(t *testing.T, r *readerRig) {
				r.seed(t, repos(contractRepo, installed(nil)))
				r.installations(t)
			},
			seed: repos(contractRepo, installedAs(691, nil)),
			call: get("/installation/repositories?per_page=100&page=1"),
			read: func(t *testing.T, r *readerRig) {
				names, err := r.client.ListInstallationRepositoriesByID(testwait.Context(t), contractInstallation)
				if err != nil || len(names) != 0 {
					t.Fatalf("ListInstallationRepositoriesByID(%d) = %q, %v from the fake's repositories of an installation it holds no repository of: want none, an empty repositories", contractInstallation, names, err)
				}
			}},
		{id: "installation-repositories", route: routeInstallationRepositories,
			seed: map[string]any{contractRepo: installed(nil), "acme/gadgets": installed(nil), "acme/elsewhere": installedAs(691, nil)},
			call: get("/installation/repositories?per_page=100&page=1"),
			read: func(t *testing.T, r *readerRig) {
				r.installations(t)
				names, err := r.client.ListInstallationRepositoriesByID(testwait.Context(t), contractInstallation)
				if want := []string{"acme/gadgets", contractRepo}; err != nil || !slices.Equal(names, want) {
					t.Fatalf("ListInstallationRepositoriesByID(%d) = %q, %v: want %q, the repositories[].full_name of each repository the fake holds of the installation", contractInstallation, names, err, want)
				}
			}},
		{id: "graphql-search-empty", route: routeGraphQL,
			seed: repos(contractRepo, installed(nil)),
			call: searchCall,
			read: func(t *testing.T, r *readerRig) {
				found, err := delivery.SearchMergedPullRequests(testwait.Context(t), r.client, contractOwner, contractName, []string{"octocat"}, windowSince, windowUntil)
				if err != nil || len(found) != 0 {
					t.Fatalf("SearchMergedPullRequests = %d pull requests, %v from the fake's empty search: want none and no error, read from data.search's issueCount 0, its empty nodes and its pageInfo (endCursor null, hasNextPage false)", len(found), err)
				}
			}},
		{id: "workflow-runs-not-found", route: routeWorkflowRuns, before: mintToken, seed: map[string]any{},
			call: workflowRunsCall,
			read: func(t *testing.T, r *readerRig) {
				err := delivery.ListWorkflowRuns(testwait.Context(t), r.client, contractOwner, contractName, workflowPath, windowSince, windowUntil, 100,
					func(time.Time, []delivery.FetchedRun) error { return nil })
				requireRefusal(t, "ListWorkflowRuns", err, http.StatusNotFound, "Not Found")
			}},
		{id: "workflow-runs-empty", route: routeWorkflowRuns, seed: repos(contractRepo, installed(nil)),
			call: workflowRunsCall,
			read: func(t *testing.T, r *readerRig) {
				var windows, runs int
				err := delivery.ListWorkflowRuns(testwait.Context(t), r.client, contractOwner, contractName, workflowPath, windowSince, windowUntil, 100,
					func(_ time.Time, fetched []delivery.FetchedRun) error {
						windows++
						runs += len(fetched)
						return nil
					})
				if err != nil || windows != 1 || runs != 0 {
					t.Fatalf("ListWorkflowRuns visited %d windows of %d runs (%v): want one window of none, read from the fake's total_count 0 and empty workflow_runs", windows, runs, err)
				}
			}},
		{id: "actions-runs-not-found", route: routeActionsRuns, before: mintToken, seed: map[string]any{},
			call: get("/repos/acme/widgets/actions/runs?head_sha=" + shaHead),
			read: func(t *testing.T, r *readerRig) {
				requireProxiedRefusal(t, r.proxy(t, "repos/acme/widgets/actions/runs?head_sha="+shaHead), http.StatusNotFound, "Not Found")
			}},
		{id: "actions-runs-empty", route: routeActionsRuns, seed: repos(contractRepo, installed(map[string]any{"workflow_runs": map[string]any{}})),
			call: get("/repos/acme/widgets/actions/runs?head_sha=" + shaHead),
			read: func(t *testing.T, r *readerRig) {
				var runs proxiedWorkflowRuns
				r.proxied(t, "repos/acme/widgets/actions/runs?head_sha="+shaHead, &runs)
				if runs.TotalCount != 0 || runs.WorkflowRuns == nil || len(runs.WorkflowRuns) != 0 {
					t.Fatalf("the proxy read total_count %d and workflow_runs %v: want 0 and an empty list", runs.TotalCount, runs.WorkflowRuns)
				}
			}},
		{id: "actions-runs", route: routeActionsRuns,
			seed: repos(contractRepo, installed(map[string]any{"workflow_runs": map[string]any{shaHead: []map[string]any{
				{"check_suite_id": 41, "event": "pull_request", "id": 40, "name": "CI"},
				{"check_suite_id": 42, "event": "push", "id": 50, "name": "Deploy"},
			}}})),
			call: get("/repos/acme/widgets/actions/runs?head_sha=" + shaHead + "&per_page=1&page=2"),
			read: func(t *testing.T, r *readerRig) {
				var runs proxiedWorkflowRuns
				r.proxied(t, "repos/acme/widgets/actions/runs?head_sha="+shaHead+"&per_page=1&page=2", &runs)
				if runs.TotalCount != 2 {
					t.Errorf("the proxy read total_count %d: want 2, the whole list's", runs.TotalCount)
				}
				if len(runs.WorkflowRuns) != 1 {
					t.Fatalf("the proxy read workflow_runs %+v: want page 2 of one run a page, the push", runs.WorkflowRuns)
				}
				if run := runs.WorkflowRuns[0]; run.CheckSuiteID != 42 || run.Event != "push" || run.Name != "Deploy" {
					t.Fatalf("the proxy read workflow_runs[0] %+v: want check_suite_id 42, event push and name Deploy", run)
				}
			}},
		{id: "pull-open", route: routePull,
			seed: repos(contractRepo, installed(map[string]any{"pulls": map[string]any{"301": openPull, "302": closedPull}})),
			call: get("/repos/acme/widgets/pulls/301"),
			read: func(t *testing.T, r *readerRig) {
				pull, err := delivery.FetchPullRequest(testwait.Context(t), r.client, contractOwner, contractName, 301)
				if err != nil {
					t.Fatalf("FetchPullRequest(301): %v", err)
				}
				if pull.Number != 301 || pull.Title != "ACME-1 the widget" || pull.Body != "Closes ACME-1." || pull.HeadRef != "legion/ACME-1" {
					t.Errorf("FetchPullRequest(301) read number %d, title %q, body %q and head.ref %q: want the seeded number, title, body and head ref", pull.Number, pull.Title, pull.Body, pull.HeadRef)
				}
				if pull.MergedAt != nil || pull.MergeCommitSHA != nil {
					t.Errorf("FetchPullRequest(301) read merged_at %v and merge_commit_sha %v: want both null, as an open pull request's", pull.MergedAt, pull.MergeCommitSHA)
				}
				requireOpenOrMerged(t, r, 301, true, "state open")
				requireOpenOrMerged(t, r, 302, false, "state closed and merged false")
			}},
		{id: "pull-merged", route: routePull,
			seed: repos(contractRepo, installed(map[string]any{"pulls": map[string]any{"303": mergedPull}})),
			call: get("/repos/acme/widgets/pulls/303"),
			read: func(t *testing.T, r *readerRig) {
				pull, err := delivery.FetchPullRequest(testwait.Context(t), r.client, contractOwner, contractName, 303)
				if err != nil {
					t.Fatalf("FetchPullRequest(303): %v", err)
				}
				if pull.MergedAt == nil || !pull.MergedAt.Equal(time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)) {
					t.Errorf("FetchPullRequest(303) read merged_at %v: want the seeded 2026-11-12T10:00:00Z", pull.MergedAt)
				}
				if pull.MergeCommitSHA == nil || *pull.MergeCommitSHA != shaMerge {
					t.Errorf("FetchPullRequest(303) read merge_commit_sha %v: want the seeded %s", pull.MergeCommitSHA, shaMerge)
				}
				requireOpenOrMerged(t, r, 303, true, "merged true")
			}},
		{id: "check-runs-not-found", route: routeCheckRuns, before: mintToken, seed: map[string]any{},
			call: checkRunsCall(shaHead),
			read: func(t *testing.T, r *readerRig) {
				_, err := r.client.CommitCheckRuns(testwait.Context(t), r.token(t), contractOwner, contractName, shaHead, 1, "")
				if !errors.Is(err, githubapp.ErrRepositoryUnreadable) {
					t.Fatalf("CommitCheckRuns of a repository the fake does not hold: %v, want ErrRepositoryUnreadable, its reading of a 404", err)
				}
				requireProxiedRefusal(t, r.proxy(t, "repos/acme/widgets/commits/"+shaHead+"/check-runs"), http.StatusNotFound, "Not Found")
			}},
		{id: "check-runs-empty", route: routeCheckRuns, seed: checkRunsSeed(),
			call: checkRunsCall(shaHead),
			read: func(t *testing.T, r *readerRig) {
				page, err := r.client.CommitCheckRuns(testwait.Context(t), r.token(t), contractOwner, contractName, shaHead, 1, "")
				if err != nil || len(page.Objects) != 0 || page.Full {
					t.Fatalf("CommitCheckRuns = %d objects (full %t), %v: want none from the fake's empty check_runs", len(page.Objects), page.Full, err)
				}
				var runs proxiedCheckRuns
				r.proxied(t, "repos/acme/widgets/commits/"+shaHead+"/check-runs", &runs)
				if runs.CheckRuns == nil || len(runs.CheckRuns) != 0 {
					t.Fatalf("the proxy read check_runs %+v: want an empty list", runs.CheckRuns)
				}
			}},
		{id: "check-runs-in-progress", route: routeCheckRuns,
			seed: checkRunsSeed(map[string]any{"id": 9105, "name": "contracts", "check_suite_id": 41, "status": "in_progress", "conclusion": nil}),
			call: checkRunsCall(shaHead),
			read: func(t *testing.T, r *readerRig) {
				run := r.checkRun(t)
				requireMember(t, run, "status", "in_progress")
				requireMember(t, run, "conclusion", nil)
				requireMember(t, run, "completed_at", nil)
				requireMember(t, run, "html_url", "https://github.com/acme/widgets/runs/9105")
				requireMember(t, run, "app.slug", "github-actions")
				requireMember(t, run, "output.title", nil)
				requireMember(t, run, "output.summary", nil)
				proxied := r.proxiedCheckRun(t)
				if proxied.ID != 9105 || proxied.Name != "contracts" || proxied.Status != "in_progress" || proxied.Conclusion != nil {
					t.Errorf("the proxy read id %d, name %q, status %q and conclusion %v: want the seeded run's 9105, contracts, in_progress and null", proxied.ID, proxied.Name, proxied.Status, proxied.Conclusion)
				}
				if proxied.App == nil || proxied.App.ID != 15368 || proxied.CheckSuite == nil || proxied.CheckSuite.ID != 41 {
					t.Errorf("the proxy read app %+v and check_suite %+v: want app.id 15368, GitHub Actions', and check_suite.id 41", proxied.App, proxied.CheckSuite)
				}
			}},
		{id: "check-runs-completed", route: routeCheckRuns,
			seed: checkRunsSeed(map[string]any{"id": 9101, "name": "contracts", "check_suite_id": 41, "status": "completed", "conclusion": "success",
				"completed_at": "2026-11-12T10:00:00Z", "html_url": "https://github.com/acme/widgets/actions/runs/40/job/9101", "app_id": 4242}),
			call: checkRunsCall(shaHead),
			read: func(t *testing.T, r *readerRig) {
				run := r.checkRun(t)
				requireMember(t, run, "status", "completed")
				requireMember(t, run, "conclusion", "success")
				requireMember(t, run, "completed_at", "2026-11-12T10:00:00Z")
				requireMember(t, run, "html_url", "https://github.com/acme/widgets/actions/runs/40/job/9101")
				proxied := r.proxiedCheckRun(t)
				if proxied.Conclusion == nil || *proxied.Conclusion != "success" || proxied.App == nil || proxied.App.ID != 4242 {
					t.Errorf("the proxy read conclusion %v and app %+v: want success and app.id 4242, the seeded app_id", proxied.Conclusion, proxied.App)
				}
			}},
		{id: "check-runs-output", route: routeCheckRuns,
			seed: checkRunsSeed(map[string]any{"id": 9110, "name": "contracts", "check_suite_id": 41, "status": "completed", "conclusion": "success",
				"completed_at": "2026-11-12T10:00:00Z", "output": map[string]any{"title": "contracts success", "summary": "The contracts job concluded success."}}),
			call: checkRunsCall(shaHead),
			read: func(t *testing.T, r *readerRig) {
				run := r.checkRun(t)
				requireMember(t, run, "output.title", "contracts success")
				requireMember(t, run, "output.summary", "The contracts job concluded success.")
			}},
		{id: "commit-pulls-not-found", route: routeCommitPulls, before: mintToken, seed: map[string]any{},
			call: get("/repos/acme/widgets/commits/" + shaHead + "/pulls"),
			read: func(t *testing.T, r *readerRig) {
				_, err := r.commitPulls(t, shaHead)
				if !errors.Is(err, githubapp.ErrRepositoryUnreadable) {
					t.Fatalf("the pull requests of a commit of a repository the fake does not hold: %v, want ErrRepositoryUnreadable, delivery's reading of a 404", err)
				}
			}},
		{id: "commit-pulls-empty", route: routeCommitPulls, seed: repos(contractRepo, installed(map[string]any{"commit_pulls": map[string]any{}})),
			call: get("/repos/acme/widgets/commits/" + shaHead + "/pulls"),
			read: func(t *testing.T, r *readerRig) {
				pulls, err := r.commitPulls(t, shaHead)
				if err != nil || pulls == nil || len(pulls) != 0 {
					t.Fatalf("the pull requests of a commit no pull request names = %+v, %v: want an empty list", pulls, err)
				}
			}},
		{id: "commit-pulls-open", route: routeCommitPulls,
			seed: repos(contractRepo, installed(map[string]any{"pulls": map[string]any{"301": openPull}, "commit_pulls": map[string]any{shaHead: []int{301}}})),
			call: get("/repos/acme/widgets/commits/" + shaHead + "/pulls"),
			read: func(t *testing.T, r *readerRig) {
				pull := r.commitPull(t, shaHead)
				if pull.Number != 301 || pull.Title != "ACME-1 the widget" || pull.Body != "Closes ACME-1." || pull.HTMLURL != "https://github.com/acme/widgets/pull/301" || pull.State != "open" {
					t.Errorf("the commit's pull request read number %d, title %q, body %q, html_url %q and state %q: want the seeded open pull request's", pull.Number, pull.Title, pull.Body, pull.HTMLURL, pull.State)
				}
				if pull.Head.SHA != shaHead || pull.Head.Ref != "legion/ACME-1" || pull.Head.Repo == nil || pull.Head.Repo.FullName != contractRepo || pull.Base.Ref != "main" {
					t.Errorf("the commit's pull request read head %+v (repo %+v) and base.ref %q: want head.sha %s, head.ref legion/ACME-1, head.repo.full_name %s and base.ref main", pull.Head, pull.Head.Repo, pull.Base.Ref, shaHead, contractRepo)
				}
				if pull.Merged || pull.MergedAt != nil || pull.MergeCommitSHA != nil || pull.UpdatedAt == nil {
					t.Errorf("the commit's pull request read merged %t, merged_at %v, merge_commit_sha %v and updated_at %v: want an open pull request's false, null and null, and an updated_at", pull.Merged, pull.MergedAt, pull.MergeCommitSHA, pull.UpdatedAt)
				}
			}},
		{id: "commit-pulls-merged", route: routeCommitPulls,
			seed: repos(contractRepo, installed(map[string]any{"pulls": map[string]any{"303": mergedPull}, "commit_pulls": map[string]any{shaMerge: []int{303}}})),
			call: get("/repos/acme/widgets/commits/" + shaMerge + "/pulls"),
			read: func(t *testing.T, r *readerRig) {
				pull := r.commitPull(t, shaMerge)
				if !pull.Merged || pull.MergedAt == nil || pull.MergeCommitSHA == nil || *pull.MergeCommitSHA != shaMerge || pull.Number != 303 {
					t.Errorf("the commit's pull request read number %d, merged %t, merged_at %v and merge_commit_sha %v: want 303, true, 2026-11-12T10:00:00Z and %s", pull.Number, pull.Merged, pull.MergedAt, pull.MergeCommitSHA, shaMerge)
				}
			}},
		{id: "compare-not-found", route: routeCompare, before: mintToken, seed: map[string]any{},
			call: get("/repos/acme/widgets/compare/main..." + shaHead + "?per_page=1&page=2"),
			read: func(t *testing.T, r *readerRig) {
				_, err := r.client.CommitOnBranch(testwait.Context(t), r.token(t), contractOwner, contractName, "main", shaHead)
				if !errors.Is(err, githubapp.ErrRepositoryUnreadable) {
					t.Fatalf("CommitOnBranch of a repository the fake does not hold: %v, want ErrRepositoryUnreadable, its reading of a 404", err)
				}
			}},
		{id: "compare-status", route: routeCompare,
			seed: repos(contractRepo, installed(map[string]any{"branch_commits": map[string]any{"main": []string{shaBase, shaHead}}})),
			call: get("/repos/acme/widgets/compare/main..." + shaHead + "?per_page=1&page=2"),
			read: func(t *testing.T, r *readerRig) {
				for _, c := range []struct {
					sha, status string
					on          bool
				}{{shaBase, "behind", true}, {shaHead, "identical", true}, {shaMerge, "diverged", false}} {
					on, err := r.client.CommitOnBranch(testwait.Context(t), r.token(t), contractOwner, contractName, "main", c.sha)
					if err != nil || on != c.on {
						t.Errorf("CommitOnBranch(main, %s) = %t, %v: want %t, its reading of the fake's status %s", c.sha, on, err, c.on, c.status)
					}
				}
			}},
		{id: "branch-ref-not-found", route: routeBranchRef, seed: repos(contractRepo, installed(nil)),
			call: get("/repos/acme/widgets/git/ref/heads/release"),
			read: func(t *testing.T, r *readerRig) {
				_, err := r.client.Branch(testwait.Context(t), r.token(t), contractOwner, contractName, "release")
				if !errors.Is(err, githubapp.ErrNoBranch) {
					t.Fatalf("Branch(release) of a repository that has only main: %v, want ErrNoBranch, its reading of a 404", err)
				}
			}},
		{id: "branch-ref", route: routeBranchRef,
			seed: repos(contractRepo, installed(map[string]any{"files": map[string]any{"overview.md": overviewFile}, "branches": []string{"main", "legion/ACME-1"}})),
			call: get("/repos/acme/widgets/git/ref/heads/" + url.PathEscape("legion/ACME-1")),
			read: func(t *testing.T, r *readerRig) {
				sha, err := r.client.Branch(testwait.Context(t), r.token(t), contractOwner, contractName, "legion/ACME-1")
				if err != nil || sha != overviewCommit {
					t.Fatalf("Branch(legion/ACME-1) = %q, %v: want %s, the object.sha of ref refs/heads/legion/ACME-1, the commit the seeded files derive", sha, err, overviewCommit)
				}
			}},
		{id: "commit-not-found", route: routeCommit, before: mintToken, seed: map[string]any{},
			call: call{method: http.MethodGet, path: "/repos/acme/widgets/commits/" + shaHead, accept: "application/vnd.github.sha"},
			read: func(t *testing.T, r *readerRig) {
				if _, err := r.client.HasCommit(testwait.Context(t), r.token(t), contractOwner, contractName, shaHead); !errors.Is(err, githubapp.ErrRepositoryUnreadable) {
					t.Errorf("HasCommit of a repository the fake does not hold: %v, want ErrRepositoryUnreadable, its reading of a 404", err)
				}
				if _, err := r.client.Ref(testwait.Context(t), r.token(t), contractOwner, contractName, "main"); !errors.Is(err, githubapp.ErrNoBranch) {
					t.Errorf("Ref(main) of a repository the fake does not hold: %v, want ErrNoBranch, its reading of a 404", err)
				}
			}},
		{id: "commit-unknown-sha", route: routeCommit, seed: repos(contractRepo, installed(nil)),
			call: call{method: http.MethodGet, path: "/repos/acme/widgets/commits/" + shaUnknown, accept: "application/vnd.github.sha"},
			read: func(t *testing.T, r *readerRig) {
				held, err := r.client.HasCommit(testwait.Context(t), r.token(t), contractOwner, contractName, shaUnknown)
				if err != nil || held {
					t.Fatalf("HasCommit(%s) = %t, %v: want false, no error, its reading of the 422 whose message is No commit found for SHA", shaUnknown, held, err)
				}
			}},
		{id: "commit-sha-media-type", route: routeCommit, seed: repos(contractRepo, withFiles()),
			call: call{method: http.MethodGet, path: "/repos/acme/widgets/commits/main", accept: "application/vnd.github.sha"},
			read: func(t *testing.T, r *readerRig) {
				sha, err := r.client.Ref(testwait.Context(t), r.token(t), contractOwner, contractName, "main")
				if err != nil || sha != overviewCommit {
					t.Fatalf("Ref(main) = %q, %v: want %s, the bare sha the fake answers as application/vnd.github.sha", sha, err, overviewCommit)
				}
				if held, err := r.client.HasCommit(testwait.Context(t), r.token(t), contractOwner, contractName, overviewCommit); err != nil || !held {
					t.Fatalf("HasCommit(%s) = %t, %v: want true, the commit the seeded files derive", overviewCommit, held, err)
				}
			}},
		{id: "commit", route: routeCommit, seed: repos(contractRepo, withFiles()),
			call: get("/repos/acme/widgets/commits/main"),
			read: func(t *testing.T, r *readerRig) {
				// No reader of Dispatch's decodes the JSON form (Ref and HasCommit ask for the sha
				// media type), so the row reads it through the client's own Read, as any read of
				// the App reads GitHub, and holds its sha to Ref's at the same ref.
				body, status, _, err := r.client.Read(testwait.Context(t), r.token(t), "/repos/acme/widgets/commits/main")
				var commit struct {
					SHA string `json:"sha"`
				}
				if err != nil || status != http.StatusOK || json.Unmarshal(body, &commit) != nil || commit.SHA != overviewCommit {
					t.Fatalf("the commit read %d %s (%v): want 200 with sha %s, the commit Ref reads at main", status, body, err, overviewCommit)
				}
			}},
		{id: "tree-not-found", route: routeTree, seed: repos(contractRepo, withFiles()),
			call: get("/repos/acme/widgets/git/trees/" + url.PathEscape(overviewCommit+":.dispatch/spec")),
			read: func(t *testing.T, r *readerRig) {
				listing, err := r.client.Dir(testwait.Context(t), r.token(t), contractOwner, contractName, overviewCommit, ".dispatch/spec", notes.IsNote)
				if err != nil || listing.SHA != "" || len(listing.Files) != 0 {
					t.Fatalf("Dir(.dispatch/spec) = %+v, %v: want an empty Dir, its reading of a 404", listing, err)
				}
			}},
		{id: "tree-empty", route: routeTree, seed: repos(contractRepo, installed(nil)),
			call: get("/repos/acme/widgets/git/trees/" + url.PathEscape(noFilesCommit+":.dispatch/architecture")),
			read: func(t *testing.T, r *readerRig) {
				listing, err := r.client.Dir(testwait.Context(t), r.token(t), contractOwner, contractName, noFilesCommit, ".dispatch/architecture", notes.IsNote)
				if err != nil || listing.SHA != "tree-"+noFilesCommit || len(listing.Files) != 0 {
					t.Fatalf("Dir(.dispatch/architecture) = %+v, %v: want the sha tree-%s and no files, from the fake's empty tree", listing, err, noFilesCommit)
				}
			}},
		{id: "tree", route: routeTree, seed: repos(contractRepo, withFiles()),
			call: get("/repos/acme/widgets/git/trees/" + url.PathEscape(overviewCommit+":.dispatch/architecture")),
			read: func(t *testing.T, r *readerRig) {
				listing := r.dir(t)
				want := []githubapp.DirFile{{Name: "overview.md", Path: ".dispatch/architecture/overview.md", SHA: "blob-overview.md", Size: int64(len(overviewFile))}}
				if listing.SHA != "tree-"+overviewCommit || !slices.Equal(listing.Files, want) {
					t.Fatalf("Dir(.dispatch/architecture) = %+v: want the sha tree-%s and the tree's one entry, %+v: its path, sha and size, a blob of mode 100644", listing, overviewCommit, want)
				}
			}},
		{id: "blob-not-found", route: routeBlob, seed: repos(contractRepo, withFiles()),
			call: get("/repos/acme/widgets/git/blobs/blob-missing.md"),
			read: func(t *testing.T, r *readerRig) {
				listing := githubapp.Dir{SHA: "tree-" + overviewCommit, Files: []githubapp.DirFile{{Name: "missing.md", Path: ".dispatch/architecture/missing.md", SHA: "blob-missing.md", Size: 1}}}
				_, err := r.client.DirFiles(testwait.Context(t), r.token(t), contractOwner, contractName, listing)
				if err == nil || !strings.Contains(err.Error(), "status 404") || !strings.Contains(err.Error(), "Not Found") {
					t.Fatalf("DirFiles of a blob the fake does not hold: %v, want its reading of a 404 naming the message Not Found", err)
				}
			}},
		{id: "blob", route: routeBlob, seed: repos(contractRepo, withFiles()),
			call: get("/repos/acme/widgets/git/blobs/blob-overview.md"),
			read: func(t *testing.T, r *readerRig) {
				files, err := r.client.DirFiles(testwait.Context(t), r.token(t), contractOwner, contractName, r.dir(t))
				if err != nil || string(files["overview.md"]) != overviewFile {
					t.Fatalf("DirFiles = %q, %v: want overview.md's seeded text, decoded from the blob's content in its encoding base64", files, err)
				}
			}},
		{id: "repository-unauthenticated", route: routeRepository, seed: repos(contractRepo, installed(nil)),
			call: call{method: http.MethodGet, path: "/repos/acme/widgets", anonymous: true},
			read: func(t *testing.T, r *readerRig) {
				_, err := r.client.DefaultBranch(testwait.Context(t), "a-token-the-fake-did-not-mint", contractOwner, contractName)
				requireRefusal(t, "DefaultBranch", err, http.StatusUnauthorized, "Requires authentication")
			}},
		{id: "repository-not-found", route: routeRepository, before: mintToken, seed: map[string]any{},
			call: get("/repos/acme/widgets"),
			read: func(t *testing.T, r *readerRig) {
				if _, err := r.client.DefaultBranch(testwait.Context(t), r.token(t), contractOwner, contractName); !errors.Is(err, githubapp.ErrRepositoryUnreadable) {
					t.Fatalf("DefaultBranch of a repository the fake does not hold: %v, want ErrRepositoryUnreadable, its reading of a 404", err)
				}
			}},
		{id: "repository", route: routeRepository, seed: repos(contractRepo, installed(map[string]any{"default_branch": "trunk"})),
			call: get("/repos/acme/widgets"),
			read: func(t *testing.T, r *readerRig) {
				branch, err := r.client.DefaultBranch(testwait.Context(t), r.token(t), contractOwner, contractName)
				if err != nil || branch != "trunk" {
					t.Errorf("DefaultBranch = %q, %v: want trunk, the default_branch the fake answers", branch, err)
				}
				source, err := r.client.CheckSource(testwait.Context(t), contractOwner, contractName)
				if err != nil || source.InstallationID != contractInstallation || source.AppSlug != fakeAppSlug {
					t.Errorf("CheckSource = %+v, %v: want installation %d of %s, the repository read answering 200 to the token it minted", source, err, contractInstallation, fakeAppSlug)
				}
			}},
	}
}

// TestDispatchsGitHubClientReadsEachAnswerOfTheFake holds each contract row of
// testdata/answer-inventory.tsv to the reader Dispatch reads it with: the row seeds a fake of its
// own, drives the reader, and fails naming the JSON member the reader read otherwise than the
// fake answered. A member the fake renames, or one Dispatch's reader renames, fails here.
func TestDispatchsGitHubClientReadsEachAnswerOfTheFake(t *testing.T) {
	t.Parallel()
	rows := contractRows()
	captures := contractCaptures(t)
	for _, row := range rows {
		if _, listed := captures[row.id]; !listed {
			t.Errorf("row %q is no contract row of testdata/answer-inventory.tsv", row.id)
		}
	}
	for id := range captures {
		if !slices.ContainsFunc(rows, func(row contractRow) bool { return row.id == id }) {
			t.Errorf("contract row %q of testdata/answer-inventory.tsv has no row here", id)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	for _, row := range rows {
		t.Run(row.id, func(t *testing.T) {
			t.Parallel()
			r := newReaderRig(t)
			if row.before != nil {
				row.before(t, r)
			}
			r.seed(t, row.seed)
			row.read(t, r)
		})
	}
}

// contractCaptures is the capture file of each contract row of testdata/answer-inventory.tsv, by
// the row's id.
func contractCaptures(t *testing.T) map[string]string {
	t.Helper()
	captures := map[string]string{}
	for _, row := range readAnswerInventory(t, "testdata/answer-inventory.tsv") {
		if row.kind == "contract" {
			captures[row.id] = row.capture
		}
	}
	return captures
}

// TestDispatchsAppClientReadsTheAppJWTAnswersOfTheFake holds the fake-only rows of the App's own
// routes, the ones GitHub answers only to the App's JWT, which this pod cannot sign (their shapes
// are GitHub's OpenAPI description's, fake_test.go), to githubapp.Client, which reads each.
func TestDispatchsAppClientReadsTheAppJWTAnswersOfTheFake(t *testing.T) {
	t.Parallel()
	t.Run("repo-installation-not-found", func(t *testing.T) {
		t.Parallel()
		r := newReaderRig(t)
		r.seed(t, map[string]any{"acme/missing": installed(map[string]any{"installation_missing": true})})
		for _, name := range []string{contractName, "missing"} {
			if installed, err := r.client.Installed(testwait.Context(t), contractOwner, name); err != nil || installed {
				t.Errorf("Installed(acme/%s) = %t, %v: want false, its reading of the fake's 404", name, installed, err)
			}
			if _, err := r.client.Installation(testwait.Context(t), contractOwner, name); !errors.Is(err, githubapp.ErrNoInstallation) {
				t.Errorf("Installation(acme/%s): %v, want ErrNoInstallation", name, err)
			}
		}
	})
	t.Run("repo-installation-full-permissions", func(t *testing.T) {
		t.Parallel()
		r := newReaderRig(t)
		r.seed(t, repos(contractRepo, installed(nil)))
		installation, err := r.client.DeliveryPermissions(testwait.Context(t), contractOwner, contractName)
		if err != nil || installation.ID != contractInstallation || installation.AppID != fakeAppID || installation.AppSlug != fakeAppSlug {
			t.Fatalf("DeliveryPermissions = %+v, %v: want id %d, app_id %d and app_slug %s", installation, err, contractInstallation, fakeAppID, fakeAppSlug)
		}
		if got := installation.Permissions; got.Contents != "read" || got.Actions != "read" || got.PullRequests != "read" {
			t.Fatalf("DeliveryPermissions read the permissions %+v: want contents, actions and pull_requests read", got)
		}
	})
	t.Run("repo-installation-partial-permissions", func(t *testing.T) {
		t.Parallel()
		r := newReaderRig(t)
		r.seed(t, repos(contractRepo, map[string]any{"contents": "read", "installation_id": contractInstallation}))
		if installation, err := r.client.Installation(testwait.Context(t), contractOwner, contractName); err != nil || installation.Permissions.Contents != "read" {
			t.Fatalf("Installation = %+v, %v: want permissions.contents read", installation, err)
		}
		if _, err := r.client.DeliveryPermissions(testwait.Context(t), contractOwner, contractName); !errors.Is(err, githubapp.ErrNoActionsRead) {
			t.Fatalf("DeliveryPermissions of an installation the fake names no actions permission of: %v, want ErrNoActionsRead", err)
		}
	})
	t.Run("installation-access-token", func(t *testing.T) {
		t.Parallel()
		r := newReaderRig(t)
		r.seed(t, repos(contractRepo, installed(nil)))
		if token := r.token(t); token != contractToken {
			t.Fatalf("RepositoryToken = %q: want %s, the token the fake mints for installation %d", token, contractToken, contractInstallation)
		}
	})
	t.Run("app-installations-empty", func(t *testing.T) {
		t.Parallel()
		r := newReaderRig(t)
		if installations := r.installations(t); len(installations) != 0 {
			t.Fatalf("ListInstallations = %+v: want none from the fake's []", installations)
		}
	})
	t.Run("app-installations-rows", func(t *testing.T) {
		t.Parallel()
		r := newReaderRig(t)
		r.seed(t, map[string]any{contractRepo: installed(nil), "acme/elsewhere": installedAs(691, nil)})
		installations := r.installations(t)
		if len(installations) != 2 {
			t.Fatalf("ListInstallations = %+v: want one item for each of installations 690 and 691", installations)
		}
		for _, installation := range installations {
			if installation.AccountLogin != installationAccount || installation.AppID != fakeAppID || installation.AppSlug != fakeAppSlug || installation.Permissions.Contents != "read" {
				t.Errorf("ListInstallations read %+v: want account.login %s, app_id %d, app_slug %s and permissions.contents read", installation, installationAccount, fakeAppID, fakeAppSlug)
			}
		}
	})
}

// TestTheGitHubFakeServesEveryHarnessRoute: each route the harness calls on the fake (plan.md, "The
// four lists": the GitHub fake's sixteen product routes, GET /healthz and the two control routes)
// answers anything but the fake's plain-text 404, and each product route is the route of a row of
// TestDispatchsGitHubClientReadsEachAnswerOfTheFake, so Dispatch's reader reads it. A route the
// fake lacks fails by name.
func TestTheGitHubFakeServesEveryHarnessRoute(t *testing.T) {
	t.Parallel()
	productRoutes := []string{
		routeRepoInstallation, routeAccessTokens, routeAppInstallations, routeInstallationRepositories, routeGraphQL,
		routeWorkflowRuns, routeActionsRuns, routePull, routeCheckRuns, routeCommitPulls, routeCompare, routeBranchRef,
		routeCommit, routeTree, routeBlob, routeRepository,
	}
	harnessRoutes := []struct {
		route string
		call  call
	}{
		{routeRepoInstallation, get("/repos/acme/widgets/installation")},
		{routeAccessTokens, call{method: http.MethodPost, path: "/app/installations/690/access_tokens", body: `{"permissions":{"contents":"read"}}`}},
		{routeAppInstallations, get("/app/installations?per_page=100&page=1")},
		{routeInstallationRepositories, get("/installation/repositories?per_page=100&page=1")},
		{routeGraphQL, searchCall},
		{routeWorkflowRuns, workflowRunsCall},
		{routeActionsRuns, get("/repos/acme/widgets/actions/runs?head_sha=" + shaHead)},
		{routePull, get("/repos/acme/widgets/pulls/301")},
		{routeCheckRuns, checkRunsCall(shaHead)},
		{routeCommitPulls, get("/repos/acme/widgets/commits/" + shaHead + "/pulls")},
		{routeCompare, get("/repos/acme/widgets/compare/main..." + shaHead + "?per_page=1&page=2")},
		{routeBranchRef, get("/repos/acme/widgets/git/ref/heads/main")},
		{routeCommit, call{method: http.MethodGet, path: "/repos/acme/widgets/commits/main", accept: "application/vnd.github.sha"}},
		{routeCommit, call{method: http.MethodGet, path: "/repos/acme/widgets/commits/" + shaUnknown, accept: "application/vnd.github.sha"}},
		{routeTree, get("/repos/acme/widgets/git/trees/" + url.PathEscape(overviewCommit+":.dispatch/architecture"))},
		{routeBlob, get("/repos/acme/widgets/git/blobs/blob-overview.md")},
		{routeRepository, get("/repos/acme/widgets")},
		{"GET /healthz", get("/healthz")},
		{routeGetRequests, get("/__fixture/requests")},
		// Last, since it replaces what the routes above read.
		{routePutRepos, call{method: http.MethodPut, path: "/__fixture/repos", body: `{}`}},
	}
	f := newFakeSide(t, FakeConfig{})
	f.seed(t, repos(contractRepo, installed(map[string]any{"files": map[string]any{"overview.md": overviewFile}, "pulls": map[string]any{"301": openPull}})))
	requested, read := map[string]bool{}, map[string]bool{}
	for _, route := range harnessRoutes {
		requested[route.route] = true
		if got := f.send(t, route.call); isCatchAll(got) {
			t.Errorf("the fake does not serve %s: %s %s answered %d %q", route.route, route.call.method, route.call.path, got.status, got.raw)
		}
	}
	for _, row := range contractRows() {
		read[row.route] = true
	}
	for _, route := range productRoutes {
		if !requested[route] {
			t.Errorf("no request of this test is of %s", route)
		}
		if !read[route] && !appJWTRoute(route) {
			t.Errorf("no row of TestDispatchsGitHubClientReadsEachAnswerOfTheFake reads %s through Dispatch's reader", route)
		}
	}
}

// appJWTRoute reports whether route is one of the App's own routes, whose rows are fake-only
// (TestDispatchsAppClientReadsTheAppJWTAnswersOfTheFake reads them).
func appJWTRoute(route string) bool {
	return route == routeRepoInstallation || route == routeAccessTokens || route == routeAppInstallations
}

// isCatchAll reports whether got is the fake's answer to a route it does not serve.
func isCatchAll(got answer) bool {
	return got.status == http.StatusNotFound && string(got.raw) == "not found" && strings.HasPrefix(got.contentType, "text/plain")
}

// readerRig is a fake of one row's own, served on a loopback listener of its own, and Dispatch's
// App client of it. Its server answers one route beside the fake's: GET
// /repos/{owner}/{repo}/pulls/{number}/commits, the first-commit read FetchPullRequest makes after
// its read of the pull request, which fake-github.ts never served, since no harness row reaches
// FetchPullRequest; it answers one commit, so the pull rows read the pull request through
// FetchPullRequest whole.
type readerRig struct {
	*fakeSide
	client *githubapp.Client
}

func newReaderRig(t *testing.T) *readerRig {
	t.Helper()
	fake := NewFake(FakeConfig{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if parts := strings.Split(r.URL.Path, "/"); r.Method == http.MethodGet && len(parts) == 7 && parts[1] == "repos" && parts[4] == "pulls" && parts[6] == "commits" {
			w.Header().Set("Content-Type", contentTypeJSON)
			_, _ = io.WriteString(w, `[{"sha":"`+shaBase+`","commit":{"author":{"date":"2026-11-01T00:00:00Z"}}}]`)
			return
		}
		fake.ServeHTTP(w, r)
	})
	side := serveFake(t, fake, handler)
	return &readerRig{fakeSide: side, client: newAppClient(t, side.url)}
}

// appKeyPEM is the PEM of the one App key every client of this test binary signs with, made by
// githubapptest.Key once: a key costs more to make than most rows take, and the fake checks no
// signature.
var appKeyPEM = struct {
	once sync.Once
	pem  string
}{}

func newAppClient(t *testing.T, base string) *githubapp.Client {
	t.Helper()
	appKeyPEM.once.Do(func() { _, appKeyPEM.pem = githubapptest.Key(t) })
	if appKeyPEM.pem == "" {
		t.Fatal("githubapptest.Key made no App key")
	}
	// A transport of the client's own, so no other test's server's Close, which closes
	// http.DefaultTransport's idle connections, breaks one of its requests.
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.githubtest-contract", PEM: appKeyPEM.pem}, base, githubapp.WithHTTPClient(&http.Client{Transport: transport}))
	if err != nil || client == nil {
		t.Fatalf("githubapp.New: %v", err)
	}
	return client
}

// mintToken is a row's before: the client mints contractRepo's installation token while the fake
// holds the repository, so the row's read of the repository the seed then drops is sent with it.
func mintToken(t *testing.T, r *readerRig) {
	t.Helper()
	r.seed(t, repos(contractRepo, installed(nil)))
	r.token(t)
}

// token is contractRepo's installation token, as Dispatch's readers mint it, cached by the client
// from its first mint.
func (r *readerRig) token(t *testing.T) string {
	t.Helper()
	token, err := r.client.RepositoryToken(testwait.Context(t), contractOwner, contractName)
	if err != nil {
		t.Fatalf("RepositoryToken(%s): %v", contractRepo, err)
	}
	return token
}

// installations is the App's installations, which the client keeps each one's grant of.
func (r *readerRig) installations(t *testing.T) []githubapp.Installation {
	t.Helper()
	installations, err := r.client.ListInstallations(testwait.Context(t))
	if err != nil {
		t.Fatalf("ListInstallations: %v", err)
	}
	return installations
}

// dir is the architecture directory at overviewCommit, as the architecture importer lists it.
func (r *readerRig) dir(t *testing.T) githubapp.Dir {
	t.Helper()
	listing, err := r.client.Dir(testwait.Context(t), r.token(t), contractOwner, contractName, overviewCommit, ".dispatch/architecture", notes.IsNote)
	if err != nil {
		t.Fatalf("Dir(.dispatch/architecture): %v", err)
	}
	return listing
}

// checkRun is the one check run CommitCheckRuns reads of shaHead, the object the results read and
// the CI reconcile take each member of by name (api's ciRunOf, contracts.GithubCIObservation).
func (r *readerRig) checkRun(t *testing.T) map[string]any {
	t.Helper()
	page, err := r.client.CommitCheckRuns(testwait.Context(t), r.token(t), contractOwner, contractName, shaHead, 1, "")
	if err != nil || len(page.Objects) != 1 {
		t.Fatalf("CommitCheckRuns = %+v, %v: want the one seeded run in check_runs", page, err)
	}
	return page.Objects[0]
}

// requireMember fails t unless the member of object at path (dotted) is want: a string, or nil
// for null.
func requireMember(t *testing.T, object map[string]any, path string, want any) {
	t.Helper()
	var value any = object
	for _, name := range strings.Split(path, ".") {
		inner, ok := value.(map[string]any)
		if !ok {
			t.Errorf("CommitCheckRuns read no object holding %s in %v", path, object)
			return
		}
		value = inner[name]
	}
	if value != want {
		t.Errorf("CommitCheckRuns read %s %#v: want %#v", path, value, want)
	}
}

// proxiedCheckRuns and proxiedWorkflowRuns are what the web app reads of GitHub's check-runs and
// workflow-runs answers through githubapi.ProxyREST, which trims each to the members the web app
// reads.
type proxiedCheckRuns struct {
	CheckRuns []proxiedCheckRun `json:"check_runs"`
}

type proxiedCheckRun struct {
	ID         int64   `json:"id"`
	Name       string  `json:"name"`
	Status     string  `json:"status"`
	Conclusion *string `json:"conclusion"`
	App        *struct {
		ID int64 `json:"id"`
	} `json:"app"`
	CheckSuite *struct {
		ID int64 `json:"id"`
	} `json:"check_suite"`
}

type proxiedWorkflowRuns struct {
	TotalCount   int `json:"total_count"`
	WorkflowRuns []struct {
		CheckSuiteID int64  `json:"check_suite_id"`
		Event        string `json:"event"`
		Name         string `json:"name"`
	} `json:"workflow_runs"`
}

// proxy is githubapi.ProxyREST's answer to the web app's GET of path, a GitHub API path with its
// query, read with the client's installation token.
func (r *readerRig) proxy(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	githubapi.ProxyREST(recorder, httptest.NewRequestWithContext(testwait.Context(t), http.MethodGet, githubapi.Prefix+path, nil), r.client)
	return recorder
}

// proxied decodes the proxy's 200 to the web app's GET of path into into.
func (r *readerRig) proxied(t *testing.T, path string, into any) {
	t.Helper()
	recorder := r.proxy(t, path)
	if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), into) != nil {
		t.Fatalf("the proxy answered %d %s to GET %s: want 200 with what the web app reads", recorder.Code, recorder.Body, path)
	}
}

// proxiedCheckRun is the one check run the proxy reads of shaHead.
func (r *readerRig) proxiedCheckRun(t *testing.T) proxiedCheckRun {
	t.Helper()
	var runs proxiedCheckRuns
	r.proxied(t, "repos/acme/widgets/commits/"+shaHead+"/check-runs", &runs)
	if len(runs.CheckRuns) != 1 {
		t.Fatalf("the proxy read check_runs %+v: want the one seeded run", runs.CheckRuns)
	}
	return runs.CheckRuns[0]
}

// requireProxiedRefusal fails t unless the proxy passed GitHub's refusal through: status, with the
// message GitHub writes.
func requireProxiedRefusal(t *testing.T, recorder *httptest.ResponseRecorder, status int, message string) {
	t.Helper()
	var refusal struct {
		Message string `json:"message"`
	}
	if recorder.Code != status || json.Unmarshal(recorder.Body.Bytes(), &refusal) != nil || refusal.Message != message {
		t.Fatalf("the proxy answered %d %s: want GitHub's %d passed through, its message %s", recorder.Code, recorder.Body, status, message)
	}
}

// requireRefusal fails t unless err is the reader's *githubapp.StatusError of status, whose
// message, read from the body's message member, is message.
func requireRefusal(t *testing.T, reader string, err error, status int, message string) {
	t.Helper()
	var refused *githubapp.StatusError
	if !errors.As(err, &refused) || refused.Status != status || refused.Message() != message {
		t.Fatalf("%s: %v, want its *StatusError of %d, the message %s", reader, err, status, message)
	}
}

// requireOpenOrMerged fails t unless PullRequestOpenOrMerged reads pull request number as open or
// merged, or as neither, as want says, from what (the members it read).
func requireOpenOrMerged(t *testing.T, r *readerRig, number int, want bool, what string) {
	t.Helper()
	got, err := delivery.PullRequestOpenOrMerged(testwait.Context(t), r.client, contractRepo, number)
	if err != nil || got != want {
		t.Errorf("PullRequestOpenOrMerged(%d) = %t, %v: want %t, from its %s", number, got, err, want, what)
	}
}

// pullRequestPayload is delivery's pullRequestPayload (internal/dispatch/delivery/github_prs.go),
// the one type both of delivery's readers of a pull request decode GitHub's answer into. The read
// of a commit's pull requests (fetchCommitPullPayloads) has no exported reader that runs without
// Dispatch's database (Attributor.ReadCommitPulls attributes each pull request it reads against
// it), so the commit-pulls rows read the answer through the client's own Read, classify it as that
// read does (githubapp.CheckRepositoryResponse, a 422 handled) and decode it into this copy,
// which TestTheCommitPullsRowsDecodeAsDeliveryDoes holds to delivery's own type, member by member.
type pullRequestPayload struct {
	Number  int    `json:"number"`
	Title   string `json:"title"`
	HTMLURL string `json:"html_url"`
	User    struct {
		Login string `json:"login"`
	} `json:"user"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Body           string     `json:"body"`
	State          string     `json:"state"`
	Merged         bool       `json:"merged"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      *time.Time `json:"updated_at"`
	MergedAt       *time.Time `json:"merged_at"`
	MergeCommitSHA *string    `json:"merge_commit_sha"`
	Additions      int        `json:"additions"`
	Deletions      int        `json:"deletions"`
	Locked         bool       `json:"locked"`
	Head           struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref  string `json:"ref"`
		Repo struct {
			Archived bool `json:"archived"`
		} `json:"repo"`
	} `json:"base"`
}

// commitPulls is the pull requests GitHub names for sha, read as delivery's
// fetchCommitPullPayloads reads them.
func (r *readerRig) commitPulls(t *testing.T, sha string) ([]pullRequestPayload, error) {
	t.Helper()
	path := "/repos/acme/widgets/commits/" + sha + "/pulls"
	body, status, header, err := r.client.Read(testwait.Context(t), r.token(t), path)
	if err != nil {
		return nil, err
	}
	if err := githubapp.CheckRepositoryResponse(status, header, body, contractRepo, path, http.StatusUnprocessableEntity); err != nil {
		return nil, err
	}
	var payloads []pullRequestPayload
	if err := json.Unmarshal(body, &payloads); err != nil {
		return nil, err
	}
	return payloads, nil
}

// commitPull is the one pull request GitHub names for sha.
func (r *readerRig) commitPull(t *testing.T, sha string) pullRequestPayload {
	t.Helper()
	pulls, err := r.commitPulls(t, sha)
	if err != nil || len(pulls) != 1 {
		t.Fatalf("the pull requests of %s = %+v, %v: want the one seeded pull request", sha, pulls, err)
	}
	return pulls[0]
}

// deliveryPullRequestPayload is where delivery declares the type pullRequestPayload copies.
const deliveryPullRequestPayload = "../dispatch/delivery/github_prs.go"

// TestTheCommitPullsRowsDecodeAsDeliveryDoes holds pullRequestPayload, the commit-pulls rows'
// decode, to delivery's own pullRequestPayload, read from its source: the same JSON members at
// every depth, each a list or not as delivery's is. A member delivery renames, adds or drops fails
// here naming it, so the rows keep reading what Dispatch reads.
func TestTheCommitPullsRowsDecodeAsDeliveryDoes(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), deliveryPullRequestPayload, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", deliveryPullRequestPayload, err)
	}
	structs := map[string]*ast.StructType{}
	for _, declaration := range file.Decls {
		general, ok := declaration.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range general.Specs {
			if typeSpec, ok := spec.(*ast.TypeSpec); ok {
				if structType, ok := typeSpec.Type.(*ast.StructType); ok {
					structs[typeSpec.Name.Name] = structType
				}
			}
		}
	}
	payload, ok := structs["pullRequestPayload"]
	if !ok {
		t.Fatalf("%s declares no struct pullRequestPayload", deliveryPullRequestPayload)
	}
	want := map[string]bool{}
	astMembers("", payload, structs, want)
	got := map[string]bool{}
	reflectMembers("", reflect.TypeFor[pullRequestPayload](), got)
	for member := range want {
		if !got[member] {
			t.Errorf("delivery's pullRequestPayload decodes %s, which the commit-pulls rows' copy does not", member)
		}
	}
	for member := range got {
		if !want[member] {
			t.Errorf("the commit-pulls rows' copy decodes %s, which delivery's pullRequestPayload does not", member)
		}
	}
}

// astMembers adds to members the JSON member path of each field of a struct the source declares,
// at every depth: a list's element after "[]", a struct type of the same file within its field.
func astMembers(prefix string, structType *ast.StructType, structs map[string]*ast.StructType, members map[string]bool) {
	for _, field := range structType.Fields.List {
		for _, name := range field.Names {
			member := name.Name
			if field.Tag != nil {
				tag, _ := strconv.Unquote(field.Tag.Value)
				if jsonName, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ","); jsonName != "" {
					member = jsonName
				}
			}
			path := prefix + member
			expression := field.Type
			for {
				switch inner := expression.(type) {
				case *ast.StarExpr:
					expression = inner.X
					continue
				case *ast.ArrayType:
					path += "[]"
					expression = inner.Elt
					continue
				}
				break
			}
			members[path] = true
			switch inner := expression.(type) {
			case *ast.StructType:
				astMembers(path+".", inner, structs, members)
			case *ast.Ident:
				if declared, ok := structs[inner.Name]; ok {
					astMembers(path+".", declared, structs, members)
				}
			}
		}
	}
}

// reflectMembers is astMembers of a Go type: time.Time is a member of its own, as the JSON
// string it decodes.
func reflectMembers(prefix string, structType reflect.Type, members map[string]bool) {
	for i := range structType.NumField() {
		field := structType.Field(i)
		member := field.Name
		if jsonName, _, _ := strings.Cut(field.Tag.Get("json"), ","); jsonName != "" {
			member = jsonName
		}
		path := prefix + member
		fieldType := field.Type
		for fieldType.Kind() == reflect.Pointer || fieldType.Kind() == reflect.Slice {
			if fieldType.Kind() == reflect.Slice {
				path += "[]"
			}
			fieldType = fieldType.Elem()
		}
		members[path] = true
		if fieldType.Kind() == reflect.Struct && fieldType != reflect.TypeFor[time.Time]() {
			reflectMembers(path+".", fieldType, members)
		}
	}
}

// fakeSide is a fake of the test's own, served on a loopback listener of its own
// (testport.ListenLoopback) until the test ends, with a client of its own.
type fakeSide struct {
	fake   *Fake
	url    string
	client *http.Client
}

func newFakeSide(t *testing.T, config FakeConfig) *fakeSide {
	t.Helper()
	fake := NewFake(config)
	return serveFake(t, fake, fake)
}

// serveFake serves handler, which answers through fake, until the test ends: fake's Close comes
// first, releasing every read it holds, so the server's Close, which waits for every request it
// took, returns.
func serveFake(t *testing.T, fake *Fake, handler http.Handler) *fakeSide {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the fake GitHub: %v", err)
	}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: handler}}
	server.Start()
	t.Cleanup(server.Close)
	t.Cleanup(fake.Close)
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return &fakeSide{fake: fake, url: server.URL, client: &http.Client{Transport: transport}}
}

// answer is one answer of the fake: its status, its Content-Type, its body as sent, and that
// body decoded (nil when it is no JSON).
type answer struct {
	status      int
	contentType string
	raw         []byte
	body        any
	isJSON      bool
}

// send sends c to the fake over HTTP, with the installation token the fake mints for
// contractInstallation unless c is anonymous.
func (f *fakeSide) send(t *testing.T, c call) answer {
	t.Helper()
	var body io.Reader
	if c.body != "" {
		body = strings.NewReader(c.body)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), c.method, f.url+c.path, body)
	if err != nil {
		t.Fatal(err)
	}
	if !c.anonymous {
		request.Header.Set("Authorization", "Bearer "+contractToken)
	}
	if c.accept != "" {
		request.Header.Set("Accept", c.accept)
	}
	if c.body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := f.client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", c.method, c.path, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer of %s %s: %v", c.method, c.path, err)
	}
	got := answer{status: response.StatusCode, contentType: response.Header.Get("Content-Type"), raw: raw}
	got.isJSON = json.Unmarshal(raw, &got.body) == nil
	return got
}

// seed puts seed to PUT /__fixture/repos, replacing the fake's repositories, and fails t unless
// the fake takes it.
func (f *fakeSide) seed(t *testing.T, seed any) {
	t.Helper()
	encoded, err := json.Marshal(seed)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.send(t, call{method: http.MethodPut, path: "/__fixture/repos", body: string(encoded)}); got.status != http.StatusOK {
		t.Fatalf("seed %s: the fake answered %d %s", encoded, got.status, got.raw)
	}
}
