//go:build testhooks

package issuestate_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

type closeRequestPath struct {
	name, method string
	path         func(issue string) string
	field        string
	projects     bool
}

var closeRequestPaths = []closeRequestPath{
	{name: "patch", method: http.MethodPatch, path: func(issue string) string { return "/api/v1/issues/" + issue }, field: "status"},
	{name: "status_change", method: http.MethodPost, path: apitest.LegionStatusChangePath, field: "status"},
	{name: "state", method: http.MethodPut, path: apitest.IssueStatePath, field: "state", projects: true},
}

func closeRequestClose(t *testing.T, handler http.Handler, issue string, path closeRequestPath) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, handler, path.method, path.path(issue), map[string]any{path.field: "done"}, "alice")
}

func TestAStateWriteSaysThatItsCheckAnswersStayedUnconfirmed(t *testing.T) {
	t.Parallel()
	rig := closeRequiredHeadsCase("store_fails", true, false, true, nil).build(t, closeByPatch)
	if rig.finish != nil {
		defer rig.finish()
	}
	status := closeMatrixStatus(t, rig.database, rig.issue)
	answer := apitest.DispatchRequest(t, rig.handler, http.MethodPut, apitest.IssueStatePath(rig.issue), map[string]any{"state": "done"}, "alice")
	apitest.CloseCheckRefusal(t, answer, closeUnconfirmed.status, closeUnconfirmed.code, closeUnconfirmed.names...)
	apitest.CloseCheckStatus(t, rig.database, rig.issue, status, false)
}

func closeRequestDiverged(string, string) (int, string) {
	return http.StatusOK, "diverged"
}

func closeRequestStaleOnce(t *testing.T, served *api.ServerForTest, database *store.Store, issue string, number int) *atomic.Int64 {
	t.Helper()
	var confirmations atomic.Int64
	(*api.ServerCloseConfirmingForTest(served)) = func(context.Context, string) func() {
		if confirmations.Add(1) != 1 {
			return nil
		}
		apitest.SeedExec(t, database, "another writer moves the merge time while the close confirms its read", `
			update pull_request_heads set merged_at = merged_at + interval '1 second' where repo = $1 and number = $2
		`, apitest.CloseCheckRepo, number)
		return func() {
			apitest.SeedExec(t, database, "the merge time moves back", `
				update pull_request_heads set merged_at = merged_at - interval '1 second' where repo = $1 and number = $2
			`, apitest.CloseCheckRepo, number)
		}
	}
	return &confirmations
}

func closeRequestLiveReads(served *api.ServerForTest) *atomic.Int64 {
	var reads atomic.Int64
	(*api.ServerResultsPrefetchedForTest(served)) = func() { reads.Add(1) }
	return &reads
}

func closeRequestGets(counter *githubtest.Counter, path string) int {
	gets := 0
	for _, request := range counter.Requests() {
		if request.Method == http.MethodGet && request.Path == path {
			gets++
		}
	}
	return gets
}

