//go:build testhooks

package closes_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestatetest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func closeCheckPatch(t *testing.T, handler http.Handler, issue, status string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": status}, "alice")
}

func closeCheckNoChanges(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	changed, ok := apitest.DecodeBody[map[string]any](t, response)["changed"].([]any)
	if !ok || len(changed) != 0 {
		t.Errorf("status change refusal = %s, want changed: []", response.Body.String())
	}
}

func closeCheckRunsOptions(t *testing.T, serve http.HandlerFunc) testserver.TestServerOptions {
	t.Helper()
	options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", Handler: serve})
	options.StagedCI = true
	return options
}

func closeCheckRunsServed(t *testing.T, serve http.HandlerFunc, records *apitest.ListenerCIRig) (http.Handler, *store.Store, *api.ServerForTest) {
	t.Helper()
	options := closeCheckRunsOptions(t, serve)
	if records != nil {
		options.CiRecords = records.Reader
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	return handler, database, served
}

func closeGitHubCheckRuns(t *testing.T) (http.Handler, *store.Store, *apitest.CheckRunsFake) {
	t.Helper()
	fake := apitest.NewCheckRunsFake()
	handler, database, _ := closeCheckRunsServed(t, fake.Serve, nil)
	return handler, database, fake
}

func TestACloseOfAnIssueWithNoMergedPullRequestIsTakenWhateverItsChecks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, state string }{
		{"no pull request", ""},
		{"open pull request", "open"},
		{"closed unmerged pull request", "closed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			handler, database := testserver.ResultsGitHub(t, map[string]bool{apitest.CloseCheckRepo: true}, func(string, string) string { return "diverged" })
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, row.name).Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
			if row.state != "" {
				apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{Repo: apitest.CloseCheckRepo, Number: 12, State: row.state, Issue: issue})
			}
			testserver.CloseCheckResult(t, handler, issue, "k1", "fail", fmt.Sprintf("%040d", 12))

			apitest.RequireTaken(t, "close with no merged pull request", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
			apitest.CloseCheckStatus(t, database, issue, "done", true)
		})
	}
}

func TestAnIssueWithNoMergedPullRequestReadsNoCheck(t *testing.T) {
	t.Parallel()
	github := &apitest.LinkedGitHub{}
	handler, database, _ := testserver.LinkedRepositoriesGitHubWith(t, github, testserver.TestServerOptions{StagedCI: true})
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Open pull request with a CI check").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckKept))
	apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{Repo: apitest.CloseCheckRepo, Number: 12, State: "open", Issue: issue})

	before := len(github.Requests())
	apitest.ReadResults(t, handler, issue)
	requests := github.Requests()
	want := "GET /repos/" + apitest.CloseCheckRepo + "/commits/" + fmt.Sprintf("%040d", 12) + "/check-runs"
	if !slices.Contains(requests[before:], want) {
		t.Fatalf("results asked GitHub for %v, want %s", requests[before:], want)
	}

	apitest.RequireTaken(t, "close with only an open pull request", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	if got := github.Requests()[len(requests):]; len(got) != 0 {
		t.Errorf("close asked GitHub for %v, want no request", got)
	}
	apitest.CloseCheckStatus(t, database, issue, "done", true)
}

func TestACloseOfAMergedIssueWhoseStoredParentsLoopAnswers500(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Merged below a loop of parents").Key
	filed := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "CLOSE", "title": "Its parent and its child"}, "alice")
	apitest.RequireTaken(t, "file the other issue of the loop", filed, http.StatusCreated)
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	apitest.CloseCheckStoredMerge(t, database, issue)
	apitest.SeedExec(t, database, "a loop of parents", `update issues set parent_key = case key when $1 then $2 else $1 end where key in ($1, $2)`,
		issue, apitest.DecodeBody[model.Issue](t, filed).Key)

	apitest.RequireRefused(t, closeCheckPatch(t, handler, issue, "done"), http.StatusInternalServerError, "INTERNAL")
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
}

func TestACloseOfAMergedIssueWithNoVerificationDocumentIsTaken(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Merged without a Verification document").Key
	apitest.CloseCheckStoredMerge(t, database, issue)

	apitest.RequireTaken(t, "close without a Verification document", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	apitest.CloseCheckStatus(t, database, issue, "done", true)
}

func TestACloseIsRefusedWhileACheckHasNoPass(t *testing.T) {
	t.Parallel()
	github := &apitest.LinkedGitHub{}
	handler, database := testserver.LinkedRepositoriesGitHub(t, github)
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Merged with no result").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	apitest.CloseCheckStoredMerge(t, database, issue)

	before := len(github.Requests())
	answer := closeCheckPatch(t, handler, issue, "done")
	if got := github.Requests()[before:]; len(got) != 0 {
		t.Errorf("close with no recorded result and no CI check asked GitHub for %v, want no request", got)
	}
	apitest.RequireRefused(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, no_result)")
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
}

func TestACloseIsRefusedWhileACheckFailsOnAnIssueWithAMergedPullRequest(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHub(t, map[string]bool{apitest.CloseCheckRepo: true}, func(string, string) string { return "diverged" })
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Merged with a failing check").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	head := apitest.CloseCheckStoredMerge(t, database, issue)
	testserver.CloseCheckResult(t, handler, issue, "k1", "fail", head)

	apitest.RequireRefused(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, fail)")
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
	if got := apitest.CountRows(t, database, `select count(*) from events where issue_key = $1 and type = 'issue.closed'`, issue); got != 0 {
		t.Errorf("refusal appended %d issue.closed events on %s, want none", got, issue)
	}
}

func TestACloseIsTakenOnceEveryCheckPasses(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHub(t, map[string]bool{apitest.CloseCheckRepo: true}, func(string, string) string { return "diverged" })
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Merged with a passing check").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	head := apitest.CloseCheckStoredMerge(t, database, issue)
	testserver.CloseCheckResult(t, handler, issue, "k1", "pass", head)

	apitest.RequireTaken(t, "close when the check passes at the final head", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	apitest.CloseCheckStatus(t, database, issue, "done", true)
}

// The write of a version can leave its block index to the background pass. Until that pass, the
// index holds the check's words from before the write.
func TestAPassOfEarlierWordsHoldsNoCloseWhileTheIndexIsOwed(t *testing.T) {
	t.Parallel()
	const (
		bound    = 20
		before   = "The server builds at the head."
		reworded = "The server builds and starts at the head."
	)
	check := func(words string) string {
		return ":::check{#k1 " + apitest.CiCheckOrdinary + "}\n" + words + "\n:::\n"
	}
	rows := "\n" + strings.Repeat("A line of its own.\n\n", bound)
	edit := func(ops ...map[string]string) func(*testing.T, http.Handler, string, string) {
		return func(t *testing.T, handler http.Handler, _, document string) {
			testserver.AgentEdit(t, handler, document, 2, append(ops, map[string]string{"op": "insert", "markdown": rows, "after": "end"})...)
		}
	}
	upload := func(words string) func(*testing.T, http.Handler, string, string) {
		return func(t *testing.T, handler http.Handler, issue, _ string) {
			apitest.CloseCheckDocument(t, handler, issue, check(words)+rows)
		}
	}
	for _, row := range []struct {
		name  string
		write func(t *testing.T, handler http.Handler, issue, document string)
		moved bool
	}{
		{"an agent's edit that changes the words", edit(map[string]string{"op": "replace", "find": before, "with": reworded}), true},
		{"an agent's edit that keeps the words", edit(), false},
		{"an upload that changes the words", upload(reworded), true},
		{"an upload that keeps the words", upload(before), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" })
			options.DeferBlockIndexBlocks = bound
			handler, database, deps := testserver.NewTestServer(t, options)
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, row.name).Key
			apitest.CloseCheckDocument(t, handler, issue, check(before))
			head := apitest.CloseCheckStoredMerge(t, database, issue)
			testserver.CloseCheckResult(t, handler, issue, "k1", "pass", head)
			read := apitest.ReadResults(t, handler, issue)
			if stands := apitest.CheckOf(t, read, "k1").PassStands; stands.Answer != "yes" {
				t.Fatalf("before the write, k1 stands %+v, want yes", stands)
			}
			document := read.VerificationArtifactID
			apitest.RequireIndexedAt(t, database, document, 1)

			row.write(t, handler, issue, document)
			if indexed := apitest.BlockIndexVersion(t, database, document); indexed != nil {
				t.Fatalf("the write indexed version %d itself, want its index left to the pass", *indexed)
			}
			standing := func(when, want string) {
				t.Helper()
				if stands := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "k1").PassStands; stands.Answer != want {
					t.Errorf("%s, k1 stands %+v, want %s", when, stands, want)
				}
			}
			if !row.moved {
				standing("while the index is owed", "yes")
				apitest.RequireTaken(t, "close with a pass of these words", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
				apitest.CloseCheckStatus(t, database, issue, "done", true)
				return
			}
			standing("while the index is owed", "no")
			apitest.RequireRefused(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, no_result)")
			apitest.CloseCheckStatus(t, database, issue, "triage", false)

			testserver.ReconcileBlockIndexPass(t, deps)
			apitest.RequireIndexedAt(t, database, document, 2)
			standing("after the pass", "no")
			apitest.RequireRefused(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, no_result)")
		})
	}
}

