//go:build testhooks

package checks_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	afterMergeH1 = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	afterMergeT  = "2026-11-20T12:00:00Z"
)

func mergedSeventy(t *testing.T, rig *testserver.AfterMergeRig, issue, base, merge string) {
	t.Helper()
	rig.Github.SetPull(70, apitest.AfterMergePull(issue, 70, afterMergeH1, "legion/"+issue, base, merge, afterMergeT), 0)
	apitest.WriteHeadOnBase(t, rig.Database, "acme/widgets", 70, afterMergeH1, "merged", issue, base)
}

func TestAfterMergeResultsUseTheRepositoryTokenSourceWithoutAnAppKey(t *testing.T) {
	t.Parallel()
	var refuse atomic.Bool
	var refused atomic.Int32
	rig := testserver.NewAfterMergeRigWithSource(t, func(_ context.Context, owner, repo string) (string, int64, time.Time, error) {
		if owner != "acme" || repo != "widgets" {
			return "", 0, time.Time{}, fmt.Errorf("unexpected result repository %s/%s", owner, repo)
		}
		if refuse.Load() {
			refused.Add(1)
			return "", 0, time.Time{}, errors.New("repository token source refused the read")
		}
		return apitest.AfterMergeReadToken, 77, time.Now().Add(time.Hour), nil
	})
	issue := rig.Issue(t, "A merged change with a results-only GitHub reader", apitest.AfterMergeChecks)
	apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 70, afterMergeH1, issue, "main", apitest.AfterMergeM)
	rig.Github.Carry("main", apitest.AfterMergeM, apitest.AfterMergeC0, apitest.AfterMergeC1)
	rig.Github.Hold(apitest.AfterMergeM, apitest.AfterMergeC1)

	early := rig.Record(t, issue, "k5", "tester", "pass", apitest.AfterMergeC0)
	earlyRead := rig.Read(t, issue)["k5"]
	got := earlyRead.Result(t, early).CommitStands
	if got.Answer != "other_commit" {
		t.Fatalf("the result before the merge stands at %+v, want other_commit", got)
	}
	apitest.WantStands(t, "a pass before the merge", earlyRead.PassStands, "no", "no_result", nil, "")

	later := rig.Record(t, issue, "k5", "tester", "pass", apitest.AfterMergeC1)
	if called := rig.Github.ComparesOf(apitest.AfterMergeC1, apitest.AfterMergeM); called != 0 {
		t.Fatalf("GitHub compared the later result before the results read: %d calls", called)
	}
	refuse.Store(true)
	blocked := rig.Read(t, issue)["k5"]
	refuse.Store(false)
	if refused.Load() == 0 || blocked.Result(t, later).CommitStands.Answer != "unknown" || blocked.PassStands.Answer == "yes" {
		t.Fatalf("the refused token source qualified the fresh pass or was not reached: refusals=%d check=%+v", refused.Load(), blocked)
	}
	if branchCalls, mergeCalls := rig.Github.ComparesOf("main", apitest.AfterMergeC1), rig.Github.ComparesOf(apitest.AfterMergeC1, apitest.AfterMergeM); branchCalls != 0 || mergeCalls != 0 {
		t.Fatalf("GitHub received compares for the refused result: branch=%d merge=%d", branchCalls, mergeCalls)
	}
	read := rig.Read(t, issue)["k5"]
	apitest.WantBases(t, "the results-only GitHub reader", read, apitest.BranchBasis("main", apitest.AfterMergeM))
	apitest.WantStands(t, "a pass after the merge", read.PassStands, "yes", "", []string{later}, apitest.AfterMergeC1)
	if called := rig.Github.ComparesOf(apitest.AfterMergeC1, apitest.AfterMergeM); called != 1 {
		t.Fatalf("the results read compared the later commit with the merge %d times, want one", called)
	}

	response := apitest.AgentRequest(t, rig.Handler, http.MethodGet, "/api/v2/repositories/acme/widgets/app-installation", nil, "agent-token")
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "GITHUB_APP_UNCONFIGURED" {
		t.Fatalf("the App installation route with only the comparison reader: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestAnAfterMergePassStaysOnTheDefaultBranchAfterASideMerge(t *testing.T) {
	t.Parallel()
	const (
		repo      = "acme/widgets"
		side      = "slice/one"
		sideMerge = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
		sideHead  = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	)
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "A default-branch merge and a later slice merge", apitest.AfterMergeChecks)
	rig.Github.Carry("main", apitest.AfterMergeC0, apitest.AfterMergeM)
	rig.Github.Carry(side, sideMerge)
	putMerge := func(t *testing.T, number int, base, head, commit string) {
		t.Helper()
		mergedAt := apitest.MergedHeadsAt.Add(time.Duration(number) * time.Second)
		if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
			Repo: repo, Number: number, HeadSHA: head, HeadRef: fmt.Sprintf("work/%d", number),
			BaseRef: base, State: "merged", IssueKey: &issue, AttributionSource: "title",
			AttributionComplete: true, MergedAt: &mergedAt, MergeCommitSHA: commit,
		})); err != nil {
			t.Fatalf("store the merge of #%d into %s: %v", number, base, err)
		}
	}
	putMerge(t, 69, "main", apitest.AfterMergeC1, apitest.AfterMergeC0)
	putMerge(t, 70, "main", afterMergeH1, apitest.AfterMergeM)
	pass := rig.Record(t, issue, "k5", "tester", "pass", apitest.AfterMergeM)
	defaultPass := rig.Record(t, issue, "k6", "tester", "pass", apitest.AfterMergeM)
	check := func(t *testing.T) {
		t.Helper()
		reads := rig.Read(t, issue)
		basis := apitest.BranchBasis("main", apitest.AfterMergeM)
		for check, result := range map[string]string{"k5": pass, "k6": defaultPass} {
			read := reads[check]
			stands := read.Result(t, result).CommitStands
			if read.ComparedNothing != "" || !slices.Equal(read.ComparedWith, []apitest.AfterMergeBasis{basis}) ||
				stands.Answer != "at_basis" || stands.Basis == nil || *stands.Basis != basis {
				t.Fatalf("check %s compared with %+v (%q); result stands %+v and pass stands %+v; want only %+v with the result standing at it",
					check, read.ComparedWith, read.ComparedNothing, stands, read.PassStands, basis)
			}
			apitest.WantStands(t, "pass at the default-branch merge", read.PassStands, "yes", "", []string{result}, apitest.AfterMergeM)
		}
	}
	t.Run("only default-branch merges", check)
	t.Run("later side-branch merge", func(t *testing.T) {
		putMerge(t, 71, side, sideHead, sideMerge)
		onSide := rig.Record(t, issue, "k6", "tester", "pass", sideMerge)
		check(t)
		if stands := rig.Read(t, issue)["k6"].Result(t, onSide).CommitStands; stands.Answer != "other_commit" {
			t.Fatalf("the default-branch check counted an intermediate merge: %+v", stands)
		}
	})
	t.Run("side-branch merge with no stored merge time", func(t *testing.T) {
		putMerge(t, 71, side, sideHead, sideMerge)
		if _, err := rig.Database.Pool.Exec(t.Context(),
			`update pull_request_heads set merged_at = null where repo = $1 and number = 71`, repo); err != nil {
			t.Fatal(err)
		}
		check(t)
	})
}