// A close reads the check runs of each head from GitHub once in each attempt: the checks of two CI
// jobs select their runs from that one read, and the attempt after a stale confirmation reads them
// again, since a run can turn in between.
func TestACloseReadsTheCheckRunsOfEachHeadOnceInEachAttempt(t *testing.T) {
	t.Parallel()
	const (
		headX = "4c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c"
		headZ = "4c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c"
	)
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			runs := apitest.NewCheckRunsFake()
			runs.Record = apitest.NewListenerCIRig(t)
			handler, database, served := closeCheckRunsServed(t, runs.Serve, runs.Record)
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Two CI jobs at two open heads").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckKept)+"\n"+
				apitest.CiCheckBlock("k2", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="lint"`))
			merged := apitest.CloseCheckStoredMerge(t, database, issue)
			apitest.WriteHead(t, database, apitest.CloseCheckRepo, 13, headX, "open", issue)
			apitest.WriteHead(t, database, apitest.CloseCheckRepo, 14, headZ, "open", issue)
			runs.Set(merged, apitest.CompletedRun(20, apitest.CiCheckRun, "success"), apitest.CompletedRun(21, "lint", "success"))
			runs.Set(headX, apitest.CompletedRun(22, apitest.CiCheckRun, "success"), apitest.CompletedRun(23, "lint", "success"))
			runs.Set(headZ, apitest.CompletedRun(24, apitest.CiCheckRun, "success"), apitest.CompletedRun(25, "lint", "success"))
			runs.Deliver(t, 13, headX)
			runs.Deliver(t, 14, headZ)
			for _, check := range apitest.ReadResults(t, handler, issue).Checks {
				if check.PassStands.Answer != model.PassStandsYes {
					t.Fatalf("before the close %s stands %+v, want yes", check.BlockID, check.PassStands)
				}
			}
			heads := []string{merged, headX, headZ}
			before := map[string]int{}
			for _, head := range heads {
				before[head] = runs.Reads(head)
			}
			confirmations := closeRequestStaleOnce(t, served, database, issue, 12)
			reads := closeRequestLiveReads(served)

			apitest.RequireTaken(t, "the close on the "+path.name, closeRequestClose(t, handler, issue, path), http.StatusOK)
			if got := reads.Load(); got < 2 || confirmations.Load() < 2 {
				t.Fatalf("the close read %d times and confirmed %d times, want a read again after the stale confirmation", got, confirmations.Load())
			}
			fetched := 0
			for _, head := range heads {
				got := runs.Reads(head) - before[head]
				fetched += got
				if got != 0 && int64(got) != reads.Load() {
					t.Errorf("the close fetched the check runs of %s at %s %d times in %d attempts, want once in each", apitest.CloseCheckRepo, head, got, reads.Load())
				}
			}
			if fetched == 0 {
				t.Errorf("the close fetched no check runs, want each head it reads once in each attempt")
			}
		})
	}
}

// A read a close request takes again asks GitHub for no comparison of two commits the request
// already compared, even where storing that answer failed.
func TestARereadOfACloseComparesNoCommitsTheRequestCompared(t *testing.T) {
	t.Parallel()
	const (
		head   = "4d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d"
		merge  = "4d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d"
		passed = "4d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d"
	)
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			options, counter := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
				func(base, compared string) (int, string) {
					if base == passed && compared == merge {
						return http.StatusOK, "behind"
					}
					return http.StatusOK, "diverged"
				})
			handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "An after-merge pass held by the merge").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` when="after_merge"`))
			apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 12, head, issue, "main", merge)
			apitest.WriteBranchAnswer(t, database, apitest.CloseCheckRepo, "main", passed, true)
			testserver.CloseCheckResult(t, handler, issue, "k1", "pass", passed)
			closeCheckRefuseWrites(t, database, "commit_holds", "true")
			if stands := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "k1").PassStands; stands.Answer != model.PassStandsYes {
				t.Fatalf("before the close k1 stands %+v, want yes", stands)
			}
			compare := "/repos/" + apitest.CloseCheckRepo + "/compare/" + passed + "..." + merge
			before := closeRequestGets(counter, compare)
			confirmations := closeRequestStaleOnce(t, served, database, issue, 12)
			reads := closeRequestLiveReads(served)

			apitest.RequireTaken(t, "the close on the "+path.name, closeRequestClose(t, handler, issue, path), http.StatusOK)
			if got := reads.Load(); got < 2 || confirmations.Load() < 2 {
				t.Fatalf("the close read %d times and confirmed %d times, want a read again after the stale confirmation", got, confirmations.Load())
			}
			if got := closeRequestGets(counter, compare) - before; got != 1 {
				t.Errorf("the close compared %s with %s %d times in one request, want once", passed, merge, got)
			}
		})
	}
}

// A close whose answer storage refuses asks GitHub for the pull requests of a commit once in each
// of its attempts.
func TestACloseAsksForACommitsPullRequestsOnceInEachAttempt(t *testing.T) {
	t.Parallel()
	const oldPass = "4f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f"
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			handler, database, served, fake := testserver.ReadThroughGitHub(t, apitest.CloseCheckRepo)
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "An answer the close cannot store").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
			other := apitest.CreateOutcomeIssue(t, handler, "CLOSE", "Another issue the answer credits")
			merged := apitest.CloseCheckStoredMerge(t, database, issue)
			testserver.CloseCheckResult(t, handler, issue, "k1", "pass", merged)
			apitest.WriteHead(t, database, apitest.CloseCheckRepo, 91, apitest.HeadCommit, "open", issue)
			apitest.SeedExec(t, database, "allow the fetched pull request answer to overlay the stored head", `
				update pull_request_heads set event_at = null where repo = $1 and number = 91
			`, apitest.CloseCheckRepo)
			testserver.CloseCheckResult(t, handler, issue, "k1", "fail", apitest.HeadCommit)
			testserver.CloseCheckResult(t, handler, issue, "k1", "pass", oldPass)
			fake.Answers(func(repo, sha string) string {
				if sha != oldPass {
					return "[]"
				}
				return apitest.OpenPullAt(91, other)(repo, apitest.HeadCommit)
			})
			testserver.ForgetCommitPullReads(t, served)
			apitest.RefuseHeadWrites(t, database, 91)
			if stands := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "k1").PassStands; stands.Answer != model.PassStandsYes {
				t.Fatalf("before the close k1 stands %+v, want yes", stands)
			}
			testserver.ForgetCommitPullReads(t, served)
			before := fake.Asks(apitest.CloseCheckRepo)
			reads := closeRequestLiveReads(served)

			answer := closeRequestClose(t, handler, issue, path)
			if got := reads.Load(); got < 2 {
				t.Fatalf("the close read %d times (answer %d %s), want a read again after a stale confirmation", got, answer.Code, answer.Body.String())
			}
			if got := int64(fake.Asks(apitest.CloseCheckRepo) - before); got != reads.Load() {
				t.Errorf("the close asked GitHub for the pull requests of %s's commits %d times in %d reads, want once in each", apitest.CloseCheckRepo, got, reads.Load())
			}
		})
	}
}

func TestACloseComparesACommitWithABranchOnceInEachAttempt(t *testing.T) {
	t.Parallel()
	const (
		merge      = "4a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a"
		descendant = "4a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a"
	)
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			options, counter := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
				func(base, compared string) (int, string) {
					if base == "main" && compared == descendant || base == descendant && compared == merge {
						return http.StatusOK, "behind"
					}
					return http.StatusOK, "diverged"
				})
			handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "An after-merge pass whose branch answer storage refuses").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k9", `when="after_merge"`))
			apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 12, merge, issue, "main", merge)
			testserver.RecordAfterMerge(t, handler, issue, "k9", "tester", "pass", descendant)
			apitest.SeedExec(t, database, "forget the branch answer the record learned", `
				delete from branch_commits where repo = $1 and branch = 'main' and sha = $2
			`, apitest.CloseCheckRepo, descendant)
			closeCheckRefuseWrites(t, database, "branch_commits", "new.sha = '"+descendant+"'")
			if stands := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "k9").PassStands; stands.Answer != model.PassStandsYes {
				t.Fatalf("before the close k9 stands %+v, want yes", stands)
			}
			compare := "/repos/" + apitest.CloseCheckRepo + "/compare/main..." + descendant
			before := closeRequestGets(counter, compare)
			confirmations := closeRequestStaleOnce(t, served, database, issue, 12)
			reads := closeRequestLiveReads(served)

			apitest.CloseCheckRefusal(t, closeRequestClose(t, handler, issue, path), http.StatusServiceUnavailable, "ISSUE_CHECKS_CHANGED", "Retry the close")
			apitest.CloseCheckStatus(t, database, issue, "triage", false)
			if got := reads.Load(); got < 2 || confirmations.Load() < 2 {
				t.Errorf("the close read %d times and confirmed %d times, want a read again after the stale confirmation", got, confirmations.Load())
			}
			if got := int64(closeRequestGets(counter, compare) - before); got != reads.Load() {
				t.Errorf("the close compared %s with main %d times in %d reads, want once in each", descendant, got, reads.Load())
			}
		})
	}
}

// A close request asks GitHub for the pull requests of a commit once for an issue, whichever
// spelling of its repository a result names: two checks whose results name one commit of
// acme/tools as Acme/Tools and as acme/tools read it once, though storing the answer fails and so
// releases each read's claim.
func TestACloseRequestAsksForACommitsPullRequestsOnceAcrossSpellingsOfItsRepository(t *testing.T) {
	t.Parallel()
	const shared = "4c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c"
	spellings := []string{"Acme/Tools", "acme/tools"}
	handler, database, served, fake := testserver.ReadThroughGitHub(t, apitest.CloseCheckRepo, spellings[0], spellings[1])
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A close whose results spell one repository two ways").Key
	other := apitest.CreateOutcomeIssue(t, handler, "CLOSE", "Another issue the pull request credits")
	checks := []string{"k1", "k2"}
	apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{Repo: apitest.CloseCheckRepo, Number: 12, State: "merged", Issue: issue, MergedAt: &apitest.MergedHeadsAt})
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock(checks[0], apitest.CiCheckOrdinary)+"\n"+apitest.CiCheckBlock(checks[1], apitest.CiCheckOrdinary))
	for index, check := range checks {
		testserver.CloseCheckResult(t, handler, issue, check, "pass", fmt.Sprintf("%040d", 12))
		testserver.CloseCheckResult(t, handler, issue, check, "pass", shared)
		apitest.SeedExec(t, database, "the result at the shared commit names the repository in its own spelling", `
			update check_results set commit_repo = $1 where issue_key = $2 and check_block_id = $3 and commit_sha = $4
		`, spellings[index], issue, check, shared)
	}
	fake.Answers(func(repo, sha string) string {
		if sha != shared {
			return "[]"
		}
		return apitest.OpenPullAt(91, other)(repo, sha)
	})
	apitest.RefuseHeadWrites(t, database, 91)
	testserver.ForgetCommitPullReads(t, served)
	results := apitest.ReadResults(t, handler, issue)
	for _, check := range checks {
		if stands := apitest.CheckOf(t, results, check).PassStands; stands.Answer != model.PassStandsYes {
			t.Fatalf("before the close %s stands %+v, want yes", check, stands)
		}
	}
	testserver.ForgetCommitPullReads(t, served)
	asks := func() int { return fake.Asks(spellings[0]) + fake.Asks(spellings[1]) }
	before := asks()

	answer := closeRequestClose(t, handler, issue, closeRequestPaths[1])
	apitest.RequireTaken(t, "the close", answer, http.StatusOK)
	if got := asks() - before; got != 1 {
		t.Errorf("the close asked GitHub for the pull requests of %s %d times across %v, want once", shared, got, spellings)
	}
	if got := apitest.CountRows(t, database, `select count(*) from pull_request_heads where number = 91`); got != 0 {
		t.Errorf("storage holds %d rows of #91, want none: the test refuses each store", got)
	}
}

func TestAColdGroupCloseWhoseResultsSpellOneRepositoryTwoWaysCloses(t *testing.T) {
	t.Parallel()
	const shared = "4c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c"
	for _, row := range []struct {
		name          string
		parent, child string
	}{
		{"the parent's result capitalizes it", "Acme/Tools", "acme/tools"},
		{"the child's result capitalizes it", "acme/tools", "Acme/Tools"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _, _ := testserver.ReadThroughGitHub(t, apitest.CloseCheckRepo, row.parent, row.child)
			parent := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A cold group close whose results spell one repository two ways").Key
			created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": "CLOSE", "title": "The child the group close closes with its parent", "parent": parent}, "alice")
			apitest.RequireTaken(t, "create the child", created, http.StatusCreated)
			child := apitest.DecodeBody[model.Issue](t, created).Key
			members, checks, spellings := []string{parent, child}, []string{"k1", "k2"}, []string{row.parent, row.child}
			for index, issue := range members {
				number := 12 + index
				apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{Repo: apitest.CloseCheckRepo, Number: number, State: "merged", Issue: issue, MergedAt: &apitest.MergedHeadsAt})
				apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock(checks[index], apitest.CiCheckOrdinary))
				testserver.CloseCheckResult(t, handler, issue, checks[index], "pass", fmt.Sprintf("%040d", number))
				testserver.CloseCheckResult(t, handler, issue, checks[index], "pass", shared)
				apitest.SeedExec(t, database, "the result at the shared commit names the repository in its own spelling", `
					update check_results set commit_repo = $1 where issue_key = $2 and commit_sha = $3
				`, spellings[index], issue, shared)
			}

			answer := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.LegionStatusChangePath(parent),
				map[string]any{"status": "done", "include_children": true}, "alice")
			apitest.RequireTaken(t, "the group close", answer, http.StatusOK)
			for _, issue := range members {
				apitest.CloseCheckStatus(t, database, issue, "done", true)
			}
		})
	}
}

// A read a close request takes again refreshes from GitHub no merged pull request that storage
// still holds, and refreshes again each one whose merge time storage lost.
func TestARereadOfACloseRefreshesNoMergedPullRequestThatStorageStillHolds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		move func(t *testing.T, database *store.Store, issue string)
		asks int
	}{
		{name: "storage_keeps_both_merges", asks: 1, move: func(t *testing.T, database *store.Store, issue string) {
			apitest.SeedExec(t, database, "another request retracts the older pass", `
				insert into check_result_retractions (result_id, reason, actor)
				select id, 'Another request retracts it.', '{"kind":"user","id":"alice"}'
				from check_results where issue_key = $1 order by created_at, id limit 1
			`, issue)
		}},
		{name: "storage_loses_both_merge_times", asks: 2, move: func(t *testing.T, database *store.Store, _ string) {
			apitest.SeedExec(t, database, "another writer stores both merges without their times again", `
				update pull_request_heads set merged_at = null, attribution_rule = $2 where repo = $1 and number in (70, 71)
			`, apitest.CloseCheckRepo, delivery.AttributionRuleVersion-1)
		}},
	} {
		for _, path := range closeRequestPaths {
			t.Run(row.name+"/"+path.name, func(t *testing.T) {
				t.Parallel()
				pulls := &apitest.MergedOrderPulls{Pulls: map[string]map[string]any{}}
				options, counter := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeRequestDiverged,
					apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}", Handler: pulls.Serve},
					apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", Handler: func(w http.ResponseWriter, _ *http.Request) {
						fmt.Fprint(w, `[]`)
					}})
				handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
				issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Two merges whose times only GitHub holds").Key
				apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
				pulls.Set(70, apitest.MergedPull(issue, 70, apitest.MergedOrderF70, apitest.MergedOrderM70, apitest.MergedOrderT2))
				pulls.Set(71, apitest.MergedPull(issue, 71, apitest.MergedOrderF71, apitest.MergedOrderM71, apitest.MergedOrderT1))
				apitest.WriteMergeWithNoTime(t, database, 70, apitest.MergedOrderF70, issue)
				apitest.WriteMergeWithNoTime(t, database, 71, apitest.MergedOrderF71, issue)
				testserver.CloseCheckResult(t, handler, issue, "k1", "pass", apitest.MergedOrderF70)
				testserver.CloseCheckResult(t, handler, issue, "k1", "pass", apitest.MergedOrderF70)
				paths := []string{"/repos/" + apitest.CloseCheckRepo + "/pulls/70", "/repos/" + apitest.CloseCheckRepo + "/pulls/71"}
				before := map[string]int{}
				for _, pull := range paths {
					before[pull] = closeRequestGets(counter, pull)
				}
				var confirmations atomic.Int64
				(*api.ServerCloseConfirmingForTest(served)) = func(context.Context, string) func() {
					if confirmations.Add(1) == 1 {
						row.move(t, database, issue)
					}
					return nil
				}
				reads := closeRequestLiveReads(served)

				answer := closeRequestClose(t, handler, issue, path)
				if got := reads.Load(); got < 2 {
					t.Fatalf("the close read %d times (answer %d %s), want a read again after the stale confirmation", got, answer.Code, answer.Body.String())
				}
				for _, pull := range paths {
					if got := closeRequestGets(counter, pull) - before[pull]; got != row.asks {
						t.Errorf("the close asked GitHub for %s %d times in one request, want %d", pull, got, row.asks)
					}
				}
				apitest.RequireTaken(t, "the close whose first confirmation was stale", answer, http.StatusOK)
			})
		}
	}
}

type closeListenerReadMutation struct {
	records delivery.CIRecords
	after   func(repo, number, sha string)
}

func (m closeListenerReadMutation) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	state, held, err := m.records.Head(ctx, owner, repo, number, sha)
	m.after(owner+"/"+repo, number, sha)
	return state, held, err
}

func TestACloseStoresTheWholeReadRequestOfAHeadOnlyItsStoredViewNames(t *testing.T) {
	t.Parallel()
	const (
		headY = "4e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e"
		headX = "4e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e"
	)
	merged := fmt.Sprintf("%040d", 12)
	runs := apitest.NewCheckRunsFake()
	runs.Record = apitest.NewListenerCIRig(t)
	runs.Set(merged, apitest.CompletedRun(20, apitest.CiCheckRun, "success"))
	runs.Set(headX, apitest.CompletedRun(21, apitest.CiCheckRun, "success"))
	runs.Set(headY, apitest.CompletedRun(22, apitest.CiCheckRun, "success"))
	options, _ := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeRequestDiverged,
		apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", Handler: runs.Serve},
		apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", Handler: func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `[]`)
		}},
		apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", Handler: func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `[]`)
		}})
	options.StagedCI, options.CiRecords = true, runs.Record.Reader
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "The stored view reads CI at a head the live read did not").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k0", apitest.CiCheckOrdinary)+"\n"+apitest.CiCheckBlock("k1", apitest.CiCheckKept))
	apitest.CloseCheckStoredMerge(t, database, issue)
	apitest.WriteHead(t, database, apitest.CloseCheckRepo, 13, headX, "open", issue)
	for _, commit := range []string{merged, headY, headX} {
		testserver.CloseCheckResult(t, handler, issue, "k0", "pass", commit)
	}
	runs.Deliver(t, 13, headX)
	apitest.FoldListenerCIWorkflowRun(t, runs.Record, apitest.CloseCheckRepo, 13, headY, apitest.CiWorkflowRun{
		Suite: 22, Path: apitest.CiWorkflowPath, Event: "pull_request", RunID: 22, Attempt: 1, StartedAt: apitest.CiSuiteStartedAt,
	})
	for _, check := range apitest.ReadResults(t, handler, issue).Checks {
		if check.PassStands.Answer != model.PassStandsYes {
			t.Fatalf("before the close %s stands %+v, want yes", check.BlockID, check.PassStands)
		}
	}
	if asked := apitest.CiReadWholeSHA(t, database, apitest.CloseCheckRepo, 13); asked != "" {
		t.Fatalf("before the close %s#13 asks a whole read at %q, want none", apitest.CloseCheckRepo, asked)
	}
	readsAtY := runs.Reads(headY)
	var moved sync.Once
	(*api.ServerDepsForTest(served)).CIRecords = closeListenerReadMutation{records: runs.Record.Reader, after: func(repo, number, sha string) {
		if repo == apitest.CloseCheckRepo && number == "13" && sha == headX {
			moved.Do(func() {
				apitest.SeedExec(t, database, "the head moves after the live CI read", `
					update pull_request_heads set head_sha = $2 where repo = $1 and number = 13
				`, apitest.CloseCheckRepo, headY)
			})
		}
	}}
	var confirmations atomic.Int64
	(*api.ServerCloseConfirmingForTest(served)) = func(context.Context, string) func() {
		if confirmations.Add(1) == 1 {
			if got := runs.Reads(headY) - readsAtY; got != 1 {
				t.Errorf("before the first confirmation the pre-run read %s %d times, want once", headY, got)
			}
			if asked := apitest.CiReadWholeSHA(t, database, apitest.CloseCheckRepo, 13); asked != headY {
				t.Errorf("before the first confirmation the pre-run requested %q, want %s", asked, headY)
			}
		}
		return nil
	}

	answer := closeCheckPatch(t, handler, issue, "done")
	apitest.RequireTaken(t, "the close", answer, http.StatusOK)
	if got := runs.Reads(headY) - readsAtY; got != 2 {
		t.Errorf("the close fetched the check runs at %s %d times, want once by the pre-run and once by the attempt after it", headY, got)
	}
	if asked := apitest.CiReadWholeSHA(t, database, apitest.CloseCheckRepo, 13); asked != headY {
		t.Errorf("after the close %s#13 asks a whole read at %q, want %s, the head only the stored view names", apitest.CloseCheckRepo, asked, headY)
	}
}

func TestACloseAsksAgainForAWholeReadTheReconcileClearedBetweenItsReads(t *testing.T) {
	t.Parallel()
	const head = "4b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b"
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			runs := apitest.NewCheckRunsFake()
			runs.Record = apitest.NewListenerCIRig(t)
			handler, database, served := closeCheckRunsServed(t, runs.Serve, runs.Record)
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "An open head whose record lacks a suite GitHub lists").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckKept))
			merged := apitest.CloseCheckStoredMerge(t, database, issue)
			apitest.WriteHead(t, database, apitest.CloseCheckRepo, 13, head, "open", issue)
			runs.Set(merged, apitest.CompletedRun(20, apitest.CiCheckRun, "success"))
			runs.Deliver(t, 12, merged)
			runs.Set(head, apitest.CompletedRun(21, apitest.CiCheckRun, "success"), apitest.CompletedRun(22, apitest.CiCheckRun, "success"))
			apitest.DeliverListenerCIRuns(t, runs.Record, apitest.CloseCheckRepo, 13, head, []map[string]any{apitest.CompletedRun(21, apitest.CiCheckRun, "success")})
			confirmations := closeRequestStaleOnce(t, served, database, issue, 12)
			stale := (*api.ServerCloseConfirmingForTest(served))
			var storedFirst string
			(*api.ServerCloseConfirmingForTest(served)) = func(ctx context.Context, key string) func() {
				if confirmations.Load() == 0 {
					storedFirst = apitest.CiReadWholeSHA(t, database, apitest.CloseCheckRepo, 13)
					var asks int64
					if err := database.Pool.QueryRow(t.Context(), `select ci_read_whole_asks from pull_request_heads
						where repo = $1 and number = 13`, apitest.CloseCheckRepo).Scan(&asks); err != nil {
						t.Fatal(err)
					}
					if err := delivery.ClearCIWholeRead(t.Context(), database.Pool, apitest.CloseCheckRepo, 13, head, asks); err != nil {
						t.Fatalf("the reconcile clears #13's request for a whole read: %v", err)
					}
				}
				return stale(ctx, key)
			}
			reads := closeRequestLiveReads(served)

			answer := closeRequestClose(t, handler, issue, path)
			if got := reads.Load(); got < 2 || confirmations.Load() < 2 {
				t.Fatalf("the close read %d times and confirmed %d times (answer %d %s), want a read again after the stale confirmation",
					got, confirmations.Load(), answer.Code, answer.Body.String())
			}
			if storedFirst != head {
				t.Fatalf("when the close first confirmed, %s#13 asked a whole read at %q, want %s, which the close's first read stored", apitest.CloseCheckRepo, storedFirst, head)
			}
			if asked := apitest.CiReadWholeSHA(t, database, apitest.CloseCheckRepo, 13); asked != head {
				t.Errorf("after the close %s#13 asks a whole read at %q, want %s, which the close's read after the reconcile's clear asked for again", apitest.CloseCheckRepo, asked, head)
			}
		})
	}
}

// The stored run answers the CI of every check of a head in one read, as the live read does: a
// check whose agent result says its job is absent reads the jobs GitHub lists at the head because
// another check's job is listed there, so the close takes what the live read decided.
func TestTheStoredRunAnswersTheCIOfEveryCheckOfAHeadTogether(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			records := &apitest.ListenerBridgeFixture{}
			settled := apitest.SettledBridgeFixture("")
			settled.Checks = map[string]cistore.Check{"other": {
				Name: "other", AppID: contracts.GithubActionsAppID, SuiteID: "100", CheckRunID: 2,
				Status: "completed", Conclusion: "success", StartedAt: apitest.CiRunStartedAt, CompletedAt: apitest.CiRunCompletedAt,
			}}
			settled.SuiteFacts = apitest.BridgeSuiteFacts()
			settled.SettledHash = settled.Hash()
			records.Set(settled, true, nil)
			run := func(id int64, name string) map[string]any {
				return apitest.WithFields(apitest.CompletedRun(id, name, "success"), map[string]any{
					"check_suite": map[string]any{"id": 100}, "started_at": apitest.CiRunStartedAt,
				})
			}
			options, _ := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeRequestDiverged,
				apitest.LegacyBridgeRun(apitest.HeadCommit, run(2, "other"), run(3, "runme")))
			options.CiRecords, options.StagedCI = records, true
			handler, database, _, _ := testserver.NewRegisteredTestServer(t, options)
			apitest.StoreCIChecksMapWith(t, database, apitest.CloseCheckRepo, apitest.CiMapCommit, nil, nil, map[string][]string{}, map[string]string{})
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "An absent job's result beside a listed job").Key
			apitest.CloseCheckStoredMerge(t, database, issue)
			apitest.WriteHead(t, database, apitest.CloseCheckRepo, 70, apitest.HeadCommit, "open", issue)
			apitest.CloseCheckDocument(t, handler, issue,
				apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`)+"\n"+
					apitest.CiCheckBlock("ordinary", `negative_control="Make the other fail." ci_check="other"`))
			if response := testserver.RecordResult(t, handler, issue, apitest.ResultBody("fixture", "pass", apitest.HeadCommit, map[string]any{"role": "tester"})); response.Code != http.StatusCreated {
				t.Fatalf("record against the verified listener absence: %d %s", response.Code, response.Body.String())
			}
			unsettled := settled
			unsettled.SettledHash = ""
			records.Set(unsettled, true, nil)
			for _, check := range apitest.ReadResults(t, handler, issue).Checks {
				if check.PassStands.Answer != model.PassStandsYes {
					t.Fatalf("before the close %s stands %+v (CI %+v), want yes", check.BlockID, check.PassStands, check.CI)
				}
			}

			apitest.RequireTaken(t, "the close on the "+path.name, closeRequestClose(t, handler, issue, path), http.StatusOK)
		})
	}
}

