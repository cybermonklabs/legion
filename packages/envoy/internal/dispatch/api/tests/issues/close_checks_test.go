//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

func closeCheckRunsServed(t *testing.T, serve http.HandlerFunc, records *apitest.ListenerCIRig) (http.Handler, *store.Store, *api.ServerForTest) {
	t.Helper()
	options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", Handler: serve})
	options.StagedCI = true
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

	apitest.CloseCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusInternalServerError, "INTERNAL")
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
	apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, no_result)")
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
}

func TestACloseIsRefusedWhileACheckFailsOnAnIssueWithAMergedPullRequest(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHub(t, map[string]bool{apitest.CloseCheckRepo: true}, func(string, string) string { return "diverged" })
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Merged with a failing check").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	head := apitest.CloseCheckStoredMerge(t, database, issue)
	testserver.CloseCheckResult(t, handler, issue, "k1", "fail", head)

	apitest.CloseCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, fail)")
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

func TestACloseIsTakenOnceAnInapplicableCheckIsRemoved(t *testing.T) {
	t.Parallel()
	handler, database := testserver.ResultsGitHub(t, map[string]bool{apitest.CloseCheckRepo: true}, func(string, string) string { return "diverged" })
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Merged with a check that no longer applies").Key
	kept := apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary)
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary)+"\n"+kept)
	head := apitest.CloseCheckStoredMerge(t, database, issue)
	testserver.CloseCheckResult(t, handler, issue, "k1", "fail", head)
	testserver.CloseCheckResult(t, handler, issue, "k2", "pass", head)

	apitest.CloseCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, fail)")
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

	apitest.CloseCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, no_result)")
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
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
	apitest.CloseCheckRefusal(t, answer, http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED", "save the links")
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
	if got := apitest.CountRows(t, database, `select count(*) from issue_external_links where issue_key = $1`, issue); got != 0 {
		t.Fatalf("refused patch stored %d links on %s, want none", got, issue)
	}

	apitest.LinkPullRequests(t, handler, issue, url)
	apitest.CloseCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, no_result)")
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
			apitest.CloseCheckRefusal(t, refusal, http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED", "save the links")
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
	apitest.CloseCheckRefusal(t, sameBasis, http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, no_result)")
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
	apitest.CloseCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusServiceUnavailable, apitest.CloseCheckUnreadable, "k1 (unknown, read_failed)")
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
			apitest.CloseCheckRefusal(t, response, http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED", "save the links")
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
			apitest.CloseCheckRefusal(t, real, http.StatusBadRequest, "STATUS_CHANGE_INPUT", "require dry_run")
			fields["dry_run"] = true
			preview := apitest.DispatchRequest(t, handler, http.MethodPost, path, fields, "alice")
			apitest.CloseCheckRefusal(t, preview, http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED", "save the links")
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
	apitest.CloseCheckRefusal(t, answer, http.StatusConflict, "ISSUE_CHANGED")
	if got := answer.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("close refusal Content-Type = %q, want application/json", got)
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
	apitest.CloseCheckRefusal(t, retry, http.StatusBadRequest, "PARENT_INPUT", "own parent")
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

func TestEveryCloseRouteMeetsTheChecks(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	number := 11
	for _, credential := range []string{apitest.LegionBrowserSignIn, apitest.LegionDaemonToken} {
		t.Run(credential, func(t *testing.T) {
			as := rig.Credential(t, credential)
			for _, route := range childStatusRoutes {
				t.Run(route.name, func(t *testing.T) {
					issue := rig.Issue(t, nil, "", "in_progress")
					apitest.CloseCheckDocument(t, rig.Handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
					number++
					apitest.WritePullRequestHeads(t, rig.Database, apitest.PullRequestHead{
						Repo: apitest.CloseCheckRepo, Number: number, State: "merged", Issue: issue, MergedAt: &apitest.MergedHeadsAt,
					})

					answer := route.Write(t, rig, as, issue, "done", false)
					apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, no_result)")
					if route.cascade && !route.state {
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
	before := childStatusSnapshotOf(t, rig, parent, sibling, child, grandchild)

	answer := rig.AsPerson(t, http.MethodPost, apitest.LegionStatusChangePath(parent), map[string]any{
		"status": "done", "include_children": true, "dry_run": dryRun,
	})
	apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, no_result)", "dispatch results --issue "+child)
	closeCheckNoChanges(t, answer)
	requireChildStatusUnchanged(t, rig, before, parent, sibling, child, grandchild)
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

	apitest.CloseCheckRefusal(t, answer, http.StatusConflict, "ISSUE_CLOSED")
	apitest.CloseCheckStatus(t, database, issue, "done", true)
	if got := apitest.CountRows(t, database, `select count(*) from events where issue_key = $1 and type = 'issue.closed'`, issue); got != 1 {
		t.Errorf("issue.closed events on %s = %d, want only the initial close", issue, got)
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
	apitest.CloseCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusServiceUnavailable, apitest.CloseCheckUnreadable,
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

	apitest.CloseCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, apitest.CloseCheckNotPassing,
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

			message := apitest.CloseCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), row.status, row.code, row.detail)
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

			message := apitest.CloseCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), row.status, row.code,
				"and 2 more", "dispatch results --issue "+issue, "remove from its Verification document")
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
	apitest.WriteResultsDefaultBranch(t, database, apitest.CloseCheckRepo, "main")
	apitest.WriteResultsBranchMembership(t, database, apitest.CloseCheckRepo, "main", head, []string{head}, nil)

	stands := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "k9").PassStands
	if stands.Answer != "no" || stands.Reason != "no_result" || len(stands.Subjects) != 0 {
		t.Fatalf("k9 stands %+v, want no for no_result and no subjects", stands)
	}

	apitest.CloseCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, apitest.CloseCheckNotPassing, "k9 (no, no_result)")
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
	apitest.WriteResultsDefaultBranch(t, database, apitest.CloseCheckRepo, "main")
	apitest.WriteResultsBranchMembership(t, database, apitest.CloseCheckRepo, "main", descendant, []string{merge, descendant}, nil)
	writer, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	pass := testserver.RecordAfterMerge(t, writer, issue, "k9", "tester", "pass", descendant)
	if err := delivery.RecordCommitPullCoverage(t.Context(), database.Pool, apitest.CloseCheckRepo, descendant, "read", time.Now()); err != nil {
		t.Fatalf("store pull request coverage for the descendant: %v", err)
	}

	before := failedComparisons.Load()
	answer := closeCheckPatch(t, handler, issue, "done")
	if failedComparisons.Load() == before {
		t.Errorf("close did not ask GitHub whether %s contains %s", descendant, merge)
	}
	apitest.CloseCheckRefusal(t, answer, http.StatusServiceUnavailable, apitest.CloseCheckUnreadable, "k9 (unknown, read_failed)")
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
	apitest.WriteResultsDefaultBranch(t, database, apitest.CloseCheckRepo, "main")
	apitest.WriteResultsBranchMembership(t, database, apitest.CloseCheckRepo, "main", merge, []string{merge}, nil)
	writer, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	testserver.RecordAfterMerge(t, writer, issue, "k9", "tester", "pass", descendant)
	if _, err := database.Pool.Exec(context.Background(),
		`delete from branch_commits where repo = $1 and branch = 'main' and sha = $2`, apitest.CloseCheckRepo, descendant); err != nil {
		t.Fatal(err)
	}
	if stored, _, err := delivery.StoredOnBranch(t.Context(), database.Pool, apitest.CloseCheckRepo, "main", descendant); err != nil || stored != delivery.OnBranchNone {
		t.Fatalf("before close the store holds %v for the descendant, error %v, want no branch answer", stored, err)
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

func TestACloseRechecksAChangedStoredBranchAnswer(t *testing.T) {
	t.Parallel()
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
	settlement := &afterCloseSettlementDocs{}
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documents := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		apitest.ShutDownAtEnd(t, documents)
		settlement.API = documents
		return settlement
	}, func(input *api.DepsInput) {
		input.App, input.GitHubAPIBase = github.App, github.GithubAPIBase
	})
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Close using stored branch membership").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k9", `when="after_merge"`))
	apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 12, merge, issue, "main", merge)
	apitest.WriteResultsDefaultBranch(t, database, apitest.CloseCheckRepo, "main")
	apitest.WriteResultsBranchMembership(t, database, apitest.CloseCheckRepo, "main", descendant, []string{merge, descendant}, []string{later})
	apitest.SeedExec(t, database, "the close reader's negative branch answer", `
		insert into branch_commits (repo, branch, sha, on_branch, checked_at)
		values ($1, 'main', $2, false, now())`, apitest.CloseCheckRepo, later)
	testserver.RecordAfterMerge(t, handler, issue, "k9", "tester", "pass", descendant)
	testserver.RecordAfterMerge(t, handler, issue, "k9", "tester", "fail", later)
	if got := apitest.ReadAfterMerge(t, handler, issue)["k9"].PassStands.Answer; got != "yes" {
		t.Fatalf("before changing branch membership the check stands %s, want yes", got)
	}

	settlement.after = func() {
		tag, err := database.Pool.Exec(context.Background(), `
			update branch_commits set on_branch = true, checked_at = now()
			where repo = $1 and branch = 'main' and sha = $2 and not on_branch
		`, apitest.CloseCheckRepo, later)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("change branch membership: updated %d rows, error %v", tag.RowsAffected(), err)
		}
		if err := delivery.RecordCommitOnBranch(t.Context(), database.Pool, apitest.CloseCheckRepo, "main", later, true, "", time.Now()); err != nil {
			t.Fatalf("record the changed stored branch membership: %v", err)
		}
		stored, _, err := delivery.StoredOnBranch(t.Context(), database.Pool, apitest.CloseCheckRepo, "main", later)
		if err != nil || stored != delivery.OnBranchYes {
			t.Fatalf("change branch membership: the store holds %v, error %v, want a yes", stored, err)
		}
	}
	apitest.CloseCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, apitest.CloseCheckNotPassing, "k9")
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
	apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (unknown, pass_and_fail)")
	stands := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "k1").PassStands
	if stands.Answer != "unknown" || stands.Reason != "pass_and_fail" || len(stands.Subjects) != 1 ||
		stands.Subjects[0].Basis.Commit != head {
		t.Errorf("after the competing result, k1 stands %+v, want unknown for pass_and_fail at %s", stands, head)
	}
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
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
	apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "manual (unknown, pass_and_fail)")
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
}