func TestACloseIsTakenOnceAnInapplicableCheckIsRemoved(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHub(t, map[string]bool{apitest.CloseCheckRepo: true}, func(string, string) string { return "diverged" })
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Merged with a check that no longer applies").Key
	kept := apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary)
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary)+"\n"+kept)
	head := apitest.CloseCheckStoredMerge(t, database, issue)
	testserver.CloseCheckResult(t, handler, issue, "k1", "fail", head)
	testserver.CloseCheckResult(t, handler, issue, "k2", "pass", head)

	apitest.RequireRefused(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, fail)")
	apitest.CloseCheckDocument(t, handler, issue, kept)
	apitest.RequireTaken(t, "close after removing the failing check", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	apitest.CloseCheckStatus(t, database, issue, "done", true)
}

func TestALinkedMergedPullRequestInAnotherRepositoryHoldsTheClose(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Merged in a linked repository").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	apitest.LinkPullRequests(t, handler, issue, "https://github.com/acme/gadgets/pull/5")
	apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{Repo: "acme/gadgets", Number: 5, State: "merged", MergedAt: &apitest.MergedHeadsAt})

	apitest.RequireRefused(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, no_result)")
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
}

// TestALinkedMergedPullRequestReadThroughAForkHoldsNoClose: the issue links a merged pull request in
// another repository, acme/gadgets#5, read through a fork (read_via). Main's read of the issue's
// heads asked read_via is null in its linked arm, so main's close saw no merged pull request, took
// the close whatever the checks said, and asked GitHub nothing. This branch takes it the same way
// (mainCloseHeads). The control is the same link to a row main held (read_via null): the close is
// held, as TestALinkedMergedPullRequestInAnotherRepositoryHoldsTheClose shows. The one-patch cases
// link the pull request in the patch that closes the issue (proposedCloseBasis): with a row main
// held, the merged pull request changes the close basis and the patch is refused, as
// TestLinkingAMergedPullRequestAndClosingInOnePatchChangesNeitherField shows; read through a fork,
// main's proposed basis held no merged pull request, so the patch closes the issue and saves the link.
//
// Mutant: the close checks hold every row the read returns (no mainCloseHeads), so the merged row
// main did not hold starts the close-check read and holds the close, or changes the proposed basis.
func TestALinkedMergedPullRequestReadThroughAForkHoldsNoClose(t *testing.T) {
	t.Parallel()
	const url = "https://github.com/acme/gadgets/pull/5"
	for _, row := range []struct {
		name, readVia   string
		taken, onePatch bool
	}{
		{name: "control, read_via null", readVia: ""},
		{name: "read through a fork", readVia: "acme/gizmos", taken: true},
		{name: "control, linked in the closing patch, read_via null", readVia: "", onePatch: true},
		{name: "linked in the closing patch, read through a fork", readVia: "acme/gizmos", taken: true, onePatch: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			github := &apitest.LinkedGitHub{}
			handler, database, _ := testserver.LinkedRepositoriesGitHubWith(t, github, testserver.TestServerOptions{StagedCI: true})
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, row.name).Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
			if !row.onePatch {
				apitest.LinkPullRequests(t, handler, issue, url)
			}
			apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{Repo: "acme/gadgets", Number: 5, State: "merged", MergedAt: &apitest.MergedHeadsAt})
			if row.readVia != "" {
				if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads set read_via = $1, head_repo = $1
					where repo = 'acme/gadgets' and number = 5`, row.readVia); err != nil {
					t.Fatalf("read acme/gadgets#5 through %s: %v", row.readVia, err)
				}
			}
			before := len(github.Requests())
			var response *httptest.ResponseRecorder
			if row.onePatch {
				response = apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
					"status": "done", "external_links": []map[string]string{{"url": url}},
				}, "alice")
			} else {
				response = closeCheckPatch(t, handler, issue, "done")
			}
			made := github.Requests()[before:]
			links := apitest.CountRows(t, database, `select count(*) from issue_external_links where issue_key = $1`, issue)
			if !row.taken {
				if response.Code == http.StatusOK {
					t.Fatalf("control: the close of an issue linking a merged pull request main held was taken: %s", response.Body.String())
				}
				if row.onePatch {
					apitest.RequireRefused(t, response, http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED", "save the links")
				}
				apitest.CloseCheckStatus(t, database, issue, "triage", false)
				return
			}
			apitest.RequireTaken(t, "close beside a merged pull request main did not hold", response, http.StatusOK)
			apitest.CloseCheckStatus(t, database, issue, "done", true)
			if links != 1 {
				t.Errorf("the issue holds %d links after the close, want the one link", links)
			}
			if !row.onePatch && len(made) != 0 {
				t.Errorf("the close asked GitHub for %v, where main held no merged pull request and asked nothing", made)
			}
		})
	}
}

func TestLinkingAMergedPullRequestAndClosingInOnePatchChangesNeitherField(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Add a merged pull request and close").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	const url = "https://github.com/acme/gadgets/pull/5"
	apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{Repo: "acme/gadgets", Number: 5, State: "merged", MergedAt: &apitest.MergedHeadsAt})

	answer := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
		"status": "done", "external_links": []map[string]string{{"url": url}},
	}, "alice")
	apitest.RequireRefused(t, answer, http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED", "save the links")
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
	if got := apitest.CountRows(t, database, `select count(*) from issue_external_links where issue_key = $1`, issue); got != 0 {
		t.Fatalf("refused patch stored %d links on %s, want none", got, issue)
	}

	apitest.LinkPullRequests(t, handler, issue, url)
	apitest.RequireRefused(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, no_result)")
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
}

func TestAStatusChangeDryRunCarryingTheRequestsLinkAnswersTheBasisRefusal(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Preview a close that links merged work").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	const url = "https://github.com/acme/gadgets/pull/5"
	apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{Repo: "acme/gadgets", Number: 5, State: "merged", MergedAt: &apitest.MergedHeadsAt})
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, apitest.LegionStatusChangePath(issue)},
		{http.MethodPatch, "/api/v2/issues/" + issue},
	} {
		t.Run(route.method, func(t *testing.T) {
			fields := map[string]any{"status": "done", "dry_run": true}
			apitest.RequireTaken(t, "preview without the proposed link",
				apitest.DispatchRequest(t, handler, route.method, route.path, fields, "alice"), http.StatusOK)
			fields["external_links"] = []map[string]string{{"url": url}}
			refusal := apitest.DispatchRequest(t, handler, route.method, route.path, fields, "alice")
			apitest.RequireRefused(t, refusal, http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED", "save the links")
			closeCheckNoChanges(t, refusal)
		})
	}
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
	if got := apitest.CountRows(t, database, `select count(*) from issue_external_links where issue_key = $1`, issue); got != 0 {
		t.Fatalf("dry run stored %d links, want none", got)
	}

	apitest.LinkPullRequests(t, handler, issue, url)
	sameBasis := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.LegionStatusChangePath(issue), map[string]any{
		"status": "done", "dry_run": true, "external_links": []map[string]string{{"url": url}},
	}, "alice")
	apitest.RequireRefused(t, sameBasis, http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, no_result)")
	closeCheckNoChanges(t, sameBasis)
}

func TestAChangedCloseBasisTakesPrecedenceOverAnUnreadableCurrentCheck(t *testing.T) {
	t.Parallel()
	handler, database, github := closeGitHubCheckRuns(t)
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Change a basis with an unreadable CI check").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckKept))
	head := apitest.CloseCheckStoredMerge(t, database, issue)
	apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{Repo: "acme/gadgets", Number: 5, State: "merged", MergedAt: &apitest.MergedHeadsAt})
	github.FailWith(http.StatusBadGateway)
	apitest.RequireRefused(t, closeCheckPatch(t, handler, issue, "done"), http.StatusServiceUnavailable, apitest.CloseCheckUnreadable, "k1 (unknown, read_failed)")
	before := github.Reads(head)
	stored := apitest.ParityStored(t, database)

	for _, route := range []struct {
		name, method, path string
		dryRun             bool
	}{
		{"status change preview", http.MethodPost, apitest.LegionStatusChangePath(issue), true},
		{"PATCH preview", http.MethodPatch, "/api/v2/issues/" + issue, true},
		{"PATCH write", http.MethodPatch, "/api/v2/issues/" + issue, false},
	} {
		t.Run(route.name, func(t *testing.T) {
			fields := map[string]any{"status": "done", "external_links": []map[string]string{{"url": "https://github.com/acme/gadgets/pull/5"}}}
			if route.dryRun {
				fields["dry_run"] = true
			}
			response := apitest.DispatchRequest(t, handler, route.method, route.path, fields, "alice")
			apitest.RequireRefused(t, response, http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED", "save the links")
			if route.dryRun {
				closeCheckNoChanges(t, response)
			}
		})
	}
	if got := github.Reads(head); got != before {
		t.Errorf("basis refusals read current CI check %d times, want none", got-before)
	}
	if got := apitest.ParityStored(t, database); got != stored {
		t.Fatal("a basis refusal stored discovery or wrote an event")
	}
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
	if got := apitest.CountRows(t, database, `select count(*) from issue_external_links where issue_key = $1`, issue); got != 0 {
		t.Fatalf("a basis refusal stored %d links, want none", got)
	}
}

func TestAStatusChangeDryRunUsesTheProposedRepositoryAndParent(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Preview a changed repository").Key
	parentAnswer := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]string{"project": "CLOSE", "title": "Parent in a different repository", "repo": "acme/gadgets"}, "alice")
	apitest.RequireTaken(t, "create prospective parent", parentAnswer, http.StatusCreated)
	parent := apitest.DecodeBody[model.Issue](t, parentAnswer).Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	apitest.LinkPullRequests(t, handler, issue, "https://github.com/acme/widgets/pull/5")
	apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{Repo: apitest.CloseCheckRepo, Number: 5, State: "merged", MergedAt: &apitest.MergedHeadsAt})
	path := apitest.LegionStatusChangePath(issue)
	apitest.RequireTaken(t, "same-repository link is not a merged basis by itself", apitest.DispatchRequest(t, handler, http.MethodPost, path,
		map[string]any{"dry_run": true, "status": "done"}, "alice"), http.StatusOK)

	for field, value := range map[string]string{"repo": "acme/gadgets", "parent": parent} {
		t.Run(field, func(t *testing.T) {
			fields := map[string]any{"status": "done", field: value}
			real := apitest.DispatchRequest(t, handler, http.MethodPost, path, fields, "alice")
			apitest.RequireRefused(t, real, http.StatusBadRequest, "STATUS_CHANGE_INPUT", "require dry_run")
			fields["dry_run"] = true
			preview := apitest.DispatchRequest(t, handler, http.MethodPost, path, fields, "alice")
			apitest.RequireRefused(t, preview, http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED", "save the links")
			closeCheckNoChanges(t, preview)
		})
	}
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
	if got := apitest.CountRows(t, database, `select count(*) from issues where key = $1 and repo is null and parent_key is null`, issue); got != 1 {
		t.Fatalf("the dry runs changed the issue's repository or parent")
	}
}

func TestAStatusChangeDryRunWithASelfParentKeepsItsClosePreview(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Preview a close naming itself as parent").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	apitest.SettleIssue(t, deps.Docs.(*docs.Service), issue)
	before := apitest.ReadIssueDetail(t, handler, issue).LastSeq
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, apitest.LegionStatusChangePath(issue)},
		{http.MethodPatch, "/api/v2/issues/" + issue},
	} {
		t.Run(route.method, func(t *testing.T) {
			preview := apitest.DispatchRequest(t, handler, route.method, route.path, map[string]any{
				"status": "done", "dry_run": true, "parent": issue,
			}, "alice")
			apitest.RequireTaken(t, "preview a close naming itself as parent", preview, http.StatusOK)
			if got := preview.Header().Get("Content-Type"); got != "application/json" {
				t.Errorf("preview Content-Type = %q, want application/json", got)
			}
			if got, want := testserver.ChangedOf(t, preview), []string{issue + " done under "}; !slices.Equal(got, want) {
				t.Errorf("planned steps = %v, want %v", got, want)
			}
		})
	}
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
	if got := apitest.ReadIssueDetail(t, handler, issue).LastSeq; got != before {
		t.Errorf("preview moved the issue's sequence from %d to %d", before, got)
	}
	if got := apitest.CountRows(t, database, `select count(*) from issues where key = $1 and parent_key is null`, issue); got != 1 {
		t.Error("preview changed the issue's parent")
	}
}

func TestAClosingPatchSettlesBrowserEditsBeforeRefusingAnInvalidParent(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, BrowserPeers: true})
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Settle a browser edit before checking the close's parent")
	documents := deps.Docs.(*docs.Service)
	apitest.SettleIssue(t, documents, issue.Key)
	versions := apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID)
	if len(versions) == 0 {
		t.Fatal("the original spec has no saved version")
	}
	version := versions[len(versions)-1].Number
	sequence := apitest.ReadIssueDetail(t, handler, issue.Key).LastSeq
	const pending = "A browser edit not settled yet.\n"
	apitest.WriteBrowserDocument(t, documents, issue.PrimaryArtifactID, pending)
	testwait.Until(t, "the browser edit to owe settlement", func() (bool, bool) {
		owed := apitest.DocumentOwesSettlement(t, database, issue.PrimaryArtifactID)
		return owed, owed
	})
	if got := len(apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID)); got != len(versions) {
		t.Fatalf("before the close, the spec has %d saved versions, want %d", got, len(versions))
	}
	if got := apitest.ReadIssueDetail(t, handler, issue.Key).LastSeq; got != sequence {
		t.Fatalf("before the close, the issue's sequence = %d, want %d", got, sequence)
	}

	answer := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{
		"status": "done", "parent": issue.Key, "expected_sequence": sequence,
	}, "alice")
	apitest.RequireRefused(t, answer, http.StatusConflict, "ISSUE_CHANGED")
	if got := answer.Header().Get("Content-Type"); got != apirefusal.ProblemContentType {
		t.Errorf("close refusal Content-Type = %q, want %s", got, apirefusal.ProblemContentType)
	}
	apitest.CloseCheckStatus(t, database, issue.Key, "triage", false)
	if got := apitest.ReadIssueDetail(t, handler, issue.Key).LastSeq; got <= sequence {
		t.Errorf("after settlement, the issue's sequence = %d, want more than %d", got, sequence)
	}
	if got := apitest.CountRows(t, database, `select count(*) from issues where key = $1 and parent_key is null`, issue.Key); got != 1 {
		t.Error("the refused close changed the issue's parent")
	}
	var number int
	var saved string
	if err := database.Pool.QueryRow(t.Context(), `
		select number, markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, issue.PrimaryArtifactID).Scan(&number, &saved); err != nil {
		t.Fatalf("read the latest saved spec version: %v", err)
	}
	if number != version+1 || saved != pending {
		t.Errorf("latest spec version = %d, %q; want version %d holding %q", number, saved, version+1, pending)
	}

	retry := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{
		"status": "done", "parent": issue.Key, "expected_sequence": apitest.ReadIssueDetail(t, handler, issue.Key).LastSeq,
	}, "alice")
	apitest.RequireRefused(t, retry, http.StatusBadRequest, "PARENT_INPUT", "own parent")
	apitest.CloseCheckStatus(t, database, issue.Key, "triage", false)
}

