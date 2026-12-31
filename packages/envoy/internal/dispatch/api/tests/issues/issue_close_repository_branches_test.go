//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestVerifiedCloseUsesDiscoveredRepositoryBranches(t *testing.T) {
	t.Parallel()
	contract, route := testserver.NewTourContract(t), testserver.TableRoute(t, "POST /api/v2/issues/{key}/close")
	for _, tc := range []struct {
		name, projectRepo, issueRepo, mergeRepo string
		status                                  int
		mergeFirst, window, results, changes    bool
	}{
		{name: "new project", projectRepo: "acme/project", mergeRepo: "acme/project", status: http.StatusOK},
		{name: "issue override", projectRepo: "acme/project", issueRepo: "acme/override", mergeRepo: "acme/override", status: http.StatusOK},
		{name: "attributed pull request", mergeRepo: "acme/attributed", status: http.StatusOK, mergeFirst: true},
		{name: "first read after merge", projectRepo: "acme/project", mergeRepo: "acme/project", status: http.StatusOK, mergeFirst: true},
		{name: "results writer reads the branch", projectRepo: "acme/project", mergeRepo: "acme/project", status: http.StatusOK, mergeFirst: true, results: true},
		{name: "default branch changes twice", projectRepo: "acme/project", mergeRepo: "acme/project", status: http.StatusOK, changes: true},
		{name: "not found", projectRepo: "acme/project", mergeRepo: "acme/project", status: http.StatusNotFound, mergeFirst: true},
		{name: "forbidden", projectRepo: "acme/project", mergeRepo: "acme/project", status: http.StatusForbidden, mergeFirst: true},
		{name: "merge window fallback", projectRepo: "acme/window", mergeRepo: "acme/window", status: http.StatusNotFound, window: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var reads atomic.Int32
			var alternateBranch atomic.Bool
			var discoveryReady atomic.Bool
			repositoryID, pullID := apitest.TestPullIDs(tc.mergeRepo, 71)
			options := testserver.ResultsGitHubOptions(t, map[string]bool{tc.projectRepo: true, tc.mergeRepo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "behind" },
				apitest.GitHubRoute{Pattern: "GET /repos/" + tc.mergeRepo, Handler: func(w http.ResponseWriter, _ *http.Request) {
					reads.Add(1)
					if tc.status == http.StatusOK && tc.projectRepo == tc.mergeRepo && !discoveryReady.Load() {
						w.WriteHeader(http.StatusServiceUnavailable)
						fmt.Fprint(w, `{"message":"repository metadata temporarily unavailable"}`)
						return
					}
					if tc.status != http.StatusOK {
						w.WriteHeader(tc.status)
						fmt.Fprintf(w, `{"message":%q}`, http.StatusText(tc.status))
						return
					}
					branch := "main"
					if alternateBranch.Load() {
						branch = "trunk"
					}
					fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":%q}`, repositoryID, tc.mergeRepo, branch)
				}})
			options.MergeWindowRepos = []string{"acme/window"}
			handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
			const project = "REPO"
			const title = "Verify a merge into a repository's default branch"
			var issue string
			if tc.projectRepo == "" {
				issue = testserver.CreateTestIssue(t, handler, project, title)
			} else {
				issue = testserver.IssueInRepository(t, handler, project, tc.projectRepo, title).Key
			}
			if tc.issueRepo != "" {
				response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
					map[string]any{"project": project, "title": "Deliver the repository override", "spec": "Override the repository\n", "repo": tc.issueRepo}, "alice")
				issue = apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "create an issue naming its own repository", response, http.StatusCreated)).Key
			}
			rig := testserver.CloseRig{RouteTour: &testserver.RouteTour{Handler: handler, Database: database, Served: served}, Project: project, Issue: issue}
			if tc.status == http.StatusOK && tc.projectRepo == tc.mergeRepo && reads.Load() == 0 {
				t.Fatal("setting the project's default repository did not try the GitHub read")
			}
			requestClose := func() *httptest.ResponseRecorder {
				t.Helper()
				response := rig.Close(t, testserver.TourPerson("alice"), uuid.NewString(), rig.Revision(t))
				contract.HoldStatusOrDefault(t, route, response)
				return response
			}
			if tc.window {
				apitest.SeedExec(t, database, "the merge window's existing default branch record",
					`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					values ($1, 'main', 'base', '{}', now())`, tc.mergeRepo)
			}
			write := func() {
				t.Helper()
				if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, api.ServerDepsForTest(served).Events, delivery.PullRequestHead{
					Repo: tc.mergeRepo, Number: 71, HeadSHA: apitest.HeadCommit, HeadRef: "legion/work", BaseRef: "main",
					PullRepositoryID: repositoryID, PullRequestID: pullID,
					State: "merged", MergeCommitSHA: apitest.MergeCommit, IssueKey: &rig.Issue, AttributionComplete: true,
					AttributionSource: "title", URL: "https://github.com/" + tc.mergeRepo + "/pull/71",
				}); err != nil {
					t.Fatalf("record the attributed merge: %v", err)
				}
			}
			wantFinalized := func(want ...bool) {
				t.Helper()
				rows, err := database.Pool.Query(t.Context(), `select payload from events where issue_key = $1 and type = $2 order by seq`, rig.Issue, delivery.FinalizedEventType)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				var got []bool
				for rows.Next() {
					var p model.PullRequestFinalizedEventPayload
					if err := rows.Scan(&p); err != nil {
						t.Fatal(err)
					}
					if p.Repository != tc.mergeRepo || p.Number != 71 || p.Head != apitest.HeadCommit || p.Merge != apitest.MergeCommit || p.State != "merged" || p.Base != "main" {
						t.Errorf("finalized payload = %+v, want the attributed merge", p)
					}
					got = append(got, p.Protected)
				}
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(got, want) {
					t.Errorf("finalized protected values = %v, want %v", got, want)
				}
				t.Logf("%s finalized protected values = %v", tc.mergeRepo, got)
			}
			var resultsIssue string
			if tc.results {
				response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
					map[string]any{"project": project, "title": "Read the standing checks", "spec": "Read the checks\n"}, "alice")
				resultsIssue = apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "create the issue whose results read GitHub", response, http.StatusCreated)).Key
				apitest.UploadDocument(t, handler, "/api/v1/issues/"+resultsIssue, "verification.md", apitest.ParityDefaultBranchCheck)
			}
			pass := func() {
				t.Helper()
				if tc.results {
					apitest.ReadResults(t, handler, resultsIssue)
					return
				}
				if err := delivery.RefreshRepositoryBranches(t.Context(), database.Pool, api.ServerDepsForTest(served).Events, api.ServerDepsForTest(served).GitHub); err != nil {
					t.Fatalf("refresh repository default branches: %v", err)
				}
			}
			if tc.mergeFirst {
				write()
				wantFinalized(false)
			}
			discoveryReady.Store(true)
			before := reads.Load()
			pass()
			if !tc.window && reads.Load() == before {
				t.Errorf("the pass did not read %s from GitHub", tc.mergeRepo)
			}
			if !tc.mergeFirst {
				write()
			}
			want := []bool{tc.status == http.StatusOK || tc.window}
			if tc.mergeFirst && tc.status == http.StatusOK {
				want = []bool{false, true}
			}
			wantFinalized(want...)
			pass()
			wantFinalized(want...)
			if tc.status != http.StatusOK {
				var recorded bool
				err := database.Pool.QueryRow(t.Context(), `select exists (
					select from repository_default_branches where repo = $1)`, tc.mergeRepo).Scan(&recorded)
				if err != nil || recorded {
					t.Fatalf("GitHub HTTP %d left default branch record=%t, error=%v", tc.status, recorded, err)
				}
			}
			if tc.changes {
				ageBranch := func() {
					t.Helper()
					apitest.SeedExec(t, database, "age the default branch past the refresh interval",
						`update repository_default_branches set read_at = now() - interval '25 hours' where repo = $1`, tc.mergeRepo)
				}
				alternateBranch.Store(true)
				ageBranch()
				pass()
				wantFinalized(true, false)
				testserver.WantCloseRefused(t, requestClose(), apicode.CloseDeliveryMissing, tc.mergeRepo+"#71")
				pass()
				wantFinalized(true, false)
				alternateBranch.Store(false)
				ageBranch()
				pass()
				wantFinalized(true, false, true)
				pass()
				wantFinalized(true, false, true)
			}
			response := requestClose()
			if tc.status == http.StatusOK || tc.window {
				testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
			} else {
				testserver.WantCloseRefused(t, response, apicode.CloseDeliveryMissing, "no default branch is recorded for "+tc.mergeRepo)
			}
			t.Logf("%s verified close answered HTTP %d", tc.mergeRepo, response.Code)
		})
	}
}

