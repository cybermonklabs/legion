//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestACloseLearnsAMissingDefaultBranch(t *testing.T) {
	t.Parallel()
	checkCloseLearnsDefaultBranch(t, false)
}

func TestACloseRetriesAnUnreadDefaultBranch(t *testing.T) {
	t.Parallel()
	checkCloseLearnsDefaultBranch(t, true)
}

func checkCloseLearnsDefaultBranch(t *testing.T, unread bool) {
	t.Helper()
	const repo, merge = apitest.CloseCheckRepo, apitest.HeadCommit
	options, github, _ := closeDefaultBranchGitHub(t, "")
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "CLOSE", repo, "After-merge pass without a recorded default branch").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k9", `when="after_merge"`))
	apitest.WriteKnownMergeOnBase(t, database, repo, 12, merge, issue, "main", merge)
	apitest.WriteResultsBranchMembership(t, database, repo, "main", merge, []string{merge}, nil)
	apitest.SeedExec(t, database, "record the merge on the branch for ordinary close", `
		insert into branch_commits (repo, branch, sha, on_branch, checked_at)
		values ($1, 'main', $2, true, now())`, repo, merge)
	writer, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	testserver.RecordAfterMerge(t, writer, issue, "k9", "tester", "pass", merge)
	apitest.SeedExec(t, database, "remove the default branch learned during setup", `
		delete from repository_default_branches where repo = $1`, repo)
	if unread {
		fact := delivery.MissingFact{Kind: delivery.FactDefaultBranch, Repo: repo}
		if err := delivery.StoreUnread(t.Context(), database.Pool, fact, delivery.UnreadReadFailed, "writer", fmt.Errorf("GitHub was unavailable")); err != nil {
			t.Fatalf("store an earlier default branch read failure: %v", err)
		}
	}
	before := len(github.Requests())
	for _, path := range []string{"/api/v1/issues/" + issue + "/results", "/api/v2/issues/" + issue + "/checks"} {
		apitest.RequireTaken(t, "read "+path, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), http.StatusOK)
	}
	if sent := github.Requests()[before:]; len(sent) != 0 {
		t.Fatalf("results reads with no default branch sent GitHub requests %v, want zero", sent)
	}
	fact, held, err := delivery.StoredDefaultBranch(t.Context(), database.Pool, repo)
	if err != nil || held != unread || fact.Branch != "" || unread && fact.Unread.Reason != delivery.UnreadReadFailed {
		t.Fatalf("before close, the default branch is %+v, held = %t, error = %v, want held = %t with no branch", fact, held, err, unread)
	}
	var attempts atomic.Int32
	*api.ServerResultsPrefetchedForTest(served) = func() { attempts.Add(1) }

	before = len(github.Requests())
	apitest.RequireTaken(t, "close learns the default branch", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	requireCloseDefaultBranchRead(t, github, before, "close learns the default branch")
	if got := attempts.Load(); got != 1 {
		t.Errorf("close read the checks %d times, want one", got)
	}
	apitest.CloseCheckStatus(t, database, issue, "done", true)
}

func TestACloseUsesTheStoredDefaultBranchAfterARename(t *testing.T) {
	t.Parallel()
	const repo, merge = apitest.CloseCheckRepo, apitest.HeadCommit
	options, github, rename := closeDefaultBranchGitHub(t, "trunk")
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "CLOSE", repo, "After-merge pass on the renamed default branch").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k9", `when="after_merge"`))
	apitest.WriteKnownMergeOnBase(t, database, repo, 12, merge, issue, "trunk", merge)
	apitest.WriteResultsBranchMembership(t, database, repo, "trunk", merge, []string{merge}, nil)
	apitest.SeedExec(t, database, "record the merge on the branch for ordinary close", `
		insert into branch_commits (repo, branch, sha, on_branch, checked_at)
		values ($1, 'trunk', $2, true, now())`, repo, merge)
	writer, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	testserver.RecordAfterMerge(t, writer, issue, "k9", "tester", "pass", merge)

	cacheTime := time.Now()
	*api.ServerResultsClockForTest(served) = func() time.Time { return cacheTime }
	ctx := t.Context()
	before := len(github.Requests())
	if branch, read := served.Branches.DefaultBranchOf(ctx, deps.ResultsGitHubForAPI(), nil, repo, cacheTime); branch != "main" || read != delivery.RepositoryReadable {
		t.Fatalf("warm close's branch cache: got %q (%v), want readable main", branch, read)
	}
	requireCloseDefaultBranchRead(t, github, before, "warm the close cache")

	apitest.SeedExec(t, database, "make the stored default branch due for refresh", `
		update repository_default_branches set read_at = statement_timestamp() - interval '2 hours' where repo = $1`, repo)
	rename()
	before = len(github.Requests())
	if err := delivery.RefreshRepositoryBranches(ctx, database.Pool, deps.Events, deps.GitHub); err != nil {
		t.Fatalf("refresh the renamed default branch: %v", err)
	}
	requireCloseDefaultBranchRead(t, github, before, "refresh the renamed default branch")
	if fact, held, err := delivery.StoredDefaultBranch(ctx, database.Pool, repo); err != nil || !held || fact.Branch != "trunk" {
		t.Fatalf("default branch after refresh = %+v, held = %t, error = %v, want trunk", fact, held, err)
	}
	if branch, read := served.Branches.CachedDefaultBranch(repo); branch != "main" || read != delivery.RepositoryReadable {
		t.Fatalf("close cache after refresh = %q (%v), want readable main", branch, read)
	}

	before = len(github.Requests())
	answer := closeCheckPatch(t, handler, issue, "done")
	if sent := github.Requests()[before:]; len(sent) != 0 {
		t.Errorf("close with a stored default branch sent GitHub requests %v, want zero", sent)
	}
	apitest.RequireTaken(t, "close using stored default branch trunk", answer, http.StatusOK)
	apitest.CloseCheckStatus(t, database, issue, "done", true)
}