func TestLinkingAMergedPullRequestWithoutVerificationCanCloseInOnePatch(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Link a merge without Verification").Key
	apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{Repo: "acme/gadgets", Number: 5, State: "merged", MergedAt: &apitest.MergedHeadsAt})
	answer := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
		"status": "done", "external_links": []map[string]string{{"url": "https://github.com/acme/gadgets/pull/5"}},
	}, "alice")
	apitest.RequireTaken(t, "close without Verification", answer, http.StatusOK)
	apitest.CloseCheckStatus(t, database, issue, "done", true)
	if got := apitest.CountRows(t, database, `select count(*) from issue_external_links where issue_key = $1`, issue); got != 1 {
		t.Fatalf("successful patch stored %d links, want one", got)
	}
}

func TestAClosingPatchMayAlsoChangeTheParentOfTheIssue(t *testing.T) {
	t.Parallel()
	for _, approved := range []bool{false, true} {
		for _, joins := range []bool{true, false} {
			t.Run(fmt.Sprintf("the Verification is approved %t, the issue gets a parent %t", approved, joins), func(t *testing.T) {
				t.Parallel()
				handler, database := testserver.ResultsGitHub(t, map[string]bool{apitest.CloseCheckRepo: true}, func(string, string) string { return "diverged" })
				parent := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "The parent").Key
				created := apitest.CreateIssueRequest(t, handler, map[string]any{"project": "CLOSE", "title": "Closes and changes its parent"})
				issue := apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "create the issue", created, http.StatusCreated)).Key
				document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary)).Artifact.ID
				if approved {
					apitest.ApproveVersion(t, handler, document, "alice", 1)
				}
				testserver.CloseCheckResult(t, handler, issue, "k1", "pass", apitest.CloseCheckStoredMerge(t, database, issue))
				patch := func(fields map[string]any) {
					t.Helper()
					apitest.RequireTaken(t, fmt.Sprintf("patch %v", fields), apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, fields, "alice"), http.StatusOK)
				}
				after := any(parent)
				if !joins {
					patch(map[string]any{"parent": parent})
					after = nil
				}

				patch(map[string]any{"status": "done", "parent": after})
				apitest.CloseCheckStatus(t, database, issue, "done", true)
				if got := apitest.CountRows(t, database, `select count(*) from issues where key = $1 and parent_key is not distinct from $2`, issue, after); got != 1 {
					t.Errorf("the close left the issue without the parent %v", after)
				}
			})
		}
	}
}