func TestACloseAsksAgainForALookupThatFailedInAStaleAttempt(t *testing.T) {
	t.Parallel()
	const (
		head   = "7d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d"
		merge  = "7d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d"
		passed = "7d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d"
	)
	for _, lookup := range []string{"comparison", "comparison with the merge", "pull request", "pull requests of a commit"} {
		for _, path := range closeRequestPaths {
			t.Run(lookup+"/"+path.name, func(t *testing.T) {
				t.Parallel()
				var stale atomic.Pointer[func()]
				var asked atomic.Int64
				fails := func(name string) bool {
					if name != lookup {
						return false
					}
					moves := stale.Swap(nil)
					if moves != nil {
						(*moves)()
					}
					asked.Add(1)
					return moves != nil
				}
				var issue string
				options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", func(base, sha string) (int, string) {
					switch {
					case base == "main" && sha == passed && fails("comparison"):
						return http.StatusBadGateway, "Bad Gateway"
					case base == passed && sha == merge && fails("comparison with the merge"):
						return http.StatusBadGateway, "Bad Gateway"
					case base == "main" && (sha == merge || sha == passed), base == passed && sha == merge:
						return http.StatusOK, "behind"
					}
					return http.StatusOK, "diverged"
				}, apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", Handler: func(w http.ResponseWriter, r *http.Request) {
					if r.PathValue("sha") == passed && fails("pull requests of a commit") {
						fmt.Fprint(w, `[{`)
						return
					}
					fmt.Fprint(w, `[]`)
				}}, apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}", Handler: func(w http.ResponseWriter, _ *http.Request) {
					if fails("pull request") {
						fmt.Fprint(w, `{`)
						return
					}
					core.WriteJSON(w, http.StatusOK, apitest.AfterMergePull(issue, 12, head, "legion/"+strings.ToLower(issue), "main", merge, "2026-11-21T12:00:00Z"))
				}}, closeCommitList)
				handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
				issue = testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A lookup fails while another write makes the attempt stale").Key
				apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary)+"\n"+apitest.CiCheckBlock("k9", `when="after_merge"`))
				apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 12, head, issue, "main", merge)
				if lookup == "pull requests of a commit" {
					testserver.CloseCheckResult(t, handler, issue, "k1", "pass", passed)
				}
				testserver.CloseCheckResult(t, handler, issue, "k1", "pass", head)
				testserver.CloseCheckResult(t, handler, issue, "k9", "pass", passed)
				apitest.SeedExec(t, database, "no branch answer of the pass's commit is stored", `delete from branch_commits where sha = $1`, passed)
				apitest.SeedExec(t, database, "no comparison with the merge is stored", `delete from commit_holds`)
				if lookup == "pull request" {
					apitest.SeedExec(t, database, "leave the merge commit of the issue's pull request unread", `
						update pull_request_heads set merge_commit_sha = '', merged_at = null, attribution_rule = 0, event_at = null
						where repo = $1 and number = 12
					`, apitest.CloseCheckRepo)
				}
				testserver.ForgetCommitPullReads(t, served)
				if lookup == "pull requests of a commit" {
					closeUnstoredPredicate(t, database, apitest.CloseCheckRepo, passed, issue)
					if !api.ServerCommitPullsForTest(served).Claim(apitest.CloseCheckRepo, passed, api.ServerResultsNowForTest(served)) {
						t.Fatalf("another read could not claim the lookup of %s", passed)
					}
				}
				asked.Store(0)
				moves := func() {
					apitest.RequireTaken(t, "another caller records a result", testserver.RecordResult(t, handler, issue, apitest.ResultBody("k1", "pass", head, nil)), http.StatusCreated)
				}
				stale.Store(&moves)
				apitest.RequireTaken(t, "the close whose first attempt was stale", closeRequestClose(t, handler, issue, path), http.StatusOK)
				if got := asked.Load(); got != 2 {
					t.Errorf("the close asked GitHub for the %s %d times, want the failed lookup and the one after it", lookup, got)
				}
				apitest.CloseCheckStatus(t, database, issue, "done", true)
			})
		}
	}
}