func TestAnAfterMergePassBeforeALandingDoesNotStand(t *testing.T) {
	t.Parallel()
	const (
		repo        = "acme/widgets"
		integration = "legion/ACME-0"
		side        = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
		sideHead    = "b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4"
		landingHead = "f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5"
		landing     = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
		onMain      = "b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3"
	)
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "A direct merge followed by work that lands from an integration branch", apitest.AfterMergeChecks)
	rig.Github.Carry("main", apitest.AfterMergeM, apitest.AfterMergeC1, landing, onMain)
	rig.Github.Hold(apitest.AfterMergeM, apitest.AfterMergeC1, landing, onMain)
	rig.Github.Hold(side, landingHead, landing, onMain)
	rig.Github.Hold(landing, onMain)
	put := func(number int, head, headRef, baseRef, commit string, issueKey *string, mergedAt time.Time) {
		t.Helper()
		row := delivery.PullRequestHead{
			Repo: repo, Number: number, HeadSHA: head, HeadRef: headRef, BaseRef: baseRef, State: "merged",
			IssueKey: issueKey, MergedAt: &mergedAt, MergeCommitSHA: commit,
		}
		if issueKey != nil {
			row.AttributionSource, row.AttributionComplete = "title", true
		}
		if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, row); err != nil {
			t.Fatalf("store the merge of #%d into %s: %v", number, baseRef, err)
		}
	}
	put(69, afterMergeH1, "work/69", "main", apitest.AfterMergeM, &issue, apitest.MergedHeadsAt)
	put(70, sideHead, "work/70", integration, side, &issue, apitest.MergedHeadsAt.Add(time.Hour))
	put(5, landingHead, integration, "main", landing, nil, apitest.MergedHeadsAt.Add(2*time.Hour))

	early := rig.Record(t, issue, "k5", "tester", "pass", apitest.AfterMergeC1)
	before := rig.Read(t, issue)["k5"]
	if stands := before.Result(t, early).CommitStands; stands.Answer != "other_commit" {
		t.Errorf("the pass before the landing stands %+v, want other_commit; compared with %+v", stands, before.ComparedWith)
	}
	apitest.WantBases(t, "the landing supersedes the earlier direct merge", before, apitest.BranchBasis("main", landing))
	apitest.WantStands(t, "the pass before the landing", before.PassStands, "no", "no_result", nil, "")

	later := rig.Record(t, issue, "k5", "tester", "pass", onMain)
	after := rig.Read(t, issue)["k5"]
	apitest.WantBases(t, "the comparison stays at the landing", after, apitest.BranchBasis("main", landing))
	apitest.WantStands(t, "the pass at a commit containing the landing", after.PassStands, "yes", "", []string{later}, onMain)

	t.Run("the unlanded merge does not restore the older direct merge", func(t *testing.T) {
		put(71, "b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4", "work/71", integration,
			"b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5", &issue, apitest.MergedHeadsAt.Add(3*time.Hour))
		check := rig.Read(t, issue)["k5"]
		apitest.WantBases(t, "the landing still supersedes the earlier direct merge", check, apitest.BranchBasis("main", landing))
		if stands := check.Result(t, early).CommitStands; stands.Answer != "other_commit" {
			t.Fatalf("the pass before the landing stands %+v, want other_commit", stands)
		}
		apitest.WantStands(t, "the pass at the landing still stands", check.PassStands, "yes", "", []string{later}, onMain)
	})
}

func TestAnAfterMergeLinkedPassSurvivesAnUnreadableOwnDefaultBranch(t *testing.T) {
	t.Parallel()
	const own, linked = "acme/widgets", "acme/tools"
	github := &apitest.LinkedGitHub{
		Hidden:   []string{own},
		Held:     map[string][]string{linked: {apitest.AfterMergeM, afterMergeH1}},
		Pulls:    map[string]string{linked + "#9": "merged"},
		Branches: map[string][]string{linked + ":main": {apitest.AfterMergeM}},
	}
	handler, database := testserver.LinkedRepositoriesGitHub(t, github)
	issue := testserver.IssueInRepository(t, handler, "REL", own, "Work merged into a linked repository").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.AfterMergeChecks)
	apitest.LinkPullRequests(t, handler, issue, "https://github.com/"+linked+"/pull/9")
	apitest.WriteKnownMergeOnBase(t, database, own, 70, apitest.AfterMergeC0, issue, "slice/one", apitest.AfterMergeC1)
	apitest.WriteKnownMergeOnBase(t, database, linked, 9, afterMergeH1, "", "main", apitest.AfterMergeM)
	pass := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", apitest.AfterMergeM)
	check := apitest.ReadAfterMerge(t, handler, issue)["k5"]
	apitest.WantBases(t, "the readable linked comparison", check,
		apitest.AfterMergeBasis{Kind: "branch", Repo: linked, Branch: "main", MergeCommit: apitest.AfterMergeM})
	apitest.WantStands(t, "the linked pass", check.PassStands, "yes", "", []string{pass}, apitest.AfterMergeM)
}

func TestAnAfterMergeCheckCannotRuleOutAMergeWithoutTheLinkedDefaultBranch(t *testing.T) {
	t.Parallel()
	const own, linked = "acme/widgets", "acme/tools"
	handler, database := testserver.LinkedRepositoriesGitHub(t, &apitest.LinkedGitHub{Hidden: []string{linked}})
	issue := testserver.IssueInRepository(t, handler, "REL", own, "Linked work with no readable default branch").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.AfterMergeChecks)
	apitest.LinkPullRequests(t, handler, issue, "https://github.com/"+linked+"/pull/9")
	apitest.WriteKnownMergeOnBase(t, database, linked, 9, afterMergeH1, "", "slice/one", apitest.AfterMergeM)

	apitest.ComparedNothing(t, apitest.ReadResults(t, handler, issue), "k5", model.ReasonRepositoryUnreadable, model.PassStandsUnknown)
}

// With no GitHub reader, a merge stored for a linked repository cannot be placed on that
// repository's default branch, so the after_merge check compares with nothing because Dispatch
// holds no reader, and so does the default_branch check of the issue's own repository.
func TestAnAfterMergeCheckOfALinkedMergeComparesNothingWithNoGitHubReader(t *testing.T) {
	t.Parallel()
	const own, linked = "acme/widgets", "acme/tools"
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	if deps.ResultsGitHubForAPI() != nil {
		t.Fatalf("the fixture holds a GitHub reader, want the deployment that holds none")
	}
	issue := testserver.IssueInRepository(t, handler, "REL", own, "Linked work with no GitHub reader").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.AfterMergeChecks)
	apitest.LinkPullRequests(t, handler, issue, "https://github.com/"+linked+"/pull/9")
	apitest.WriteKnownMergeOnBase(t, database, linked, 9, afterMergeH1, "", "slice/one", apitest.AfterMergeM)

	read := apitest.ReadResults(t, handler, issue)
	for _, check := range []string{"k5", "k6"} {
		apitest.ComparedNothing(t, read, check, model.ReasonNoGitHubReader, model.PassStandsUnknown)
	}
}

// An after_merge check scoped with ci_repo to a linked repository is decided by that repository
// alone, so where Dispatch cannot read it, a result recorded against it is unknown for the reason
// that repository gave and names it in commit_stands.repo, on the v1 results read and the v2 checks
// read alike: no_github_reader where Dispatch holds no GitHub reader, and repository_unreadable
// where GitHub refuses the reader that repository.
func TestAScopedLinkedAfterMergeResultNamesTheRepositoryItCouldNotRead(t *testing.T) {
	t.Parallel()
	const own, linked = "acme/widgets", "acme/tools"
	for _, row := range []struct {
		name, project, reason string
		serve                 func(t *testing.T) (http.Handler, *store.Store)
	}{
		{"no GitHub reader", "RELSN", model.ReasonNoGitHubReader, func(t *testing.T) (http.Handler, *store.Store) {
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
			if deps.ResultsGitHubForAPI() != nil {
				t.Fatalf("the fixture holds a GitHub reader, want the deployment that holds none")
			}
			return handler, database
		}},
		{"a reader GitHub refuses the linked repository", "RELSR", model.ReasonRepositoryUnreadable, func(t *testing.T) (http.Handler, *store.Store) {
			return testserver.LinkedRepositoriesGitHub(t, &apitest.LinkedGitHub{
				Hidden: []string{linked}, Held: map[string][]string{own: {apitest.AfterMergeM}},
			})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler, database := row.serve(t)
			issue := testserver.IssueInRepository(t, handler, row.project, own, "Work scoped to a linked repository").Key
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md",
				apitest.CiCheckBlock("s5", apitest.CiCheckOrdinary+` when="after_merge" ci_repo="`+linked+`"`))
			pass := testserver.RecordAfterMerge(t, handler, issue, "s5", "tester", "pass", apitest.AfterMergeM)
			apitest.SeedExec(t, database, "store the pass as one of the linked repository",
				`update check_results set commit_repo = $2 where id = $1::uuid`, pass, linked)
			apitest.LinkPullRequests(t, handler, issue, "https://github.com/"+linked+"/pull/9")
			apitest.WriteKnownMergeOnBase(t, database, linked, 9, afterMergeH1, "", "main", apitest.AfterMergeM)
			for _, read := range []struct {
				route   string
				results apitest.IssueResults
			}{
				{"GET /api/v1/issues/{key}/results", apitest.ReadResults(t, handler, issue)},
				{"GET /api/v2/issues/{key}/checks", testserver.ReadChecksV2(t, handler, issue)},
			} {
				apitest.ComparedNothing(t, read.results, "s5", row.reason, model.PassStandsUnknown)
				stands := apitest.StandsAt(t, read.results, "s5", pass, read.route+": the linked repository's pass", model.CommitUnknown, false)
				if stands.Reason != row.reason || stands.Repo != linked {
					t.Errorf("%s: the linked repository's pass stands %+v, want unknown for %s in %s", read.route, stands, row.reason, linked)
				}
			}
		})
	}
}

