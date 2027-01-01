//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	mergedOrderF70 = "7070707070707070707070707070707070707070"
	mergedOrderF71 = "7171717171717171717171717171717171717171"
	mergedOrderM70 = "a070a070a070a070a070a070a070a070a070a070"
	mergedOrderM71 = "a071a071a071a071a071a071a071a071a071a071"
	mergedOrderT1  = "2026-11-20T11:00:00Z"
	mergedOrderT2  = "2026-11-20T12:00:00Z"
)

var mergedOrderVerification = apitest.CiCheckBlock("c1", apitest.CiCheckKept) + "\n" + apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary)

type mergedOrderPulls struct {
	mu    sync.Mutex
	pulls map[string]map[string]any
}

func (p *mergedOrderPulls) Set(number int, pull map[string]any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pulls[fmt.Sprint(number)] = pull
}

func (p *mergedOrderPulls) Serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	pull, held := p.pulls[r.PathValue("number")]
	p.mu.Unlock()
	if !held {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
		return
	}
	body, err := json.Marshal(pull)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(body)
}

func mergedPull(issue string, number int, head, merge, mergedAt string) map[string]any {
	const repo = "acme/widgets"
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	repository := map[string]any{"id": repositoryID, "full_name": repo}
	return map[string]any{
		"id": pullID, "number": number, "title": issue + ": a change", "body": "",
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number),
		"user":     map[string]any{"login": "alice"}, "labels": []any{},
		"state": "closed", "merged": true, "merged_at": mergedAt, "merge_commit_sha": merge,
		"created_at": "2026-11-20T09:00:00Z", "updated_at": mergedAt,
		"head": map[string]any{"ref": "legion/" + issue, "sha": head, "repo": repository},
		"base": map[string]any{"ref": "main", "repo": repository},
	}
}

func writeMergeWithNoTime(t *testing.T, database *store.Store, number int, head, issueKey string) {
	t.Helper()
	attributed := issueKey
	if err := delivery.UpsertPullRequestHead(context.Background(), database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: "acme/widgets", Number: number, HeadSHA: head, HeadRef: "legion/" + issueKey,
		BaseRef: "main", State: "merged", IssueKey: &attributed, AttributionSource: "title",
		AttributionComplete: true, Title: issueKey + ": a change",
		URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
	})); err != nil {
		t.Fatalf("store the merge of acme/widgets#%d: %v", number, err)
	}
	if _, err := database.Pool.Exec(context.Background(),
		`update pull_request_heads set attribution_rule = $3 where repo = $1 and number = $2`,
		"acme/widgets", number, delivery.AttributionGitHubReadRule-1); err != nil {
		t.Fatalf("judge acme/widgets#%d by a rule before the GitHub read rule: %v", number, err)
	}
}

type mergedOrderRig struct {
	handler http.Handler
	github  *githubtest.Counter
	issue   string
}

func newMergedOrderRig(t *testing.T, seventyGone bool) mergedOrderRig {
	t.Helper()
	pulls := &mergedOrderPulls{pulls: map[string]map[string]any{}}
	options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}", Handler: pulls.Serve},
		apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", Handler: func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `[]`)
		}})
	options.CiRecord = apitest.NewCIRecordRig(t)
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, "RESMO", "acme/widgets", "Two merges").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", mergedOrderVerification)
	pulls.Set(71, mergedPull(issue, 71, mergedOrderF71, mergedOrderM71, mergedOrderT1))
	if !seventyGone {
		pulls.Set(70, mergedPull(issue, 70, mergedOrderF70, mergedOrderM70, mergedOrderT2))
	}
	writeMergeWithNoTime(t, database, 70, mergedOrderF70, issue)
	writeMergeWithNoTime(t, database, 71, mergedOrderF71, issue)
	apitest.DeliverCIRuns(t, options.CiRecord, "acme/widgets", mergedOrderF70, []map[string]any{apitest.CompletedRun(170, apitest.CiCheckRun, "success")})
	apitest.DeliverCIRuns(t, options.CiRecord, "acme/widgets", mergedOrderF71, []map[string]any{apitest.CompletedRun(171, apitest.CiCheckRun, "success")})
	return mergedOrderRig{handler: handler, github: github, issue: issue}
}