func TestACloseRequestReadsStoredCIEvidenceAgainOnEachAttempt(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			options, _ := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeRequestDiverged)
			options.CiRecord = apitest.NewCIRecordRig(t)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "CI evidence that fails before the close reads again").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckKept))
			merged := apitest.CloseCheckStoredMerge(t, database, issue)
			apitest.DeliverCIRuns(t, options.CiRecord, apitest.CloseCheckRepo, merged, []map[string]any{apitest.CompletedRun(20, apitest.CiCheckRun, "success")})
			if stands := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "k1").PassStands; stands.Answer != model.PassStandsYes {
				t.Fatalf("before the close k1 stands %+v, want yes", stands)
			}
			confirmations := closeRequestStaleOnce(t, served, database, issue, 12)
			stale := (*api.ServerCloseConfirmingForTest(served))
			var failed sync.Once
			(*api.ServerCloseConfirmingForTest(served)) = func(ctx context.Context, key string) func() {
				failed.Do(func() {
					apitest.SeedExec(t, database, "storage holds a complete failure at the merged head", `
						update ci_check_runs set conclusion = 'failure' where repo = $1 and head_sha = $2
					`, apitest.CloseCheckRepo, merged)
				})
				return stale(ctx, key)
			}
			reads := closeRequestLiveReads(served)

			apitest.CloseCheckRefusal(t, closeRequestClose(t, handler, issue, path), http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, fail)")
			if got := reads.Load(); got < 2 || confirmations.Load() < 2 {
				t.Errorf("the close read %d times and confirmed %d times, want a read again after the stale confirmation", got, confirmations.Load())
			}
		})
	}
}