// A before_merge check scoped with ci_repo to a linked repository that holds no head of the issue
// takes its reason from the issue's own repository, so its result does not say that Dispatch could
// not read the linked one, on the v1 results read and the v2 checks read alike.
func TestAScopedLinkedBeforeMergeResultDoesNotBlameTheRepositoryDispatchReads(t *testing.T) {
	t.Parallel()
	const own, linked = "acme/widgets", "acme/tools"
	handler, database := testserver.LinkedRepositoriesGitHub(t, &apitest.LinkedGitHub{
		Uninstalled: []string{own}, Held: map[string][]string{linked: {apitest.HeadCommit}},
		Pulls: map[string]string{linked + "#7": "open"},
	})
	issue := testserver.IssueInRepository(t, handler, "RELSB", own, "Work scoped to a repository Dispatch reads").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md",
		apitest.CiCheckBlock("s6", apitest.CiCheckOrdinary+` when="before_merge" ci_repo="`+linked+`"`))
	apitest.LinkPullRequests(t, handler, issue, "https://github.com/"+linked+"/pull/7")
	recorded := testserver.RecordStored(t, handler, issue, "s6", apitest.HeadCommit)
	if repo := apitest.StoredCommitRepo(t, database, recorded); repo == nil || *repo != linked {
		t.Fatalf("the result at a commit only %s holds stored commit_repo %v, want %s", linked, repo, linked)
	}
	for _, read := range []struct {
		route   string
		results apitest.IssueResults
	}{
		{"GET /api/v1/issues/{key}/results", apitest.ReadResults(t, handler, issue)},
		{"GET /api/v2/issues/{key}/checks", testserver.ReadChecksV2(t, handler, issue)},
	} {
		apitest.ComparedNothing(t, read.results, "s6", model.ReasonRepositoryUnreadable, model.PassStandsUnknown)
		stands := apitest.StandsAt(t, read.results, "s6", recorded.ID, read.route+": the linked repository's pass", model.CommitUnknown, false)
		if stands.Reason != model.ReasonRepositoryUnreadable || stands.Repo != "" {
			t.Errorf("%s: the pass stands %+v, want unknown for %s with no repository, since Dispatch reads %s", read.route, stands, model.ReasonRepositoryUnreadable, linked)
		}
	}
}

// TestAnAfterMergeResultCountsOnlyAtACommitThatHoldsTheMerge: v-after-merge, cases 1, 2 and 3. An
// `after_merge` check counts results only at a commit of the branch that holds the merge.
// Conflicting verdicts at the newest eligible commit need an explicit supersession.
// A `default_branch` check of an issue with no merged pull request counts any commit of that branch.
func TestAnAfterMergeResultCountsOnlyAtACommitThatHoldsTheMerge(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "A merged change", apitest.AfterMergeChecks)
	rig.Github.Carry("main", apitest.AfterMergeC0, apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2)
	rig.Github.Hold(apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2)
	mergedSeventy(t, rig, issue, "main", apitest.AfterMergeM)
	k5 := func() apitest.AfterMergeCheck { t.Helper(); return rig.Read(t, issue)["k5"] }

	apitest.WantStands(t, "no result", k5().PassStands, "no", "no_result", nil, "")
	atC0 := rig.Record(t, issue, "k5", "tester", "pass", apitest.AfterMergeC0)
	read := k5()
	if stands := read.Result(t, atC0).CommitStands; stands.Answer != "other_commit" {
		t.Fatalf("the pass at C0, a commit of main before the merge, stands %+v, want other_commit", stands)
	}
	apitest.WantStands(t, "a pass at C0 alone", read.PassStands, "no", "no_result", nil, "")
	rig.Record(t, issue, "k5", "tester", "pass", afterMergeH1)
	apitest.WantStands(t, "and a pass at H1, #70's head", k5().PassStands, "no", "no_result", nil, "")
	atM := rig.Record(t, issue, "k5", "tester", "pass", apitest.AfterMergeM)
	read = k5()
	apitest.WantBases(t, "after the pass at M", read, apitest.BranchBasis("main", apitest.AfterMergeM))
	apitest.WantStands(t, "a pass at M", read.PassStands, "yes", "", []string{atM}, apitest.AfterMergeM)
	if asked := rig.Github.ComparesOf(apitest.AfterMergeM, apitest.AfterMergeM); asked != 0 {
		t.Fatalf("GitHub was asked whether M holds M %d times, want never: a commit holds itself", asked)
	}
	failAtC1 := rig.Record(t, issue, "k5", "tester", "fail", apitest.AfterMergeC1)
	apitest.WantStands(t, "a later fail at C1", k5().PassStands, "no", "fail", []string{failAtC1}, apitest.AfterMergeC1)
	passAtC1 := rig.Record(t, issue, "k5", "tester", "pass", apitest.AfterMergeC1)
	apitest.WantStands(t, "a pass at C1 after that fail", k5().PassStands, "unknown", "pass_and_fail", []string{passAtC1, failAtC1}, apitest.AfterMergeC1)
	secondAtC1 := rig.Record(t, issue, "k5", "reviewer", "pass", apitest.AfterMergeC1)
	apitest.WantStands(t, "a second pass at C1", k5().PassStands, "unknown", "pass_and_fail", []string{secondAtC1, failAtC1}, apitest.AfterMergeC1)
	passAtC2 := rig.Record(t, issue, "k5", "tester", "pass", apitest.AfterMergeC2)
	apitest.WantStands(t, "a pass at C2, another commit of main that holds the merge", k5().PassStands, "yes", "", []string{passAtC2}, apitest.AfterMergeC2)
	failAtC2 := rig.Record(t, issue, "k5", "tester", "fail", apitest.AfterMergeC2)
	apitest.WantStands(t, "a later fail at C2 after that pass", k5().PassStands, "unknown", "pass_and_fail", []string{passAtC2, failAtC2}, apitest.AfterMergeC2)

	liveIssue := rig.Issue(t, "A live observation after its deploy", ":::check{#live when=\"after_merge\" subject=\"production\" program=\"renderer\"}\nThe running program answers.\n:::\n")
	apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 71, afterMergeH1, liveIssue, "main", apitest.AfterMergeM)
	current := apitest.PostDeploy(t, rig.Handler, apitest.DeployBody("renderer", apitest.AfterMergeC1), http.StatusCreated)
	latePass := rig.Record(t, liveIssue, "live", "tester", "pass", apitest.AfterMergeC0)
	live := apitest.ReadLiveCheck(t, rig.Handler, liveIssue, "")
	apitest.RequireNotCounted(t, live, latePass, "it names a commit that the current deploy of the program this check reads does not run")
	apitest.RequireLiveDecision(t, "a late pass at an old commit", live, "unknown", "no_result_from_deploy", "", &current)

	unmerged := rig.Issue(t, "A change with no pull request", apitest.AfterMergeChecks)
	atC1 := rig.Record(t, unmerged, "k6", "tester", "pass", apitest.AfterMergeC1)
	k6 := rig.Read(t, unmerged)["k6"]
	apitest.WantBases(t, "the default_branch check of an issue with no pull request", k6, apitest.BranchBasis("main", ""))
	apitest.WantStands(t, "case 3, a pass at C1", k6.PassStands, "yes", "", []string{atC1}, apitest.AfterMergeC1)
}