// The sequence of a default branch that changes while Dispatch's record of it is hours old, in a
// repository without a merge window and without a workflow run on its new branch: Dispatch reads
// main, the repository's default branch becomes trunk, and three hours later the issue's pull request
// merges into main. The merge owes the repository a read, and the close waits until the branch is
// read. Where the read learns trunk, the merge did not reach the default branch and the close stays
// refused; where it answers main again, the close goes through.
func TestACloseWaitsForTheBranchReadThatAMergeIntoTheRecordedBranchOwes(t *testing.T) {
	t.Parallel()
	contract, route := testserver.NewTourContract(t), testserver.TableRoute(t, "POST /api/v2/issues/{key}/close")
	for _, tc := range []struct {
		name, branch string
		closes       bool
	}{
		{name: "the default branch changed", branch: "trunk"},
		{name: "the default branch stayed", branch: "main", closes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const repo, project = "acme/project", "REPO"
			var reads atomic.Int32
			var answered atomic.Value
			answered.Store("main")
			repositoryID, pullID := apitest.TestPullIDs(repo, 71)
			options := testserver.ResultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "behind" },
				apitest.GitHubRoute{Pattern: "GET /repos/" + repo, Handler: func(w http.ResponseWriter, _ *http.Request) {
					reads.Add(1)
					fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":%q}`, repositoryID, repo, answered.Load())
				}})
			handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
			issue := testserver.IssueInRepository(t, handler, project, repo, "Verify a merge into a repository's default branch").Key
			rig := testserver.CloseRig{RouteTour: &testserver.RouteTour{Handler: handler, Database: database, Served: served}, Project: project, Issue: issue}
			if reads.Load() == 0 {
				t.Fatal("setting the project's default repository did not read it from GitHub")
			}
			requestClose := func() *httptest.ResponseRecorder {
				t.Helper()
				response := rig.Close(t, testserver.TourPerson("alice"), uuid.NewString(), rig.Revision(t))
				contract.HoldStatusOrDefault(t, route, response)
				return response
			}
			apitest.SeedExec(t, database, "the default branch read three hours before the merge",
				`update repository_default_branches set read_at = now() - interval '3 hours' where repo = $1`, repo)
			answered.Store(tc.branch)
			merged := time.Now()
			if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, api.ServerDepsForTest(served).Events, delivery.PullRequestHead{
				Repo: repo, Number: 71, HeadSHA: apitest.HeadCommit, HeadRef: "legion/work", BaseRef: "main",
				PullRepositoryID: repositoryID, PullRequestID: pullID, State: "merged", MergeCommitSHA: apitest.MergeCommit, MergedAt: &merged,
				IssueKey: &rig.Issue, AttributionComplete: true, AttributionSource: "title", URL: "https://github.com/" + repo + "/pull/71",
			}); err != nil {
				t.Fatalf("record the attributed merge into main: %v", err)
			}
			before := reads.Load()
			testserver.WantCloseRefused(t, requestClose(), apicode.CloseDeliveryMissing, repo+"#71", "reads their repositories' default branches again")
			if err := delivery.RefreshRepositoryBranches(t.Context(), database.Pool, api.ServerDepsForTest(served).Events, api.ServerDepsForTest(served).GitHub); err != nil {
				t.Fatalf("refresh repository default branches: %v", err)
			}
			if got := reads.Load() - before; got != 1 {
				t.Fatalf("the pass after the merge read %s %d times, want once", repo, got)
			}
			response := requestClose()
			if tc.closes {
				testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
			} else {
				testserver.WantCloseRefused(t, response, apicode.CloseDeliveryMissing, repo+"#71", "have no recorded merge commit into their repositories' default branches")
			}
		})
	}
}