func TestACloseReadsListenerRecordsAndCheckRunsAgainInEachAttempt(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		for _, changes := range []string{"the listener's record", "the job map"} {
			t.Run(path.name+"/"+changes, func(t *testing.T) {
				t.Parallel()
				runs := apitest.NewCheckRunsFake()
				runs.Record = apitest.NewListenerCIRig(t)
				handler, database, served := closeCheckRunsServed(t, runs.Serve, runs.Record)
				issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A head whose jobs or suite facts change between attempts").Key
				apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckKept))
				merged := apitest.CloseCheckStoredMerge(t, database, issue)
				const unit = "go / unit"
				listed := []map[string]any{
					apitest.CompletedRun(20, apitest.CiCheckRun, "success"), apitest.CompletedRun(21, apitest.CiMapRace, "failure"), apitest.CompletedRun(22, unit, "success"),
				}
				runs.Set(merged, listed...)
				apitest.RecordListenerCIRuns(t, runs.Record, apitest.CloseCheckRepo, 12, merged, listed)
				answer := "k1 (no"
				leavesTheCheck := func() {
					apitest.FoldListenerCIWorkflowRun(t, runs.Record, apitest.CloseCheckRepo, 12, merged, apitest.CiWorkflowRun{
						Suite: 20, Path: apitest.CiWorkflowPath, Event: "workflow_dispatch", RunID: 20, Attempt: 1, StartedAt: apitest.CiSuiteStartedAt,
					})
				}
				maps := func(job string) {
					apitest.StoreCIChecksMap(t, database, apitest.CloseCheckRepo, apitest.CiMapCommit, nil, nil, map[string][]string{apitest.CiCheckRun: {job}})
				}
				if changes == "the job map" {
					answer = "k1 (no, fail)"
					leavesTheCheck()
					maps(unit)
				}
				if stands := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "k1").PassStands; stands.Answer != model.PassStandsYes {
					t.Fatalf("before the close k1 stands %+v, want yes from a job that passed", stands)
				}
				before := runs.Reads(merged)
				confirmations := closeRequestStaleOnce(t, served, database, issue, 12)
				stale := (*api.ServerCloseConfirmingForTest(served))
				var changed atomic.Bool
				(*api.ServerCloseConfirmingForTest(served)) = func(ctx context.Context, key string) func() {
					switch {
					case !changed.CompareAndSwap(false, true):
					case changes == "the job map":
						maps(apitest.CiMapRace)
					default:
						leavesTheCheck()
					}
					return stale(ctx, key)
				}
				reads := closeRequestLiveReads(served)

				apitest.CloseCheckRefusal(t, closeRequestClose(t, handler, issue, path), http.StatusConflict, apitest.CloseCheckNotPassing, answer)
				if got := reads.Load(); got < 2 || confirmations.Load() < 2 {
					t.Errorf("the close read %d times and confirmed %d times, want a read again after the stale confirmation", got, confirmations.Load())
				}
				if got := runs.Reads(merged) - before; int64(got) != reads.Load() {
					t.Errorf("the close listed the check runs of %s at %s %d times in %d attempts, want once in each", apitest.CloseCheckRepo, merged, got, reads.Load())
				}
			})
		}
	}
}

type closeRequestDocs struct {
	docs.API
	read func(artifact string)
}

func (d closeRequestDocs) Text(ctx context.Context, artifact string) (string, error) {
	d.read(artifact)
	return d.API.Text(ctx, artifact)
}