func TestACloseWhoseInputsChangeOnEveryAttemptAnswers503(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := testserver.ReadThroughGitHub(t, apitest.CloseCheckRepo)
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Replayed close with moving inputs").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	apitest.CloseCheckStoredMerge(t, database, issue)
	testserver.CloseCheckResult(t, handler, issue, "k1", "pass", apitest.HeadCommit)
	fake.Answers(apitest.OpenPullAt(91, issue))
	testserver.ForgetCommitPullReads(t, served)
	testserver.CloseCheckResult(t, handler, issue, "k1", "pass", apitest.HeadCommit)
	if got := apitest.CountRows(t, database, `select count(*) from pull_request_heads where repo = $1 and number = 91 and issue_key = $2`, apitest.CloseCheckRepo, issue); got != 1 {
		t.Fatalf("the result write stored %d heads of #91, want one", got)
	}
	settlement := &closeCheckBeforeSettlementDocs{API: api.ServerDepsForTest(served).Docs}
	api.ServerDepsForTest(served).Docs = settlement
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
	apitest.CloseCheckRefusal(t, answer, http.StatusServiceUnavailable, "ISSUE_CHECKS_CHANGED", "Retry the close")
	if attempts != 3 {
		t.Errorf("close started %d attempts with changing inputs, want three", attempts)
	}
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
	if got := apitest.CountRows(t, database, `select count(*) from pull_request_heads where repo = $1 and number = 91 and issue_key = $2`, apitest.CloseCheckRepo, issue); got != 1 {
		t.Fatalf("after the refused close the store holds %d heads of #91, want the one the result write learned", got)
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
	parent := rig.Issue(t, []string{core.RepoLabelPrefixForTest + apitest.CloseCheckRepo}, "", "in_progress")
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
	apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k2 (no, no_result)", "dispatch results --issue "+child)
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

	message := apitest.CloseCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, no_result)")
	if strings.Contains(message, "k6 (") {
		t.Errorf("close refusal %q names k6, which passes at the final head of the branch it names", message)
	}
	testserver.CloseCheckResult(t, handler, issue, "k1", "pass", fmt.Sprintf("%040d", 13))
	apitest.RequireTaken(t, "close with each check passed at its compared head", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	apitest.CloseCheckStatus(t, database, issue, "done", true)
}

func TestACloseRevalidatesTheHeadProofItsComparisonUsed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		loseProof bool
	}{
		{"stable proven head", false},
		{"proven head loses only its proof", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			github := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" },
				apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}", Handler: func(w http.ResponseWriter, _ *http.Request) {
					http.Error(w, "pull request detail unavailable", http.StatusBadGateway)
				}},
				apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", Handler: func(w http.ResponseWriter, _ *http.Request) {
					fmt.Fprint(w, apitest.CommitListAt(apitest.HeadCommit))
				}})
			handler, database, _, served := testserver.NewRegisteredTestServer(t, github)
			issue := testserver.IssueInRepository(t, handler, "PROOF", apitest.CloseCheckRepo, row.name).Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
			apitest.CloseCheckStoredMerge(t, database, issue)
			testserver.CloseCheckResult(t, handler, issue, "k1", "pass", apitest.HeadCommit)
			eventAt := time.Date(2026, 11, 5, 7, 15, 8, 0, time.UTC)
			readAt := eventAt.Add(time.Minute)
			head := apitest.WithTestPullIDs(delivery.PullRequestHead{
				Repo: apitest.CloseCheckRepo, Number: 62, HeadSHA: apitest.HeadCommit, HeadRef: "legion/x", BaseRef: "main", State: "open",
				IssueKey: &issue, AttributionSource: "commit_message", AttributionComplete: true, Title: "Tidy the build",
				URL: "https://github.com/" + apitest.CloseCheckRepo + "/pull/62", EventAt: &eventAt, CheckedAt: &readAt,
			})
			if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, head); err != nil {
				t.Fatalf("store the proven head: %v", err)
			}
			incomplete := head
			incomplete.IssueKey = nil
			incomplete.AttributionSource = "none"
			incomplete.AttributionComplete = false
			incomplete.CheckedAt = nil
			incomplete.FromEvent = true

			readHead := func() (checkedAt time.Time, rule int, credit string, proven bool) {
				t.Helper()
				if err := database.Pool.QueryRow(t.Context(), `
					select checked_at, attribution_rule, coalesce(issue_key, ''),
						attribution_complete and attribution_whole_read_at is not null
					from pull_request_heads where repo = $1 and number = 62`, apitest.CloseCheckRepo).
					Scan(&checkedAt, &rule, &credit, &proven); err != nil {
					t.Fatalf("read the stored head of #62: %v", err)
				}
				return
			}
			settled := false
			deps := api.ServerDepsForTest(served)
			deps.Docs = &afterCloseSettlementDocs{API: deps.Docs, after: func() {
				settled = true
				before, beforeRule, credit, proven := readHead()
				if credit != issue || !proven {
					t.Fatalf("at settlement #62 has credit %q and proof %t, want %q and true", credit, proven, issue)
				}
				if !row.loseProof {
					return
				}
				if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, incomplete); err != nil {
					t.Fatalf("write the incomplete copy: %v", err)
				}
				after, afterRule, credit, proven := readHead()
				const incompleteRule = 20
				if !before.Equal(after) || beforeRule != delivery.AttributionRuleVersion || afterRule != incompleteRule {
					t.Fatalf("incomplete copy changed read time/rule: %s/%d -> %s/%d, want the same read time and rule %d -> %d",
						before, beforeRule, after, afterRule, delivery.AttributionRuleVersion, incompleteRule)
				}
				if credit != issue || proven {
					t.Fatalf("incomplete copy left credit %q, proven %t, want %q and false", credit, proven, issue)
				}
			}}
			response := closeCheckPatch(t, handler, issue, "done")
			if !settled {
				t.Fatal("close did not reach the settlement boundary")
			}
			if !row.loseProof {
				apitest.RequireTaken(t, "close with stable proof", response, http.StatusOK)
				apitest.CloseCheckStatus(t, database, issue, "done", true)
				return
			}
			apitest.CloseCheckRefusal(t, response, http.StatusServiceUnavailable, apitest.CloseCheckUnreadable, "k1")
			apitest.CloseCheckStatus(t, database, issue, "triage", false)
		})
	}
}