// Neither check may count the side branch itself; both can count its landing on main.
func TestAnIntegrationBranchReachesTheDefaultBranchThroughItsLanding(t *testing.T) {
	t.Parallel()
	const (
		integration = "legion/ACME-0"
		m1          = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
		m2          = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
		f5          = "f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5"
		onMain      = "b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3"
	)
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "Work on an integration branch", apitest.AfterMergeChecks)
	rig.Github.Carry(integration, m1, f5)
	rig.Github.Carry("main", m2, onMain)
	rig.Github.Hold(m1, f5, m2, onMain)
	rig.Github.Hold(m2, onMain)
	mergedSeventy(t, rig, issue, integration, m1)
	before := rig.Read(t, issue)
	if check := before["k5"]; check.ComparedNothing != "not_merged" || len(check.ComparedWith) != 0 {
		t.Fatalf("side-only after_merge: compared_with=%+v, compared_nothing=%q", check.ComparedWith, check.ComparedNothing)
	}
	apitest.WantBases(t, "default_branch before #5 merges", before["k6"], apitest.BranchBasis("main", ""))

	mergedAt := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	rig.Github.SetPull(5, apitest.AfterMergePull("ACME-0", 5, f5, integration, "main", m2, mergedAt.Format(time.RFC3339)), 0)
	if err := delivery.UpsertPullRequestHead(context.Background(), rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: "acme/widgets", Number: 5, HeadSHA: f5, HeadRef: integration, BaseRef: "main", State: "merged",
		Title: "Land the integration branch", URL: "https://github.com/acme/widgets/pull/5", MergedAt: &mergedAt,
	})); err != nil {
		t.Fatalf("store the merge of #5: %v", err)
	}
	wantLandingPass := func(t *testing.T, id, pass string) {
		t.Helper()
		check := rig.Read(t, issue)[id]
		basis := apitest.BranchBasis("main", m2)
		apitest.WantBases(t, id+" after #5 merged", check, basis)
		if stands := check.Result(t, pass).CommitStands; stands.Answer != "at_basis" || stands.Basis == nil || *stands.Basis != basis {
			t.Fatalf("%s: the pass stands %+v, want at_basis on main at M2", id, stands)
		}
		apitest.WantStands(t, id+" at a commit of main that holds M2", check.PassStands, "yes", "", []string{pass}, onMain)
	}
	afterPass := rig.Record(t, issue, "k5", "tester", "pass", onMain)
	wantLandingPass(t, "k5", afterPass)
	wantLandingPass(t, "k6", rig.Record(t, issue, "k6", "tester", "pass", onMain))

	t.Run("a later side merge does not replace the landing", func(t *testing.T) {
		mergedLater := mergedAt.Add(time.Hour)
		if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
			Repo: "acme/widgets", Number: 71, HeadRef: "work/later",
			HeadSHA: "b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4", BaseRef: integration, State: "merged",
			IssueKey: &issue, AttributionSource: "title", AttributionComplete: true, MergedAt: &mergedLater,
			MergeCommitSHA: "b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5",
		})); err != nil {
			t.Fatalf("store the later side merge: %v", err)
		}
		wantLandingPass(t, "k5", afterPass)
	})

	t.Run("a later landing on another side branch does not replace the default landing", func(t *testing.T) {
		const head = "b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6"
		rig.Github.Hold(m1, head)
		mergedLater := mergedAt.Add(2 * time.Hour)
		if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
			Repo: "acme/widgets", Number: 6, HeadSHA: head, HeadRef: integration, BaseRef: "release", State: "merged",
			MergedAt: &mergedLater, MergeCommitSHA: "b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7",
		})); err != nil {
			t.Fatalf("store the later landing on release: %v", err)
		}
		wantLandingPass(t, "k5", afterPass)
	})
}

// In a repository that GitHub renamed, a merge into an integration branch still reaches the default
// branch through its landing: both pull requests are stored under the new name with the GitHub
// repository id that the project recorded for the old one, so the read crosses names and asks GitHub
// under the name GitHub gives the repository now.
func TestARenamedRepositorysIntegrationBranchReachesTheDefaultBranchThroughItsLanding(t *testing.T) {
	t.Parallel()
	const (
		renamed     = "acme/widgets-renamed"
		integration = "legion/ACME-0"
		m1          = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
		m2          = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
		f5          = "f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5"
		onMain      = "b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3"
	)
	rig := testserver.NewAfterMergeRig(t)
	rig.Github.Rename("acme/widgets", renamed)
	issue := rig.Issue(t, "Work on an integration branch of a renamed repository", apitest.AfterMergeChecks)
	rig.Github.Carry(integration, m1, f5)
	rig.Github.Carry("main", m2, onMain)
	rig.Github.Hold(m1, f5, m2, onMain)
	rig.Github.Hold(m2, onMain)
	apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 70, afterMergeH1, issue, integration, m1)
	landedAt := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: "acme/widgets", Number: 5, HeadSHA: f5, HeadRef: integration, BaseRef: "main", State: "merged",
		Title: "Land the integration branch", URL: "https://github.com/acme/widgets/pull/5", MergedAt: &landedAt,
		MergeCommitSHA: m2,
	})); err != nil {
		t.Fatalf("store the merge of #5: %v", err)
	}
	apitest.SeedExec(t, rig.Database, "store both pull requests under the renamed repository's new name",
		`update pull_request_heads set repo = $2 where repo = $1`, "acme/widgets", renamed)
	passes := map[string]string{
		"k5": rig.Record(t, issue, "k5", "tester", "pass", onMain),
		"k6": rig.Record(t, issue, "k6", "tester", "pass", onMain),
	}
	read := rig.Read(t, issue)
	for _, id := range []string{"k5", "k6"} {
		t.Run(id, func(t *testing.T) {
			check := read[id]
			apitest.WantBases(t, id+" after the landing in the renamed repository", check, apitest.BranchBasis("main", m2))
			apitest.WantStands(t, id+" at a commit of main that holds the landing", check.PassStands, "yes", "", []string{passes[id]}, onMain)
		})
	}
}

