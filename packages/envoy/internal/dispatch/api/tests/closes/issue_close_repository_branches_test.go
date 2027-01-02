//go:build testhooks

package closes_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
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

type branchAnswer struct {
	status int
	branch string
}

type branchWaitRig struct {
	testserver.CloseRig
	repo         string
	repositoryID int64
	reads        atomic.Int32
	secondReads  atomic.Int32
	answer       atomic.Value
	contract     *testserver.TourContract
	route        core.ApiRouteForTest
}

const secondRepo = "acme/second"

func newBranchWaitRig(t *testing.T, window bool) *branchWaitRig {
	t.Helper()
	r := &branchWaitRig{repo: "acme/project", contract: testserver.NewTourContract(t), route: testserver.TableRoute(t, "POST /api/v2/issues/{key}/close")}
	r.repositoryID, _ = apitest.TestPullIDs(r.repo, 0)
	secondID, _ := apitest.TestPullIDs(secondRepo, 0)
	r.answering(http.StatusOK, "main")
	options := testserver.ResultsGitHubOptions(t, map[string]bool{r.repo: true, secondRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "behind" },
		apitest.GitHubRoute{Pattern: "GET /repos/" + r.repo, Handler: func(w http.ResponseWriter, _ *http.Request) {
			r.reads.Add(1)
			answer := r.answer.Load().(branchAnswer)
			if answer.status != http.StatusOK {
				w.WriteHeader(answer.status)
				fmt.Fprintf(w, `{"message":%q}`, http.StatusText(answer.status))
				return
			}
			fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":%q}`, r.repositoryID, r.repo, answer.branch)
		}},
		apitest.GitHubRoute{Pattern: "GET /repos/" + secondRepo, Handler: func(w http.ResponseWriter, _ *http.Request) {
			r.secondReads.Add(1)
			fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, secondID, secondRepo)
		}})
	if window {
		options.MergeWindowRepos = []string{r.repo}
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "REPO", r.repo, "Verify a merge into a repository's default branch").Key
	r.CloseRig = testserver.CloseRig{RouteTour: &testserver.RouteTour{Handler: handler, Database: database, Served: served}, Project: "REPO", Issue: issue}
	if r.reads.Load() == 0 {
		t.Fatal("setting the project's default repository did not read it from GitHub")
	}
	r.readAgo(t, 3*time.Hour)
	return r
}

func (r *branchWaitRig) answering(status int, branch string) {
	r.answer.Store(branchAnswer{status: status, branch: branch})
}

func (r *branchWaitRig) readAgo(t *testing.T, ago time.Duration) {
	t.Helper()
	apitest.SeedExec(t, r.Database, "the last read of the default branch",
		`update repository_default_branches set read_at = now() - $2::interval where repo = $1`, r.repo, ago)
}

func (r *branchWaitRig) retryAgo(t *testing.T, ago time.Duration) {
	t.Helper()
	apitest.SeedExec(t, r.Database, "the retry of the failed read",
		`update repository_default_branch_read_retries set retry_at = now() - $2::interval where repo = $1`, r.repo, ago)
}

func (r *branchWaitRig) merge(t *testing.T, number int, ago time.Duration, head, merge, issue string) {
	t.Helper()
	r.mergeIn(t, r.repo, number, ago, head, merge, issue)
}

func (r *branchWaitRig) mergeIn(t *testing.T, repo string, number int, ago time.Duration, head, merge, issue string) {
	t.Helper()
	at := time.Now().Add(-ago)
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	pull := delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: head, HeadRef: fmt.Sprintf("legion/work-%d", number), BaseRef: "main",
		PullRepositoryID: repositoryID, PullRequestID: pullID, State: "merged", MergeCommitSHA: merge, MergedAt: &at, EventAt: &at,
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number),
	}
	if issue != "" {
		pull.IssueKey, pull.AttributionComplete, pull.AttributionSource = &issue, true, "title"
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), r.Database.Pool, api.ServerDepsForTest(r.Served).Events, pull); err != nil {
		t.Fatalf("record the merge of %s#%d: %v", repo, number, err)
	}
}