func TestACloseConfirmsLinkedMergeProofsInTheirOriginalScope(t *testing.T) {
	t.Parallel()
	const (
		merge       = "1111111111111111111111111111111111111111"
		descendant  = "2222222222222222222222222222222222222222"
		linkedRepo  = "acme-upstream/widgets"
		linkedHead  = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
		linkedMerge = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
		otherHead   = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
		otherMerge  = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
	)
	for _, throughFork := range []bool{false, true} {
		t.Run(fmt.Sprintf("read-through-fork=%t", throughFork), func(t *testing.T) {
			handler, database, _ := testserver.ResultsGitHubServed(t, map[string]bool{apitest.CloseCheckRepo: true, linkedRepo: true}, nil, "main",
				func(base, head string) (int, string) {
					if base == "main" && head == descendant || base == descendant && head == merge {
						return http.StatusOK, "behind"
					}
					return http.StatusOK, "diverged"
				})
			issue := testserver.IssueInRepository(t, handler, "LINKPROOF", apitest.CloseCheckRepo, "A stable linked merge permits close").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k9", `when="after_merge"`))
			apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 12, merge, issue, "main", merge)
			apitest.WriteResultsDefaultBranch(t, database, apitest.CloseCheckRepo, "main")
			apitest.WriteResultsBranchMembership(t, database, apitest.CloseCheckRepo, "main", descendant, []string{merge, descendant}, nil)
			testserver.RecordAfterMerge(t, handler, issue, "k9", "tester", "pass", descendant)
			apitest.LinkPullRequests(t, handler, issue, "https://github.com/"+linkedRepo+"/pull/5")
			apitest.WriteKnownMergeOnBase(t, database, linkedRepo, 5, linkedHead, "", "main", linkedMerge)
			if throughFork {
				apitest.SeedExec(t, database, "the linked head read through the fork",
					`update pull_request_heads set read_via = $1 where repo = $2 and number = 5`, apitest.CloseCheckRepo, linkedRepo)
			} else {
				apitest.WriteKnownMergeOnBase(t, database, strings.ToUpper(linkedRepo), 5, otherHead, "", "main", otherMerge)
			}
			apitest.WriteResultsDefaultBranch(t, database, linkedRepo, "main")
			if stands := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue), "k9").PassStands; stands.Answer != model.PassStandsYes {
				t.Fatalf("the unchanged comparison stands %+v, want yes", stands)
			}
			apitest.RequireTaken(t, "close with stable linked merge proofs", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
			apitest.CloseCheckStatus(t, database, issue, "done", true)
		})
	}
}