// A landing is taken in the issue's own repository by its GitHub repository id on each hop: one
// stored under the new name after GitHub renamed the repository between the merge and its landing
// still lands the merge, and one stored under the old name by the repository that later took that
// name does not. Where the issue's merge is stored under the old name alone and its landing under
// the new name, the branches and commits are read under the name GitHub gives the repository now,
// which GitHub gives for the new name where a repository that took the old name answers for that
// one: that repository, with a default branch and a history of its own, hides nothing.
func TestALandingIsTakenInTheIssuesOwnRepositoryByItsGitHubID(t *testing.T) {
	t.Parallel()
	const (
		renamed     = "acme/widgets-renamed"
		integration = "legion/ACME-0"
		m1          = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
		m2          = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
		f5          = "f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5"
		onMain      = "b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3"
	)
	for _, tc := range []struct {
		name         string
		replaced     bool
		oldNameTaken bool
	}{
		{name: "the repository was renamed between the merge and its landing"},
		{name: "the repository that took the old name landed the branch", replaced: true},
		{name: "another repository took the old name after the landing under the new name", oldNameTaken: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			if !tc.replaced {
				rig.Github.Rename("acme/widgets", renamed)
			}
			if tc.oldNameTaken {
				// GitHub answers for the old name with the other repository's id, default branch and
				// history, from the first read on, so no read holds the renamed repository's answer
				// for the old name.
				rig.Github.Replace("acme/widgets", "trunk", apitest.TestRepositoryIDOf("acme/gizmos"))
			}
			issue := rig.Issue(t, "Work on an integration branch", apitest.AfterMergeChecks)
			if tc.oldNameTaken {
				// The project recorded the renamed repository's GitHub id when the issue was made,
				// before the rename, and keeps it.
				apitest.SeedExec(t, rig.Database, "store the GitHub id the project recorded before the rename",
					`update project_repository_ids set repository_id = $1 where repo = 'acme/widgets'`, apitest.TestRepositoryIDOf("acme/widgets"))
			}
			rig.Github.Carry(integration, m1, f5)
			rig.Github.Carry("main", m2, onMain)
			rig.Github.Hold(m1, f5, m2, onMain)
			rig.Github.Hold(m2, onMain)
			apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 70, afterMergeH1, issue, integration, m1)
			landedAt := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
			if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
				Repo: "acme/widgets", Number: 5, HeadSHA: f5, HeadRef: integration, BaseRef: "main", State: "merged",
				Title: "Land the integration branch", URL: "https://github.com/acme/widgets/pull/5", MergedAt: &landedAt,
				MergeCommitSHA: m2,
			})); err != nil {
				t.Fatalf("store the merge of #5: %v", err)
			}
			if tc.replaced {
				other := apitest.TestRepositoryIDOf("acme/gizmos")
				apitest.SeedExec(t, rig.Database, "store the landing with the GitHub id of the repository that took the old name",
					`update pull_request_heads set pull_repository_id = $2, pull_request_id = $3 where number = $1`, 5, other, apitest.TestPullID(other, 5))
			} else {
				apitest.SeedExec(t, rig.Database, "store the landing alone under the renamed repository's new name",
					`update pull_request_heads set repo = $2 where number = $1`, 5, renamed)
			}
			if tc.oldNameTaken {
				apitest.SeedExec(t, rig.Database, "store the default branch the old name now has",
					`update repository_default_branches set default_branch = 'trunk' where repo = 'acme/widgets'`)
			}
			passes := map[string]string{
				"k5": rig.Record(t, issue, "k5", "tester", "pass", onMain),
				"k6": rig.Record(t, issue, "k6", "tester", "pass", onMain),
			}
			if tc.oldNameTaken {
				recordedInTheRenamedRepository(t, rig, passes)
			}
			read := rig.Read(t, issue)
			if tc.replaced {
				if k5 := read["k5"]; k5.ComparedNothing != "not_merged" || len(k5.ComparedWith) != 0 || k5.PassStands.Answer != "no" {
					t.Errorf("k5 after another repository's landing: compared_with=%+v compared_nothing=%q pass_stands=%+v, want not_merged and no",
						k5.ComparedWith, k5.ComparedNothing, k5.PassStands)
				}
				apitest.WantBases(t, "k6 after another repository's landing", read["k6"], apitest.BranchBasis("main", ""))
				return
			}
			if tc.oldNameTaken {
				var recorded int64
				if err := rig.Database.Pool.QueryRow(t.Context(),
					`select coalesce(repository_id, 0) from project_repository_ids where repo = 'acme/widgets'`).Scan(&recorded); err != nil ||
					recorded != apitest.TestRepositoryIDOf("acme/widgets") {
					t.Fatalf("the project's GitHub id of acme/widgets = %d, %v; want %d, the renamed repository's, recorded when the issue was made",
						recorded, err, apitest.TestRepositoryIDOf("acme/widgets"))
				}
			}
			for _, id := range []string{"k5", "k6"} {
				check := read[id]
				apitest.WantBases(t, id+" after the landing under the new name", check, apitest.BranchBasis("main", m2))
				apitest.WantStands(t, id+" at a commit of main that holds the landing", check.PassStands, "yes", "", []string{passes[id]}, onMain)
			}
		})
	}
}

// A read that crosses names takes each row as its repository's only by GitHub's repository id
// (store.RepositoryWalk), since a landing without an id may be a pull request of a repository that
// took the old name. Here the issue's #70 is stored under the new name with the repository's id and
// merged into an integration branch, which makes the read cross names; #80, stored under the old name
// before the rename with the id, took that branch to release; and #90, of the repository that took the
// old name, is stored there without an id and took release to main. Neither branch check may place a
// pass at #90's merge. Where #90 carries the repository's id, or where no row is under another name,
// so the read does not cross names, the read lands at #90's merge as it does on main.
func TestAfterARenameALandingWithoutAGitHubIDLandsNoMerge(t *testing.T) {
	t.Parallel()
	const (
		renamed     = "acme/widgets-renamed"
		integration = "legion/ACME-0"
		release     = "release"
		m1          = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
		m2          = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
		m3          = "b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3"
		f80         = "f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8"
		f90         = "f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9"
		onMain      = "b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4"
	)
	for _, tc := range []struct {
		name          string
		notRenamed    bool
		lastCarriesID bool
		wantLanded    bool
	}{
		{name: "the last landing carries no id after the walk crossed to the new name"},
		{name: "the last landing carries the repository's id", lastCarriesID: true, wantLanded: true},
		{name: "no row crosses to another name", notRenamed: true, wantLanded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			if !tc.notRenamed {
				rig.Github.Rename("acme/widgets", renamed)
			}
			issue := rig.Issue(t, "Work on an integration branch", apitest.AfterMergeChecks)
			rig.Github.Carry(integration, m1, f80)
			rig.Github.Carry(release, m2, f90)
			rig.Github.Carry("main", m3, onMain)
			rig.Github.Hold(m1, f80, m2, f90, m3, onMain)
			rig.Github.Hold(m2, f90, m3, onMain)
			rig.Github.Hold(m3, onMain)
			apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 70, afterMergeH1, issue, integration, m1)
			if !tc.notRenamed {
				apitest.SeedExec(t, rig.Database, "store the issue's merge under the renamed repository's new name",
					`update pull_request_heads set repo = $2 where number = $1`, 70, renamed)
			}
			for k, landing := range []struct {
				number           int
				head, from, onto string
				merge            string
			}{{80, f80, integration, release, m2}, {90, f90, release, "main", m3}} {
				landedAt := time.Date(2026, 11, 21+k, 12, 0, 0, 0, time.UTC)
				if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
					Repo: "acme/widgets", Number: landing.number, HeadSHA: landing.head, HeadRef: landing.from, BaseRef: landing.onto, State: "merged",
					Title: "Land " + landing.from, URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", landing.number), MergedAt: &landedAt,
					MergeCommitSHA: landing.merge,
				})); err != nil {
					t.Fatalf("store the merge of #%d: %v", landing.number, err)
				}
			}
			if !tc.lastCarriesID {
				apitest.SeedExec(t, rig.Database, "store #90 without GitHub's ids, as a row of the repository that took the old name may be",
					`update pull_request_heads set pull_repository_id = null, pull_request_id = null where number = $1`, 90)
			}
			passes := map[string]string{
				"k5": rig.Record(t, issue, "k5", "tester", "pass", onMain),
				"k6": rig.Record(t, issue, "k6", "tester", "pass", onMain),
			}
			read := rig.Read(t, issue)
			if !tc.wantLanded {
				if k5 := read["k5"]; k5.ComparedNothing != "not_merged" || len(k5.ComparedWith) != 0 || k5.PassStands.Answer != "no" {
					t.Errorf("k5 after a landing without an id past the rename: compared_with=%+v compared_nothing=%q pass_stands=%+v, want not_merged and no",
						k5.ComparedWith, k5.ComparedNothing, k5.PassStands)
				}
				apitest.WantBases(t, "k6 after a landing without an id past the rename", read["k6"], apitest.BranchBasis("main", ""))
				return
			}
			for _, id := range []string{"k5", "k6"} {
				check := read[id]
				apitest.WantBases(t, id+" after #90 landed release on main", check, apitest.BranchBasis("main", m3))
				apitest.WantStands(t, id+" at a commit of main that holds #90's merge", check.PassStands, "yes", "", []string{passes[id]}, onMain)
			}
		})
	}
}