func TestEveryCloseRouteMeetsTheChecks(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	number := 11
	for _, credential := range []string{apitest.LegionBrowserSignIn, apitest.LegionDaemonToken} {
		t.Run(credential, func(t *testing.T) {
			as := rig.Credential(t, credential)
			for _, route := range issuestatetest.ChildStatusRoutes {
				t.Run(route.Name, func(t *testing.T) {
					issue := rig.Issue(t, nil, "", "in_progress")
					apitest.CloseCheckDocument(t, rig.Handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
					number++
					apitest.WritePullRequestHeads(t, rig.Database, apitest.PullRequestHead{
						Repo: apitest.CloseCheckRepo, Number: number, State: "merged", Issue: issue, MergedAt: &apitest.MergedHeadsAt,
					})

					answer := route.Write(t, rig, as, issue, "done", false)
					apitest.RequireRefused(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, no_result)")
					if route.Cascade && !route.State {
						closeCheckNoChanges(t, answer)
					}
					apitest.CloseCheckStatus(t, rig.Database, issue, "in_progress", false)
				})
			}
		})
	}
}

func TestAStatusChangeDryRunAnswersTheChecksRefusal(t *testing.T) {
	t.Parallel()
	closeChecksOfChildren(t, true)
}

func TestIncludeChildrenStopsAtTheChildWhoseChecksDoNotPass(t *testing.T) {
	t.Parallel()
	closeChecksOfChildren(t, false)
}

func closeChecksOfChildren(t *testing.T, dryRun bool) {
	t.Helper()
	rig := testserver.NewLegionStatusRig(t)
	parent := rig.Issue(t, nil, "", "in_progress")
	sibling := rig.Issue(t, nil, parent, "todo")
	child := rig.Issue(t, nil, parent, "todo")
	grandchild := rig.Issue(t, nil, child, "todo")
	apitest.CloseCheckDocument(t, rig.Handler, child, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))

	preview := rig.AsPerson(t, http.MethodPost, apitest.LegionStatusChangePath(parent), map[string]any{
		"status": "done", "include_children": true, "dry_run": true,
	})
	apitest.RequireTaken(t, "preview the close before learning the merge", preview, http.StatusOK)
	want := []string{grandchild + " done under " + child, sibling + " done under " + parent,
		child + " done under " + parent, parent + " done under "}
	if got := testserver.ChangedOf(t, preview); !slices.Equal(got, want) {
		t.Fatalf("planned steps = %v, want %v", got, want)
	}

	apitest.CloseCheckStoredMerge(t, rig.Database, child)
	before := issuestatetest.ChildStatusSnapshotOf(t, rig, parent, sibling, child, grandchild)

	answer := rig.AsPerson(t, http.MethodPost, apitest.LegionStatusChangePath(parent), map[string]any{
		"status": "done", "include_children": true, "dry_run": dryRun,
	})
	apitest.RequireRefused(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, no_result)", "dispatch results --issue "+child)
	closeCheckNoChanges(t, answer)
	issuestatetest.RequireChildStatusUnchanged(t, rig, before, parent, sibling, child, grandchild)
}

func TestAReopenIsNotJudgedByTheChecks(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHub(t, map[string]bool{apitest.CloseCheckRepo: true}, func(string, string) string { return "diverged" })
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Done before Dispatch learned the merge").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	testserver.CloseCheckResult(t, handler, issue, "k1", "fail", fmt.Sprintf("%040d", 12))
	apitest.RequireTaken(t, "close before Dispatch stores a merge", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	apitest.CloseCheckStoredMerge(t, database, issue)

	apitest.RequireTaken(t, "reopen despite a failing check", closeCheckPatch(t, handler, issue, "backlog"), http.StatusOK)
	apitest.CloseCheckStatus(t, database, issue, "backlog", false)
}

func TestARepeatedCloseOfAnAlreadyClosedIssueReadsNoChecks(t *testing.T) {
	t.Parallel()
	handler, database, github := closeGitHubCheckRuns(t)
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Closed before the merge and pending job were known").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckKept))
	apitest.RequireTaken(t, "close before learning the merge or check", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	head := apitest.CloseCheckStoredMerge(t, database, issue)
	github.Set(head, apitest.PendingRun(12, apitest.CiCheckRun, "in_progress"))

	before := github.AllReads()
	answer := closeCheckPatch(t, handler, issue, "done")
	if got := github.AllReads() - before; got != 0 {
		t.Errorf("repeat close read %d GitHub check-run pages, want none", got)
	}
	beforeHead := github.Reads(head)
	check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "k1")
	if github.Reads(head) == beforeHead {
		t.Fatalf("control: results did not ask GitHub for check runs at %s", head)
	}
	apitest.AssertCI(t, check, apitest.CiCheckRun, model.CIStateNoResult, "not_completed", apitest.CiUnconcludedLineOf("k1", apitest.CiCheckRun, "not_completed"))

	apitest.RequireRefused(t, answer, http.StatusConflict, "ISSUE_CLOSED")
	apitest.CloseCheckStatus(t, database, issue, "done", true)
	if got := apitest.CountRows(t, database, `select count(*) from events where issue_key = $1 and type = 'issue.closed'`, issue); got != 1 {
		t.Errorf("issue.closed events on %s = %d, want only the initial close", issue, got)
	}
}

func TestACloseOfADoneIssueReadsItsChecksUntilItHasAClosingTime(t *testing.T) {
	t.Parallel()
	type route struct{ name, method, path, status string }
	state := route{"state", http.MethodPut, "/api/v2/issues/%s/state", "state"}
	statusChange := route{"status-change", http.MethodPost, "/api/v1/issues/%s/status-change", "status"}
	for _, row := range []struct {
		name, verdict  string
		closed         bool
		code, refusal  string
		closesOncePass route
	}{
		{name: "no closing time and an open check", code: apitest.CloseCheckNotPassing, refusal: "k1 (no, no_result)", closesOncePass: state},
		{name: "no closing time and a red check", verdict: "fail", code: apitest.CloseCheckNotPassing, refusal: "k1 (no, fail)", closesOncePass: statusChange},
		{name: "a closing time and an open check", closed: true, code: "ISSUE_CLOSED", refusal: "issue is closed"},
		{name: "a closing time and a red check", verdict: "fail", closed: true, code: "ISSUE_CLOSED", refusal: "issue is closed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler, database := testserver.ResultsGitHub(t, map[string]bool{apitest.CloseCheckRepo: true}, func(string, string) string { return "diverged" })
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Done with an open child").Key
			filed := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "CLOSE", "title": "The open child", "parent": issue}, "alice")
			apitest.RequireTaken(t, "file the open child", filed, http.StatusCreated)
			child := apitest.DecodeBody[model.Issue](t, filed).Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
			head := apitest.CloseCheckStoredMerge(t, database, issue)
			if row.verdict != "" {
				testserver.CloseCheckResult(t, handler, issue, "k1", row.verdict, head)
			}
			apitest.SeedExec(t, database, "a done issue", `update issues set status = 'done', closed_at = case when $2 then now() end where key = $1`, issue, row.closed)
			send := func(t *testing.T, to route, dryRun bool) *httptest.ResponseRecorder {
				t.Helper()
				request := apitest.NewDispatchRequest(t, to.method, fmt.Sprintf(to.path, issue),
					map[string]any{to.status: "done", "include_children": true, "dry_run": dryRun}, "bob")
				ctx, cancel := context.WithTimeout(request.Context(), 30*time.Second)
				defer cancel()
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request.WithContext(ctx))
				return response
			}
			moves := func(t *testing.T) int64 {
				t.Helper()
				return apitest.CountRows(t, database, `select count(*) from events where issue_key in ($1, $2) and type in ('issue.closed', 'issue.updated')`, issue, child)
			}

			for _, to := range []route{state, statusChange} {
				for _, dryRun := range []bool{true, false} {
					t.Run(fmt.Sprintf("%s/dry_run=%t", to.name, dryRun), func(t *testing.T) {
						before := moves(t)
						answer := send(t, to, dryRun)
						apitest.CloseCheckStatus(t, database, child, "triage", false)
						apitest.CloseCheckStatus(t, database, issue, "done", row.closed)
						if after := moves(t); after != before {
							t.Errorf("the refused close stored %d events, want none", after-before)
						}
						apitest.RequireRefused(t, answer, http.StatusConflict, row.code, row.refusal)
					})
				}
			}
			if row.closed {
				return
			}
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary))
			testserver.CloseCheckResult(t, handler, issue, "k2", "pass", head)
			apitest.RequireTaken(t, "close once its only check passes", send(t, row.closesOncePass, false), http.StatusOK)
			apitest.CloseCheckStatus(t, database, child, "done", true)
			apitest.CloseCheckStatus(t, database, issue, "done", true)
		})
	}
}

func TestTheOutageEndClosesAnIssueWithNoChecks(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOutageRig(t)
	join := rig.Send(t, "close-check-join", apitest.OutageJoin(1, 11, "A/x", "launch refused: no pod"))
	apitest.RequireTaken(t, "join outage", join, http.StatusOK)
	issue := apitest.DecodeBody[core.LegionOutageRecordForTest](t, join).Issue
	apitest.CloseCheckStoredMerge(t, rig.Database, issue)

	end := rig.Send(t, "close-check-end", map[string]any{"action": "end", "item": 1, "effect": 12})
	apitest.RequireTaken(t, "end outage", end, http.StatusOK)
	if ended := apitest.DecodeBody[core.LegionOutageRecordForTest](t, end); !ended.Ended || ended.Issue != issue {
		t.Errorf("end outage = %+v, want ended on %s", ended, issue)
	}
	apitest.CloseCheckStatus(t, rig.Database, issue, "done", true)
}

func TestACloseIsRefusedWhileACICheckCannotBeRead(t *testing.T) {
	t.Parallel()
	handler, database, github := closeGitHubCheckRuns(t)
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Merged with an unreadable CI check").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckKept))
	head := apitest.CloseCheckStoredMerge(t, database, issue)
	github.FailWith(http.StatusBadGateway)

	before := github.Reads(head)
	apitest.RequireRefused(t, closeCheckPatch(t, handler, issue, "done"), http.StatusServiceUnavailable, apitest.CloseCheckUnreadable,
		"k1 (unknown, read_failed)", "Retry the close", "dispatch results --issue "+issue, "remove from its Verification document")
	if github.Reads(head) == before {
		t.Errorf("close did not ask GitHub for check runs at %s", head)
	}
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
}