func TestTheStoredRunMissesAListenerRecordAtItsHead(t *testing.T) {
	t.Parallel()
	const head = "4a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a"
	for _, path := range closeRequestPaths {
		if path.projects {
			continue
		}
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			runs := apitest.NewCheckRunsFake()
			runs.Record = apitest.NewListenerCIRig(t)
			handler, database, served := closeCheckRunsServed(t, runs.Serve, runs.Record)
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Two merges at one head whose records differ").Key
			other := apitest.CreateOutcomeIssue(t, handler, "CLOSE", "The issue #12 belongs to while the close reads")
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckKept))
			apitest.WriteHead(t, database, apitest.CloseCheckRepo, 11, head, "merged", issue)
			apitest.WriteHead(t, database, apitest.CloseCheckRepo, 12, head, "merged", issue)
			runs.Set(head, apitest.CompletedRun(20, apitest.CiCheckRun, "success"))
			apitest.FoldListenerCIWorkflowRun(t, runs.Record, apitest.CloseCheckRepo, 12, head, apitest.CiWorkflowRun{
				Suite: 20, Path: apitest.CiWorkflowPath, Event: "workflow_dispatch", RunID: 20, Attempt: 1, StartedAt: apitest.CiSuiteStartedAt,
			})
			read := apitest.ReadResults(t, handler, issue)
			if stands := apitest.CheckOf(t, read, "k1").PassStands; stands.Answer == model.PassStandsYes {
				t.Fatalf("before the close k1 stands %+v, want no pass from a workflow_dispatch run", stands)
			}
			move := func(to string) {
				apitest.SeedExec(t, database, "credit #12 to "+to, `update pull_request_heads set issue_key = $3 where repo = $1 and number = $2`,
					apitest.CloseCheckRepo, 12, to)
			}
			var reads, confirmations atomic.Int64
			(*api.ServerDepsForTest(served)).Docs = closeRequestDocs{API: (*api.ServerDepsForTest(served)).Docs, read: func(artifact string) {
				if artifact == read.VerificationArtifactID && reads.Add(1) == 1 {
					move(other)
				}
			}}
			(*api.ServerCloseConfirmingForTest(served)) = func(context.Context, string) func() {
				if confirmations.Add(1) == 1 {
					move(issue)
				}
				return nil
			}

			apitest.CloseCheckRefusal(t, closeRequestClose(t, handler, issue, path), http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no")
			if got := reads.Load(); got < 2 || confirmations.Load() < 2 {
				t.Errorf("the close read %d times and confirmed %d times, want a read again after the stored run missed #12's record", got, confirmations.Load())
			}
		})
	}
}

func TestTheStoredRunMissesTheListingOfAHeadItHoldsNoneOf(t *testing.T) {
	t.Parallel()
	remote := checkkit.NewCloseRemoteForTest(checkkit.CloseRemoteFieldsForTest{Records: map[checkkit.CiRecordKeyForTest]checkkit.CiRecordAnswerForTest{
		*checkkit.NewCiRecordKeyForTest(core.CiRecordKeyFieldsForTest{Repo: apitest.CloseCheckRepo, Sha: apitest.HeadCommit, Number: "70"}): *checkkit.NewCiRecordAnswerForTest(core.CiRecordAnswerFieldsForTest{State: apitest.SettledBridgeFixture(""), Held: true}),
	}})
	repo, moved := apitest.CloseCheckRepo, false
	absent := displaymodel.CheckBlock{IssueKey: "CLOSE-1", ArtifactID: "00000000-0000-4000-8000-0000000000a1", BlockID: "fixture",
		Results: []displaymodel.CheckResult{{ID: "absent", Verdict: "pass", CIAbsent: true, CommitRepo: &repo, CommitSHA: apitest.HeadCommit, CheckWordsMoved: &moved}}}
	var misses checkkit.CloseMissesForTest
	source := checkkit.NewViewCISourceForTest(checkkit.ViewCISourceFieldsForTest{View: checkkit.NewCloseCIForTest(checkkit.CloseCIFieldsForTest{Bucket: true, Maps: []byte(`[]`),
		Formers:  map[checkkit.CheckStateOpenPullForTest][]checkkit.CheckStateFormerForTest{*checkkit.NewCheckStateOpenPullForTest(core.CheckStateOpenPullFieldsForTest{Repo: apitest.CloseCheckRepo, Number: 70, RowRepo: apitest.CloseCheckRepo}): nil},
		MapRepos: map[string]bool{apitest.CloseCheckRepo: true},
		Marks:    map[checkkit.CiFallbackAskForTest][]checkkit.CiFallbackMarkForTest{*checkkit.NewCiFallbackAskForTest(checkkit.CiFallbackAskFieldsForTest{Key: *checkkit.NewCiSupersessionKeyForTest(core.CiSupersessionKeyFieldsForTest{Artifact: absent.ArtifactID, Block: absent.BlockID, Repo: apitest.CloseCheckRepo, Sha: apitest.HeadCommit})}): nil},
	}), Remote: remote, Misses: &misses})
	ordinary := displaymodel.CheckBlock{IssueKey: "CLOSE-1", ArtifactID: "00000000-0000-4000-8000-0000000000a1", BlockID: "ordinary"}
	head := delivery.NewestHead{Repo: apitest.CloseCheckRepo, Number: 70, HeadSHA: apitest.HeadCommit}
	proved := []checkkit.ProvedCIForTest{
		*checkkit.NewProvedCIForTest(core.ProvedCIFieldsForTest{Check: &absent, Name: "runme", Heads: []delivery.NewestHead{head}}),
		*checkkit.NewProvedCIForTest(core.ProvedCIFieldsForTest{Check: &ordinary, Name: "other", Heads: []delivery.NewestHead{head}}),
	}

	if _, err := checkkit.AnswerCIForTest(t.Context(), source, checkkit.NoCommitNamedForTest, func(context.Context) ([]delivery.AttributedHead, error) {
		return []delivery.AttributedHead{{Repo: apitest.CloseCheckRepo, Number: 70, HeadSHA: apitest.HeadCommit, Open: true}}, nil
	}, "CLOSE-1", proved, nil); err != nil {
		t.Fatalf("the stored run's CI: %v", err)
	}
	if !checkkit.ViewCISourceMissedForTest(source) {
		t.Fatal("the stored run missed nothing, want the listing of the head it holds none of")
	}
}

type closeCIReadMutation struct {
	read cievents.HeadsReader
	then func()
	once sync.Once
}

func (m *closeCIReadMutation) Read(ctx context.Context, repo, sha string) (cievents.Head, error) {
	head, err := m.read.Read(ctx, repo, sha)
	m.once.Do(m.then)
	return head, err
}

func (m *closeCIReadMutation) ReadHeads(ctx context.Context, refs []cievents.HeadRef) ([]cievents.Head, error) {
	heads, err := m.read.ReadHeads(ctx, refs)
	m.once.Do(m.then)
	return heads, err
}

func TestARefusalFreezesItsLiveCIBeforeThePreRun(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			options, _ := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeRequestDiverged)
			options.CiRecord = apitest.NewCIRecordRig(t)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A failed CI job passes before the pre-run").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckKept))
			merged := apitest.CloseCheckStoredMerge(t, database, issue)
			apitest.DeliverCIRuns(t, options.CiRecord, apitest.CloseCheckRepo, merged, []map[string]any{apitest.CompletedRun(20, apitest.CiCheckRun, "failure")})
			if got := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "k1").PassStands.Answer; got != model.PassStandsNo {
				t.Fatalf("before the close k1 = %s, want no", got)
			}
			(*api.ServerDepsForTest(served)).CIEvidence = &closeCIReadMutation{read: core.DepsCiEvidenceForTest((*api.ServerDepsForTest(served))), then: func() {
				apitest.SeedExec(t, database, "the job passes after the live CI read", `
					update ci_check_runs set conclusion = 'success' where repo = $1 and head_sha = $2
				`, apitest.CloseCheckRepo, merged)
			}}
			reads := closeRequestLiveReads(served)

			apitest.RequireTaken(t, "the close after CI passes", closeRequestClose(t, handler, issue, path), http.StatusOK)
			if reads.Load() < 2 {
				t.Fatalf("the close made %d live reads, want a fresh attempt after its failed live answer changed", reads.Load())
			}
			apitest.CloseCheckStatus(t, database, issue, "done", true)
		})
	}
}