func (r *branchWaitRig) close(t *testing.T, request string) *httptest.ResponseRecorder {
	t.Helper()
	response := r.Close(t, testserver.TourPerson("alice"), request, r.Revision(t))
	r.contract.HoldStatusOrDefault(t, r.route, response)
	return response
}

func (r *branchWaitRig) closeReading(t *testing.T, reads int32) *httptest.ResponseRecorder {
	t.Helper()
	before := r.reads.Load()
	response := r.close(t, uuid.NewString())
	if got := r.reads.Load() - before; got != reads {
		t.Fatalf("the close read %s %d times, want %d: %d %s", r.repo, got, reads, response.Code, response.Body.String())
	}
	return response
}

const otherHead, otherMerge = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"

// The sequence of a default branch that changes while Dispatch's record of it is hours old, in a
// repository without a merge window and without a workflow run on its new branch: Dispatch reads
// main, the repository's default branch becomes trunk, and three hours later the issue's pull request
// merges into main. The merge waits for a read of the branch, and the first close makes it. Where the
// read learns trunk, the merge did not reach the default branch, and the close at the revision the
// branch's correction moves is refused for its delivery; where it answers main again, the first close
// goes through.
func TestTheFirstCloseReadsTheBranchThatAMergeIntoTheRecordedBranchWaitsFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, branch string
		closes       bool
	}{
		{name: "the default branch changed", branch: "trunk"},
		{name: "the default branch stayed", branch: "main", closes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBranchWaitRig(t, false)
			r.answering(http.StatusOK, tc.branch)
			r.merge(t, 71, 0, apitest.HeadCommit, apitest.MergeCommit, r.Issue)
			response := r.closeReading(t, 1)
			if tc.closes {
				if record := testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest); record.Reason != "" {
					t.Errorf("the close read main and still says %q, want no reason", record.Reason)
				}
				return
			}
			if response.Code != http.StatusConflict {
				t.Fatalf("the close that read trunk answered %d %s, want 409", response.Code, response.Body.String())
			}
			testserver.WantCloseRefused(t, r.closeReading(t, 0), apicode.CloseDeliveryMissing, r.repo+"#71",
				"have no recorded merge commit into their repositories' default branches")
		})
	}
}

// GitHub refuses the read of a repository that is deleted or that the App lost (404 or 403). The
// close then counts the merge on its stored record of the branch, as it does without the wait, and
// its answer says that it could not confirm the branch. The refusal waits an hour, so a second
// close within it does not read again.
func TestACloseThatGitHubRefusesTheBranchReadClosesOnTheStoredBranch(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusNotFound, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			r := newBranchWaitRig(t, false)
			r.answering(status, "")
			r.merge(t, 71, 0, apitest.HeadCommit, apitest.MergeCommit, r.Issue)
			record := testserver.WantClosed(t, r.closeReading(t, 1), core.CloseOutcomeClosedForTest)
			for _, want := range []string{"could not confirm the default branch that " + r.repo + "#71 merged into", "404 or 403", "stored record"} {
				if !strings.Contains(record.Reason, want) {
					t.Errorf("the close's reason %q does not say %q", record.Reason, want)
				}
			}
		})
	}
}