func TestACloseConfirmsDirectMergeProofProvenDuringComparison(t *testing.T) {
	t.Parallel()
	const merge = "1111111111111111111111111111111111111111"
	const descendant = "2222222222222222222222222222222222222222"
	github := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
		func(base, head string) (int, string) {
			if base == descendant && head == merge {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
	handler, database, _, served := testserver.NewRegisteredTestServer(t, github)
	issue := testserver.IssueInRepository(t, handler, "MRGPROOF", apitest.CloseCheckRepo, "Direct merge proof must survive to commit").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k9", `when="after_merge"`))
	mergedAt := apitest.MergedHeadsAt
	head := apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: apitest.CloseCheckRepo, Number: 12, HeadSHA: merge, HeadRef: "legion/work", BaseRef: "main",
		State: "merged", IssueKey: &issue, AttributionSource: "commit_message", AttributionComplete: true,
		Title: issue + " merged work", URL: "https://github.com/" + apitest.CloseCheckRepo + "/pull/12",
		MergedAt: &mergedAt, MergeCommitSHA: merge,
	})
	prove := func() {
		t.Helper()
		if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, head); err != nil {
			t.Fatalf("prove the direct merge: %v", err)
		}
	}
	prove()
	apitest.WriteResultsDefaultBranch(t, database, apitest.CloseCheckRepo, "main")
	apitest.WriteResultsBranchMembership(t, database, apitest.CloseCheckRepo, "main", descendant, []string{merge, descendant}, nil)
	testserver.RecordAfterMerge(t, handler, issue, "k9", "tester", "pass", descendant)
	loseProof := func() {
		t.Helper()
		apitest.SeedExec(t, database, "remove the direct merge proof", `
			update pull_request_heads set attribution_complete = false, attribution_whole_read_at = null
			where repo = $1 and number = 12`, apitest.CloseCheckRepo)
	}
	loseProof()
	before, err := core.ReadCloseCheckInputsForTest(served.Server, t.Context(), database.Pool, issue)
	if err != nil {
		t.Fatal(err)
	}
	deps := api.ServerDepsForTest(served)
	requireMergeProof := func(want bool) {
		t.Helper()
		heads, err := deps.Attributor.HeadsAttributedTo(t.Context(), database.Pool, issue, delivery.HeadAnswers{}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(heads) != 1 || heads[0].Open || heads[0].Number != 12 || heads[0].Proven != want {
			t.Fatalf("the store holds %+v, want only direct merge #12 with proof %t", heads, want)
		}
	}
	requireMergeProof(false)
	proof := &apitest.HoldConversationStatement{Prefix: core.VerificationDocumentOfReadQueryForTest}
	proof.Before.Store(&prove)
	deps.Store = storetest.TracedStore(t, database, proof)
	settled := false
	deps.Docs = &afterCloseSettlementDocs{API: deps.Docs, after: func() {
		settled = true
		requireMergeProof(true)
		loseProof()
		apitest.SeedExec(t, database, "record the read that left the merge unproven", `
			update pull_request_heads set attribution_incomplete_by = $3, attribution_incomplete_cause = $4,
				attribution_incomplete_at = $5 where repo = $1 and number = $2`,
			apitest.CloseCheckRepo, 12, "merge-reconcile", "pull request detail unavailable", time.Now())
		after, err := core.ReadCloseCheckInputsForTest(served.Server, t.Context(), database.Pool, issue)
		if err != nil {
			t.Fatal(err)
		}
		if !core.CloseCheckInputsEqualForTest(before, after) {
			t.Fatalf("losing the merge proof changed the close inputs: before %+v, after %+v", before, after)
		}
	}}
	response := closeCheckPatch(t, handler, issue, "done")
	if proof.Before.Load() != nil {
		t.Fatal("close did not reach the comparison query that restores the merge proof")
	}
	if !settled {
		t.Fatal("close did not reach the settlement boundary")
	}
	apitest.CloseCheckRefusal(t, response, http.StatusServiceUnavailable, apitest.CloseCheckUnreadable, "k9")
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
}