func TestACloseHonorsADefaultBranchRefreshRefusal(t *testing.T) {
	t.Parallel()
	const repo, merge = apitest.CloseCheckRepo, apitest.HeadCommit
	options, github, refuse := closeDefaultBranchGitHub(t, "")
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "CLOSE", repo, "Repository default branch refresh refused").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k9", `when="after_merge"`))
	apitest.WriteKnownMergeOnBase(t, database, repo, 12, merge, issue, "main", merge)
	writer, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	testserver.RecordAfterMerge(t, writer, issue, "k9", "tester", "pass", merge)
	apitest.SeedExec(t, database, "leave the repository without a known default branch", `
		delete from repository_default_branches where repo = $1`, repo)

	refuse()
	ctx := t.Context()
	before := len(github.Requests())
	if err := delivery.RefreshRepositoryBranches(ctx, database.Pool, deps.Events, deps.GitHub); err != nil {
		t.Fatalf("refresh the refused default branch: %v", err)
	}
	requireCloseDefaultBranchRead(t, github, before, "refresh the refused default branch")
	const cause = "GitHub refused the repository metadata read: 404 Not Found"
	if err := delivery.RecordRepositoryRefused(ctx, database.Pool, repo, cause, "repository_read"); err != nil {
		t.Fatalf("record the repository refusal: %v", err)
	}
	if fact, held, err := delivery.StoredDefaultBranch(ctx, database.Pool, repo); err != nil || !held || fact.Branch != "" || fact.RefusedCause != cause {
		t.Fatalf("default branch after refusal = %+v, held = %t, error = %v, want the refusal without a branch", fact, held, err)
	}
	var retryAt time.Time
	if err := database.Pool.QueryRow(ctx, `select retry_at from repository_default_branch_read_retries
		where repo = $1 and retry_at > statement_timestamp()`, repo).Scan(&retryAt); err != nil {
		t.Fatalf("read the future retry time after the refused refresh: %v", err)
	}

	var attempts atomic.Int32
	*api.ServerResultsPrefetchedForTest(served) = func() { attempts.Add(1) }
	for range 2 {
		before = len(github.Requests())
		attempts.Store(0)
		answer := closeCheckPatch(t, handler, issue, "done")
		if sent := github.Requests()[before:]; len(sent) != 0 {
			t.Errorf("close during default-branch backoff sent GitHub requests %v, want zero", sent)
		}
		if got := attempts.Load(); got != 1 {
			t.Errorf("close during default-branch backoff read the checks %d times, want one", got)
		}
		apitest.CloseCheckRefusal(t, answer, http.StatusServiceUnavailable, apitest.CloseCheckUnreadable, "k9 (unknown, read_failed)")
	}
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
	if got := apitest.CountRows(t, database, `select count(*) from repository_default_branch_read_retries
		where repo = $1 and retry_at = $2`, repo, retryAt); got != 1 {
		t.Errorf("the refused closes left %d retries at the original retry time, want one", got)
	}
}

func closeDefaultBranchGitHub(t *testing.T, replacement string) (testserver.TestServerOptions, *githubtest.Counter, func()) {
	t.Helper()
	const repo = apitest.CloseCheckRepo
	var changed atomic.Bool
	options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		apitest.GitHubRoute{Pattern: "GET /repos/" + repo, Handler: func(w http.ResponseWriter, _ *http.Request) {
			branch := "main"
			if changed.Load() {
				branch = replacement
			}
			if branch == "" {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"Not Found"}`)
				return
			}
			fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":%q}`, apitest.TestRepositoryIDOf(repo), repo, branch)
		}})
	return options, github, func() { changed.Store(true) }
}

func requireCloseDefaultBranchRead(t *testing.T, github *githubtest.Counter, before int, what string) {
	t.Helper()
	sent := github.Requests()[before:]
	path := "/repos/" + apitest.CloseCheckRepo
	reads := 0
	for _, request := range sent {
		if request.Method == http.MethodGet && request.Path == path {
			reads++
		}
	}
	if reads != 1 {
		t.Fatalf("%s sent %d GET %s requests, want one (all sends: %v)", what, reads, path, sent)
	}
}