func TestACloseWithAnUnreadableAndAFailingCheckIsRefused409(t *testing.T) {
	t.Parallel()
	handler, database, github := closeGitHubCheckRuns(t)
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Merged with unreadable and failing checks").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckKept)+"\n"+apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary))
	head := apitest.CloseCheckStoredMerge(t, database, issue)
	testserver.CloseCheckResult(t, handler, issue, "k2", "fail", head)
	github.FailWith(http.StatusBadGateway)

	apitest.RequireRefused(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, apitest.CloseCheckNotPassing,
		"k1 (unknown, read_failed)", "k2 (no, fail)")
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
}

func TestACloseUsesTheCommonReasonOfACIChecksUnpassedHeads(t *testing.T) {
	t.Parallel()
	unreadHead, otherHead := fmt.Sprintf("%040d", 13), fmt.Sprintf("%040d", 14)
	for _, row := range []struct {
		name, otherAnswer, otherReason, detail, code string
		status                                       int
	}{
		{"both reads fail", "unknown", "read_failed", "k1 (unknown, read_failed)", apitest.CloseCheckUnreadable, http.StatusServiceUnavailable},
		{"one read fails and the other reports failure", "no", "fail", "k1 (no)", apitest.CloseCheckNotPassing, http.StatusConflict},
	} {
		t.Run(row.name, func(t *testing.T) {
			unread, other := apitest.NewCheckRunsFake(), apitest.NewCheckRunsFake()
			unread.FailWith(http.StatusBadGateway)
			var records *apitest.ListenerCIRig
			if row.otherReason == "read_failed" {
				other.FailWith(http.StatusBadGateway)
			} else {
				failed := apitest.CompletedRun(14, apitest.CiCheckRun, "failure")
				other.Set(otherHead, failed)
				records = apitest.NewListenerCIRig(t)
				apitest.DeliverListenerCIRuns(t, records, apitest.CloseCheckRepo, 14, otherHead, []map[string]any{failed})
			}
			handler, database, _ := closeCheckRunsServed(t,
				func(w http.ResponseWriter, r *http.Request) {
					switch r.PathValue("sha") {
					case unreadHead:
						unread.Serve(w, r)
					case otherHead:
						other.Serve(w, r)
					default:
						http.NotFound(w, r)
					}
				}, records)
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, row.name).Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckKept))
			apitest.CloseCheckStoredMerge(t, database, issue)
			apitest.WritePullRequestHeads(t, database,
				apitest.PullRequestHead{Repo: apitest.CloseCheckRepo, Number: 13, State: "open", Issue: issue},
				apitest.PullRequestHead{Repo: apitest.CloseCheckRepo, Number: 14, State: "open", Issue: issue},
			)

			stands := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "k1").PassStands
			if stands.Answer != row.otherAnswer || stands.Reason != "" || len(stands.Subjects) != 2 {
				t.Fatalf("k1 stands %+v, want %s with two subjects and no aggregate reason", stands, row.otherAnswer)
			}
			for _, want := range []struct{ head, answer, reason string }{
				{unreadHead, "unknown", "read_failed"},
				{otherHead, row.otherAnswer, row.otherReason},
			} {
				if !slices.ContainsFunc(stands.Subjects, func(subject model.PassStandsSubject) bool {
					return subject.Basis.Commit == want.head && subject.Answer == want.answer && subject.Reason == want.reason
				}) {
					t.Fatalf("k1's subjects %+v do not include %s (%s, %s)", stands.Subjects, want.head, want.answer, want.reason)
				}
			}

			message := apitest.RequireRefused(t, closeCheckPatch(t, handler, issue, "done"), row.status, row.code, row.detail).Error
			if row.status == http.StatusConflict && strings.Contains(message, "k1 (no,") {
				t.Errorf("close refusal %q gives k1 a reason its two subjects do not share", message)
			}
			apitest.CloseCheckStatus(t, database, issue, "triage", false)
		})
	}
}

func TestTheChecksRefusalNamesEachCheckAndTheCommand(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, attributes, code, state, text string
		status                              int
	}{
		{"409", apitest.CiCheckOrdinary, apitest.CloseCheckNotPassing, "no, no_result", "%s cannot be done: it has a merged pull request, and 12 of the 12 checks " +
			"of its Verification document do not pass as Dispatch computes them: %s, and 2 more. dispatch results --issue %s shows each one; " +
			"close the issue once every check passes, or remove from its Verification document each check that no longer applies.", http.StatusConflict},
		{"503", apitest.CiCheckKept, apitest.CloseCheckUnreadable, "unknown, read_failed", "%s cannot be done yet: it has a merged pull request, and 12 of the 12 " +
			"checks of its Verification document could not be read by Dispatch: %s, and 2 more. Retry the close; dispatch results --issue %s shows " +
			"each one; close the issue once every check passes, or remove from its Verification document each check that no longer applies.",
			http.StatusServiceUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			handler, database, github := closeGitHubCheckRuns(t)
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Merged with twelve unpassed checks").Key
			var doc strings.Builder
			order := []string{"k4", "k12", "k2", "k5", "k1", "k7", "k8", "k10", "k3", "k6", "k9", "k11"}
			for _, check := range order {
				doc.WriteString(apitest.CiCheckBlock(check, row.attributes))
				doc.WriteByte('\n')
			}
			apitest.CloseCheckDocument(t, handler, issue, doc.String())
			apitest.CloseCheckStoredMerge(t, database, issue)
			if row.status == http.StatusServiceUnavailable {
				github.FailWith(http.StatusBadGateway)
			}

			message := apitest.RequireRefused(t, closeCheckPatch(t, handler, issue, "done"), row.status, row.code,
				"and 2 more", "dispatch results --issue "+issue, "remove from its Verification document").Error
			if row.status == http.StatusServiceUnavailable && !strings.Contains(message, "Retry the close") {
				t.Errorf("503 refusal %q omits the retry instruction", message)
			}
			previous := -1
			for _, check := range order[:10] {
				name := check + " (" + row.state + ")"
				pos := strings.Index(message, name)
				if pos <= previous {
					t.Errorf("refusal %q does not name %s in document order", message, name)
					continue
				}
				previous = pos
			}
			named := make([]string, 0, 10)
			for _, check := range order[:10] {
				named = append(named, check+" ("+row.state+")")
			}
			if want := fmt.Sprintf(row.text, issue, strings.Join(named, ", "), issue); message != want {
				t.Errorf("refusal %q, want %q", message, want)
			}
			for _, check := range order[10:] {
				if strings.Contains(message, check+" (") {
					t.Errorf("refusal %q names %s beyond the ten-check limit", message, check)
				}
			}
			apitest.CloseCheckStatus(t, database, issue, "triage", false)
		})
	}
}

func TestAnAfterMergeCheckWithNoPassHoldsTheClose(t *testing.T) {
	t.Parallel()
	head := fmt.Sprintf("%040d", 12)
	handler, database := testserver.ResultsGitHub(t, map[string]bool{apitest.CloseCheckRepo: true}, func(base, commit string) string {
		if base == "main" && commit == head {
			return "behind"
		}
		return "diverged"
	})
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Merged with an after-merge check").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k9", `when="after_merge"`))
	apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 12, head, issue, "main", head)

	stands := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "k9").PassStands
	if stands.Answer != "no" || stands.Reason != "no_result" || len(stands.Subjects) != 0 {
		t.Fatalf("k9 stands %+v, want no for no_result and no subjects", stands)
	}

	apitest.RequireRefused(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, apitest.CloseCheckNotPassing, "k9 (no, no_result)")
	testserver.CloseCheckResult(t, handler, issue, "k9", "pass", head)
	apitest.RequireTaken(t, "close after the after-merge pass", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	apitest.CloseCheckStatus(t, database, issue, "done", true)
}

func TestAnUnreadableAfterMergeComparisonHoldsTheClose(t *testing.T) {
	t.Parallel()
	const merge = "1111111111111111111111111111111111111111"
	const descendant = "2222222222222222222222222222222222222222"
	var failedComparisons atomic.Int32
	handler, database, _ := testserver.ResultsGitHubServed(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
		func(base, head string) (int, string) {
			switch {
			case base == descendant && head == merge:
				failedComparisons.Add(1)
				return http.StatusBadGateway, "Bad Gateway"
			case base == "main" && (head == merge || head == descendant):
				return http.StatusOK, "behind"
			default:
				return http.StatusOK, "diverged"
			}
		})
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "After-merge pass whose ancestry cannot be read").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k9", `when="after_merge"`))
	apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 12, merge, issue, "main", merge)
	pass := testserver.RecordAfterMerge(t, handler, issue, "k9", "tester", "pass", descendant)

	before := failedComparisons.Load()
	answer := closeCheckPatch(t, handler, issue, "done")
	if failedComparisons.Load() == before {
		t.Errorf("close did not ask GitHub whether %s contains %s", descendant, merge)
	}
	apitest.RequireRefused(t, answer, http.StatusServiceUnavailable, apitest.CloseCheckUnreadable, "k9 (unknown, read_failed)")
	check := apitest.ReadAfterMerge(t, handler, issue)["k9"]
	commit := check.Result(t, pass).CommitStands
	if commit.Answer != "unknown" || commit.Reason != "read_failed" {
		t.Errorf("the descendant's stored pass stands %+v, want unknown for read_failed", commit)
	}
	apitest.WantStands(t, "pass whose ancestry read failed", check.PassStands, "unknown", "not_placed", []string{pass}, descendant)
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
}

