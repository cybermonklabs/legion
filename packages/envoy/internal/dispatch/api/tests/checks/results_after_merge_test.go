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

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 70, afterMergeH1, issue, base, merge)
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
	apitest.SeedAfterMergeMain(t, rig.Database, "acme/widgets", apitest.AfterMergeC0, apitest.AfterMergeC1)
	rig.Github.Hold(apitest.AfterMergeM, apitest.AfterMergeC1)

	early := rig.Record(t, issue, "k5", "tester", "pass", apitest.AfterMergeC0)
	earlyRead := rig.Read(t, issue)["k5"]
	got := earlyRead.Result(t, early).CommitStands
	if got.Answer != "other_commit" {
		t.Fatalf("the result before the merge stands at %+v, want other_commit", got)
	}
	apitest.WantStands(t, "a pass before the merge", earlyRead.PassStands, "no", "no_result", nil, "")

	later := rig.RecordKeyless(t, issue, "k5", "tester", "pass", apitest.AfterMergeC1)
	if err := delivery.RecordCommitPullCoverage(t.Context(), rig.Database.Pool, "acme/widgets", apitest.AfterMergeC1, "read", time.Now()); err != nil {
		t.Fatal(err)
	}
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

	response := apitest.AgentRequest(t, rig.Handler, http.MethodGet, "/api/v1/github/app-installation/acme/widgets", nil, "agent-token")
	body := apitest.DecodeBody[map[string]string](t, response)
	if response.Code != http.StatusServiceUnavailable || body["code"] != "GITHUB_APP_UNCONFIGURED" {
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
	check := func(t *testing.T) {
		t.Helper()
		read := rig.Read(t, issue)["k5"]
		basis := apitest.BranchBasis("main", apitest.AfterMergeM)
		stands := read.Result(t, pass).CommitStands
		if read.ComparedNothing != "" || !slices.Equal(read.ComparedWith, []apitest.AfterMergeBasis{basis}) ||
			stands.Answer != "at_basis" || stands.Basis == nil || *stands.Basis != basis {
			t.Fatalf("compared with %+v (%q); result stands %+v and pass stands %+v; want only %+v with the result standing at it",
				read.ComparedWith, read.ComparedNothing, stands, read.PassStands, basis)
		}
		apitest.WantStands(t, "pass at the default-branch merge", read.PassStands, "yes", "", []string{pass}, apitest.AfterMergeM)
	}
	t.Run("only default-branch merges", check)
	t.Run("later side-branch merge", func(t *testing.T) {
		putMerge(t, 71, side, sideHead, sideMerge)
		check(t)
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
		rig.Settle(t, issue)
		check := rig.Read(t, issue)["k5"]
		apitest.WantBases(t, "the landing still supersedes the earlier direct merge", check, apitest.BranchBasis("main", landing))
		if stands := check.Result(t, early).CommitStands; stands.Answer != "other_commit" {
			t.Fatalf("the pass before the landing stands %+v, want other_commit", stands)
		}
		apitest.WantStands(t, "the pass at the landing still stands", check.PassStands, "yes", "", []string{later}, onMain)
	})
}

type issueMerge struct {
	number                      int
	head, headRef, base, commit string
	credited, unproven          bool
	mergedAfter                 time.Duration
}