// A read decides once, at its start, whether it crosses names, and every lookup of the read takes
// rows that way (mergeTargetOf), so two merges of the issue under two names cannot each be walked by
// its own name. Here the issue's #71 is stored under the new name with the repository's id and merged
// into a branch that nothing landed; its newer #70 is stored under the old name with the id and merged
// into an integration branch; and #80, of the repository that took the old name, is stored there
// without an id and took the integration branch to main. GitHub answers for the old name with that
// repository, whose default branch is trunk, and for the new name with the renamed one, whose default
// branch is main. #71 makes the read cross names, so the read asks about main under the new name and
// no lookup takes #80: neither check may place a pass at #80's merge. Where #80 carries the
// repository's id, both checks land at its merge.
func TestAMergeUnderTheNewNameMakesTheWholeReadCrossNames(t *testing.T) {
	t.Parallel()
	const (
		renamed     = "acme/widgets-renamed"
		integration = "legion/ACME-0"
		feature     = "legion/ACME-0-feature"
		h71         = "a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7"
		m0          = "b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0"
		m1          = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
		m2          = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
		f80         = "f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8"
		onMain      = "b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4"
	)
	for _, tc := range []struct {
		name      string
		carriesID bool
	}{
		{name: "the landing carries no id"},
		{name: "the landing carries the repository's id", carriesID: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			rig.Github.Rename("acme/widgets", renamed)
			rig.Github.Replace("acme/widgets", "trunk", apitest.TestRepositoryIDOf("acme/gizmos"))
			issue := rig.Issue(t, "Work on two branches", apitest.AfterMergeChecks)
			apitest.SeedExec(t, rig.Database, "store the GitHub id the project recorded before the rename",
				`update project_repository_ids set repository_id = $1 where repo = 'acme/widgets'`, apitest.TestRepositoryIDOf("acme/widgets"))
			rig.Github.Carry(integration, m1, f80)
			rig.Github.Carry("main", m2, onMain)
			rig.Github.Hold(m1, f80, m2, onMain)
			rig.Github.Hold(m2, onMain)
			apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 71, h71, issue, feature, m0)
			apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 70, afterMergeH1, issue, integration, m1)
			apitest.SeedExec(t, rig.Database, "store the issue's older merge under the renamed repository's new name",
				`update pull_request_heads set repo = $2, merged_at = merged_at - interval '1 day' where number = $1`, 71, renamed)
			landedAt := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
			if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
				Repo: "acme/widgets", Number: 80, HeadSHA: f80, HeadRef: integration, BaseRef: "main", State: "merged",
				Title: "Land " + integration, URL: "https://github.com/acme/widgets/pull/80", MergedAt: &landedAt, MergeCommitSHA: m2,
			})); err != nil {
				t.Fatalf("store the merge of #80: %v", err)
			}
			if !tc.carriesID {
				apitest.SeedExec(t, rig.Database, "store #80 without GitHub's ids, as a row of the repository that took the old name may be",
					`update pull_request_heads set pull_repository_id = null, pull_request_id = null where number = $1`, 80)
			}
			apitest.SeedExec(t, rig.Database, "store the default branch the old name now has",
				`update repository_default_branches set default_branch = 'trunk' where repo = 'acme/widgets'`)
			passes := map[string]string{
				"k5": rig.Record(t, issue, "k5", "tester", "pass", onMain),
				"k6": rig.Record(t, issue, "k6", "tester", "pass", onMain),
			}
			recordedInTheRenamedRepository(t, rig, passes)
			read := rig.Read(t, issue)
			if !tc.carriesID {
				if k5 := read["k5"]; k5.ComparedNothing != "not_merged" || len(k5.ComparedWith) != 0 || k5.PassStands.Answer != "no" {
					t.Errorf("k5 after a landing without an id in a read that crosses names: compared_with=%+v compared_nothing=%q pass_stands=%+v, want not_merged and no",
						k5.ComparedWith, k5.ComparedNothing, k5.PassStands)
				}
				apitest.WantBases(t, "k6 after a landing without an id in a read that crosses names", read["k6"], apitest.BranchBasis("main", ""))
				return
			}
			for _, id := range []string{"k5", "k6"} {
				check := read[id]
				apitest.WantBases(t, id+" after #80 landed the integration branch on main", check, apitest.BranchBasis("main", m2))
				apitest.WantStands(t, id+" at a commit of main that holds #80's merge", check.PassStands, "yes", "", []string{passes[id]}, onMain)
			}
		})
	}
}

// A read can refresh a landing it took, and the refresh can store a pull request of another
// repository, with that repository's id or with none, at the same name and number
// (delivery.MergedPullRequestOf). The read takes the refreshed row as it takes every row, so the
// refresh lends the read nothing. Here the issue's #70 is stored under the new name with the
// repository's id and merged into an integration branch, and #80, stored under the old name with the
// id before the rename, landed that branch; the passes are recorded, and then #80's base and merge
// commit are cleared, so the read takes #80 and refreshes it under the name GitHub gives the
// repository now. Where GitHub answers with another repository's pull request, which merged into a
// release branch that #90, with the repository's id, landed on main, neither check may place a pass
// at #90's merge. Where GitHub answers with the repository's own #80, both checks land at #90's merge.
func TestARefreshThatStoresAnotherRepositorysPullRequestLendsTheReadNothing(t *testing.T) {
	t.Parallel()
	const (
		renamed     = "acme/widgets-renamed"
		integration = "legion/ACME-0"
		release     = "release"
		m1          = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
		mX          = "c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9"
		m3          = "b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3"
		f80         = "f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8"
		fX          = "e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8"
		f90         = "f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9"
		onMain      = "b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4"
	)
	for _, tc := range []struct {
		name    string
		another bool
		noIDs   bool
	}{
		{name: "GitHub answers with another repository's pull request", another: true},
		{name: "GitHub answers with a pull request without ids", another: true, noIDs: true},
		{name: "GitHub answers with the repository's own pull request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			rig.Github.Rename("acme/widgets", renamed)
			issue := rig.Issue(t, "Work on an integration branch", apitest.AfterMergeChecks)
			rig.Github.Carry(integration, m1, f80)
			rig.Github.Carry(release, mX, f90)
			rig.Github.Carry("main", m3, onMain)
			rig.Github.Hold(m1, f80)
			rig.Github.Hold(mX, f90, m3, onMain)
			rig.Github.Hold(m3, onMain)
			apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 70, afterMergeH1, issue, integration, m1)
			apitest.SeedExec(t, rig.Database, "store the issue's merge under the renamed repository's new name",
				`update pull_request_heads set repo = $2 where number = $1`, 70, renamed)
			for k, landing := range []struct {
				number           int
				head, from, onto string
				merge            string
			}{{80, f80, integration, release, mX}, {90, f90, release, "main", m3}} {
				landedAt := time.Date(2026, 11, 21+2*k, 12, 0, 0, 0, time.UTC)
				if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
					Repo: "acme/widgets", Number: landing.number, HeadSHA: landing.head, HeadRef: landing.from, BaseRef: landing.onto, State: "merged",
					Title: "Land " + landing.from, URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", landing.number), MergedAt: &landedAt,
					MergeCommitSHA: landing.merge,
				})); err != nil {
					t.Fatalf("store the merge of #%d: %v", landing.number, err)
				}
			}
			passes := map[string]string{
				"k5": rig.Record(t, issue, "k5", "tester", "pass", onMain),
				"k6": rig.Record(t, issue, "k6", "tester", "pass", onMain),
			}
			if reads := rig.Github.PullReadsOf(80); reads != 0 {
				t.Fatalf("recording the passes asked GitHub for #80 %d times, want none: the read below must be the one that refreshes it", reads)
			}
			apitest.SeedExec(t, rig.Database, "clear #80's base and merge commit, so the read refreshes the landing it takes",
				`update pull_request_heads set base_ref = '', merge_commit_sha = '' where number = $1`, 80)
			answer := apitest.AfterMergePull(issue, 80, f80, integration, release, mX, "2026-11-22T12:00:00Z")
			if tc.another {
				other := apitest.TestRepositoryIDOf("acme/gizmos")
				answer = apitest.AfterMergePull(issue, 80, fX, "other-work", release, mX, "2026-11-22T12:00:00Z")
				answer["id"] = apitest.TestPullID(other, 80)
				for _, side := range []string{"head", "base"} {
					answer[side].(map[string]any)["repo"] = map[string]any{"id": other, "full_name": "acme/widgets"}
				}
				if tc.noIDs {
					delete(answer, "id")
					for _, side := range []string{"head", "base"} {
						answer[side].(map[string]any)["repo"] = map[string]any{"full_name": "acme/widgets"}
					}
				}
			}
			answer["title"] = "Land a branch"
			rig.Github.SetPull(80, answer, 0)
			read := rig.Read(t, issue)
			if reads := rig.Github.PullReadsOf(80); reads == 0 {
				t.Fatalf("the read asked GitHub for #80 %d times, want a refresh: this test cannot see what a refresh lends the read", reads)
			}
			atNinety := func(basis apitest.AfterMergeBasis) bool { return basis.MergeCommit == m3 }
			if tc.another {
				if k5 := read["k5"]; slices.ContainsFunc(k5.ComparedWith, atNinety) || k5.PassStands.Answer == "yes" {
					t.Errorf("k5 after a refresh stored another repository's #80: compared_with=%+v pass_stands=%+v, want no comparison at #90's merge and no pass that stands",
						k5.ComparedWith, k5.PassStands)
				}
				if k6 := read["k6"]; slices.ContainsFunc(k6.ComparedWith, atNinety) {
					t.Errorf("k6 after a refresh stored another repository's #80: compared_with=%+v, want no comparison at #90's merge", k6.ComparedWith)
				}
				return
			}
			for _, id := range []string{"k5", "k6"} {
				check := read[id]
				apitest.WantBases(t, id+" after the repository's own #80 and #90 landed the integration branch on main", check, apitest.BranchBasis("main", m3))
				apitest.WantStands(t, id+" at a commit of main that holds #90's merge", check.PassStands, "yes", "", []string{passes[id]}, onMain)
			}
		})
	}
}