func TestACloseFencesTheAbsentJobAttestersInputs(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			records := &apitest.ListenerBridgeFixture{}
			records.Set(apitest.SettledBridgeFixture(""), true, nil)
			options, _ := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeRequestDiverged)
			options.CiRecords, options.StagedCI = records, true
			handler, database, _, _ := testserver.NewRegisteredTestServer(t, options)
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A tester is assigned after the reviewer's result is read").Key
			apitest.CloseCheckStoredMerge(t, database, issue)
			apitest.WriteHead(t, database, apitest.CloseCheckRepo, 70, apitest.HeadCommit, "open", issue)
			plan := apitest.DefaultPlanBody(apitest.DaemonSessionOf("CLOSE"), 1)
			plan["tasks"] = []map[string]any{{"id": "default", "steps": []string{"implementer", "reviewer", "acceptance:owner"}}}
			apitest.PutPlanRecordOK(t, handler, issue, uuid.NewString(), plan)
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			apitest.RequireTaken(t, "the reviewer's absent-job pass", testserver.RecordResult(t, handler, issue,
				apitest.ResultBody("fixture", "pass", apitest.HeadCommit, map[string]any{"role": "reviewer"})), http.StatusCreated)
			if check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "fixture"); check.PassStands.Answer != model.PassStandsYes {
				t.Fatalf("before assignment the reviewer's pass stands %+v, want yes", check.PassStands)
			}
			var assigned sync.Once
			records.BeforeRead = func(context.Context) {
				assigned.Do(func() {
					next := apitest.DefaultPlanBody(apitest.DaemonSessionOf("CLOSE"), 2)
					apitest.PutPlanRecordOK(t, handler, issue, uuid.NewString(), next)
				})
			}

			apitest.CloseCheckRefusal(t, closeRequestClose(t, handler, issue, path),
				http.StatusConflict, apitest.CloseCheckNotPassing, "fixture (no")
			apitest.CloseCheckStatus(t, database, issue, "triage", false)
			if check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "fixture"); check.PassStands.Answer == model.PassStandsYes {
				t.Fatalf("after the tester assignment the reviewer's result still passes: %+v", check)
			}
		})
	}
}

func TestACloseKeepsMalformedCIMapsScopedToItsCIReads(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		for _, ci := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/ci=%t", path.name, ci), func(t *testing.T) {
				t.Parallel()
				options, _ := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeRequestDiverged)
				options.CiRecord = apitest.NewCIRecordRig(t)
				handler, database, _, _ := testserver.NewRegisteredTestServer(t, options)
				issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A malformed CI map applies only to a CI check").Key
				attributes := apitest.CiCheckOrdinary
				if ci {
					attributes = apitest.CiCheckKept
				}
				apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", attributes))
				merged := apitest.CloseCheckStoredMerge(t, database, issue)
				if ci {
					apitest.DeliverCIRuns(t, options.CiRecord, apitest.CloseCheckRepo, merged, []map[string]any{apitest.CompletedRun(20, apitest.CiCheckRun, "success")})
				} else {
					testserver.CloseCheckResult(t, handler, issue, "k1", "pass", merged)
				}
				apitest.StoreCIChecksMap(t, database, apitest.CloseCheckRepo, apitest.CiMapCommit, nil, nil, nil)
				apitest.SeedExec(t, database, "an imported map has an invalid job list", `
					update ci_check_maps set entries = '{"go-test": 1}'::jsonb where repo = $1
				`, apitest.CloseCheckRepo)

				answer := closeRequestClose(t, handler, issue, path)
				if ci {
					apitest.CloseCheckRefusal(t, answer, http.StatusServiceUnavailable, "ISSUE_CHECKS_UNREADABLE", "k1 (unknown, read_failed)")
					apitest.CloseCheckStatus(t, database, issue, "triage", false)
				} else {
					apitest.RequireTaken(t, "the non-CI close", answer, http.StatusOK)
					apitest.CloseCheckStatus(t, database, issue, "done", true)
				}
			})
		}
	}
}

type closeCaptureFailure struct {
	armed atomic.Bool
	fired atomic.Bool
}

func (f *closeCaptureFailure) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "ci.formers, ci.records") && f.armed.CompareAndSwap(true, false) {
		f.fired.Store(true)
		failed, cancel := context.WithCancel(ctx)
		cancel()
		return failed
	}
	return ctx
}

func (*closeCaptureFailure) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAFailedClosePrepareStillFlushesItsPendingWholeRead(t *testing.T) {
	t.Parallel()
	hook := &closeCaptureFailure{}
	runs := apitest.NewCheckRunsFake()
	runs.Record = apitest.NewListenerCIRig(t)
	options, _ := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeRequestDiverged,
		apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", Handler: runs.Serve})
	options.Store, options.Tracer = storetest.Open(t), hook
	options.StagedCI, options.CiRecords = true, runs.Record.Reader
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A pending CI request outlives a failed capture").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	merged := apitest.CloseCheckStoredMerge(t, database, issue)
	testserver.CloseCheckResult(t, handler, issue, "k1", "pass", merged)
	apitest.WriteHead(t, database, apitest.CloseCheckRepo, 13, apitest.HeadCommit, "open", issue)
	runs.Set(apitest.HeadCommit, apitest.CompletedRun(21, apitest.CiCheckRun, "success"), apitest.CompletedRun(22, apitest.CiCheckRun, "success"))
	apitest.DeliverListenerCIRuns(t, runs.Record, apitest.CloseCheckRepo, 13, apitest.HeadCommit, []map[string]any{apitest.CompletedRun(21, apitest.CiCheckRun, "success")})
	ctx := store.WithoutBeforeCommit(checkkit.WithCloseRequest(t.Context()))
	checks, reader, err := checkkit.ServerDiscoverIssueChecksForTest(served.Server, ctx, issue, checkkit.NoCommitNamedForTest, false, nil, nil, *checkkit.NewResultsViewForTest(core.ResultsViewFieldsForTest{CloseChecks: true}), nil)
	if err != nil {
		t.Fatal(err)
	}
	check := displaymodel.CheckBlock{IssueKey: issue, BlockID: "k1", CICheck: apitest.CiCheckRun}
	checkkit.LiveFactsReadMissedCIForTest(reader.Live(), ctx, issue, []checkkit.MissedCIForTest{*checkkit.NewMissedCIForTest(checkkit.MissedCIFieldsForTest{
		Proved:     []checkkit.ProvedCIForTest{*checkkit.NewProvedCIForTest(core.ProvedCIFieldsForTest{Check: &check, Name: apitest.CiCheckRun, Heads: []delivery.NewestHead{{Repo: apitest.CloseCheckRepo, Number: 13, HeadSHA: apitest.HeadCommit}}})},
		Attributed: []delivery.AttributedHead{{Repo: apitest.CloseCheckRepo, Number: 13, HeadSHA: apitest.HeadCommit, Open: true}},
	})})
	if len(checkkit.CloseRequestPendingWholeReadsForTest(checkkit.LiveFactsRequestOfForTest(reader.Live(), ctx))) != 1 {
		t.Fatal("the pre-run's CI fill queued no whole-read request")
	}
	var authorityChecks int
	read := checkkit.NewCloseCheckReadForTest(checkkit.CloseCheckReadFieldsForTest{Authorize: func(context.Context) error {
		authorityChecks++
		return nil
	}})
	hook.armed.Store(true)

	_, err = issuekit.ServerRunCloseChecksForTest(served.Server, ctx, database.Pool, issue, read, reader, checks.Checks)
	if err == nil || !errors.Is(err, context.Canceled) || !hook.fired.Load() {
		t.Fatalf("the failed capture returned %v (hook fired=%t), want its original cancellation", err, hook.fired.Load())
	}
	if authorityChecks != 1 {
		t.Fatalf("the failed pre-run rechecked authority %d times before its CI flush, want once", authorityChecks)
	}
	if asked := apitest.CiReadWholeSHA(t, database, apitest.CloseCheckRepo, 13); asked != apitest.HeadCommit {
		t.Fatalf("the failed prepare left a whole-read request at %q, want %s", asked, apitest.HeadCommit)
	}
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
}