func storeIssueMerge(t *testing.T, database *store.Store, repo, issue string, merged issueMerge) {
	t.Helper()
	mergedAt := apitest.MergedHeadsAt.Add(merged.mergedAfter)
	put := delivery.PullRequestHead{
		Repo: repo, Number: merged.number, HeadSHA: merged.head, HeadRef: merged.headRef, BaseRef: merged.base,
		State: "merged", MergedAt: &mergedAt, MergeCommitSHA: merged.commit,
		Title: "Merge into " + merged.base, URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, merged.number),
	}
	if merged.credited {
		put.IssueKey, put.AttributionSource, put.AttributionComplete = &issue, "title", true
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, apitest.WithTestPullIDs(put)); err != nil {
		t.Fatalf("store the merge of #%d into %s: %v", merged.number, merged.base, err)
	}
	if merged.unproven {
		if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads
			set attribution_source = 'commit_message', attribution_whole_read_at = null
			where repo = $1 and number = $2`, repo, merged.number); err != nil {
			t.Fatalf("leave the credit of #%d unproven: %v", merged.number, err)
		}
	}
}

const scopedBranchChecks = apitest.AfterMergeChecks + "\n" +
	":::check{#k7 when=\"after_merge\" ci_repo=\"acme/widgets\"}\n" +
	"Production answers at the merged commit of acme/widgets.\n" +
	":::\n\n" +
	":::check{#k8 when=\"default_branch\" ci_repo=\"acme/widgets\"}\n" +
	"The trunk of acme/widgets answers at the merged commit.\n" +
	":::\n"

const (
	comparedWithNothing   = "compared with nothing"
	comparedWithMainAlone = "compared with main at no merge commit"
)

const (
	unprovenIntegration = "legion/ACME-0"
	unprovenOlderMerge  = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
	unprovenOlderHead   = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
	unprovenOnMain      = "d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3"
	unprovenSideMerge   = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"
	unprovenSideHead    = "d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5"
	unprovenLandingHead = "d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6"
	unprovenLanding     = "d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7"
)

func newerMainMerge(unproven bool) issueMerge {
	return issueMerge{70, afterMergeH1, "work/70", "main", apitest.AfterMergeM, true, unproven, time.Hour}
}

func olderMainMerge(unproven bool) issueMerge {
	return issueMerge{69, unprovenOlderHead, "work/69", "main", unprovenOlderMerge, true, unproven, 0}
}

func integrationBranchMerge(unproven bool) issueMerge {
	return issueMerge{71, unprovenSideHead, "work/71", unprovenIntegration, unprovenSideMerge, true, unproven, 2 * time.Hour}
}

func integrationBranchLanding() issueMerge {
	return issueMerge{5, unprovenLandingHead, unprovenIntegration, "main", unprovenLanding, false, false, 3 * time.Hour}
}

type unprovenMergeRow struct {
	name                      string
	merges                    []issueMerge
	afterMerge, defaultBranch string
}

func (row unprovenMergeRow) restsOnAnUnprovenCredit() bool {
	return row.afterMerge == comparedWithNothing || row.afterMerge == comparedWithMainAlone ||
		row.defaultBranch == comparedWithNothing || row.defaultBranch == comparedWithMainAlone
}

func decidesWhetherMerged(merges []issueMerge) bool {
	return len(merges) > 0 && !slices.ContainsFunc(merges, func(merged issueMerge) bool { return !merged.unproven })
}

func stampUnproven(t *testing.T, database *store.Store, repo string, merges []issueMerge, failure string) {
	t.Helper()
	at := time.Now().Truncate(time.Microsecond)
	for _, merged := range merges {
		if merged.unproven {
			stampStoredHead(t, database, repo, merged.number, "the history writer", failure, at)
		}
	}
}

func settleResultsFacts(t *testing.T, deps core.Deps, issue string) {
	t.Helper()
	if _, err := api.NewResultsFacts(deps).Settle(t.Context(), issue,
		delivery.SettlePolicy{FailedBy: t.Name(), Writer: "test"}, delivery.NewReadCap(0)); err != nil {
		t.Fatalf("settle the results facts of %s: %v", issue, err)
	}
}

func recordAskingNoCredit(t *testing.T, asks func() int, record func()) {
	t.Helper()
	before := asks()
	defer func() {
		if asked := asks() - before; asked != 0 {
			t.Errorf("the writes' settles asked GitHub for an unproven credit %d times, want none: no answer of the credit could change an answer", asked)
		}
	}()
	record()
}

func readUnprovenMergeRows(t *testing.T, rows []unprovenMergeRow) {
	t.Helper()
	const repo = "acme/widgets"
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			rig := testserver.NewAfterMergeRig(t)
			issue := rig.Issue(t, "Two merges, one of them unproven", scopedBranchChecks)
			rig.Github.Carry("main", unprovenOlderMerge, apitest.AfterMergeM, unprovenLanding, unprovenOnMain)
			rig.Github.Hold(unprovenOlderMerge, apitest.AfterMergeM, unprovenOnMain)
			rig.Github.Hold(apitest.AfterMergeM, unprovenOnMain)
			rig.Github.Hold(unprovenSideMerge, unprovenLandingHead)
			rig.Github.Hold(unprovenLanding, unprovenOnMain)
			passes := map[string]string{}
			recordPasses := func() {
				for _, id := range []string{"k5", "k6", "k7", "k8"} {
					passes[id] = rig.Record(t, issue, id, "tester", "pass", unprovenOnMain)
				}
			}
			rests := row.restsOnAnUnprovenCredit()
			if rests {
				recordPasses()
			}
			for _, merged := range row.merges {
				storeIssueMerge(t, rig.Database, repo, issue, merged)
				if merged.unproven {
					rig.Github.SetPull(merged.number, nil, http.StatusBadGateway)
				}
			}
			if rests {
				stampUnproven(t, rig.Database, repo, row.merges, "GitHub answered 502")
				rig.Settle(t, issue)
			} else {
				recordAskingNoCredit(t, func() int {
					asked := 0
					for _, merged := range row.merges {
						if merged.unproven {
							asked += rig.Github.PullReadsOf(merged.number)
						}
					}
					return asked
				}, recordPasses)
			}
			read := rig.Read(t, issue)
			wants := map[string]string{"k5": row.afterMerge, "k6": row.defaultBranch, "k7": row.afterMerge, "k8": row.defaultBranch}
			for _, id := range []string{"k5", "k6", "k7", "k8"} {
				t.Run(id, func(t *testing.T) {
					got, want, what := read[id], wants[id], row.name+": "+id
					switch want {
					case comparedWithNothing:
						if got.ComparedNothing != model.ReasonReadFailed || len(got.ComparedWith) != 0 || got.PassStands.Answer != model.PassStandsUnknown {
							t.Errorf("%s compares with %+v (compared_nothing %q) and its pass stands %+v; want it compared with nothing for %s and its pass unknown",
								what, got.ComparedWith, got.ComparedNothing, got.PassStands, model.ReasonReadFailed)
						}
					case comparedWithMainAlone:
						apitest.WantBases(t, what, got, apitest.BranchBasis("main", ""))
						apitest.WantStands(t, what, got.PassStands, "unknown", "not_placed", []string{passes[id]}, unprovenOnMain)
					default:
						apitest.WantBases(t, what, got, apitest.BranchBasis("main", want))
						apitest.WantStands(t, what, got.PassStands, "yes", "", []string{passes[id]}, unprovenOnMain)
					}
				})
			}
		})
	}
}

func TestAnUnprovenMergeIntoMainOlderThanTheProvenOneLeavesEveryBranchPassStanding(t *testing.T) {
	t.Parallel()
	readUnprovenMergeRows(t, []unprovenMergeRow{
		{"both merges proven", []issueMerge{olderMainMerge(false), newerMainMerge(false)}, apitest.AfterMergeM, apitest.AfterMergeM},
		{"an unproven merge older than the proven one", []issueMerge{olderMainMerge(true), newerMainMerge(false)}, apitest.AfterMergeM, apitest.AfterMergeM},
	})
}

func TestAnUnprovenMergeIntoMainThatCouldBeTheNewestLeavesABranchCheckNotKnown(t *testing.T) {
	t.Parallel()
	readUnprovenMergeRows(t, []unprovenMergeRow{
		{"an unproven merge newer than the proven one", []issueMerge{olderMainMerge(false), newerMainMerge(true)}, comparedWithNothing, comparedWithMainAlone},
		{"an unproven merge alone", []issueMerge{newerMainMerge(true)}, comparedWithNothing, comparedWithNothing},
	})
}

func TestAProvenMergeIntoAnIntegrationBranchThatLandedOnMainMovesEveryBranchCheckToTheLanding(t *testing.T) {
	t.Parallel()
	readUnprovenMergeRows(t, []unprovenMergeRow{
		{"a proven merge into an integration branch that landed after the proven merge",
			[]issueMerge{newerMainMerge(false), integrationBranchMerge(false), integrationBranchLanding()}, unprovenLanding, unprovenLanding},
	})
}

func TestAnUnprovenMergeIntoAnIntegrationBranchLeavesABranchCheckNotKnownOnlyWhereItCouldBeTheNewest(t *testing.T) {
	t.Parallel()
	readUnprovenMergeRows(t, []unprovenMergeRow{
		{"an unproven merge into an integration branch that landed after the proven merge",
			[]issueMerge{newerMainMerge(false), integrationBranchMerge(true), integrationBranchLanding()}, comparedWithNothing, comparedWithMainAlone},
		{"an unproven merge into an integration branch that never landed",
			[]issueMerge{newerMainMerge(false), integrationBranchMerge(true)}, apitest.AfterMergeM, comparedWithMainAlone},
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
	if err := delivery.RecordRepositoryRefused(t.Context(), database.Pool, own, "Not Found", "repository_read"); err != nil {
		t.Fatal(err)
	}
	apitest.SeedAfterMergeMain(t, database, linked, apitest.AfterMergeM)
	pass := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", apitest.AfterMergeM)
	check := apitest.ReadAfterMerge(t, handler, issue)["k5"]
	apitest.WantBases(t, "the readable linked comparison", check,
		apitest.AfterMergeBasis{Kind: "branch", Repo: linked, Branch: "main", MergeCommit: apitest.AfterMergeM})
	apitest.WantStands(t, "the linked pass", check.PassStands, "yes", "", []string{pass}, apitest.AfterMergeM)
}

func TestALinkedPassStandsWhereOnlyAnOwnMergeIsUnproven(t *testing.T) {
	t.Parallel()
	const (
		own, linked = "acme/widgets", "acme/tools"
		toolsMerge  = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
		toolsHead   = "e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2"
	)
	toolsMain := apitest.AfterMergeBasis{Kind: "branch", Repo: linked, Branch: "main", MergeCommit: toolsMerge}
	ownMain := apitest.BranchBasis("main", apitest.AfterMergeM)
	for _, row := range []struct {
		name   string
		merges []issueMerge
		k5, k6 []apitest.AfterMergeBasis
	}{
		{"an unproven own merge older than a proven one", []issueMerge{olderMainMerge(true), newerMainMerge(false)},
			[]apitest.AfterMergeBasis{ownMain, toolsMain}, []apitest.AfterMergeBasis{ownMain, toolsMain}},
		{"an unproven own merge alone", []issueMerge{newerMainMerge(true)},
			[]apitest.AfterMergeBasis{toolsMain}, []apitest.AfterMergeBasis{apitest.BranchBasis("main", ""), toolsMain}},
	} {
		t.Run(row.name, func(t *testing.T) {
			github := &apitest.LinkedGitHub{
				Held:     map[string][]string{linked: {toolsMerge, toolsHead}},
				Pulls:    map[string]string{linked + "#9": "merged"},
				Branches: map[string][]string{linked + ":main": {toolsMerge}},
				Erroring: []string{own},
			}
			handler, database, deps := testserver.LinkedRepositoriesGitHubWith(t, github, testserver.TestServerOptions{})
			issue := testserver.IssueInRepository(t, handler, "REL", own, "Work merged in its own repository and a linked one").Key
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.AfterMergeChecks)
			apitest.LinkPullRequests(t, handler, issue, "https://github.com/"+linked+"/pull/9")
			apitest.WriteKnownMergeOnBase(t, database, linked, 9, toolsHead, "", "main", toolsMerge)
			apitest.SeedAfterMergeMain(t, database, linked, toolsMerge)
			var passK5, passK6 string
			record := func() {
				passK5 = testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", toolsMerge)
				passK6 = testserver.RecordAfterMerge(t, handler, issue, "k6", "tester", "pass", toolsMerge)
			}
			decides := decidesWhetherMerged(row.merges)
			if decides {
				record()
			}
			for _, merged := range row.merges {
				storeIssueMerge(t, database, own, issue, merged)
			}
			if decides {
				stampUnproven(t, database, own, row.merges, "GitHub answered 500")
				settleResultsFacts(t, deps, issue)
			} else {
				recordAskingNoCredit(t, func() int { asked, _ := github.Counts(own); return asked }, record)
			}
			read := apitest.ReadAfterMerge(t, handler, issue)
			apitest.WantBases(t, row.name+": k5", read["k5"], row.k5...)
			apitest.WantStands(t, row.name+": k5", read["k5"].PassStands, "yes", "", []string{passK5}, toolsMerge)
			apitest.WantBases(t, row.name+": k6", read["k6"], row.k6...)
			apitest.WantStands(t, row.name+": k6", read["k6"].PassStands, "yes", "", []string{passK6}, toolsMerge)
		})
	}
}

type linkedScopedRow struct {
	name   string
	merges []issueMerge
	hidden bool
	answer string
}

func readLinkedScopedRows(t *testing.T, rows []linkedScopedRow) {
	t.Helper()
	const (
		own, linked = "acme/widgets", "acme/tools"
		toolsOnMain = "e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3"
		scopedCheck = ":::check{#d1 when=\"default_branch\" ci_repo=\"acme/tools\"}\nThe trunk of acme/tools answers.\n:::\n"
	)
	toolsMain := apitest.AfterMergeBasis{Kind: "branch", Repo: linked, Branch: "main"}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			github := &apitest.LinkedGitHub{
				Held:     map[string][]string{linked: {toolsOnMain}},
				Pulls:    map[string]string{linked + "#9": "open"},
				Branches: map[string][]string{linked + ":main": {toolsOnMain}},
				Erroring: []string{own},
			}
			if row.hidden {
				github.Hidden = []string{linked}
			}
			handler, database, deps := testserver.LinkedRepositoriesGitHubWith(t, github, testserver.TestServerOptions{})
			issue := testserver.IssueInRepository(t, handler, "REL", own, "Work checked on a linked repository's trunk").Key
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", scopedCheck)
			apitest.LinkPullRequests(t, handler, issue, "https://github.com/"+linked+"/pull/9")
			if !row.hidden {
				apitest.SeedAfterMergeMain(t, database, linked, toolsOnMain)
			}
			var pass string
			decides := decidesWhetherMerged(row.merges)
			if decides {
				pass = testserver.RecordAfterMerge(t, handler, issue, "d1", "tester", "pass", toolsOnMain)
			}
			for _, merged := range row.merges {
				storeIssueMerge(t, database, own, issue, merged)
			}
			if decides {
				stampUnproven(t, database, own, row.merges, "GitHub answered 500")
				settleResultsFacts(t, deps, issue)
			} else {
				pass = testserver.RecordAfterMerge(t, handler, issue, "d1", "tester", "pass", toolsOnMain)
			}
			d1 := apitest.ReadAfterMerge(t, handler, issue)["d1"]
			switch row.answer {
			case model.PassStandsYes:
				apitest.WantBases(t, row.name, d1, toolsMain)
				apitest.WantStands(t, row.name, d1.PassStands, "yes", "", []string{pass}, toolsOnMain)
			case model.PassStandsNo:
				apitest.WantBases(t, row.name, d1, toolsMain)
				apitest.WantStands(t, row.name, d1.PassStands, "no", "no_result", nil, "")
			default:
				if d1.ComparedNothing != row.answer || len(d1.ComparedWith) != 0 || d1.PassStands.Answer != model.PassStandsUnknown {
					t.Fatalf("%s: d1 compares with %+v (compared_nothing %q) and its pass stands %+v; want it compared with nothing for %s and its pass unknown",
						row.name, d1.ComparedWith, d1.ComparedNothing, d1.PassStands, row.answer)
				}
			}
		})
	}
}

func TestALinkedScopedCheckCountsTheLinkedDefaultBranchOnlyUntilTheIssueMerges(t *testing.T) {
	t.Parallel()
	readLinkedScopedRows(t, []linkedScopedRow{
		{"no own merge", nil, false, model.PassStandsYes},
		{"a proven own merge", []issueMerge{newerMainMerge(false)}, false, model.PassStandsNo},
	})
}

func TestALinkedScopedCheckReadsAnUnprovenOwnMergeOnlyWhereItDecidesWhetherTheIssueMerged(t *testing.T) {
	t.Parallel()
	readLinkedScopedRows(t, []linkedScopedRow{
		{"an unproven own merge older than a proven one", []issueMerge{olderMainMerge(true), newerMainMerge(false)}, false, model.PassStandsNo},
		{"an unproven own merge alone", []issueMerge{newerMainMerge(true)}, false, model.ReasonReadFailed},
		{"an unproven own merge older than a proven one, the linked default branch unread",
			[]issueMerge{olderMainMerge(true), newerMainMerge(false)}, true, model.ReasonRepositoryUnreadable},
	})
}

func TestAnUncertainOwnMergeStillRulesOutAFailureKnownOffTheDefaultBranch(t *testing.T) {
	t.Parallel()
	const (
		own, linked = "acme/widgets", "acme/tools"
		linkedMerge = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
		linkedHead  = "e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2"
	)
	for _, onMain := range []bool{false, true} {
		t.Run(fmt.Sprintf("own-failure-on-main=%t", onMain), func(t *testing.T) {
			branches := map[string][]string{linked + ":main": {linkedMerge}}
			if onMain {
				branches[own+":main"] = []string{apitest.AfterMergeC1}
			}
			handler, database, deps := testserver.LinkedRepositoriesGitHubWith(t, &apitest.LinkedGitHub{
				Held:     map[string][]string{own: {apitest.AfterMergeC1}, linked: {linkedMerge, linkedHead}},
				Pulls:    map[string]string{linked + "#9": "merged"},
				Branches: branches,
				Erroring: []string{own},
			}, testserver.TestServerOptions{})
			issue := testserver.IssueInRepository(t, handler, "RELEV", own, "A known off-main failure cannot hold a linked pass").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k5", `when="after_merge"`))
			apitest.LinkPullRequests(t, handler, issue, "https://github.com/"+linked+"/pull/9")
			apitest.WriteKnownMergeOnBase(t, database, linked, 9, linkedHead, "", "main", linkedMerge)
			apitest.SeedAfterMergeMain(t, database, linked, linkedMerge)
			apitest.WriteResultsDefaultBranch(t, database, own, "main")
			if onMain {
				apitest.WriteResultsBranchMembership(t, database, own, "main", apitest.AfterMergeM, []string{apitest.AfterMergeC1}, nil)
			} else {
				apitest.WriteResultsBranchMembership(t, database, own, "main", apitest.AfterMergeM, nil, []string{apitest.AfterMergeC1})
			}
			pass := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", linkedMerge)
			fail := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "fail", apitest.AfterMergeC1)
			merge := newerMainMerge(true)
			storeIssueMerge(t, database, own, issue, merge)
			stampUnproven(t, database, own, []issueMerge{merge}, "GitHub answered 500")
			settleResultsFacts(t, deps, issue)
			read := apitest.ReadAfterMerge(t, handler, issue)["k5"]
			want, standing := "yes", "other_commit"
			if onMain {
				want, standing = "unknown", "unknown"
			}
			if read.PassStands.Answer != want {
				t.Errorf("k5 stands %+v, want %s", read.PassStands, want)
			}
			if !onMain && !slices.Equal(read.PassStands.Results, []string{pass}) {
				t.Errorf("k5 names results %v, want the proven linked pass %s", read.PassStands.Results, pass)
			}
			if result := read.Result(t, fail); result.CommitStands.Answer != standing {
				t.Errorf("own failure stands %+v, want %s", result.CommitStands, standing)
			}
		})
	}
}

func TestAnAfterMergeCheckCannotRuleOutAMergeWithoutTheLinkedDefaultBranch(t *testing.T) {
	t.Parallel()
	const own, linked = "acme/widgets", "acme/tools"
	handler, database := testserver.LinkedRepositoriesGitHub(t, &apitest.LinkedGitHub{Hidden: []string{linked}})
	issue := testserver.IssueInRepository(t, handler, "REL", own, "Linked work with no readable default branch").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.AfterMergeChecks)
	apitest.LinkPullRequests(t, handler, issue, "https://github.com/"+linked+"/pull/9")
	apitest.WriteKnownMergeOnBase(t, database, linked, 9, afterMergeH1, "", "slice/one", apitest.AfterMergeM)
	if err := delivery.RecordRepositoryRefused(t.Context(), database.Pool, linked, "Not Found", "repository_read"); err != nil {
		t.Fatal(err)
	}

	apitest.ComparedNothing(t, apitest.ReadResults(t, handler, issue), "k5", model.ReasonRepositoryUnreadable, model.PassStandsUnknown)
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
	rig.Settle(t, issue)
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
	rig.Settle(t, issue)
	before := rig.Read(t, issue)
	if check := before["k5"]; check.ComparedNothing != "not_merged" || len(check.ComparedWith) != 0 {
		t.Fatalf("side-only after_merge: compared_with=%+v, compared_nothing=%q", check.ComparedWith, check.ComparedNothing)
	}
	apitest.WantBases(t, "default_branch before #5 merges", before["k6"], apitest.BranchBasis("main", ""))

	mergedAt := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	if err := delivery.UpsertPullRequestHead(context.Background(), rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: "acme/widgets", Number: 5, HeadSHA: f5, HeadRef: integration, BaseRef: "main", State: "merged",
		Title: "Land the integration branch", URL: "https://github.com/acme/widgets/pull/5", MergedAt: &mergedAt, MergeCommitSHA: m2,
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
		rig.Settle(t, issue)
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
		rig.Settle(t, issue)
		wantLandingPass(t, "k5", afterPass)
	})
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
	if err := delivery.RecordDefaultBranch(t.Context(), rig.Database.Pool, repo, "main", start, "pull_request"); err != nil {
		t.Fatal(err)
	}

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
	apitest.WriteKnownMergeOnBase(t, database, "acme/tools", 9, toolsHead, "", "main", toolsMerge)
	apitest.SeedAfterMergeMain(t, database, "acme/widgets", widgetsEarly, widgetsMerge)
	apitest.SeedAfterMergeMain(t, database, "acme/tools", toolsEarly, toolsMerge, toolsLate)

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
	apitest.WriteKnownMergeOnBase(t, database, "acme/tools", 10, toolsHead, "", "main", toolsMerge)
	linked.Mu.Lock()
	linked.Merged["acme/widgets#3"] = apitest.LinkedMerge{Title: both + ": the work", HeadRef: "legion/" + both, HeadSHA: widgetsHead,
		Base: "main", MergeCommit: widgetsMerge, MergedAt: "2026-11-21T12:00:00Z"}
	linked.Mu.Unlock()
	apitest.WriteKnownMergeOnBase(t, database, "acme/widgets", 3, widgetsHead, both, "main", widgetsMerge)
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

func TestAMergeCommitDispatchHasNotStoredIsReadOnce(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "A merge with no stored commit", apitest.AfterMergeChecks)
	apitest.WriteResultsDefaultBranch(t, rig.Database, repo, "main")
	apitest.WriteHeadOnBase(t, rig.Database, repo, 70, afterMergeH1, "merged", issue, "main")
	rig.Github.SetPull(70, apitest.AfterMergePull(issue, 70, afterMergeH1, "legion/"+issue, "main", apitest.AfterMergeM, afterMergeT), 0)

	before := rig.Github.RequestCount()
	apitest.WantBases(t, "before the writer settles", rig.Read(t, issue)["k5"], apitest.BranchBasis("main", ""))
	if requests := rig.Github.RequestCount() - before; requests != 0 {
		t.Fatalf("the first results read made %d GitHub requests, want none", requests)
	}

	rig.Settle(t, issue)
	if reads := rig.Github.PullReadsOf(70); reads != 1 {
		t.Fatalf("the writer asked GitHub for #70 %d times, want once", reads)
	}
	merged, found, err := delivery.MergedPullRequestOf(t.Context(), rig.Database.Pool, repo, 70, delivery.HeadAnswers{})
	if err != nil || !found || merged.MergeCommitSHA != apitest.AfterMergeM || merged.MergedAt == nil ||
		merged.MergedAt.UTC().Format(time.RFC3339) != afterMergeT {
		t.Fatalf("the writer stored #70 as %+v (found=%t, err=%v), want merge %s at %s", merged, found, err, apitest.AfterMergeM, afterMergeT)
	}
	after := rig.Github.RequestCount()
	for _, phase := range []string{"first read after settling", "second read after settling"} {
		apitest.WantBases(t, phase, rig.Read(t, issue)["k5"], apitest.BranchBasis("main", apitest.AfterMergeM))
		if requests := rig.Github.RequestCount() - after; requests != 0 {
			t.Fatalf("the %s made %d GitHub requests, want none", phase, requests)
		}
	}
}

// TestAMergeThatCannotBeLearnedReadsNotKnown distinguishes a writer's failed read from
// a successful pull request read that names no merge commit.
func TestAMergeThatCannotBeLearnedReadsNotKnown(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, reason string
		answer       func(rig *testserver.AfterMergeRig, issue string)
	}{
		{"GitHub's read fails", "read_failed", func(rig *testserver.AfterMergeRig, _ string) { rig.Github.SetPull(70, nil, http.StatusBadGateway) }},
		{"GitHub names no merge commit", "not_recorded", func(rig *testserver.AfterMergeRig, issue string) {
			rig.Github.SetPull(70, apitest.AfterMergePull(issue, 70, afterMergeH1, "legion/"+issue, "main", "", afterMergeT), 0)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			issue := rig.Issue(t, "A merge Dispatch cannot learn", apitest.AfterMergeChecks)
			apitest.SeedAfterMergeMain(t, rig.Database, "acme/widgets", apitest.AfterMergeC1)
			pass := rig.Record(t, issue, "k5", "tester", "pass", apitest.AfterMergeC1)
			apitest.WriteHeadOnBase(t, rig.Database, "acme/widgets", 70, afterMergeH1, "merged", issue, "main")
			row.answer(rig, issue)
			rig.Settle(t, issue)
			k5 := rig.Read(t, issue)["k5"]
			apitest.WantBases(t, row.name, k5, apitest.BranchBasis("main", ""))
			if stands := k5.Result(t, pass).CommitStands; stands.Answer != "unknown" || stands.Reason != row.reason {
				t.Fatalf("%s: the pass at a commit of main stands %+v, want unknown for %s", row.name, stands, row.reason)
			}
			apitest.WantStands(t, row.name, k5.PassStands, "unknown", "not_placed", []string{pass}, apitest.AfterMergeC1)
		})
	}
}

func TestAFailedDiscoveryKeepsAnOffMainResultUnknownBesideALinkedPass(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, "OFFDISC", nil)
		rig.Upload(t, parityBeforeMergeCheck+"\n"+apitest.CiCheckBlock("k5", `when="after_merge"`))
		rig.stack.github.linksTo(parityLinked{
			held:     []string{linkedUnheadedCommit},
			states:   map[int]string{7: "merged"},
			branches: map[string][]string{"main": {linkedUnheadedCommit}},
		})
		handler, database := rig.stack.rig.Handler, rig.stack.rig.Database
		apitest.LinkPullRequests(t, handler, rig.issue, "https://github.com/"+parityLinkedRepo+"/pull/7")
		apitest.WriteKnownMergeOnBase(t, database, parityLinkedRepo, 7, apitest.HeadCommit, "", "main", linkedUnheadedCommit)
		storeIssueMerge(t, database, parityRepo, rig.issue, newerMainMerge(true))
		apitest.SeedAfterMergeMain(t, database, parityLinkedRepo, linkedUnheadedCommit)
		rig.recordOfLinked(t, "the linked pass", "k5", linkedUnheadedCommit)
		rig.Record(t, "the off-main failure", "k5", "fail", unheadedCommit)
		discovery := pullsKey(parityRepo, secondUnheadedCommit)
		rig.github.Answer(discovery, discoveryBadGateway)
		before := rig.github.Snapshot()
		rig.Record(t, "the discovery result", "k1", "pass", secondUnheadedCommit)
		if got := rig.github.Since(before)[discovery]; got != pageAttempts {
			t.Errorf("the result writer attempted %d reads of %s, want %d", got, discovery, pageAttempts)
		}
		const mainTip = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
		apitest.WriteResultsBranchMembership(t, database, parityRepo, "main", mainTip, nil, []string{unheadedCommit})
		if stored, _, err := delivery.StoredOnBranch(t.Context(), database.Pool, parityRepo, "main", unheadedCommit); err != nil || stored != delivery.OnBranchNo {
			t.Fatalf("main of %s holds %.7s: %v (%v), want a stored no at its tip %.7s", parityRepo, unheadedCommit, stored, err, mainTip)
		}
		rig.github.Answer(parityPull+" of "+parityRepo, discoveryServerError)

		read, asked := rig.Read(t, caller, "the branch read beside a failed discovery in its repository")
		wantAsked(t, asked, discovery, 0)
		rig.wantStands(t, read, "k5", "the off-main failure", notKnownResult)
		rig.wantStands(t, read, "k1", "the discovery result", notKnownResult)
		check := apitest.CheckOf(t, read, "k5")
		if check.PassStands.Answer != model.PassStandsUnknown || check.PassStands.Reason != model.PassStandsReasonNotPlaced {
			t.Errorf("k5 stands %+v, want unknown for not_placed despite its older linked pass", check.PassStands)
		}
		linked := apitest.ResultRead(t, read, "k5", rig.ids["the linked pass"])
		if linked.CommitStands == nil || linked.CommitStands.Answer != model.CommitAtBasis {
			t.Errorf("the linked pass stands %+v, want at_basis in the repository whose discovery succeeded", linked.CommitStands)
		}
	})
	t.Run("uncertain attribution keeps own and linked failed-discovery placement", func(t *testing.T) {
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiagnosticsRig(t, appKey, "UNCDISC", nil)
			rig.Upload(t, parityBeforeMergeCheck+"\n"+parityDefaultBranchCheck+"\n"+
				apitest.CiCheckBlock("d2", `when="default_branch" ci_repo="`+parityLinkedRepo+`"`)+"\n"+
				apitest.CiCheckBlock("d3", `when="default_branch" ci_repo="`+parityRepo+`"`))
			rig.linksTools(t)
			database := rig.stack.rig.Database
			storeIssueMerge(t, database, parityRepo, rig.issue, newerMainMerge(true))
			rig.recordOfLinked(t, "the linked discovery result", "k1", linkedUnheadedCommit)
			rig.Record(t, "the own discovery result", "k1", "pass", secondUnheadedCommit)
			rig.recordOfLinked(t, "the unscoped linked branch result", "d1", linkedUnheadedCommit)
			rig.recordOfLinked(t, "the scoped linked branch result", "d2", linkedUnheadedCommit)
			rig.Record(t, "the scoped own off-main result", "d3", "fail", unheadedCommit)
			rig.stack.github.answersCompare(func(string, string) (int, string) { return http.StatusOK, "diverged" })
			rig.github.Answer(parityPull+" of "+parityRepo, discoveryServerError)
			const failure = "GitHub answered 502"
			own := delivery.MissingFact{Kind: delivery.FactCommitPulls, Repo: parityRepo, Commit: secondUnheadedCommit}
			linked := delivery.MissingFact{Kind: delivery.FactCommitPulls, Repo: parityLinkedRepo, Commit: linkedUnheadedCommit}
			writers := map[delivery.MissingFact]string{own: "the own result write", linked: "the linked result write"}
			testserver.AwaitBackgroundWrites(t, rig.served)
			pool := database.Pool
			for fact, writer := range writers {
				if _, err := pool.Exec(t.Context(), `delete from commit_pull_coverage where repo = lower($1) and sha = $2`,
					fact.Repo, fact.Commit); err != nil {
					t.Fatalf("forget the read the record made of %s: %v", fact, err)
				}
				if err := delivery.StoreUnread(t.Context(), pool, fact, delivery.UnreadReadFailed, writer, errors.New(failure)); err != nil {
					t.Fatalf("store %s unread: %v", fact, err)
				}
				coverage, err := delivery.StoredCommitPullCoverage(t.Context(), pool, fact.Repo, []string{fact.Commit})
				if covered := coverage[fact.Commit]; err != nil || covered.Read || covered.Unread.By != writer || covered.Unread.Cause != failure {
					t.Fatalf("setup: %s is stored %+v (%v), want it unread by %s for %q", fact, covered, err, writer, failure)
				}
			}

			read, logID, lines := rig.readLogged(t, caller, "uncertain attribution beside own and linked discovery failures")
			rig.wantStands(t, read, "d1", "the unscoped linked branch result", notKnownResult+" of "+parityLinkedRepo)
			rig.wantStands(t, read, "d2", "the scoped linked branch result", notKnownResult+" of "+parityLinkedRepo)
			rig.wantStands(t, read, "d3", "the scoped own off-main result", notKnownResult)
			for _, id := range []string{"d1", "d2", "d3"} {
				check := apitest.CheckOf(t, read, id)
				if len(check.ComparedWith) != 0 || len(check.PassStands.Subjects) != 0 ||
					check.ComparedNothing != model.ReasonReadFailed || check.PassStands.Answer != model.PassStandsUnknown {
					t.Errorf("%s adds a basis or subject, or loses uncertainty: %+v", id, check)
				}
			}
			wantCauseOnceFor(t, lines, logID, causeWant{dependencyCommitPulls, map[string]any{
				"repo": parityRepo, "commit": secondUnheadedCommit, "earlier_log_id": writers[own], "earlier_error": failure,
			}, "stored the fact unread"}, "k1", "d1", "d3")
			wantCauseOnceFor(t, lines, logID, causeWant{dependencyCommitPulls, map[string]any{
				"repo": parityLinkedRepo, "commit": linkedUnheadedCommit, "earlier_log_id": writers[linked], "earlier_error": failure,
			}, "stored the fact unread"}, "k1", "d1", "d2")
		})
	})
}