// copylockorder.OwnTransactionFunctions lists readVerifiedCloseChecks, so the rule does not count
// the event append it reaches (comparisonReader.storeClaimed through delivery.StoreCommitPulls) as
// held when closeIssue then calls writeIssue, which takes the copy lock. That holds only while
// nothing of its caller's transaction reaches it: its writes go through the pool, each in a
// transaction it commits before it returns. Any parameter beyond the context and the issue key
// could carry a transaction (a pointer to one, a struct or a function holding one), and the
// listing would then hide the deadlock the rule is for, so the test holds the read to that
// signature.
func TestTheVerifiedCloseReadTakesNoTransactionOfItsCaller(t *testing.T) {
	t.Parallel()
	read := reflect.TypeOf(api.ServerReadVerifiedCloseChecksForTest)
	if read.NumIn() != 3 || read.In(1) != reflect.TypeFor[context.Context]() || read.In(2) != reflect.TypeFor[string]() {
		t.Errorf("readVerifiedCloseChecks is %s, want func(*server, context.Context, string) …: copylockorder.OwnTransactionFunctions lists it as writing only in transactions of its own, which holds only while its caller can hand it nothing but the context and the issue key; take it off that list, or read through the pool alone", read)
	}
}

func TestACloseUnderAParentAtTheDepthCapIsRefusedAsTheMoveIs(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Closes under a deep parent").Key
	filed := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "CLOSE", "title": "Root", "force": true}, "alice")
	apitest.RequireTaken(t, "file the root", filed, http.StatusCreated)
	root := apitest.DecodeBody[model.Issue](t, filed).Key
	deepest := createChain(t, handler, "CLOSE", root, core.ParentDepthCapForTest)[core.ParentDepthCapForTest-1]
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
			apitest.CloseCheckRefusal(t, answer, http.StatusConflict, route.code, issue, deepest)
			if route.dryRun {
				closeCheckNoChanges(t, answer)
			}
		})
	}
	apitest.CloseCheckStatus(t, database, issue, "triage", false)
}