func TestACloseCanLearnBranchMembershipAndFinish(t *testing.T) {
	t.Parallel()
	const merge = "1111111111111111111111111111111111111111"
	const descendant = "2222222222222222222222222222222222222222"
	var branchReads atomic.Int32
	handler, database, _ := testserver.ResultsGitHubServed(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
		func(base, head string) (int, string) {
			if base == "main" && head == descendant {
				branchReads.Add(1)
				return http.StatusOK, "behind"
			}
			if base == descendant && head == merge {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Close can learn that the branch carries a pass").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k9", `when="after_merge"`))
	apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 12, merge, issue, "main", merge)
	testserver.RecordAfterMerge(t, handler, issue, "k9", "tester", "pass", descendant)
	if _, err := database.Pool.Exec(context.Background(),
		`delete from branch_commits where repo = $1 and branch = 'main' and sha = $2`, apitest.CloseCheckRepo, descendant); err != nil {
		t.Fatal(err)
	}
	before := branchReads.Load()
	apitest.RequireTaken(t, "close learns a new branch answer", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	if got := branchReads.Load() - before; got != 1 {
		t.Errorf("close read new branch membership %d times, want one", got)
	}
	if got := apitest.CountRows(t, database, `select count(*) from branch_commits
		where repo = $1 and branch = 'main' and sha = $2 and on_branch`, apitest.CloseCheckRepo, descendant); got != 1 {
		t.Errorf("close stored %d branch answers, want one positive answer", got)
	}
	apitest.CloseCheckStatus(t, database, issue, "done", true)
}

type secondClosePreparationDocs struct {
	docs.API
	second   func()
	prepared int
}

func (d *secondClosePreparationDocs) PrepareIssueClose(ctx context.Context, issueKey string, deferred []docs.CloseSnapshot) error {
	err := d.API.PrepareIssueClose(ctx, issueKey, deferred)
	if d.prepared++; d.prepared == 2 && d.second != nil {
		d.second()
	}
	return err
}

func TestACloseRechecksAChangedStoredBranchAnswer(t *testing.T) {
	t.Parallel()
	t.Run("the status of an issue edit", func(t *testing.T) {
		t.Parallel()
		closeAcrossAChangedStoredBranchAnswer(t, false)
	})
	t.Run("the issue's state", func(t *testing.T) {
		t.Parallel()
		closeAcrossAChangedStoredBranchAnswer(t, true)
	})
}

func TestAnAnswerKeptForARepeatedReadIsConfirmed(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*testing.T, *mergedFamily){
		"its commit left the branch": func(t *testing.T, f *mergedFamily) { f.takeOffBranch(t, f.passes[0]) },
		"its repository's default branch is not read any more": func(t *testing.T, f *mergedFamily) {
			f.forgetDefaultBranch(t, apitest.CloseCheckRepo)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newMergedFamily(t, "abc")
			issue, facts := f.issues[0], checkkit.IssueGitHubFacts{}
			var repeated *core.CloseCheckRead
			for range 2 {
				read, err := issuekit.Of(f.served.Server).ReadCloseChecks(facts.Under(t.Context(), issue), issue, nil, false)
				if err != nil {
					t.Fatalf("read the checks of %s: %v", issue, err)
				}
				repeated = read
			}
			if err := f.confirm(t, issue, repeated); err != nil {
				t.Fatalf("the repeated read, before the answer changes: %v", err)
			}
			change(t, f)
			if err := f.confirm(t, issue, repeated); !errors.Is(err, core.ErrStaleCloseChecks) {
				t.Errorf("the repeated read, whose kept answer changed: %v, want %v", err, core.ErrStaleCloseChecks)
			}
		})
	}
}

func closeAcrossAChangedStoredBranchAnswer(t *testing.T, throughState bool) {
	t.Helper()
	const merge = "1111111111111111111111111111111111111111"
	const descendant = "2222222222222222222222222222222222222222"
	const later = "3333333333333333333333333333333333333333"
	github := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
		func(base, head string) (int, string) {
			if ((base == descendant || base == later) && head == merge) ||
				(base == "main" && (head == merge || head == descendant)) {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
	settlement, preparation := &afterCloseSettlementDocs{}, &secondClosePreparationDocs{}
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documents := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		apitest.ShutDownAtEnd(t, documents)
		settlement.API, preparation.API = documents, settlement
		return preparation
	}, func(input *api.DepsInput) {
		input.App, input.GitHubAPIBase = github.App, github.GithubAPIBase
	})
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Close using stored branch membership").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k9", `when="after_merge"`))
	apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 12, merge, issue, "main", merge)
	testserver.RecordAfterMerge(t, handler, issue, "k9", "tester", "pass", descendant)
	testserver.RecordAfterMerge(t, handler, issue, "k9", "tester", "fail", later)
	if got := apitest.ReadAfterMerge(t, handler, issue)["k9"].PassStands.Answer; got != "yes" {
		t.Fatalf("before changing branch membership the check stands %s, want yes", got)
	}

	changeMembership := func() {
		tag, err := database.Pool.Exec(context.Background(), `
			update branch_commits set on_branch = true, checked_at = now()
			where repo = $1 and branch = 'main' and sha = $2 and not on_branch
		`, apitest.CloseCheckRepo, later)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("change branch membership: updated %d rows, error %v", tag.RowsAffected(), err)
		}
	}
	var response *httptest.ResponseRecorder
	if throughState {
		preparation.second = changeMembership
		response = apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue), map[string]any{"state": "done"}, "alice")
	} else {
		settlement.after = changeMembership
		response = closeCheckPatch(t, handler, issue, "done")
	}
	apitest.RequireRefused(t, response, http.StatusConflict, apitest.CloseCheckNotPassing, "k9")
	if got := apitest.ReadAfterMerge(t, handler, issue)["k9"].PassStands.Answer; got != "no" {
		t.Fatalf("after main advanced the check stands %s, want no", got)
	}
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
}

func TestACloseDoesNotUseAPassSupersededByAConcurrentFail(t *testing.T) {
	t.Parallel()
	github := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	settlement := &afterCloseSettlementDocs{}
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documents := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		apitest.ShutDownAtEnd(t, documents)
		settlement.API = documents
		return settlement
	}, func(input *api.DepsInput) {
		input.App, input.GitHubAPIBase = github.App, github.GithubAPIBase
	})
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A result committed while the close is in flight").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	head := apitest.CloseCheckStoredMerge(t, database, issue)
	testserver.CloseCheckResult(t, handler, issue, "k1", "pass", head)
	if stands := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "k1").PassStands; stands.Answer != "yes" {
		t.Fatalf("before the competing result, k1 stands %+v, want yes", stands)
	}

	wroteFail := false
	settlement.after = func() {
		testserver.CloseCheckResult(t, handler, issue, "k1", "fail", head)
		wroteFail = true
	}
	answer := closeCheckPatch(t, handler, issue, "done")
	if !wroteFail {
		t.Fatal("the close did not reach the settlement boundary before the owner lock")
	}
	apitest.RequireRefused(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (unknown, pass_and_fail)")
	stands := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "k1").PassStands
	if stands.Answer != "unknown" || stands.Reason != "pass_and_fail" || len(stands.Subjects) != 1 ||
		stands.Subjects[0].Basis.Commit != head {
		t.Errorf("after the competing result, k1 stands %+v, want unknown for pass_and_fail at %s", stands, head)
	}
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
}