type mergedOrderCheck struct {
	CI      map[string]any `json:"ci"`
	Results []struct {
		ID string `json:"id"`
	} `json:"results"`
	ComparedWith []struct {
		Commit      string `json:"commit"`
		PullRequest *int   `json:"pull_request"`
		Merged      bool   `json:"merged"`
	} `json:"compared_with"`
	PassStands struct {
		Answer   string `json:"answer"`
		Reason   string `json:"reason"`
		Subjects []struct {
			Basis struct {
				Commit      string `json:"commit"`
				PullRequest *int   `json:"pull_request"`
			} `json:"basis"`
		} `json:"subjects"`
	} `json:"pass_stands"`
}

func (r mergedOrderRig) Read(t *testing.T) map[string]mergedOrderCheck {
	t.Helper()
	response := apitest.DispatchRequest(t, r.handler, http.MethodGet, "/api/v1/issues/"+r.issue+"/results", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", r.issue, response.Code, response.Body.String())
	}
	var read struct {
		Checks []struct {
			BlockID string `json:"block_id"`
			mergedOrderCheck
		} `json:"checks"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the results of %s: %v", r.issue, err)
	}
	checks := map[string]mergedOrderCheck{}
	for _, check := range read.Checks {
		checks[check.BlockID] = check.mergedOrderCheck
	}
	if len(checks) != 2 {
		t.Fatalf("the read of %s holds the checks %v, want c1 and k1: %s", r.issue, checks, response.Body.String())
	}
	return checks
}

// If this test fails because it is brittle, delete it.
func TestTheNewestMergedSubjectIsTheLastToMerge(t *testing.T) {
	t.Parallel()
	rig := newMergedOrderRig(t, false)
	k1 := rig.Read(t)["k1"]
	if subjects := k1.PassStands.Subjects; len(subjects) != 1 || subjects[0].Basis.Commit != mergedOrderF70 {
		t.Fatalf("k1's subjects are %+v, want #70's final head %s alone: #70 merged last", subjects, mergedOrderF70)
	}
}

func TestTheCIReadWithNoOpenHeadReadsTheLastToMerge(t *testing.T) {
	t.Parallel()
	rig := newMergedOrderRig(t, false)
	c1 := rig.Read(t)["c1"]
	if commit := c1.CI["commit"]; commit != mergedOrderF70 {
		t.Fatalf("c1's read is %v, want the read at #70's final head %s: #70 merged last", c1.CI, mergedOrderF70)
	}
	if len(c1.Results) != 1 || c1.Results[0].ID != "ci-run:170" {
		t.Fatalf("c1 holds the results %+v, want ci-run:170 of #70's head alone: #71's head is not read", c1.Results)
	}
	apitest.RequireNoCIReadOfGitHub(t, rig.github, "the read with no open head")
}

func TestAMergedSubjectThatCannotBeOrderedReadsNotKnown(t *testing.T) {
	t.Parallel()
	t.Run("no result", func(t *testing.T) {
		t.Parallel()
		rig := newMergedOrderRig(t, true)
		checks := rig.Read(t)
		k1 := checks["k1"]
		if k1.PassStands.Answer != "unknown" || k1.PassStands.Reason != "read_failed" || len(k1.PassStands.Subjects) != 0 {
			t.Fatalf("k1 reads %q (reason %q) with the subjects %+v, want unknown for read_failed with no subject",
				k1.PassStands.Answer, k1.PassStands.Reason, k1.PassStands.Subjects)
		}
		merged := map[int]string{}
		for _, basis := range k1.ComparedWith {
			if basis.PullRequest != nil && basis.Merged {
				merged[*basis.PullRequest] = basis.Commit
			}
		}
		if len(k1.ComparedWith) != 2 || merged[70] != mergedOrderF70 || merged[71] != mergedOrderF71 {
			t.Fatalf("k1 compares with %+v, want the merged heads of #70 (%s) and #71 (%s)", k1.ComparedWith, mergedOrderF70, mergedOrderF71)
		}
		c1 := checks["c1"]
		if c1.CI["state"] != "unread" || c1.CI["case"] != "read_failed" || c1.PassStands.Answer != "unknown" || c1.PassStands.Reason != "read_failed" {
			t.Fatalf("c1's read is %v and it reads %q (reason %q), want unread for read_failed, and unknown for read_failed",
				c1.CI, c1.PassStands.Answer, c1.PassStands.Reason)
		}
		if len(c1.Results) != 0 {
			t.Fatalf("c1 holds the results %+v, want none: no head is read while the order is not known", c1.Results)
		}
		apitest.RequireNoCIReadOfGitHub(t, rig.github, "the read whose merges cannot be ordered")
	})
	t.Run("a pass at the older merged head", func(t *testing.T) {
		t.Parallel()
		rig := newMergedOrderRig(t, true)
		recorded := testserver.RecordResult(t, rig.handler, rig.issue, apitest.ResultBody("k1", "pass", mergedOrderF71, map[string]any{"role": "tester"}))
		if recorded.Code != http.StatusCreated {
			t.Fatalf("the tester's pass of k1 at #71's head: status=%d body=%s", recorded.Code, recorded.Body.String())
		}
		if k1 := rig.Read(t)["k1"]; k1.PassStands.Answer != "unknown" || k1.PassStands.Reason != "read_failed" {
			t.Fatalf("with a pass at #71's final head, the older merge, k1 reads %q (reason %q), want unknown for read_failed and never yes",
				k1.PassStands.Answer, k1.PassStands.Reason)
		}
	})
}

const (
	mergeOrderF5 = "f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5"
	mergeOrderF6 = "f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6"
	mergeOrderM5 = "a005a005a005a005a005a005a005a005a005a005"
	mergeOrderM6 = "a006a006a006a006a006a006a006a006a006a006"
	mergeOrderP  = "9090909090909090909090909090909090909090"
)

const mergeOrderBranchChecks = ":::check{#a1 when=\"after_merge\"}\n" +
	"The branch the work merged into answers at the merged commit.\n" +
	":::\n"

func newMergeOrderBranchRig(t *testing.T) (*testserver.AfterMergeRig, string) {
	t.Helper()
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "Two merges into main", mergeOrderBranchChecks)
	rig.Github.SetPull(5, apitest.AfterMergePull(issue, 5, mergeOrderF5, "legion/"+issue, "main", mergeOrderM5, mergedOrderT2), 0)
	rig.Github.SetPull(6, apitest.AfterMergePull(issue, 6, mergeOrderF6, "legion/"+issue, "main", mergeOrderM6, mergedOrderT1), 0)
	rig.Github.Carry("main", mergeOrderP)
	rig.Github.Hold(mergeOrderM6, mergeOrderP)
	return rig, issue
}

func wantMergeNotKnown(t *testing.T, what string, a1 apitest.AfterMergeCheck, pass string) {
	t.Helper()
	apitest.WantBases(t, what, a1, apitest.BranchBasis("main", ""))
	if stands := a1.Result(t, pass).CommitStands; stands.Answer != "unknown" || stands.Reason != "read_failed" {
		t.Fatalf("%s: the pass at a commit that holds M6 alone stands %+v, want unknown for read_failed", what, stands)
	}
	apitest.WantStands(t, what, a1.PassStands, "unknown", "not_placed", []string{pass}, mergeOrderP)
}

func TestTwoMergesWithNoTimeAreReadInTheOrderTheyMerged(t *testing.T) {
	t.Parallel()
	rig, issue := newMergeOrderBranchRig(t)
	writeMergeWithNoTime(t, rig.Database, 5, mergeOrderF5, issue)
	writeMergeWithNoTime(t, rig.Database, 6, mergeOrderF6, issue)
	pass := rig.Record(t, issue, "a1", "tester", "pass", mergeOrderP)
	a1 := rig.Read(t, issue)["a1"]
	apitest.WantBases(t, "two merges with no time", a1, apitest.BranchBasis("main", mergeOrderM5))
	if stands := a1.Result(t, pass).CommitStands; stands.Answer != "other_commit" {
		t.Fatalf("the pass at a commit that holds M6 and not M5 stands %+v, want other_commit", stands)
	}
}

// If this test fails because it is brittle, delete it.
func TestAFilledMergeAndAnUnfilledOneAreReadInTheOrderTheyMerged(t *testing.T) {
	t.Parallel()
	rig, issue := newMergeOrderBranchRig(t)
	writeMergeWithNoTime(t, rig.Database, 5, mergeOrderF5, issue)
	sixMerged, err := time.Parse(time.RFC3339, mergedOrderT1)
	if err != nil {
		t.Fatalf("read #6's time of merge: %v", err)
	}
	attributed := issue
	if err := delivery.UpsertPullRequestHead(context.Background(), rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: "acme/widgets", Number: 6, HeadSHA: mergeOrderF6, HeadRef: "legion/" + issue, BaseRef: "main",
		State: "merged", IssueKey: &attributed, AttributionSource: "title", AttributionComplete: true,
		Title: issue + ": the work", URL: "https://github.com/acme/widgets/pull/6",
		MergeCommitSHA: mergeOrderM6, MergedAt: &sixMerged,
	})); err != nil {
		t.Fatalf("store the merge of acme/widgets#6: %v", err)
	}
	apitest.WantBases(t, "a filled merge and an unfilled one", rig.Read(t, issue)["a1"], apitest.BranchBasis("main", mergeOrderM5))
	apitest.SeedExec(t, rig.Database, "stored ancestry of the two default-branch merges",
		`insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
		values ('acme/widgets', $1, $2, true, now())`, mergeOrderM6, mergeOrderM5)
	apitest.WantBases(t, "stored ancestry orders the merges despite their timestamps", rig.Read(t, issue)["a1"], apitest.BranchBasis("main", mergeOrderM6))
}

func TestACheckIsComparedWithTheMergeThatTheAnswerBeforeItLearnedHoldsTheOther(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, repo string }{
		{"in the issue's repository", "acme/widgets"},
		{"in a linked repository", "acme/tools"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			issue := rig.Issue(t, "Two merges in one second", apitest.ParityDefaultBranchCheck+"\n"+mergeOrderBranchChecks)
			owner := issue
			if row.repo != "acme/widgets" {
				owner = ""
				apitest.LinkPullRequests(t, rig.Handler, issue, "https://github.com/"+row.repo+"/pull/5", "https://github.com/"+row.repo+"/pull/6")
			}
			apitest.WriteKnownMergeOnBase(t, rig.Database, row.repo, 5, mergeOrderF5, owner, "main", mergeOrderM5)
			apitest.WriteKnownMergeOnBase(t, rig.Database, row.repo, 6, mergeOrderF6, owner, "main", mergeOrderM6)
			rig.Github.Carry("main", mergeOrderM6, mergeOrderM5)
			rig.Github.Hold(mergeOrderM6, mergeOrderM5)
			rig.Record(t, issue, "d1", "tester", "pass", mergeOrderM5)
			rig.Record(t, issue, "a1", "tester", "pass", mergeOrderM6)
			if row.repo != "acme/widgets" {
				apitest.SeedExec(t, rig.Database, "store the passes as ones of the linked repository", `update check_results set commit_repo = $1`, row.repo)
			}
			apitest.SeedExec(t, rig.Database, "forget which merge holds the other", `delete from commit_holds`)

			read := rig.Read(t, issue)
			if d1 := read["d1"]; d1.PassStands.Answer != "yes" {
				t.Fatalf("the pass at #5's merge, which holds #6's, stands %+v, want yes", d1.PassStands)
			}
			a1 := read["a1"]
			if compared := a1.ComparedWith; len(compared) == 0 || compared[len(compared)-1].MergeCommit != mergeOrderM5 {
				t.Fatalf("the after_merge check is compared with %+v, want #5's merge %s", compared, mergeOrderM5)
			}
			if a1.PassStands.Answer != "no" {
				t.Fatalf("the pass at #6's merge, which #5's holds, stands %+v, want no", a1.PassStands)
			}
		})
	}
}

func TestAfterMergeResultsUseTheJoinedPullRequestsMerge(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "A joined merge into main", apitest.AfterMergeChecks)
	apitest.SeedJoinedPulls(t, rig.Database, issue, &issue, false)
	read := rig.Read(t, issue)
	t.Run("after_merge", func(t *testing.T) {
		apitest.WantBases(t, "the joined pull request merged before GitHub marked its inputs merged", read["k5"], apitest.BranchBasis("main", apitest.MergeCommit))
	})
	t.Run("default_branch", func(t *testing.T) {
		apitest.WantBases(t, "the default branch uses the joined pull request's merge", read["k6"], apitest.BranchBasis("main", apitest.MergeCommit))
	})
	t.Run("containment considers only protected merge candidates", func(t *testing.T) {
		apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 1361, mergeOrderF6, issue, "main", mergeOrderM6)
		apitest.SeedExec(t, rig.Database, "ancestry of the input's recorded commit", `insert into commit_holds
			(repo, commit_sha, merge_sha, holds, checked_at) values ('acme/widgets', $1, $2, true, now())`,
			apitest.IntegrationCommit, mergeOrderM6)
		read := rig.Read(t, issue)
		apitest.WantBases(t, "after merge orders the protected merge candidates", read["k5"], apitest.BranchBasis("main", mergeOrderM6))
		apitest.WantBases(t, "default branch orders the protected merge candidates", read["k6"], apitest.BranchBasis("main", mergeOrderM6))
	})
}

func TestAfterMergeResultsFollowTheJoinersMergeOutsideTheIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		attributed bool
	}{{"another issue", true}, {"no issue", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			issue := rig.Issue(t, "An input to a joined merge", apitest.AfterMergeChecks)
			var joiner *string
			if tc.attributed {
				other := rig.Issue(t, "The joiner's issue", apitest.AfterMergeChecks)
				joiner = &other
			}
			apitest.SeedJoinedPulls(t, rig.Database, issue, joiner, true)
			rig.Github.Carry("main", apitest.MergeCommit)
			pass := rig.Record(t, issue, "k5", "tester", "pass", apitest.MergeCommit)
			t.Run("pending", func(t *testing.T) {
				check := rig.Read(t, issue)["k5"]
				apitest.WantBases(t, "the joiner's merge is pending", check, apitest.BranchBasis("main", ""))
				if stands := check.Result(t, pass).CommitStands; stands.Answer != "unknown" || stands.Reason != "read_failed" {
					t.Fatalf("pending joiner result stands %+v, want unknown for read_failed", stands)
				}
			})
			apitest.FinishJoinedPull(t, rig.Database)
			t.Run("merged", func(t *testing.T) {
				read := rig.Read(t, issue)
				apitest.WantBases(t, "after merge follows the joiner", read["k5"], apitest.BranchBasis("main", apitest.MergeCommit))
				apitest.WantBases(t, "default branch follows the joiner", read["k6"], apitest.BranchBasis("main", apitest.MergeCommit))
			})
		})
	}
}

func TestResultsFollowTheProtectedMergeThroughJoiners(t *testing.T) {
	t.Parallel()
	for _, tc := range apitest.JoinedMergeChainCases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			issue := rig.Issue(t, "The input to successive joined merges", apitest.AfterMergeChecks)
			commit := tc.Seed(t, rig.Database, issue)
			rig.Github.Carry("main", commit)
			for _, check := range []struct{ name, id string }{{"after_merge", "k5"}, {"default_branch", "k6"}} {
				t.Run(check.name, func(t *testing.T) {
					pass := rig.Record(t, issue, check.id, "tester", "pass", commit)
					read := rig.Read(t, issue)[check.id]
					if tc.Pending {
						apitest.WantBases(t, "the chain exceeds the merge lookup bound", read, apitest.BranchBasis("main", ""))
						if stands := read.Result(t, pass).CommitStands; stands.Answer != "unknown" || stands.Reason != "read_failed" {
							t.Fatalf("pending chain result stands %+v, want unknown for read_failed", stands)
						}
						return
					}
					apitest.WantBases(t, "the pull request that made the merge", read, apitest.BranchBasis("main", commit))
				})
			}
		})
	}
}

func TestResultsSelectionFollowsAJoinerLearnedByRefreshingTheInput(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	for _, tc := range []struct {
		name      string
		delivered bool
	}{{"merged", true}, {"open", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			issue := rig.Issue(t, "An input without a recorded merge commit", apitest.AfterMergeChecks)
			apitest.WriteHeadOnBase(t, rig.Database, repo, 1358, apitest.HeadCommit, "merged", issue, "main")
			want := *checkkit.NewMergeAnswerForTest(checkkit.MergeAnswerFieldsForTest{State: checkkit.MergeUnknownForTest})
			if tc.delivered {
				apitest.WriteKnownMergeOnBase(t, rig.Database, repo, 1360, apitest.IntegrationCommit, "", "main", apitest.MergeCommit)
				want = *checkkit.NewMergeAnswerForTest(checkkit.MergeAnswerFieldsForTest{State: checkkit.MergeHeldForTest, Commit: apitest.MergeCommit})
			} else {
				apitest.WriteHeadOnBase(t, rig.Database, repo, 1360, apitest.IntegrationCommit, "open", "", "main")
			}
			rig.Github.SetPull(1358, apitest.AfterMergePull(issue, 1358, apitest.HeadCommit, "legion/"+issue,
				"main", apitest.IntegrationCommit, mergedOrderT1), 0)

			reader := api.NewComparisonReaderForTest(rig.Served, checkkit.NoCommitNamedForTest, false, nil)
			got := checkkit.AfterMergeSelectionMergeOfForTest(checkkit.ComparisonReaderAfterMergeInForTest(reader, t.Context(), issue, repo, false))
			if reads := rig.Github.PullReadsOf(1358); reads != 1 {
				t.Fatalf("read input pull request #1358 %d times, want one refresh", reads)
			}
			if got != want {
				t.Fatalf("the first selection after refreshing the input = %+v, want %+v", got, want)
			}
		})
	}
}

func TestAfterMergeResultsKeepAMergeAtTheHeadOfAReleasePullRequest(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "A merge into main before promotion", mergeOrderBranchChecks)
	const repo = "acme/widgets"
	apitest.WriteKnownMergeOnBase(t, rig.Database, repo, 5, mergeOrderF5, issue, "main", mergeOrderM5)
	apitest.WriteHeadOnBase(t, rig.Database, repo, 6, mergeOrderM5, "open", "", "release/1")

	apitest.WantBases(t, "a release pull request uses the default-branch merge as its head",
		rig.Read(t, issue)["a1"], apitest.BranchBasis("main", mergeOrderM5))
}

func TestAfterMergeResultsKeepAMergeWithAMatchingHead(t *testing.T) {
	t.Parallel()
	for _, tc := range apitest.MatchingMergeHeadCases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			issue := rig.Issue(t, "A merge into main with a matching pull request head", mergeOrderBranchChecks)
			tc.Seed(t, rig.Database, "acme/widgets", issue, 5)

			apitest.WantBases(t, tc.Name, rig.Read(t, issue)["a1"], apitest.BranchBasis("main", tc.Merge))
		})
	}
}

func TestAMergeTimeThatCannotBeReadLeavesTheMergeNotKnown(t *testing.T) {
	t.Parallel()
	rig, issue := newMergeOrderBranchRig(t)
	rig.Github.SetPull(5, nil, http.StatusBadGateway)
	writeMergeWithNoTime(t, rig.Database, 5, mergeOrderF5, issue)
	writeMergeWithNoTime(t, rig.Database, 6, mergeOrderF6, issue)
	pass := rig.Record(t, issue, "a1", "tester", "pass", mergeOrderP)
	wantMergeNotKnown(t, "#5's time cannot be read", rig.Read(t, issue)["a1"], pass)
}

func TestAMergeGitHubNoLongerAnswersLeavesTheOrderNotKnown(t *testing.T) {
	t.Parallel()
	rig, issue := newMergeOrderBranchRig(t)
	writeMergeWithNoTime(t, rig.Database, 5, mergeOrderF5, issue)
	writeMergeWithNoTime(t, rig.Database, 6, mergeOrderF6, issue)
	if err := delivery.MarkPullRequestHeadChecked(context.Background(), rig.Database.Pool, "acme/widgets", 5, 0, time.Now()); err != nil {
		t.Fatalf("stamp #5 at this build's rule: %v", err)
	}
	pass := rig.Record(t, issue, "a1", "tester", "pass", mergeOrderP)
	wantMergeNotKnown(t, "#5 stamped with no time", rig.Read(t, issue)["a1"], pass)
	if reads := rig.Github.PullReadsOf(5); reads != 0 {
		t.Fatalf("the read asked GitHub for #5 %d times, want none: the current rule already offered it", reads)
	}
}

// A merge with no time that the rule before this build's judged is not asked of GitHub. That rule
// is the GitHub read rule (delivery.AttributionGitHubReadRule): this build's rule raises a row
// from it with no read, so a results read asks GitHub no more for the row than main does, whose
// current rule the read rule is (main's TestAMergeGitHubNoLongerAnswersLeavesTheOrderNotKnown
// asks nothing for such a row). A gate at this build's rule would ask GitHub for #5 on each read.
// If this test fails because it is brittle, delete it.
func TestAMergeTheGitHubReadRuleJudgedIsNotAskedOfGitHub(t *testing.T) {
	t.Parallel()
	if delivery.AttributionRuleVersion-1 != delivery.AttributionGitHubReadRule {
		t.Fatalf("fixture premise: the rule before this build's is %d, want the GitHub read rule %d",
			delivery.AttributionRuleVersion-1, delivery.AttributionGitHubReadRule)
	}
	rig, issue := newMergeOrderBranchRig(t)
	writeMergeWithNoTime(t, rig.Database, 5, mergeOrderF5, issue)
	writeMergeWithNoTime(t, rig.Database, 6, mergeOrderF6, issue)
	if err := delivery.MarkPullRequestHeadChecked(context.Background(), rig.Database.Pool, "acme/widgets", 5, 0, time.Now()); err != nil {
		t.Fatalf("stamp #5 at this build's rule: %v", err)
	}
	if tag, err := rig.Database.Pool.Exec(context.Background(),
		`update pull_request_heads set attribution_rule = $3 where repo = $1 and number = $2`,
		"acme/widgets", 5, delivery.AttributionGitHubReadRule); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("judge acme/widgets#5 by the GitHub read rule: %d rows, %v", tag.RowsAffected(), err)
	}
	pass := rig.Record(t, issue, "a1", "tester", "pass", mergeOrderP)
	wantMergeNotKnown(t, "#5 judged by the GitHub read rule with no time", rig.Read(t, issue)["a1"], pass)
	if reads := rig.Github.PullReadsOf(5); reads != 0 {
		t.Fatalf("the read asked GitHub for #5 %d times, want none: rule %d is the GitHub read rule", reads, delivery.AttributionGitHubReadRule)
	}
}