func TestProbeTheLandingWalkSkipsLandingsOlderThanTheMerge(t *testing.T) {
	t.Parallel()
	const (
		repo    = "acme/widgets"
		develop = "develop"
		s1      = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
		s2      = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
		s3      = "d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3"
		newHead = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
		landing = "e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2"
	)
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "Work merged into a long-lived branch", apitest.AfterMergeChecks)
	rig.Github.Carry("main", landing)
	rig.Github.Hold(s1, newHead, landing)
	start := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	put := func(number int, head, headRef, baseRef, commit string, issueKey *string, mergedAt time.Time) {
		t.Helper()
		row := delivery.PullRequestHead{
			Repo: repo, Number: number, HeadSHA: head, HeadRef: headRef, BaseRef: baseRef, State: "merged",
			IssueKey: issueKey, MergedAt: &mergedAt, MergeCommitSHA: commit,
			Title: "Merge into " + baseRef, URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
		}
		if issueKey != nil {
			row.AttributionSource, row.AttributionComplete = "title", true
		}
		if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, row); err != nil {
			t.Fatalf("store the merge of #%d into %s: %v", number, baseRef, err)
		}
	}
	var oldHeads [10]string
	for index := range oldHeads {
		head := fmt.Sprintf("%040x", 0xa000+index)
		oldHeads[index] = head
		put(101+index, head, develop, "main", fmt.Sprintf("%040x", 0xb000+index), nil, start.Add(time.Duration(index)*time.Minute))
	}
	sourceTime, landingTime := start.Add(time.Hour), start.Add(2*time.Hour)
	put(70, fmt.Sprintf("%040x", 0xc070), "work/70", develop, s1, &issue, sourceTime)
	put(111, newHead, develop, "main", landing, nil, landingTime)
	put(71, fmt.Sprintf("%040x", 0xc071), "work/71", develop, s2, &issue, start.Add(3*time.Hour))
	put(72, fmt.Sprintf("%040x", 0xc072), "work/72", develop, s3, &issue, start.Add(4*time.Hour))

	read := rig.Read(t, issue)["k5"]
	apitest.WantBases(t, "the selected landing", read, apitest.BranchBasis("main", landing))
	asked := 0
	for _, head := range oldHeads {
		asked += rig.Github.ComparesOf(head, s1) + rig.Github.ComparesOf(head, s2)
	}
	t.Logf("ancestry compares of ten earlier landings against the first two side merges: %d", asked)
	if asked != 0 {
		t.Errorf("the selector asked GitHub %d times whether an earlier landing holds a later merge, want none", asked)
	}

	for _, test := range []struct {
		name                string
		sourceAt, landingAt *time.Time
	}{
		{name: "unknown source time", landingAt: &landingTime},
		{name: "unknown landing time", sourceAt: &sourceTime},
		{name: "equal merge times", sourceAt: &sourceTime, landingAt: &sourceTime},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := rig.Database.Pool.Exec(t.Context(), `update pull_request_heads
				set merged_at = case number when 70 then $2::timestamptz else $3::timestamptz end
				where repo = $1 and number in (70, 111)`, repo, test.sourceAt, test.landingAt); err != nil {
				t.Fatalf("set merge times: %v", err)
			}
			apitest.WantBases(t, test.name, rig.Read(t, issue)["k5"], apitest.BranchBasis("main", landing))
		})
	}
}