// The close route's twin of the case above: a child whose only approved check passes, a close
// request that has read that pass, and the pass retracted before the close takes the child. The
// retraction is an event of the child, so the request in flight is refused at the revision it
// expected and records nothing. Sent again at the new revision, the managing parent's request with
// a reason records a cancellation, not a verified close, and a person's request without one is
// refused with the child still open. Neither changes the parent.
func TestAPassRetractedAfterTheCloseReadItRecordsNoVerifiedClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, reason string }{
		{name: "the managing parent's request with a reason", reason: "The child's check no longer passes."},
		{name: "a person's request without a reason"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.ChildStatusRigOn(t, testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseRepo: true}, nil, "main", func(base, head string) (int, string) {
				if base == "main" && head == apitest.MergeCommit {
					return http.StatusOK, "behind"
				}
				return http.StatusOK, "diverged"
			}))
			testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, apitest.CloseRepo)
			parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
			rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
			child := rig.Issue(t, nil, parent, "in_progress")
			proof := testserver.CloseRig{RouteTour: &testserver.RouteTour{Handler: rig.Handler, Database: rig.Database, Served: rig.Served}, Issue: child}
			proof.ApproveVerification(t, apitest.CloseDocumentCheck)
			pass := apitest.RecordBranchResultAsPerson(t, rig.Handler, child, "alice", apitest.ResultBody("d1", "pass", apitest.MergeCommit, nil))
			proof.PassStands(t, "d1", model.PassStandsYes)
			if state := proof.CloseState(t, testserver.TourPerson("alice")); len(state.Blockers) != 0 {
				t.Fatalf("before the retraction the close of %s is blocked by %+v, want its conditions met", child, state.Blockers)
			}

			var armed, retracted atomic.Bool
			(*api.ServerResultsPrefetchedForTest(rig.Served)) = func() {
				if !armed.CompareAndSwap(true, false) {
					return
				}
				response := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v2/results/"+pass.ID+"/state",
					map[string]any{"state": "retracted", "reason": "The run read the wrong document."}, "alice")
				if response.Code != http.StatusOK {
					t.Errorf("retract the pass while the close is in flight: %d %s", response.Code, response.Body.String())
					return
				}
				retracted.Store(true)
			}
			parentBefore := parentHoldOf(t, rig, parent, 0)
			path := "/api/v2/issues/" + child + "/close"
			send := func() *httptest.ResponseRecorder {
				body := map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, rig.Database, child)}
				if tc.reason == "" {
					return rig.AsPerson(t, http.MethodPost, path, body)
				}
				body["reason"] = tc.reason
				return rig.ProvenSession(t, apitest.ChildStatusArchitect).Send(t, http.MethodPost, path, body)
			}
			armed.Store(true)
			inFlight := send()
			(*api.ServerResultsPrefetchedForTest(rig.Served)) = nil
			if !retracted.Load() {
				t.Fatalf("the close answered %d %s without reading its checks before the retraction", inFlight.Code, inFlight.Body.String())
			}
			testserver.WantCloseRefused(t, inFlight, apicode.CloseRevisionStale, child)
			if closed := proof.Events(t, "issue.closed"); closed != 0 {
				t.Fatalf("the close in flight across the retraction left %d issue.closed events on %s, want none", closed, child)
			}
			(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "in_progress", parent)

			again := send()
			if tc.reason != "" {
				if record := testserver.WantClosed(t, again, core.CloseOutcomeClosedForTest); record.Reason != tc.reason {
					t.Fatalf("the close answered %+v, want the reason %q", record, tc.reason)
				}
				if mark := proof.ClosedMark(t); mark == nil || mark.Disposition != model.IssueCloseCancelled || mark.Reason != tc.reason {
					t.Fatalf("the close of %s marks %+v, want a cancellation with %q", child, mark, tc.reason)
				}
				(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "done", parent)
			} else {
				testserver.WantCloseRefused(t, again, apicode.CloseCheckPending, "d1")
				if closed := proof.Events(t, "issue.closed"); closed != 0 {
					t.Fatalf("the refused close left %d issue.closed events on %s, want none", closed, child)
				}
				(testserver.RuleRig{Database: rig.Database}).RequireIssue(t, child, "in_progress", parent)
			}
			var parentEvents []string
			if tc.reason != "" {
				parentEvents = []string{"child.status"}
			}
			requireParentHeld(t, rig, parent, parentBefore, parentEvents...)
		})
	}
}

func TestCloseRechecksResultChangedWhileReadingGitHub(t *testing.T) {
	t.Parallel()
	fake := apitest.NewCheckRunsFake()
	entered, release := make(chan struct{}), make(chan struct{})
	var armed atomic.Bool
	handler, database, served := closeCheckRunsServed(t,
		func(w http.ResponseWriter, r *http.Request) {
			if armed.CompareAndSwap(true, false) {
				close(entered)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			fake.Serve(w, r)
		}, nil)
	testserver.HoldCIReadBounds(t, served)
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()

	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Result changes during the GitHub read").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("job", apitest.CiCheckKept)+"\n"+apitest.CiCheckBlock("manual", apitest.CiCheckOrdinary))
	head := apitest.CloseCheckStoredMerge(t, database, issue)
	fake.Set(head, apitest.CompletedRun(91, apitest.CiCheckRun, "success"))
	testserver.CloseCheckResult(t, handler, issue, "manual", "pass", head)
	initial := apitest.ReadResults(t, handler, issue)
	for _, id := range []string{"job", "manual"} {
		if check := apitest.CheckOf(t, initial, id); check.PassStands.Answer != "yes" {
			t.Fatalf("initial result of %s = %+v, want yes", id, check.PassStands)
		}
	}

	ctx := testwait.Context(t)
	armed.Store(true)
	closes := apitest.StartJSONRequest(t, ctx, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "done"})
	select {
	case <-entered:
	case response := <-closes:
		t.Fatalf("close did not reach GitHub: %d %s", response.Code, response.Body.String())
	case <-ctx.Done():
		t.Fatal("close did not reach the held GitHub read")
	}

	testserver.CloseCheckResult(t, handler, issue, "manual", "fail", head)
	stands := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "manual").PassStands
	if stands.Answer != "unknown" || stands.Reason != "pass_and_fail" {
		t.Fatalf("manual check while the close is in flight = %+v, want unknown for pass_and_fail", stands)
	}
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
	resume()

	answer := testwait.Receive(t, "the close to answer after its GitHub read was released", closes)
	apitest.RequireRefused(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "manual (unknown, pass_and_fail)")
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
}

func TestACloseReadsTheLiveChecksOnceTheirApprovalNoLongerApplies(t *testing.T) {
	t.Parallel()
	const (
		readApproval = "select coalesce(approved.version, 0)"
		readApproved = "select ids.block_id, held.changed_version"
		otherWords   = "The server refuses a request without a key."
	)
	for _, test := range []struct {
		name, held, method string
		dryRun             bool
	}{
		{"a dry run has read the approval", readApproval, http.MethodPut, true},
		{"a dry run has read the approved checks", readApproved, http.MethodPut, true},
		{"PUT has read the approved checks", readApproved, http.MethodPut, false},
		{"PATCH has read the approved checks", readApproved, http.MethodPatch, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			held := apitest.NewHeldStatement(t, test.held)
			options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" })
			options.Settle, options.Tracer = time.Hour, held
			handler, database, deps := testserver.NewTestServer(t, options)
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "The gate goes while the close reads").Key
			gate := func(steps ...string) {
				t.Helper()
				if _, err := database.Pool.Exec(t.Context(), `update projects set gated_steps = $1 where key = 'CLOSE'`, append([]string{}, steps...)); err != nil {
					t.Fatal(err)
				}
			}
			gate("spec")
			owner := "/api/v1/issues/" + issue
			document := apitest.UploadDocument(t, handler, owner, "verification.md", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary)).Artifact.ID
			apitest.ApproveVersion(t, handler, document, "alice", 1)
			head := apitest.CloseCheckStoredMerge(t, database, issue)
			testserver.CloseCheckResult(t, handler, issue, "k1", "pass", head)
			changed := apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, otherWords)
			if test.dryRun {
				if err := deps.Docs.(*docs.Service).Evict(t.Context(), document); err != nil {
					t.Fatal(err)
				}
				typed, err := pmdoc.Parse(changed)
				if err != nil {
					t.Fatal(err)
				}
				if err := docs.AppendStoredChangeForTest(t.Context(), database, document, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
					return pmdoc.Update(transaction, fragment, typed)
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				apitest.UploadDocument(t, handler, owner, "verification.md", changed)
			}
			if stands := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "k1").PassStands; stands.Answer != "yes" {
				t.Fatalf("while the approval applies, k1 stands %+v, want yes", stands)
			}

			path, body := owner, map[string]any{"status": "done"}
			if test.method == http.MethodPut {
				path, body = apitest.IssueStatePath(issue), map[string]any{"state": "done", "dry_run": test.dryRun}
			}
			held.Armed.Store(true)
			closes := apitest.StartJSONRequest(t, testwait.Context(t), handler, test.method, path, body)
			testwait.Receive(t, "the close's read", held.Reached)
			gate()
			held.Let()
			answer := testwait.Receive(t, "the close to answer once its read was released", closes)
			apitest.RequireRefused(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no")
			apitest.CloseCheckStatus(t, database, issue, "triage", false)
		})
	}
}

func TestACloseWhoseInputsChangeOnEveryAttemptAnswers503(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := testserver.ReadThroughGitHub(t, apitest.CloseCheckRepo)
	settlement := &closeCheckBeforeSettlementDocs{API: api.ServerDepsForTest(served).Docs}
	api.ServerDepsForTest(served).Docs = settlement
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Replayed close with moving inputs").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	apitest.CloseCheckStoredMerge(t, database, issue)
	testserver.CloseCheckResult(t, handler, issue, "k1", "pass", apitest.HeadCommit)
	fake.Answers(apitest.OpenPullAt(91, issue))
	testserver.ForgetCommitPullReads(t, served)
	attempts := 0
	settlement.before = func(key string) {
		if key == issue {
			attempts++
			testserver.CloseCheckResult(t, handler, issue, "k1", "pass", apitest.HeadCommit)
		}
	}
	close := apitest.KeyedSend(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "done"})
	const key = "retry-close-after-changing-checks"
	answer := close(key)
	apitest.RequireRefused(t, answer, http.StatusServiceUnavailable, "ISSUE_CHECKS_CHANGED", "Retry the close")
	if attempts != 3 {
		t.Errorf("close started %d attempts with changing inputs, want three", attempts)
	}
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
	if got := apitest.CountRows(t, database, `select count(*) from pull_request_heads where repo = $1 and number = 91 and issue_key = $2`, apitest.CloseCheckRepo, issue); got != 1 {
		t.Fatalf("refused close stored %d discovered heads, want one", got)
	}
	settlement.before = func(string) {}
	apitest.RequireTaken(t, "retry after the checks stop changing", close(key), http.StatusOK)
	apitest.CloseCheckStatus(t, database, issue, "done", true)
}