// A read that fails for a passing reason (5xx here) refuses the close with 503 CLOSE_DEFAULT_BRANCH_UNREAD,
// which names the failed read and when to ask again, and stores no answer to the request_id. A
// second close within the hour reads nothing, and GET shows the wait without a read. Once the
// failed read is an hour old and GitHub answers, the same request_id reads the branch and closes.
func TestAPassingFailureOfTheBranchReadLeavesTheRequestIDToBeAskedAgain(t *testing.T) {
	t.Parallel()
	r := newBranchWaitRig(t, false)
	r.answering(http.StatusInternalServerError, "")
	r.merge(t, 71, 0, apitest.HeadCommit, apitest.MergeCommit, r.Issue)
	request := uuid.NewString()
	before := r.reads.Load()
	first := r.close(t, request)
	testserver.WantCloseError(t, first, apicode.CloseDefaultBranchUnread)
	for _, want := range []string{r.repo + "#71", "read of the default branch of " + r.repo + " failed", "Ask again after", "stores no answer"} {
		if !strings.Contains(first.Body.String(), want) {
			t.Errorf("the 503 %s does not say %q", first.Body.String(), want)
		}
	}
	if got := r.reads.Load() - before; got != 1 {
		t.Fatalf("the first close read %s %d times, want once", r.repo, got)
	}
	if records := r.CloseRecords(t); records != 0 {
		t.Fatalf("the 503 stored %d close answers, want none", records)
	}
	testserver.WantCloseError(t, r.closeReading(t, 0), apicode.CloseDefaultBranchUnread)
	state := r.CloseState(t, testserver.TourPerson("alice"))
	if len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.CloseDeliveryMissing.Name() || !slices.Contains(state.Blockers[0].Keys, r.repo+"#71") {
		t.Errorf("GET close blockers %+v, want the delivery blocker naming %s#71", state.Blockers, r.repo)
	}
	if got := r.reads.Load() - before; got != 1 {
		t.Fatalf("the second close and GET read %s %d more times, want none", r.repo, got-1)
	}
	r.answering(http.StatusOK, "main")
	r.retryAgo(t, 61*time.Minute)
	before = r.reads.Load()
	testserver.WantClosed(t, r.close(t, request), core.CloseOutcomeClosedForTest)
	if got := r.reads.Load() - before; got != 1 {
		t.Fatalf("the repeated request_id read %s %d times, want once", r.repo, got)
	}
}

// The wait ends two hours after the merge: where no read of the branch succeeded by then, the close
// counts the merge on its stored record without a read, and says that it could not confirm it.
func TestTheWaitForABranchReadEndsTwoHoursAfterTheMerge(t *testing.T) {
	t.Parallel()
	r := newBranchWaitRig(t, false)
	r.readAgo(t, 4*time.Hour)
	r.answering(http.StatusInternalServerError, "")
	r.merge(t, 71, 2*time.Hour+time.Minute, apitest.HeadCommit, apitest.MergeCommit, r.Issue)
	record := testserver.WantClosed(t, r.closeReading(t, 0), core.CloseOutcomeClosedForTest)
	if !strings.Contains(record.Reason, "could not confirm the default branch that "+r.repo+"#71 merged into: no read of "+r.repo+" succeeded by") {
		t.Errorf("the close's reason %q does not say the wait ended", record.Reason)
	}
}

// A close with a reason that nothing blocks closes as verified, and where the wait for a branch read
// ended it keeps the note that Dispatch could not confirm the branch, as a close without a reason does.
func TestAClosesReasonKeepsTheNoteOfAnEndedWait(t *testing.T) {
	t.Parallel()
	r := newBranchWaitRig(t, false)
	r.readAgo(t, 4*time.Hour)
	r.answering(http.StatusInternalServerError, "")
	r.merge(t, 71, 2*time.Hour+time.Minute, apitest.HeadCommit, apitest.MergeCommit, r.Issue)
	before := r.reads.Load()
	response := r.CloseWith(t, testserver.TourPerson("alice"), map[string]any{
		"request_id": uuid.NewString(), "expected_revision": r.Revision(t), "reason": "The work is delivered.",
	})
	record := testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
	if got := r.reads.Load() - before; got != 0 {
		t.Fatalf("the close with a reason read %s %d times, want none", r.repo, got)
	}
	if !strings.Contains(record.Reason, "could not confirm the default branch that "+r.repo+"#71 merged into") {
		t.Errorf("the close with a reason says %q, want the note that the wait ended", record.Reason)
	}
}

// A close that waits both for a read of the default branch and for a check is refused for the check,
// not for its delivery: a repeat judges a check refusal again, and the daemon's request ends on a
// delivery refusal.
func TestACloseThatWaitsForABranchReadAndForACheckIsRefusedForTheCheck(t *testing.T) {
	t.Parallel()
	r := newBranchWaitRig(t, false)
	r.answering(http.StatusInternalServerError, "")
	r.Verification(t, ":::check{#d1}\nThe work holds.\n:::\n")
	r.merge(t, 71, 0, apitest.HeadCommit, apitest.MergeCommit, r.Issue)
	testserver.WantCloseRefused(t, r.close(t, uuid.NewString()), apicode.CloseCheckPending, "d1")
}

