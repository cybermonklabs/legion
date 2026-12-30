//go:build testhooks

package checks_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAFailedReadOfTheIssuesOwnRepositoryStillReadsTheLinks(t *testing.T) {
	t.Parallel()
	const (
		toolsMerge   = "9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a"
		unheldCommit = "9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b"
	)
	linked := &apitest.LinkedGitHub{
		Held:  map[string][]string{"acme/tools": {toolsMerge}},
		Pulls: map[string]string{"acme/tools#9": "merged"},
		Merged: map[string]apitest.LinkedMerge{"acme/tools#9": {Title: "The linked work", HeadRef: "work", HeadSHA: apitest.HeadCommit,
			Base: "main", MergeCommit: toolsMerge, MergedAt: "2026-11-20T12:00:00Z"}},
		Branches: map[string][]string{"acme/tools:main": {toolsMerge}},
		Failing:  []string{"acme/widgets"},
	}
	handler, database := testserver.LinkedRepositoriesGitHub(t, linked)
	issue := testserver.IssueInRepository(t, handler, "RELF", "acme/widgets", "Own repository unread").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.AfterMergeAndDefaultChecks)
	apitest.LinkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/9")
	apitest.WriteKnownMergeOnBase(t, database, "acme/tools", 9, apitest.HeadCommit, "", "main", toolsMerge)
	apitest.SeedAfterMergeMain(t, database, "acme/tools", toolsMerge)

	_, toolsAsksBefore := linked.Counts("acme/tools")
	_, widgetsAsksBefore := linked.Counts("acme/widgets")
	atLinked := testserver.RecordStored(t, handler, issue, "k4", toolsMerge)
	if repo := apitest.StoredCommitRepo(t, database, atLinked); repo == nil || *repo != "acme/tools" {
		t.Fatalf("the result at a commit only acme/tools holds stored commit_repo %v, want acme/tools", repo)
	}
	_, toolsAsks := linked.Counts("acme/tools")
	_, widgetsAsks := linked.Counts("acme/widgets")
	if toolsAsks-toolsAsksBefore != 1 || widgetsAsks-widgetsAsksBefore != 0 {
		t.Errorf("the record read the commit's pull requests through acme/tools %d times and acme/widgets %d times, want once and never",
			toolsAsks-toolsAsksBefore, widgetsAsks-widgetsAsksBefore)
	}

	unheld := testserver.RecordStored(t, handler, issue, "k4", unheldCommit)
	if repo := apitest.StoredCommitRepo(t, database, unheld); repo != nil {
		t.Fatalf("the result at a commit no linked repository holds stored commit_repo %q, want none", *repo)
	}
	_, toolsAsksAfter := linked.Counts("acme/tools")
	_, widgetsAsksAfter := linked.Counts("acme/widgets")
	if toolsAsksAfter-toolsAsks != 0 || widgetsAsksAfter-widgetsAsks != 1 {
		t.Errorf("the record read the unheld commit's pull requests through acme/tools %d times and acme/widgets %d times, want never and once",
			toolsAsksAfter-toolsAsks, widgetsAsksAfter-widgetsAsks)
	}

	stands := apitest.StandsAt(t, apitest.ReadResults(t, handler, issue), "k4", atLinked.ID,
		"an after_merge result at the linked merge commit recorded while the issue's own repository could not be read",
		model.CommitAtBasis, false)
	if basis := stands.Basis; basis == nil || basis.Branch != "main" || basis.Repo != "acme/tools" {
		t.Fatalf("that result stands at %+v, want the branch main of acme/tools", basis)
	}
}