// TestAResultBeforeTheLinkedMergeDoesNotCount: an issue whose only merge is acme/tools#9, a pull
// request it links, merged into acme/tools' main as toolsMerge. Its `after_merge` check compares
// with its own main, which holds no merge of the work, and with acme/tools' main at toolsMerge,
// before any result of acme/tools exists. A result at a commit of acme/tools' main counts only
// where it holds toolsMerge, and toolsMerge holds itself with no read. An issue with no merge
// anywhere compares with nothing for not_merged. An issue with a merge of its own and the linked
// one walks its own results in its own repository alone.
// If this test fails because it is brittle, delete it.
func TestAResultBeforeTheLinkedMergeDoesNotCount(t *testing.T) {
	t.Parallel()
	const (
		toolsEarly   = "d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0"
		toolsMerge   = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
		toolsLate    = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
		toolsHead    = "d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3"
		widgetsEarly = "e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0"
		widgetsMerge = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
		widgetsHead  = "e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3"
		toolsPull    = "https://github.com/acme/tools/pull/9"
	)
	linked := &apitest.LinkedGitHub{
		Held: map[string][]string{
			"acme/tools":   {toolsEarly, toolsMerge, toolsLate, toolsHead},
			"acme/widgets": {widgetsEarly, widgetsMerge, widgetsHead},
		},
		Pulls: map[string]string{"acme/tools#9": "merged", "acme/widgets#3": "merged"},
		Merged: map[string]apitest.LinkedMerge{
			"acme/tools#9": {Title: "The second half of the work", HeadRef: "work", HeadSHA: toolsHead, Base: "main",
				MergeCommit: toolsMerge, MergedAt: "2026-11-20T12:00:00Z"},
		},
		Branches: map[string][]string{
			"acme/tools:main":         {toolsEarly, toolsMerge, toolsLate},
			"acme/tools:" + toolsLate: {toolsMerge},
			"acme/widgets:main":       {widgetsEarly, widgetsMerge},
		},
	}
	handler, database := testserver.LinkedRepositoriesGitHub(t, linked)
	onlyLinked := testserver.IssueInRepository(t, handler, apitest.AfterMergeProject, "acme/widgets", "Work merged in the second repository").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+onlyLinked, "verification.md", apitest.AfterMergeAndDefaultChecks)
	apitest.LinkPullRequests(t, handler, onlyLinked, toolsPull)
	apitest.WriteHeadOnBase(t, database, "acme/tools", 9, toolsHead, "merged", "", "main")

	bases := []apitest.AfterMergeBasis{apitest.BranchBasis("main", ""), {Kind: "branch", Repo: "acme/tools", Branch: "main", MergeCommit: toolsMerge}}
	toolsMain := bases[1]
	k4 := func() apitest.AfterMergeCheck {
		t.Helper()
		check := apitest.ReadAfterMerge(t, handler, onlyLinked)["k4"]
		apitest.WantBases(t, "k4", check, bases...)
		return check
	}
	k4()
	early := testserver.RecordAfterMerge(t, handler, onlyLinked, "k4", "tester", "pass", toolsEarly)
	read := k4()
	if stands := read.Result(t, early).CommitStands; stands.Answer != "other_commit" || stands.Repo != "acme/tools" {
		t.Fatalf("the pass at toolsEarly, before the linked merge, stands %+v, want other_commit naming acme/tools", stands)
	}
	apitest.WantStands(t, "a pass before the linked merge", read.PassStands, "no", "no_result", nil, "")
	atMerge := testserver.RecordAfterMerge(t, handler, onlyLinked, "k4", "tester", "pass", toolsMerge)
	read = k4()
	if stands := read.Result(t, atMerge).CommitStands; stands.Answer != "at_basis" || stands.Basis == nil || *stands.Basis != toolsMain {
		t.Fatalf("the pass at toolsMerge stands %+v, want at_basis on acme/tools' main at toolsMerge", stands)
	}
	apitest.WantStands(t, "a pass at the linked merge", read.PassStands, "yes", "", []string{atMerge}, toolsMerge)
	late := testserver.RecordAfterMerge(t, handler, onlyLinked, "k4", "tester", "pass", toolsLate)
	if stands := k4().Result(t, late).CommitStands; stands.Answer != "at_basis" || stands.Basis == nil || *stands.Basis != toolsMain {
		t.Fatalf("the pass at toolsLate, after the linked merge, stands %+v, want at_basis on acme/tools' main", stands)
	}

	unmerged := apitest.IssueOfProject(t, handler, apitest.AfterMergeProject, "Work merged nowhere", apitest.AfterMergeAndDefaultChecks)
	if check := apitest.ReadAfterMerge(t, handler, unmerged)["k4"]; len(check.ComparedWith) != 0 || check.ComparedNothing != "not_merged" ||
		check.PassStands.Answer != "no" {
		t.Fatalf("the after_merge check of an issue with no merge anywhere compares with %+v for %q and answers %+v, want nothing for not_merged, and no",
			check.ComparedWith, check.ComparedNothing, check.PassStands)
	}

	linked.Mu.Lock()
	linked.Pulls["acme/tools#10"] = "merged"
	linked.Merged["acme/tools#10"] = linked.Merged["acme/tools#9"]
	linked.Mu.Unlock()
	both := apitest.IssueOfProject(t, handler, apitest.AfterMergeProject, "Work merged in both repositories", apitest.AfterMergeAndDefaultChecks)
	apitest.LinkPullRequests(t, handler, both, "https://github.com/acme/tools/pull/10")
	apitest.WriteHeadOnBase(t, database, "acme/tools", 10, toolsHead, "merged", "", "main")
	linked.Mu.Lock()
	linked.Merged["acme/widgets#3"] = apitest.LinkedMerge{Title: both + ": the work", HeadRef: "legion/" + both, HeadSHA: widgetsHead,
		Base: "main", MergeCommit: widgetsMerge, MergedAt: "2026-11-21T12:00:00Z"}
	linked.Mu.Unlock()
	apitest.WriteHeadOnBase(t, database, "acme/widgets", 3, widgetsHead, "merged", both, "main")
	atOwnMerge := testserver.RecordAfterMerge(t, handler, both, "k4", "tester", "pass", widgetsMerge)
	beforeOwnMerge := testserver.RecordAfterMerge(t, handler, both, "k4", "tester", "pass", widgetsEarly)
	toolsBefore := linked.CompareReads("acme/tools")
	check := apitest.ReadAfterMerge(t, handler, both)["k4"]
	apitest.WantBases(t, "the issue merged in both repositories", check, apitest.BranchBasis("main", widgetsMerge), toolsMain)
	if stands := check.Result(t, atOwnMerge).CommitStands; stands.Answer != "at_basis" || stands.Basis == nil || *stands.Basis != apitest.BranchBasis("main", widgetsMerge) {
		t.Fatalf("the pass at widgetsMerge stands %+v, want at_basis on the issue's own main at widgetsMerge", stands)
	}
	if stands := check.Result(t, beforeOwnMerge).CommitStands; stands.Answer != "other_commit" || stands.Repo != "" {
		t.Fatalf("the pass at widgetsEarly, before the own merge, stands %+v, want other_commit of the issue's own repository", stands)
	}
	if asked := linked.CompareReads("acme/tools") - toolsBefore; asked != 0 {
		t.Fatalf("the read of the issue's own results asked acme/tools %d compare reads, want none: an own result walks its own repository's bases alone", asked)
	}
}

// TestAMergeCommitDispatchHasNotStoredIsReadOnce: #70's row holds no merge commit. The first read
// refreshes the row from GitHub once, which stores the merge commit and the time GitHub gives,
// and names the merge; a second read asks GitHub nothing.
func TestAMergeCommitDispatchHasNotStoredIsReadOnce(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "A merge with no stored commit", apitest.AfterMergeChecks)
	mergedSeventy(t, rig, issue, "main", apitest.AfterMergeM)
	apitest.WantBases(t, "the first read", rig.Read(t, issue)["k5"], apitest.BranchBasis("main", apitest.AfterMergeM))
	if reads := rig.Github.PullReadsOf(70); reads != 1 {
		t.Fatalf("the first read asked GitHub for #70 %d times, want once", reads)
	}
	apitest.WantBases(t, "the second read", rig.Read(t, issue)["k5"], apitest.BranchBasis("main", apitest.AfterMergeM))
	if reads := rig.Github.PullReadsOf(70); reads != 1 {
		t.Fatalf("after a second read GitHub was asked for #70 %d times, want once", reads)
	}
}

// TestAMergeThatCannotBeLearnedReadsNotKnown: #70's row holds no merge commit, and the refresh
// cannot give it one: GitHub's read fails, or its answer names none. The branch names no merge, a
// result at a commit main carries is not known for read_failed, and the check answers not known
// for not_placed, named by that result.
func TestAMergeThatCannotBeLearnedReadsNotKnown(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer func(rig *testserver.AfterMergeRig, issue string)
	}{
		{"GitHub's read fails", func(rig *testserver.AfterMergeRig, _ string) { rig.Github.SetPull(70, nil, 502) }},
		{"GitHub names no merge commit", func(rig *testserver.AfterMergeRig, issue string) {
			rig.Github.SetPull(70, apitest.AfterMergePull(issue, 70, afterMergeH1, "legion/"+issue, "main", "", afterMergeT), 0)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			issue := rig.Issue(t, "A merge Dispatch cannot learn", apitest.AfterMergeChecks)
			rig.Github.Carry("main", apitest.AfterMergeC1)
			apitest.WriteHeadOnBase(t, rig.Database, "acme/widgets", 70, afterMergeH1, "merged", issue, "main")
			row.answer(rig, issue)
			pass := rig.Record(t, issue, "k5", "tester", "pass", apitest.AfterMergeC1)
			k5 := rig.Read(t, issue)["k5"]
			apitest.WantBases(t, row.name, k5, apitest.BranchBasis("main", ""))
			if stands := k5.Result(t, pass).CommitStands; stands.Answer != "unknown" || stands.Reason != "read_failed" {
				t.Fatalf("%s: the pass at a commit of main stands %+v, want unknown for read_failed", row.name, stands)
			}
			apitest.WantStands(t, row.name, k5.PassStands, "unknown", "not_placed", []string{pass}, apitest.AfterMergeC1)
		})
	}
}