func TestAStatusChangeDryRunStoresNoHeadItDiscovers(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := testserver.ReadThroughGitHub(t, apitest.CloseCheckRepo)
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Close discovers a new head").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	apitest.CloseCheckStoredMerge(t, database, issue)
	testserver.CloseCheckResult(t, handler, issue, "k1", "pass", apitest.HeadCommit)
	fake.Answers(apitest.OpenPullAt(91, issue))
	testserver.ForgetCommitPullReads(t, served)
	before := fake.Asks(apitest.CloseCheckRepo)
	if got := apitest.CountRows(t, database, `select count(*) from pull_request_heads where repo = $1 and number = 91`, apitest.CloseCheckRepo); got != 0 {
		t.Fatalf("the new head was already stored before the close")
	}
	stored := apitest.ParityStored(t, database)
	preview := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.LegionStatusChangePath(issue),
		map[string]any{"status": "done", "dry_run": true}, "alice")
	apitest.RequireTaken(t, "dry run sees the new head without storing it", preview, http.StatusOK)
	if got := fake.Asks(apitest.CloseCheckRepo) - before; got != 1 {
		t.Errorf("dry run requested the commit's pull requests %d times, want one", got)
	}
	if got := apitest.ParityStored(t, database); got != stored {
		t.Fatalf("dry run stored discovery or appended an event:\n%s\nwant unchanged:\n%s", got, stored)
	}
	apitest.CloseCheckStatus(t, database, issue, "triage", false)

	before = fake.Asks(apitest.CloseCheckRepo)

	apitest.RequireTaken(t, "close after learning new pull request head", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	if got := fake.Asks(apitest.CloseCheckRepo) - before; got != 1 {
		t.Errorf("close requested the commit's pull requests %d times, want one", got)
	}
	if got := apitest.CountRows(t, database, `select count(*) from pull_request_heads where repo = $1 and number = 91 and issue_key = $2`, apitest.CloseCheckRepo, issue); got != 1 {
		t.Errorf("close stored %d new heads attributed to %s, want one", got, issue)
	}
	apitest.CloseCheckStatus(t, database, issue, "done", true)
}

type closeCheckBeforeSettlementDocs struct {
	docs.API
	before func(string)
}

func (d closeCheckBeforeSettlementDocs) SettleIssueDocuments(ctx context.Context, issue string) error {
	d.before(issue)
	return d.API.SettleIssueDocuments(ctx, issue)
}

func TestACascadeRereadsVerificationAfterSettlingAPendingBrowserEdit(t *testing.T) {
	t.Parallel()
	options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.Settle, options.BrowserPeers = time.Hour, true
	rig := testserver.NewLegionStatusRigOn(t, options)
	documents := rig.Deps.Docs.(*docs.Service)
	parent := rig.Issue(t, []string{issuekit.RepoLabelPrefixForTest + apitest.CloseCheckRepo}, "", "in_progress")
	sibling := rig.Issue(t, nil, parent, "todo")
	child := rig.Issue(t, nil, parent, "todo")
	grandchild := rig.Issue(t, nil, child, "todo")

	initial := apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary)
	apitest.CloseCheckDocument(t, rig.Handler, child, initial)
	head := apitest.CloseCheckStoredMerge(t, rig.Database, child)
	testserver.CloseCheckResult(t, rig.Handler, child, "k1", "pass", head)
	apitest.SettleIssue(t, documents, child)
	read := apitest.ReadResults(t, rig.Handler, child)
	if stands := apitest.CheckOf(t, read, "k1").PassStands; stands.Answer != "yes" {
		t.Fatalf("before the browser edit, k1 stands %+v, want yes", stands)
	}
	artifact := read.VerificationArtifactID
	versions := apitest.DocumentVersions(t, rig.Handler, artifact)
	if len(versions) == 0 {
		t.Fatal("the original Verification document has no saved version")
	}
	before := versions[len(versions)-1].Number

	preview := rig.AsPerson(t, http.MethodPost, apitest.LegionStatusChangePath(parent), map[string]any{
		"status": "done", "include_children": true, "dry_run": true,
	})
	apitest.RequireTaken(t, "preview the cascade against the saved Verification version", preview, http.StatusOK)
	want := []string{grandchild + " done under " + child, sibling + " done under " + parent,
		child + " done under " + parent, parent + " done under "}
	if got := testserver.ChangedOf(t, preview); !slices.Equal(got, want) {
		t.Fatalf("planned steps = %v, want %v", got, want)
	}
	var injectOnce sync.Once
	inject := func() {
		injectOnce.Do(func() {
			apitest.WriteBrowserDocument(t, documents, artifact, initial+"\n"+apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary))
			if got := len(apitest.DocumentVersions(t, rig.Handler, artifact)); got != len(versions) {
				t.Fatalf("before settlement, Verification has %d saved versions, want %d", got, len(versions))
			}
		})
	}
	api.ServerDepsForTest(rig.Served).Docs = closeCheckBeforeSettlementDocs{API: documents, before: func(key string) {
		if key == child {
			inject()
		}
	}}

	const requestKey = "close-with-browser-edit"
	answer := apitest.KeyedRequest(t, rig.Handler, http.MethodPost, apitest.LegionStatusChangePath(parent), map[string]any{
		"status": "done", "include_children": true,
	}, "alice", requestKey)
	apitest.RequireRefused(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k2 (no, no_result)", "dispatch results --issue "+child)
	closeCheckNoChanges(t, answer)
	if got := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1 and committed_at is not null`, requestKey); got != 0 {
		t.Errorf("refused close marked %d keys committed after saving the document, want none", got)
	}
	apitest.CloseCheckStatus(t, rig.Database, parent, "in_progress", false)
	for _, key := range []string{sibling, child, grandchild} {
		apitest.CloseCheckStatus(t, rig.Database, key, "todo", false)
	}

	var number int
	var saved string
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select number, markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, artifact).Scan(&number, &saved); err != nil {
		t.Fatalf("read the latest saved Verification version: %v", err)
	}
	if number != before+1 || !strings.Contains(saved, "#k2") {
		t.Errorf("latest Verification version = %d, %q; want version %d containing new check k2", number, saved, before+1)
	}
}

func TestTheCloseReadsEachCheckAtItsComparedHead(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHub(t, map[string]bool{apitest.CloseCheckRepo: true}, func(string, string) string { return "diverged" })
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Merged and open pull requests on distinct branches").Key
	const partBranch = "legion/X-a"
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k6", `branches="`+partBranch+`"`)+"\n"+apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	mergedHead := apitest.CloseCheckStoredMerge(t, database, issue)
	if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads set head_ref = $1 where repo = $2 and number = 12`, partBranch, apitest.CloseCheckRepo); err != nil {
		t.Fatalf("set the merged pull request's source branch: %v", err)
	}
	apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{Repo: apitest.CloseCheckRepo, Number: 13, State: "open", Issue: issue})
	testserver.CloseCheckResult(t, handler, issue, "k6", "pass", mergedHead)

	message := apitest.RequireRefused(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, no_result)").Error
	if strings.Contains(message, "k6 (") {
		t.Errorf("close refusal %q names k6, which passes at the final head of the branch it names", message)
	}
	testserver.CloseCheckResult(t, handler, issue, "k1", "pass", fmt.Sprintf("%040d", 13))
	apitest.RequireTaken(t, "close with each check passed at its compared head", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	apitest.CloseCheckStatus(t, database, issue, "done", true)
}

func TestACloseUnderAParentAtTheDepthCapIsRefusedAsTheMoveIs(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Closes under a deep parent").Key
	filed := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "CLOSE", "title": "Root", "force": true}, "alice")
	apitest.RequireTaken(t, "file the root", filed, http.StatusCreated)
	root := apitest.DecodeBody[model.Issue](t, filed).Key
	deepest := issuestest.CreateChain(t, handler, "CLOSE", root, core.ParentDepthCapForTest)[core.ParentDepthCapForTest-1]
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	for _, route := range []struct {
		name, method, path, code string
		dryRun                   bool
	}{
		{"v1 PATCH", http.MethodPatch, "/api/v1/issues/" + issue, "PARENT_INPUT", false},
		{"v2 PATCH", http.MethodPatch, "/api/v2/issues/" + issue, "PARENT_TOO_DEEP", false},
		{"v1 status change preview", http.MethodPost, apitest.LegionStatusChangePath(issue), "PARENT_INPUT", true},
		{"v2 PATCH preview", http.MethodPatch, "/api/v2/issues/" + issue, "PARENT_TOO_DEEP", true},
	} {
		t.Run(route.name, func(t *testing.T) {
			fields := map[string]any{"status": "done", "parent": deepest}
			if route.dryRun {
				fields["dry_run"] = true
			}
			answer := apitest.DispatchRequest(t, handler, route.method, route.path, fields, "alice")
			apitest.RequireRefused(t, answer, http.StatusConflict, route.code, issue, deepest)
			if route.dryRun {
				closeCheckNoChanges(t, answer)
			}
		})
	}
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
}