// A close refused for its check while its merge waits for a read of the default branch is judged
// again at its repeat, as main judges a repeated refusal at once. A read of the branch failed just
// before the first close, so neither that close nor a repeat while the check counts may read it yet.
// The project's criteria gate stops the check from counting and leaves the issue's revision as it
// was, so the same request is sent again once that failed read is two hours old. The repeat reads the
// branch once, as a first close does: where GitHub answers the branch, it closes at the repeat, not
// after the pass's next read. Where GitHub names a new default branch, or the read fails, the repeat
// returns the first refusal, and a further repeat within the hour reads nothing; after the new
// branch, a new request is refused for the merge into the old one.
func TestARepeatOfARefusedCloseReadsTheBranchItsMergeWaitsFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, branch string
		status       int
		closes       bool
	}{
		{name: "GitHub answers the branch", status: http.StatusOK, branch: "main", closes: true},
		{name: "GitHub answers a new default branch", status: http.StatusOK, branch: "trunk"},
		{name: "the read fails", status: http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBranchWaitRig(t, false)
			r.answering(tc.status, tc.branch)
			apitest.PublishGatedSteps(t, r.Handler, r.Project, []string{})
			r.Verification(t, ":::check{#d1}\nThe work holds.\n:::\n")
			r.merge(t, 71, 0, apitest.HeadCommit, apitest.MergeCommit, r.Issue)
			apitest.SeedExec(t, r.Database, "a read of the branch that failed just before the close",
				`insert into repository_default_branch_read_retries (repo, retry_at) values ($1, now())
				on conflict (repo) do update set retry_at = excluded.retry_at`, r.repo)
			request, revision := uuid.NewString(), r.Revision(t)
			closeReading := func(what string, reads int32) *httptest.ResponseRecorder {
				t.Helper()
				before := r.reads.Load()
				response := r.Close(t, testserver.TourPerson("alice"), request, revision)
				r.contract.HoldStatusOrDefault(t, r.route, response)
				if got := r.reads.Load() - before; got != reads {
					t.Fatalf("%s read %s %d times, want %d: %d %s", what, r.repo, got, reads, response.Code, response.Body.String())
				}
				return response
			}
			refused := closeReading("the close refused for its check", 0)
			testserver.WantCloseRefused(t, refused, apicode.CloseCheckPending, "d1")
			if again := closeReading("the repeat while the check counts", 0); !sameCloseRecord(again, refused) {
				t.Fatalf("the repeat while the check counts answered %d %s, want the first refusal %s", again.Code, again.Body, refused.Body)
			}
			apitest.PublishGatedSteps(t, r.Handler, r.Project, []string{model.GatedStepCriteria})
			if moved := r.Revision(t); moved != revision {
				t.Fatalf("UNKNOWN: the gated steps write moved %s from revision %d to %d, so no repeat is judged again", r.Issue, revision, moved)
			}
			r.retryAgo(t, 2*time.Hour)
			repeat := closeReading("the repeat once the check stops counting", 1)
			if !tc.closes {
				if !sameCloseRecord(repeat, refused) {
					t.Fatalf("the repeat answered %d %s, want the first refusal %s", repeat.Code, repeat.Body, refused.Body)
				}
				if again := closeReading("a further repeat within the hour", 0); !sameCloseRecord(again, refused) {
					t.Fatalf("a further repeat answered %d %s, want the first refusal %s", again.Code, again.Body, refused.Body)
				}
				if records, status := r.CloseRecords(t), r.Status(t); records != 1 || status == "done" {
					t.Fatalf("the repeats left %d close records and status %s, want the one refusal and the issue open", records, status)
				}
				if tc.status == http.StatusOK {
					testserver.WantCloseRefused(t, r.closeReading(t, 0), apicode.CloseDeliveryMissing, r.repo+"#71",
						"have no recorded merge commit into their repositories' default branches")
				}
				return
			}
			testserver.WantClosed(t, repeat, core.CloseOutcomeClosedForTest)
			if again := closeReading("the repeat after the close", 0); !sameCloseRecord(again, repeat) {
				t.Fatalf("the repeat after the close answered %d %s, want the close %s", again.Code, again.Body, repeat.Body)
			}
			if events, records := r.Events(t, "issue.closed"), r.CloseRecords(t); events != 1 || records != 1 {
				t.Fatalf("the repeats left %d issue.closed events and %d close records, want one of each", events, records)
			}
		})
	}
}

