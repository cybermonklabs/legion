//go:build testhooks

package workflow_test

import (
	"cmp"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/basemerges"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func baseMergesPath(issue string) string { return "/api/internal/issues/" + issue + "/base-merges" }

func baseMergesPage(t *testing.T, response *httptest.ResponseRecorder) dispatchwire.List[basemerges.BaseMergeRecord] {
	t.Helper()
	page := apitest.DecodeStrict[dispatchwire.List[basemerges.BaseMergeRecord]](t, apitest.WantStatus(t, "a page of base merges", response, http.StatusOK))
	if page.Items == nil {
		t.Fatalf("a page of base merges has no items: %s", response.Body)
	}
	return page
}

func seedReview(t *testing.T, database *store.Store, repo string, number int, reviewer string, id int, state, commit string) {
	t.Helper()
	apitest.SeedExec(t, database, state+" by "+reviewer, `
		insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
		values ($1, $2, $3, $4, $5, $6, now(), true)`, repo, number, reviewer, id, state, commit)
}

// TestTheBaseMergesSayWhatCameAfterEachRecord moves the head of one pull request, whose review, test and acceptance passed
// and which one person approved on GitHub. The conflict worker compares real commits.
func TestTheBaseMergesSayWhatCameAfterEachRecord(t *testing.T) {
	t.Parallel()
	r := newApprovalCommitRig(t)
	seedReview(t, r.f.Database, mergewindowtest.Repo, apitest.SettlementPull, "alice", 9001, "APPROVED", r.reported)
	seedReview(t, r.f.Database, mergewindowtest.Repo, apitest.SettlementPull, "bob", 9002, "DISMISSED", r.reported)
	seedReview(t, r.f.Database, mergewindowtest.Repo, apitest.SettlementPull, "carol", 9003, "CHANGES_REQUESTED", r.reported)
	own := r.h.Origin.Commit(t, r.worktree, r.reported, "A commit of its own", map[string]string{"own.txt": "own\n"})
	rebased := r.git(t, "commit-tree", r.git(t, "merge-tree", "--write-tree", r.base, r.reported), "-p", r.base, "-m", "The work, rebased on main")
	r.h.Origin.Push(t, r.worktree, rebased)

	served := api.ServerDepsForTest(r.f.Served)
	served.GitHub = r.deps.GitHub
	for _, c := range []struct {
		name, head, base string
		noWorker         bool
		want, reason     string
	}{
		{"at the head that passed, with no worker to ask", r.reported, "main", true, "none", ""},
		{"after a merge of main", r.forward, "main", false, "base_merges_only", ""},
		{"after a commit of its own", own, "main", false, "others", ""},
		{"after a rebase", rebased, "main", false, "others", ""},
		{"after a merge, with no worker to ask", r.forward, "main", true, "unknown", "the conflict worker is not configured"},
		{"after a merge, with a base that GitHub does not give", r.forward, "release", false, "unknown", "Dispatch could not resolve the base branch"},
	} {
		served.ConflictWorker = r.deps.ConflictWorker
		if c.noWorker {
			served.ConflictWorker = nil
		}
		r.readHead(t, c.head, c.base)
		r.Publish(t)
		page := baseMergesPage(t, apitest.DispatchRequest(t, r.f.Handler, http.MethodGet, baseMergesPath(r.f.Issue.Key), nil, "alice"))
		attestations := []basemerges.BaseMergeRecord{{Record: "attestation", Task: "review", Attempt: r.review}, {Record: "attestation", Task: "test", Attempt: r.test}}
		slices.SortFunc(attestations, func(a, b basemerges.BaseMergeRecord) int { return cmp.Compare(a.Attempt, b.Attempt) })
		want := append([]basemerges.BaseMergeRecord{
			{Record: "acceptance", Task: "accept", Attempt: r.accept},
			{Record: "approval", Review: &basemerges.BaseMergeReview{ID: 9001, Reviewer: "alice"}},
		}, attestations...)
		if page.Total != len(want) || len(page.Items) != len(want) || page.Next != nil {
			t.Fatalf("%s: the page is %+v, want the %d records %+v", c.name, page, len(want), want)
		}
		for index, got := range page.Items {
			if !strings.HasPrefix(got.Reason, c.reason) || (got.Reason == "") != (c.reason == "") {
				t.Errorf("%s: the reason of %+v starts otherwise than %q", c.name, got, c.reason)
			}
			expected := want[index]
			expected.PullRequest = basemerges.BaseMergePullRequest{Repository: mergewindowtest.Repo, Number: apitest.SettlementPull}
			expected.Base, expected.Commit, expected.Head, expected.LaterCommits, expected.Reason = c.base, r.reported, c.head, c.want, got.Reason
			if expected.Review != nil && got.Review != nil && *expected.Review == *got.Review {
				expected.Review = got.Review
			}
			if got != expected {
				t.Errorf("%s: record %d is %+v, want %+v", c.name, index, got, expected)
			}
		}
	}

	r.readHead(t, r.forward, "main")
	r.h.Exec(`update pull_request_heads set state = 'merged', merge_commit_sha = $1, merged_at = now() where repo = $2 and number = $3`,
		r.base, mergewindowtest.Repo, apitest.SettlementPull)
	served.ConflictWorker = r.deps.ConflictWorker
	merged := baseMergesPage(t, apitest.DispatchRequest(t, r.f.Handler, http.MethodGet, baseMergesPath(r.f.Issue.Key), nil, "alice"))
	if len(merged.Items) == 0 {
		t.Fatal("the merged pull request has no record, want its approval at least")
	}
	for _, got := range merged.Items {
		if got.LaterCommits != "unknown" || !strings.HasPrefix(got.Reason, "the pull request is merged") {
			t.Errorf("a record of the merged pull request is %+v, want unknown, since its base holds every commit of it", got)
		}
	}
}

// TestTheBaseMergesAreReadWholeWhileTheyChange reads one record to a page. Before the second page an approval joins in front
// of the one that was read and one joins at the end, so a page that counted rows would give a record twice.
func TestTheBaseMergesAreReadWholeWhileTheyChange(t *testing.T) {
	t.Parallel()
	const repo, head = "acme/widgets", "1111111111111111111111111111111111111111"
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	issue := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Pages").Issue
	apitest.WriteHead(t, rig.Database, repo, 7, head, "open", issue)
	for id := 202; id <= 204; id++ {
		seedReview(t, rig.Database, repo, 7, fmt.Sprintf("reviewer-%d", id), id, "APPROVED", head)
	}
	read := func(address string) dispatchwire.List[basemerges.BaseMergeRecord] {
		t.Helper()
		return baseMergesPage(t, apitest.AgentRequest(t, rig.Handler, http.MethodGet, address, nil, "agent-token"))
	}
	page := read(baseMergesPath(issue) + "?limit=1")
	if page.Total != 3 || len(page.Items) != 1 || page.Items[0].Review.ID != 202 || page.Next == nil {
		t.Fatalf("the first page is %+v, want review 202 alone, of 3, and a next page", page)
	}
	seedReview(t, rig.Database, repo, 7, "reviewer-201", 201, "APPROVED", head)
	seedReview(t, rig.Database, repo, 7, "reviewer-205", 205, "APPROVED", head)
	var rest []int64
	for next := page.Next; next != nil; next = page.Next {
		page = read(*next)
		if page.Total != 5 {
			t.Errorf("a page counts %d records, want the 5 of now", page.Total)
		}
		for _, record := range page.Items {
			rest = append(rest, record.Review.ID)
		}
	}
	if want := []int64{203, 204, 205}; !slices.Equal(rest, want) {
		t.Errorf("the later pages hold the reviews %v, want %v", rest, want)
	}
	if count := read(baseMergesPath(issue) + "?limit=0"); len(count.Items) != 0 || count.Total != 5 || count.Next != nil {
		t.Errorf("limit=0 answers %+v, want the count of 5 alone", count)
	}
	for name, refused := range map[string]struct {
		address string
		status  int
		want    string
	}{
		"an issue that does not exist": {baseMergesPath("NOSUCH-1"), http.StatusNotFound, `"code":"ISSUE_NOT_FOUND"`},
		"more than the most rows":      {baseMergesPath(issue) + "?limit=201", http.StatusBadRequest, `"detail":"query.limit:`},
		"a token of no page":           {baseMergesPath(issue) + "?page_token=bad", http.StatusBadRequest, `"code":"PAGE_TOKEN_INVALID"`},
	} {
		answer := apitest.AgentRequest(t, rig.Handler, http.MethodGet, refused.address, nil, "agent-token")
		if answer.Code != refused.status || !strings.Contains(answer.Body.String(), refused.want) {
			t.Errorf("%s: %d %s, want %d with %s", name, answer.Code, answer.Body, refused.status, refused.want)
		}
	}
}

// TestFullMembersWhoSeeAnIssueReadItsBaseMerges reads the records of an issue in a private project. A full member who does not
// see the issue gets what an issue that does not exist gives. A limited member who sees it is refused as they are at the
// address that compares any two commits.
func TestFullMembersWhoSeeAnIssueReadItsBaseMerges(t *testing.T) {
	t.Parallel()
	const repo, head = "acme/widgets", "1111111111111111111111111111111111111111"
	const limited, missing = "carol@example.com", "NOSUCH-1"
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	open := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Open")
	hidden := testserver.SeedProject(t, rig, "HIDDEN", "Hidden")
	for number, issue := range map[int]string{7: open.Issue, 8: hidden.Issue} {
		apitest.WriteHead(t, rig.Database, repo, number, head, "open", issue)
		seedReview(t, rig.Database, repo, number, "reviewer", 300+number, "APPROVED", head)
	}
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", hidden.Key)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, hidden.Key)

	person := func(login string) func(address string) *httptest.ResponseRecorder {
		return func(address string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, address, nil, login)
		}
	}
	for _, read := range []struct{ login, issue string }{{"alice", open.Issue}, {"alice", hidden.Issue}, {"bob", open.Issue}} {
		page := baseMergesPage(t, person(read.login)(baseMergesPath(read.issue)))
		if page.Total != 1 || page.Items[0].Record != "approval" || page.Items[0].LaterCommits != "none" {
			t.Errorf("%s reads %+v of %s, want its one approval", read.login, page, read.issue)
		}
	}
	for _, issue := range []string{hidden.Issue, missing} {
		if answer := person("bob")(baseMergesPath(issue)); answer.Code != http.StatusNotFound || !strings.Contains(answer.Body.String(), `"code":"ISSUE_NOT_FOUND"`) {
			t.Errorf("bob gets %d %s of %s, want 404 ISSUE_NOT_FOUND", answer.Code, answer.Body, issue)
		}
	}
	token := apitest.MintListingToken(t, rig.Handler, limited, "the agent of "+limited, []string{hidden.Key})
	for name, send := range map[string]func(address string) *httptest.ResponseRecorder{
		"a limited member": person(limited),
		"the agent of a limited member": func(address string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.Handler, http.MethodGet, address, nil, token)
		},
	} {
		for _, address := range []string{
			baseMergesPath(hidden.Issue), baseMergesPath(open.Issue), baseMergesPath(missing),
			"/api/v2/repositories/" + repo + "/forward-merge?base=main&from=" + head + "&to=" + head,
		} {
			if answer := send(address); answer.Code != http.StatusForbidden || !strings.Contains(answer.Body.String(), `"code":"RESTRICTED_MEMBER"`) {
				t.Errorf("%s gets %d %s of %s, want 403 RESTRICTED_MEMBER", name, answer.Code, answer.Body, address)
			}
		}
	}
}