func TestACapturedCICloseKeepsItsPolicyAndRecords(t *testing.T) {
	t.Parallel()
	options, _ := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeRequestDiverged)
	options.CiRecord = apitest.NewCIRecordRig(t)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Captured CI needs no live source").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckKept))
	merged := apitest.CloseCheckStoredMerge(t, database, issue)
	apitest.DeliverCIRuns(t, options.CiRecord, apitest.CloseCheckRepo, merged, []map[string]any{apitest.CompletedRun(20, apitest.CiCheckRun, "success")})
	ctx := store.WithoutBeforeCommit(checkkit.WithCloseRequest(t.Context()))
	_, reader, err := closeDifferentialLive(ctx, served, issue)
	if err != nil {
		t.Fatal(err)
	}
	read := checkkit.NewCloseCheckReadForTest(checkkit.CloseCheckReadFieldsForTest{Copies: checkkit.CloseCopiesOfForTest(reader)})
	(*checkkit.CloseCheckReadRunForTest(read)), err = issuekit.ServerCloseRunOfForTest(served.Server, ctx, reader)
	if err != nil {
		t.Fatal(err)
	}
	view, err := issuekit.ServerCaptureCloseViewForTest(served.Server, ctx, database.Pool, issue, read, checkkit.CloseRunQueriesForTest((*checkkit.CloseCheckReadRunForTest(read)), nil, checkkit.CloseCheckReadCopiesForTest(read)))
	if err != nil {
		t.Fatal(err)
	}
	remote := checkkit.CloseCheckReadRemoteForTest(read, ctx)
	apitest.SeedExec(t, database, "the stored CI verdict changes after capture", `
		update ci_check_runs set conclusion = 'failure' where repo = $1 and head_sha = $2
	`, apitest.CloseCheckRepo, merged)
	(*api.ServerDepsForTest(served)).DispatchChecks.Approval.Name = apitest.CiCheckRun
	(*api.ServerDepsForTest(served)).DispatchChecks.Approval.AppID = cichecks.GitHubActionsAppID
	(*api.ServerDepsForTest(served)).CIEvidence = apitest.FailingCIEvidence{}
	(*checkkit.CloseRunLiveForTest((*checkkit.CloseCheckReadRunForTest(read)))) = nil
	captured, err := issuekit.ServerDecideFromStorageForTest(served.Server, ctx, issue, read, view, false, remote, nil)
	if err != nil {
		t.Fatal(err)
	}
	if checkkit.CloseMissesAnyForTest((*checkkit.StoredDecisionMissesForTest(&captured))) || checkkit.StoredDecisionAnswersForTest(&captured)["k1"] != model.PassStandsYes {
		t.Fatalf("captured CI after later writes = %+v, want its captured pass", captured)
	}
	bad := *view
	badCI := *(*issuekit.CloseViewStoredForTest(view))
	(*checkkit.CloseCIRecordsForTest(&badCI)) = cievents.HeadRecords{}
	(*issuekit.CloseViewStoredForTest(&bad)) = &badCI
	missing, err := issuekit.ServerDecideFromStorageForTest(served.Server, ctx, issue, read, &bad, false, remote, nil)
	if err != nil && !errors.Is(err, checkkit.ErrCloseFactMissingForTest) {
		t.Fatal(err)
	}
	if !checkkit.CloseMissesAnyForTest((*checkkit.StoredDecisionMissesForTest(&missing))) {
		t.Fatal("a captured CI view without its record reported no miss")
	}
}

func TestAVerifiedCloseLeavesAnUnneededLinkedMergeUnstored(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		mode    string
		results closeLinkedResults
		needed  bool
	}{
		{name: "stored_alternative", mode: "store_fails", results: closeOwnPassNewest},
		{name: "only_linked_pass", mode: "store_fails", results: closeLinkedPassAlone, needed: true},
		{name: "needed_stored", mode: "stored", results: closeLinkedPassAlone, needed: true},
		{name: "needed_rejected", mode: "rejected", results: closeLinkedPassAlone, needed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := closeUnreadLinkedMergeRig(row.mode, row.results)(t, closeByPatch)
			apitest.PublishGatedSteps(t, rig.handler, "CLOSE", []string{model.GatedStepCriteria})
			_, artifact, err := issuekit.Of(rig.served.Server).ReadCloseCheckInputs(t.Context(), rig.database.Pool, rig.issue, true)
			if err != nil {
				t.Fatal(err)
			}
			apitest.ApproveVersion(t, rig.handler, artifact.ID, "alice", 1)
			apitest.VerifyFixturePullRepository(t, rig.database, apitest.CloseCheckRepo, 12)
			apitest.WriteBranchAnswer(t, rig.database, apitest.CloseCheckRepo, "main", closeLinkedOwnMerge, true)
			apitest.SeedExec(t, rig.database, "the stored default branch of the delivered repository", `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing
			`, apitest.CloseCheckRepo)
			for _, statement := range []string{
				`create sequence close_merge_writes`,
				`create function count_close_merge_write() returns trigger language plpgsql as $$
				begin
					perform nextval('close_merge_writes');
					return new;
				end $$`,
				`create trigger count_close_merge_write before insert or update on pull_request_heads
					for each row when (new.number = 70) execute function count_close_merge_write()`,
			} {
				apitest.SeedExec(t, rig.database, "count attempts to persist the linked merge", statement)
			}
			var confirmations, asked atomic.Int64
			(*api.ServerCloseConfirmingForTest(rig.served)) = func(context.Context, string) func() {
				confirmations.Add(1)
				before := rig.sent()
				return func() { asked.Add(int64(rig.sent() - before)) }
			}
			status := closeMatrixStatus(t, rig.database, rig.issue)
			expected := apitest.IssueLastSeq(t, rig.database, rig.issue)
			answer := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.issue+"/close", map[string]any{
				"request_id": uuid.NewString(), "expected_revision": expected,
			}, "alice")
			wantConfirmations := int64(1)
			if row.needed && row.mode != "stored" {
				apitest.CloseCheckRefusal(t, answer, closeChanged.status, closeChanged.code, closeChanged.names...)
				apitest.CloseCheckStatus(t, rig.database, rig.issue, status, false)
				wantConfirmations = issuekit.CloseCheckAttempts
			} else {
				record := testserver.WantClosed(t, answer, core.CloseOutcomeClosedForTest)
				if record.ExpectedRevision != int64(expected) {
					t.Errorf("the verified close used revision %d, want %d", record.ExpectedRevision, expected)
				}
				apitest.CloseCheckStatus(t, rig.database, rig.issue, "done", true)
				if row.needed {
					wantConfirmations = 2
				}
			}
			if got := confirmations.Load(); got != wantConfirmations {
				t.Errorf("the verified close confirmed %d reads, want %d", got, wantConfirmations)
			}
			if got := asked.Load(); got != 0 {
				t.Errorf("the verified close's confirmations asked GitHub %d times, want none", got)
			}
			var writes int
			if err := rig.database.Pool.QueryRow(t.Context(), `select case when is_called then last_value else 0 end
				from close_merge_writes`).Scan(&writes); err != nil {
				t.Fatal(err)
			}
			if row.needed && row.mode != "rejected" && writes == 0 || !row.needed && writes != 0 {
				t.Errorf("the verified close attempted %d linked merge writes with needed=%t mode=%s, want writes only when needed and accepted", writes, row.needed, row.mode)
			}
			if row.mode == "stored" {
				if got := apitest.CountRows(t, rig.database, `select count(*) from pull_request_heads
					where repo = $1 and number = 70 and merge_commit_sha = $2`, closeTools, closeLinkedToolsMerge); got != 1 {
					t.Errorf("the verified close stored the linked merge commit in %d rows, want one", got)
				}
			}
			if got := apitest.CountRows(t, rig.database, `select count(*) from events where issue_key = $1
				and type in ($2, $3)`, rig.issue, model.IssuePullRequestAttributionChanged.Type(), delivery.FinalizedEventType); got != 0 {
				t.Errorf("the verified close appended %d merge attribution or finalization events, want none", got)
			}
			rig.check(t, closeByVerifiedPost, answer)
		})
	}
}