// A write of the repository's default branch that commits after the close read its delivery and
// before it read the merges' wait makes the close judge again: here the branch becomes trunk with a
// fresh read, so the merge into main does not deliver.
func TestABranchWriteBetweenTheClosesReadsMakesItJudgeAgain(t *testing.T) {
	t.Parallel()
	r := newBranchWaitRig(t, false)
	r.readAgo(t, 10*time.Minute)
	r.merge(t, 71, 0, apitest.HeadCommit, apitest.MergeCommit, r.Issue)
	var written atomic.Bool
	(*api.ServerAfterCloseWorkflowReadForTest(r.Served)) = func(context.Context, string) {
		if written.CompareAndSwap(false, true) {
			apitest.SeedExec(t, r.Database, "the branch write between the close's reads",
				`update repository_default_branches set default_branch = 'trunk', read_at = now() where repo = $1`, r.repo)
		}
	}
	testserver.WantCloseRefused(t, r.closeReading(t, 0), apicode.CloseDeliveryMissing, r.repo+"#71",
		"have no recorded merge commit into their repositories' default branches")
	if !written.Load() {
		t.Fatal("UNKNOWN: the close never reached the branch write")
	}
}

// A pull request that merged through another one waits from the later merge of the two, also where
// Dispatch stores the other one without merged_at: then from its closed_at or event_at, as a merge's
// own time does. Here GitHub's 500 refuses the close.
func TestAMergeThroughAPullRequestStoredWithoutMergedAtWaitsFromItsEvent(t *testing.T) {
	t.Parallel()
	r := newBranchWaitRig(t, false)
	r.answering(http.StatusInternalServerError, "")
	r.merge(t, 71, 2*time.Hour+30*time.Minute, apitest.HeadCommit, apitest.MergeCommit, r.Issue)
	r.merge(t, 72, 0, apitest.MergeCommit, otherMerge, "")
	apitest.SeedExec(t, r.Database, "the joined pull request without merged_at",
		`update pull_request_heads set merged_at = null, event_at = now() where repo = $1 and number = 72`, r.repo)
	testserver.WantCloseError(t, r.closeReading(t, 1), apicode.CloseDefaultBranchUnread)
}