func TestSupersessionChecksTheForkWithoutRecheckingAnotherRepositoryAtTheSameCommit(t *testing.T) {
	t.Parallel()
	const own, linked, branch = parityRepo, parityLinkedRepo, "main"
	const check = "k5"
	github := &apitest.LinkedGitHub{
		Held:  map[string][]string{own: {branchNewestC}, linked: {branchNewestC}},
		Pulls: map[string]string{own + "#31": "merged", linked + "#9": "merged"},
		Merged: map[string]apitest.LinkedMerge{
			own + "#31": {Title: "The fork work", HeadRef: "work", HeadSHA: apitest.HeadCommit,
				Base: branch, MergeCommit: branchNewestC, MergedAt: "2026-11-20T12:00:00Z"},
			linked + "#9": {Title: "The linked work", HeadRef: "work", HeadSHA: apitest.NewHeadCommit,
				Base: branch, MergeCommit: branchNewestC, MergedAt: "2026-11-19T12:00:00Z"},
		},
		Branches:      map[string][]string{own + ":" + branch: {branchNewestC}, linked + ":" + branch: {branchNewestC}},
		ExactBranches: map[string]string{own + ":" + branch: branchNewestC},
	}
	handler, database := testserver.LinkedRepositoriesGitHub(t, github)
	issue := testserver.IssueInRepository(t, handler, "SUPL", own, "Recover an observation in the issue's fork").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.AfterMergeAndDefaultChecks)
	apitest.LinkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/9")
	apitest.WriteKnownMergeOnBase(t, database, own, 31, apitest.HeadCommit, issue, branch, branchNewestC)
	apitest.WriteKnownMergeOnBase(t, database, linked, 9, apitest.NewHeadCommit, "", branch, branchNewestC)
	apitest.SeedAfterMergeMain(t, database, own, branchNewestC)
	apitest.SeedAfterMergeMain(t, database, linked, branchNewestC)
	storeParityParentHead(t, database, 22415, apitest.HeadCommit, issue, testserver.DatabaseNow(t, database.Pool))

	record := func(verdict string) displaymodel.CheckResult {
		t.Helper()
		extra := map[string]any{"run_branch": branch}
		if verdict == "fail" {
			extra["failed"] = 1
		}
		return apitest.RecordBranchResultAsPerson(t, handler, issue, "bob", apitest.ResultBody(check, verdict, branchNewestC, extra))
	}
	fail, pass, other := record("fail"), record("pass"), record("pass")
	// Older writers stored the parent on fork results. The linked result is an observation
	// of another repository that independently carries the same commit.
	if _, err := database.Pool.Exec(t.Context(), `
		update check_results set commit_repo = $1 where id in ($2, $3)`, parityParentRepo, fail.ID, pass.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update check_results set commit_repo = $1 where id = $2`, linked, other.ID); err != nil {
		t.Fatal(err)
	}
	assertLinked := func(before string) {
		t.Helper()
		stood := apitest.StandsAt(t, apitest.ReadResults(t, handler, issue), check, other.ID, before, model.CommitAtBasis, false)
		if stood.Basis == nil || stood.Basis.Repo != linked || stood.Basis.Branch != branch {
			t.Fatalf("%s: linked observation stands at %+v, want %s of %s", before, stood, branch, linked)
		}
	}
	assertLinked("the linked observation before the fork has a supersession")
	annotateTestResult(t, handler, pass.ID, fail.ID)
	assertLinked("the linked observation after the fork has a supersession")
}

func TestABeforeMergeResultAtALinkedCommitIsReadThroughThatRepository(t *testing.T) {
	t.Parallel()
	const pushedCommit = "9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c"
	linked := &apitest.LinkedGitHub{
		Held:  map[string][]string{"acme/widgets": {apitest.HeadCommit}, "acme/tools": {pushedCommit}},
		Pulls: map[string]string{"acme/tools#7": "open"},
		Heads: map[string]int{"acme/tools@" + pushedCommit: 7},
	}
	handler, database := testserver.LinkedRepositoriesGitHub(t, linked)
	issue := testserver.IssueInRepository(t, handler, "RELR", "acme/widgets", "Read through the linked repository").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
	apitest.LinkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
	apitest.WriteHead(t, database, "acme/widgets", 5, apitest.HeadCommit, "open", issue)
	_, toolsAsksBefore := linked.Counts("acme/tools")
	_, widgetsAsksBefore := linked.Counts("acme/widgets")

	result := testserver.RecordStored(t, handler, issue, "k1", pushedCommit)
	if repo := apitest.StoredCommitRepo(t, database, result); repo == nil || *repo != "acme/tools" {
		t.Fatalf("the result at a commit only acme/tools holds stored commit_repo %v, want acme/tools", repo)
	}

	_, toolsAsks := linked.Counts("acme/tools")
	_, widgetsAsks := linked.Counts("acme/widgets")
	if toolsAsks-toolsAsksBefore != 1 || widgetsAsks-widgetsAsksBefore != 0 {
		t.Errorf("the record read the commit's pull requests through acme/tools %d times and acme/widgets %d times, want once and never",
			toolsAsks-toolsAsksBefore, widgetsAsks-widgetsAsksBefore)
	}

	read := apitest.ReadResults(t, handler, issue)
	stands := apitest.StandsAt(t, read, "k1", result.ID,
		"a before_merge result at the linked head the record found",
		model.CommitAtBasis, false)
	if basis := stands.Basis; basis == nil || basis.Kind != model.CheckBasisPullRequest || basis.Repo != "acme/tools" ||
		basis.PullRequest == nil || *basis.PullRequest != 7 || basis.Commit != pushedCommit {
		t.Fatalf("that result stands at %+v, want acme/tools#7 at %s", basis, pushedCommit)
	}
	_, toolsAsksAfter := linked.Counts("acme/tools")
	_, widgetsAsksAfter := linked.Counts("acme/widgets")
	if toolsAsksAfter-toolsAsks != 0 || widgetsAsksAfter-widgetsAsks != 0 {
		t.Errorf("the results read asked for the commit's pull requests through acme/tools %d times and acme/widgets %d times, want none",
			toolsAsksAfter-toolsAsks, widgetsAsksAfter-widgetsAsks)
	}
	for _, basis := range apitest.CheckOf(t, read, "k1").ComparedWith {
		if want := map[int]string{5: "", 7: "acme/tools"}[*basis.PullRequest]; basis.Repo != want {
			t.Errorf("k1 compares with %+v, want #%d to name the repository %q", basis, *basis.PullRequest, want)
		}
	}
}

func TestABeforeMergeResultAtALinkedCommitIsDecidedByThatRepository(t *testing.T) {
	t.Parallel()
	const oldCommit = "9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e"
	linked := &apitest.LinkedGitHub{
		Held:        map[string][]string{"acme/tools": {oldCommit, apitest.HeadCommit}},
		Pulls:       map[string]string{"acme/tools#7": "open"},
		Heads:       map[string]int{},
		Uninstalled: []string{"acme/widgets"},
	}
	handler, database := testserver.LinkedRepositoriesGitHub(t, linked)
	issue := testserver.IssueInRepository(t, handler, "RELO", "acme/widgets", "Decided by the linked repository").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
	apitest.LinkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
	apitest.WriteHead(t, database, "acme/tools", 7, apitest.HeadCommit, "open", "")

	result := testserver.RecordStored(t, handler, issue, "k1", oldCommit)
	if repo := apitest.StoredCommitRepo(t, database, result); repo == nil || *repo != "acme/tools" {
		t.Fatalf("the result at a commit only acme/tools holds stored commit_repo %v, want acme/tools", repo)
	}

	stands := apitest.StandsAt(t, apitest.ReadResults(t, handler, issue), "k1", result.ID,
		"a before_merge result at a commit of the linked repository that heads no pull request",
		model.CommitOtherCommit, false)
	if stands.Reason != "" {
		t.Fatalf("that result stands at another commit with the reason %q, want none", stands.Reason)
	}
}

func TestARecordReadsAtMostTheBoundOfLinkedPullRequests(t *testing.T) {
	t.Parallel()
	const commit = "9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d"
	linked := &apitest.LinkedGitHub{Held: map[string][]string{}, Pulls: map[string]string{}}
	var repos, urls []string
	for index := 1; index <= api.LinkedPullRequestReadsForTest+1; index++ {
		repo := fmt.Sprintf("acme/linked-%02d", index)
		repos = append(repos, repo)
		urls = append(urls, "https://github.com/"+repo+"/pull/1")
		linked.Pulls[repo+"#1"] = "open"
	}
	last := repos[len(repos)-1]
	linked.Held[last] = []string{commit}
	handler, database := testserver.LinkedRepositoriesGitHub(t, linked)
	issue := testserver.IssueInRepository(t, handler, "RELN", "acme/widgets", "Many links").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
	apitest.LinkPullRequests(t, handler, issue, urls...)
	eventsBefore := resultEventsOn(t, database, issue)

	recorded := testserver.RecordResult(t, handler, issue, apitest.ResultBody("k1", "pass", commit, nil))

	code, text := testserver.RefusalOf(t, recorded)
	if recorded.Code != http.StatusBadRequest || code != "RESULT_COMMIT_UNKNOWN" {
		t.Fatalf("status=%d body=%s, want 400 RESULT_COMMIT_UNKNOWN", recorded.Code, recorded.Body.String())
	}
	for _, repo := range repos[:len(repos)-1] {
		if !strings.Contains(text, repo) {
			t.Errorf("the refusal reads %q, want %s, which it asked about the commit, named", text, repo)
		}
	}
	if strings.Contains(text, last) {
		t.Errorf("the refusal reads %q, want %s, which the bound left unread, not named", text, last)
	}
	if stored := resultEventsOn(t, database, issue) - eventsBefore; stored != 0 {
		t.Errorf("the refused result appended %d result.recorded events, want none", stored)
	}
	read := 0
	for _, repo := range repos {
		reads, _ := linked.Counts(repo)
		read += reads
		if repo == last && reads != 0 {
			t.Errorf("the record read the state of %s's linked pull request %d times, want none past the bound", repo, reads)
		}
	}
	if read != api.LinkedPullRequestReadsForTest {
		t.Errorf("the record read the state of %d linked pull requests, want %d", read, api.LinkedPullRequestReadsForTest)
	}
}

// If this test fails because it is brittle, delete it.
func TestARefusalNamesAtMostTheBoundOfLinkedPullRequestsDispatchCannotRead(t *testing.T) {
	t.Parallel()
	const (
		commit = "9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e"
		links  = api.LinkedPullRequestReadsForTest + 2
	)
	linked := &apitest.LinkedGitHub{
		Held:        map[string][]string{"acme/widgets": {apitest.HeadCommit}},
		Pulls:       map[string]string{},
		Uninstalled: []string{"acme/elsewhere"},
	}
	var urls, named []string
	for number := 101; number < 101+links; number++ {
		urls = append(urls, fmt.Sprintf("https://github.com/acme/elsewhere/pull/%d", number))
		if number < 101+api.LinkedPullRequestReadsForTest {
			named = append(named, fmt.Sprintf("acme/elsewhere#%d (%s)", number, model.ReasonRepositoryUnreadable))
		}
	}
	handler, database := testserver.LinkedRepositoriesGitHub(t, linked)
	issue := testserver.IssueInRepository(t, handler, "RELC", "acme/widgets", "Many links of one repository the App cannot read").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
	apitest.LinkPullRequests(t, handler, issue, urls...)
	eventsBefore := resultEventsOn(t, database, issue)

	recorded := testserver.RecordResult(t, handler, issue, apitest.ResultBody("k1", "pass", commit, nil))

	code, text := testserver.RefusalOf(t, recorded)
	if recorded.Code != http.StatusBadRequest || code != "RESULT_COMMIT_UNKNOWN" {
		t.Fatalf("status=%d body=%s, want 400 RESULT_COMMIT_UNKNOWN", recorded.Code, recorded.Body.String())
	}
	want := "; Dispatch could not read the linked pull requests " + strings.Join(named, ", ") +
		" and 2 more: grant Dispatch's GitHub App acme/elsewhere, or link a readable pull request"
	if !strings.Contains(text, want) {
		t.Errorf("the refusal reads %q, want it to say %q", text, want)
	}
	for _, past := range []string{"acme/elsewhere#111", "acme/elsewhere#112"} {
		if strings.Contains(text, past) {
			t.Errorf("the refusal reads %q, want %s, past the bound, counted and not named", text, past)
		}
	}
	if stored := resultEventsOn(t, database, issue) - eventsBefore; stored != 0 {
		t.Errorf("the refused result appended %d result.recorded events, want none", stored)
	}
}

// If this test fails because it is brittle, delete it.
func TestARefusalNamesALinkedRepositoryGitHubsNamingRuleRefuses(t *testing.T) {
	t.Parallel()
	const commit = "9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f"
	linked := &apitest.LinkedGitHub{Held: map[string][]string{"acme/widgets": {apitest.HeadCommit}}, Pulls: map[string]string{}}
	handler, database := testserver.LinkedRepositoriesGitHub(t, linked)
	issue := testserver.IssueInRepository(t, handler, "RELG", "acme/widgets", "A link GitHub's naming rule refuses").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
	apitest.LinkPullRequests(t, handler, issue, "https://github.com/acme/.git/pull/3")
	eventsBefore := resultEventsOn(t, database, issue)

	recorded := testserver.RecordResult(t, handler, issue, apitest.ResultBody("k1", "pass", commit, nil))

	code, text := testserver.RefusalOf(t, recorded)
	if recorded.Code != http.StatusBadRequest || code != "RESULT_COMMIT_UNKNOWN" {
		t.Fatalf("status=%d body=%s, want 400 RESULT_COMMIT_UNKNOWN", recorded.Code, recorded.Body.String())
	}
	if want := "; Dispatch set aside the links to pull requests of acme/.git, which GitHub's naming rule refuses as a repository's name"; !strings.Contains(text, want) {
		t.Errorf("the refusal reads %q, want it to say %q", text, want)
	}
	if strings.Contains(text, "could not read") {
		t.Errorf("the refusal reads %q, want acme/.git, which the naming rule refuses, not named as a repository Dispatch could not read", text)
	}
	if asked, _, _ := strings.Cut(text, "; "); strings.Contains(asked, "acme/.git") {
		t.Errorf("the refusal reads %q, want acme/.git, which it never asked about the commit, not named as asked", text)
	}
	if reads, asks := linked.Counts("acme/.git"); reads != 0 || asks != 0 {
		t.Errorf("the record asked GitHub about acme/.git %d and %d times, want never", reads, asks)
	}
	if stored := resultEventsOn(t, database, issue) - eventsBefore; stored != 0 {
		t.Errorf("the refused result appended %d result.recorded events, want none", stored)
	}
}

func TestAResultsDryRunJudgesALinkedCommitAsTheRecordDoes(t *testing.T) {
	t.Parallel()
	const linkedCommit = "9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f"
	for _, row := range []struct {
		name   string
		github func(*apitest.LinkedGitHub)
		status int
		code   string
	}{
		{"a commit only the linked repository holds", func(*apitest.LinkedGitHub) {}, http.StatusCreated, ""},
		{"a commit no repository holds", func(linked *apitest.LinkedGitHub) { linked.Held["acme/tools"] = nil },
			http.StatusBadRequest, "RESULT_COMMIT_UNKNOWN"},
		{"a linked read GitHub answered 500", func(linked *apitest.LinkedGitHub) { linked.Erroring = []string{"acme/tools"} },
			http.StatusBadGateway, "GITHUB_UNREADABLE"},
		{"a linked repository the App cannot read", func(linked *apitest.LinkedGitHub) { linked.Refusing = []string{"acme/tools"} },
			http.StatusBadRequest, "RESULT_COMMIT_UNKNOWN"},
	} {
		t.Run(row.name, func(t *testing.T) {
			linked := &apitest.LinkedGitHub{
				Held:  map[string][]string{"acme/widgets": {apitest.HeadCommit}, "acme/tools": {linkedCommit}},
				Pulls: map[string]string{"acme/tools#7": "open"},
			}
			row.github(linked)
			handler, database := testserver.LinkedRepositoriesGitHub(t, linked)
			issue := testserver.IssueInRepository(t, handler, "RELD", "acme/widgets", "A dry run at a linked commit").Key
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
			apitest.LinkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
			body := apitest.ResultBody("k1", "pass", linkedCommit, nil)
			eventsBefore := resultEventsOn(t, database, issue)

			dry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/results/dry-run", body, "alice")
			if stored := resultEventsOn(t, database, issue) - eventsBefore; stored != 0 {
				t.Errorf("the dry run appended %d result.recorded events, want none", stored)
			}
			if rows := apitest.ResultRowsOn(t, database, issue); rows != 0 {
				t.Errorf("the dry run left %d check_results rows, want none", rows)
			}
			recorded := testserver.RecordResult(t, handler, issue, body)

			if recorded.Code != row.status {
				t.Fatalf("the record: status=%d body=%s, want %d", recorded.Code, recorded.Body.String(), row.status)
			}
			if row.code == "" {
				if dry.Code != http.StatusOK {
					t.Fatalf("the dry run: status=%d body=%s, want 200 where the record is taken", dry.Code, dry.Body.String())
				}
				line := apitest.DecodeBody[apitest.ResultDryRun](t, dry).Line
				if want := "pass at " + linkedCommit; !strings.Contains(line, want) {
					t.Errorf("the dry run's line = %q, want it to say %q", line, want)
				}
				if repo := apitest.StoredCommitRepo(t, database, apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result); repo == nil || *repo != "acme/tools" {
					t.Errorf("the record stored commit_repo %v, want acme/tools", repo)
				}
				return
			}
			if dry.Code != row.status {
				t.Fatalf("the dry run: status=%d body=%s, want the record's %d", dry.Code, dry.Body.String(), row.status)
			}
			dryCode, dryText := testserver.RefusalOf(t, dry)
			code, text := testserver.RefusalOf(t, recorded)
			if dryCode != row.code || code != row.code {
				t.Errorf("the dry run refused %s and the record %s, want both %s", dryCode, code, row.code)
			}
			if dryText != text {
				t.Errorf("the dry run's refusal reads %q, want the record's %q", dryText, text)
			}
		})
	}
}