// A recent read of the merge window counts as a read of the branch, so a merge an hour after the
// repository's own read does not wait.
func TestAMergeWindowsReadSettlesTheMerge(t *testing.T) {
	t.Parallel()
	r := newBranchWaitRig(t, true)
	r.answering(http.StatusInternalServerError, "")
	apitest.SeedExec(t, r.Database, "the merge window's fresh read of the branch",
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now())`, r.repo)
	r.merge(t, 71, 0, apitest.HeadCommit, apitest.MergeCommit, r.Issue)
	testserver.WantClosed(t, r.closeReading(t, 0), core.CloseOutcomeClosedForTest)
}

// An issue without a plan needs one delivered merge. Where one merge is judged against a fresh branch,
// a second that waits does not hold the close, and the close reads nothing.
func TestAMergeThatWaitsDoesNotHoldACloseThatAnotherMergeSatisfies(t *testing.T) {
	t.Parallel()
	r := newBranchWaitRig(t, false)
	r.answering(http.StatusInternalServerError, "")
	r.merge(t, 71, 2*time.Hour+30*time.Minute, apitest.HeadCommit, apitest.MergeCommit, r.Issue)
	r.merge(t, 72, 0, otherHead, otherMerge, r.Issue)
	testserver.WantClosed(t, r.closeReading(t, 0), core.CloseOutcomeClosedForTest)
}

// A close reads the branch of each repository whose merge waits, also where a merge comes to hold the
// close only after the close read the branches before its checks. Here the issue's merges into two
// repositories both wait. GitHub refused the second repository's last read, so its merge does not hold
// the close, and the close reads only the first repository's branch, which fails. The refusal is
// cleared before the close judges: the judgment refuses the close for the second read alone, the
// close makes it, and the second merge, judged against a fresh branch, closes the issue, as it needs
// one delivered merge. A close that kept one mark for all its reads answered 503 here.
func TestACloseReadsTheBranchOfAMergeThatComesToWaitAfterItsFirstRead(t *testing.T) {
	t.Parallel()
	r := newBranchWaitRig(t, false)
	r.answering(http.StatusInternalServerError, "")
	apitest.SeedExec(t, r.Database, "a read of the second repository 3 hours ago",
		`insert into repository_default_branches (repo, default_branch, read_at) values ($1, 'main', now() - interval '3 hours')
		on conflict (repo) do update set default_branch = excluded.default_branch, read_at = excluded.read_at`, secondRepo)
	r.merge(t, 71, 0, apitest.HeadCommit, apitest.MergeCommit, r.Issue)
	r.mergeIn(t, secondRepo, 72, 0, otherHead, otherMerge, r.Issue)
	apitest.SeedExec(t, r.Database, "GitHub's refusal of the second repository's last read",
		`insert into repository_default_branch_read_retries (repo, retry_at, github_refused) values ($1, now() - interval '2 hours', true)
		on conflict (repo) do update set retry_at = excluded.retry_at, github_refused = true`, secondRepo)
	var cleared atomic.Bool
	(*api.ServerAfterCloseWorkflowReadForTest(r.Served)) = func(context.Context, string) {
		if cleared.CompareAndSwap(false, true) {
			apitest.SeedExec(t, r.Database, "the refusal clears after the close's first read",
				`update repository_default_branch_read_retries set github_refused = false where repo = $1`, secondRepo)
		}
	}
	before := r.secondReads.Load()
	testserver.WantClosed(t, r.closeReading(t, 1), core.CloseOutcomeClosedForTest)
	if !cleared.Load() {
		t.Fatal("UNKNOWN: the close never judged, so the second repository's refusal never cleared")
	}
	if got := r.secondReads.Load() - before; got != 1 {
		t.Fatalf("the close read %s %d times, want once", secondRepo, got)
	}
}

// A close that is refused before it reads its checks reads no default branch, though its merge waits
// for a read: not when the close is stale, not when another rule holds the issue, and not when a
// repeat of that refused close finds the refusal stored, after the rule that refused it has cleared.
func TestACloseThatAnotherRuleRefusesReadsNoBranch(t *testing.T) {
	t.Parallel()
	r := newBranchWaitRig(t, false)
	r.merge(t, 71, 0, apitest.HeadCommit, apitest.MergeCommit, r.Issue)
	before := r.reads.Load()
	testserver.WantCloseRefused(t, r.Close(t, testserver.TourPerson("alice"), uuid.NewString(), r.Revision(t)-1), apicode.CloseRevisionStale)
	if got := r.reads.Load() - before; got != 0 {
		t.Fatalf("the close at an old revision read %s %d times, want none", r.repo, got)
	}
	child := apitest.CreateChildIssue(t, r.Handler, "REPO", r.Issue, "A child that is not done.")
	request, revision := uuid.NewString(), r.Revision(t)
	before = r.reads.Load()
	testserver.WantCloseRefused(t, r.Close(t, testserver.TourPerson("alice"), request, revision), apicode.CloseChildOpen)
	if got := r.reads.Load() - before; got != 0 {
		t.Fatalf("the close that %s holds read %s %d times, want none", child.Key, r.repo, got)
	}
	r.PatchDone(t, child.Key)
	if now := r.Revision(t); now != revision {
		t.Fatalf("UNKNOWN: the child's close moved the issue from revision %d to %d, so a repeat is stale and tests no stored refusal", revision, now)
	}
	before = r.reads.Load()
	testserver.WantCloseRefused(t, r.Close(t, testserver.TourPerson("alice"), request, revision), apicode.CloseChildOpen)
	if got := r.reads.Load() - before; got != 0 {
		t.Fatalf("the repeat of the refused close, with nothing left but the wait, read %s %d times, want none", r.repo, got)
	}
}
