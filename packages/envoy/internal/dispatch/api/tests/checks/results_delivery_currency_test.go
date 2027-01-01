//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func requestDeliveryClose(t *testing.T, handler http.Handler, issue string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "done"}, "alice")
}

func currencyBranchRef(branch, tip string, status *atomic.Int32) apitest.GitHubRoute {
	return apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/git/ref/heads/" + branch, Handler: func(w http.ResponseWriter, _ *http.Request) {
		if status != nil {
			if unread := status.Load(); unread != 0 {
				w.WriteHeader(int(unread))
				return
			}
		}
		fmt.Fprintf(w, `{"ref":"refs/heads/%s","object":{"sha":"%s"}}`, branch, tip)
	}}
}

func TestAfterMergeCurrencyOnTheRecordedBase(t *testing.T) {
	t.Parallel()
	const (
		repo       = "acme/widgets"
		baseBranch = "maintenance"
		before     = "1010101010101010101010101010101010101010"
		head       = "2020202020202020202020202020202020202020"
		merge      = "3030303030303030303030303030303030303030"
		descendant = "4040404040404040404040404040404040404040"
		offBranch  = "5050505050505050505050505050505050505050"
		unrelated  = "6060606060606060606060606060606060606060"
		onDefault  = "7070707070707070707070707070707070707070"
		unread     = "8080808080808080808080808080808080808080"
		elsewhere  = "9090909090909090909090909090909090909090"
	)
	for _, route := range []struct {
		name string
		read func(*testing.T, http.Handler, string) apitest.IssueResults
	}{
		{"v1", apitest.ReadResults},
		{"v2", testserver.ReadChecksV2},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			ancestors := map[string][]string{
				before:     {},
				head:       {before},
				merge:      {before, head},
				descendant: {before, head, merge, unrelated},
				offBranch:  {before, head, merge},
				unrelated:  {before},
				onDefault:  {before, head, merge},
				unread:     {before, head, merge},
				elsewhere:  {before, head, merge},
			}
			var baseTip atomic.Value
			baseTip.Store(descendant)
			commits := make(map[string]bool, len(ancestors))
			for commit := range ancestors {
				commits[commit] = true
			}
			var refStatus atomic.Int32
			var unreadBranchReads atomic.Int32
			var refReads atomic.Int32
			var compareMissing atomic.Bool
			var defaultRefStatus atomic.Int32
			refRoute := currencyBranchRef(baseBranch, descendant, &refStatus)
			refRoute.Handler = func(w http.ResponseWriter, r *http.Request) {
				refReads.Add(1)
				currencyBranchRef(baseBranch, baseTip.Load().(string), &refStatus).Handler(w, r)
			}
			handler, database, _ := testserver.ResultsGitHubServed(t, map[string]bool{repo: true}, commits, "main",
				func(base, commit string) (int, string) {
					if base == baseBranch && commit == unread {
						return http.StatusForbidden, ""
					}
					if base == baseBranch && commit == offBranch {
						unreadBranchReads.Add(1)
					}
					if base == baseBranch && compareMissing.Load() {
						return http.StatusNotFound, ""
					}
					switch base {
					case baseBranch:
						base = baseTip.Load().(string)
					case "main":
						base = onDefault
					}
					switch {
					case base == commit:
						return http.StatusOK, "identical"
					case slices.Contains(ancestors[base], commit):
						return http.StatusOK, "behind"
					case slices.Contains(ancestors[commit], base):
						return http.StatusOK, "ahead"
					default:
						return http.StatusOK, "diverged"
					}
				}, refRoute, currencyBranchRef("main", onDefault, &defaultRefStatus))
			issue := testserver.IssueInRepository(t, handler, apitest.AfterMergeProject, repo, "Work merged into a non-default base").Key
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.AfterMergeChecks)
			mergedAt := apitest.MergedHeadsAt
			if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
				Repo: repo, Number: 70, HeadSHA: head, HeadRef: "work/70", BaseRef: baseBranch, State: "merged",
				IssueKey: &issue, AttributionSource: "title", AttributionComplete: true,
				MergedAt: &mergedAt, MergeCommitSHA: merge,
			})); err != nil {
				t.Fatalf("store the merge: %v", err)
			}
			current := func(t *testing.T, read apitest.IssueResults, result, branch string) {
				t.Helper()
				stands := apitest.StandsAt(t, read, "k5", result, "the after-merge result", model.CommitAtBasis, false)
				if stands.Basis == nil || *stands.Basis != (model.CheckBasis{Kind: "branch", Branch: branch, MergeCommit: merge}) {
					t.Errorf("the result stands at %+v, want %s at %s", stands.Basis, branch, merge)
				}
				if route.name == "v1" && apitest.ResultRead(t, read, "k5", result).Currency != model.CurrencyCurrent {
					t.Error("v1 did not mark the result current")
				}
				apitest.ComparedNothing(t, read, "k5", model.ReasonNotMerged, model.PassStandsNo)
			}

			atMerge := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", merge)
			t.Run("exact merge", func(t *testing.T) {
				read := route.read(t, handler, issue)
				current(t, read, atMerge, baseBranch)
			})
			later := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", descendant)
			defaultLater := testserver.RecordAfterMerge(t, handler, issue, "k6", "tester", "pass", descendant)
			unrelatedResult := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "fail", unrelated)
			offBranchControl := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", elsewhere)
			t.Run("descendant and default-only control", func(t *testing.T) {
				before := refReads.Load()
				refStatus.Store(http.StatusServiceUnavailable)
				read := route.read(t, handler, issue)
				refStatus.Store(0)
				if got := refReads.Load() - before; got != 0 {
					t.Errorf("fresh comparisons made %d extra exact-ref reads, want none", got)
				}
				if got := apitest.CheckOf(t, read, "k6"); len(got.ComparedWith) != 1 || got.ComparedWith[0].Branch != "main" || got.PassStands.Answer != "no" {
					t.Fatalf("default_branch used the non-default base: %+v", got)
				}
				apitest.StandsAt(t, read, "k6", defaultLater, "a default_branch pass only on the base", model.CommitOtherCommit, false)
				current(t, read, later, baseBranch)
				apitest.StandsAt(t, read, "k5", unrelatedResult, "a same-branch result that does not hold the merge", model.CommitOtherCommit, false)
				apitest.StandsAt(t, read, "k5", offBranchControl, "a descendant on neither live branch", model.CommitOtherCommit, false)
			})
			t.Run("reset base rejects cached descendant", func(t *testing.T) {
				writeBranchAnswer(t, database, repo, baseBranch, descendant, true)
				baseTip.Store(merge)
				t.Cleanup(func() { baseTip.Store(descendant) })
				read := route.read(t, handler, issue)
				current(t, read, atMerge, baseBranch)
				apitest.StandsAt(t, read, "k5", later, "the cached descendant excluded by the reset", model.CommitOtherCommit, false)
				if route.name == "v1" && apitest.ResultRead(t, read, "k5", later).Currency != model.CurrencyOlder {
					t.Error("v1 did not mark the descendant excluded by the reset older")
				}
			})
			t.Run("a refusal is not a deleted branch", func(t *testing.T) {
				result := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", unread)
				read := route.read(t, handler, issue)
				apitest.StandsAt(t, read, "k5", result, "forbidden comparison", model.CommitUnknown, false)
			})
			var onNeither string
			t.Run("deleted base", func(t *testing.T) {
				var stored, carried bool
				if err := database.Pool.QueryRow(t.Context(), `select
					exists(select 1 from branch_commits where repo = $1 and branch = $2 and sha = $3 and on_branch),
					exists(select 1 from branch_commits where repo = $1 and branch = $2 and sha = $4)`,
					repo, baseBranch, merge, offBranch).Scan(&carried, &stored); err != nil {
					t.Fatalf("read the stored delivery membership: %v", err)
				}
				if !carried || stored || unreadBranchReads.Load() != 0 {
					t.Fatalf("before deletion: exact merge carried=%v, off-branch descendant stored=%v, reads=%d",
						carried, stored, unreadBranchReads.Load())
				}
				compareMissing.Store(true)
				refStatus.Store(http.StatusNotFound)
				onNeither = testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", offBranch)
				onMain := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", onDefault)
				read := route.read(t, handler, issue)
				current(t, read, atMerge, baseBranch)
				current(t, read, onMain, "main")
				apitest.StandsAt(t, read, "k5", onNeither, "the descendant on neither branch", model.CommitOtherCommit, false)
				if route.name == "v1" && apitest.ResultRead(t, read, "k5", onNeither).Currency != model.CurrencyOlder {
					t.Error("v1 did not mark the descendant on neither branch older")
				}
				if unreadBranchReads.Load() == 0 {
					t.Error("the results read did not ask about the previously unread descendant on the deleted branch")
				}
			})
			defaultRefStatus.Store(http.StatusNotFound)
			writeBranchAnswer(t, database, repo, baseBranch, descendant, true)
			t.Run("cached membership without ref access", func(t *testing.T) {
				read := route.read(t, handler, issue)
				current(t, read, atMerge, baseBranch)
				apitest.StandsAt(t, read, "k5", later, "cached membership while GitHub hides both refs", model.CommitUnknown, false)
			})
			t.Run("fresh comparison without ref access", func(t *testing.T) {
				read := route.read(t, handler, issue)
				apitest.StandsAt(t, read, "k5", onNeither, "fresh comparison while GitHub hides both refs", model.CommitUnknown, false)
			})
			defaultRefStatus.Store(0)
			refStatus.Store(http.StatusConflict)
			t.Run("inconclusive exact ref", func(t *testing.T) {
				read := route.read(t, handler, issue)
				apitest.StandsAt(t, read, "k5", later, "cached membership with an inconclusive ref", model.CommitUnknown, false)
			})
			refStatus.Store(0)
			t.Run("ambiguous comparison with a live ref", func(t *testing.T) {
				read := route.read(t, handler, issue)
				apitest.StandsAt(t, read, "k5", onNeither, "unread comparison despite a readable exact ref", model.CommitUnknown, false)
			})
		})
	}
}

func TestInconclusiveDeliveryKeepsTheExactRecordedMerge(t *testing.T) {
	t.Parallel()
	const repo, branch = "acme/widgets", "maintenance"
	for _, scenario := range []string{"complete", "mixed carriers", "unordered landings", "unreadable winner", "unread only carrier"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			var refused atomic.Int32
			handler, database, _ := testserver.ResultsGitHubServed(t, map[string]bool{repo: true}, nil, "main",
				func(base, commit string) (int, string) {
					switch {
					case scenario == "unread only carrier" && base == afterMergeH1 && commit == apitest.BaseMergeCommit:
						refused.Add(1)
						return http.StatusBadGateway, ""
					case base == apitest.AfterMergeC0 && commit == apitest.BaseMergeCommit:
						refused.Add(1)
						return http.StatusBadGateway, ""
					case base == afterMergeH1 && commit == apitest.BaseMergeCommit,
						base == "main" && commit == apitest.AfterMergeM,
						base == branch && commit == apitest.AfterMergeC1,
						base == apitest.AfterMergeC1 && commit == apitest.BaseMergeCommit,
						base == "other" && commit == apitest.NearHeadCommit,
						base == apitest.NearHeadCommit && commit == apitest.IntegrationCommit:
						return http.StatusOK, "behind"
					default:
						return http.StatusOK, "diverged"
					}
				}, currencyBranchRef(branch, apitest.AfterMergeC1, nil),
				apitest.GitHubRoute{Pattern: "GET /repos/acme/widgets/pulls/71", Handler: func(w http.ResponseWriter, _ *http.Request) {
					refused.Add(1)
					w.WriteHeader(http.StatusBadGateway)
				}})
			issue := testserver.IssueInRepository(t, handler, apitest.AfterMergeProject, repo, "A stored merge with incomplete delivery evidence").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k5", `when="after_merge"`))
			apitest.WriteKnownMergeOnBase(t, database, repo, 70, apitest.HeadCommit, issue, branch, apitest.BaseMergeCommit)
			writeKnownBranchLanding(t, database, 71, branch, "main", afterMergeH1, apitest.AfterMergeM)
			switch scenario {
			case "mixed carriers":
				writeKnownBranchLanding(t, database, 72, branch, "release", apitest.AfterMergeC0, apitest.StrayCommit)
			case "unordered landings":
				apitest.WriteKnownMergeOnBase(t, database, repo, 72, apitest.NewHeadCommit, issue, "main", apitest.StrayCommit)
				if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads set merged_at = null where repo = $1 and number = 72`, repo); err != nil {
					t.Fatal(err)
				}
			case "unreadable winner":
				if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads set merge_commit_sha = '' where repo = $1 and number = 71`, repo); err != nil {
					t.Fatal(err)
				}
			}
			apitest.WriteKnownMergeOnBase(t, database, repo, 73, apitest.MergeCommit, issue, "other", apitest.IntegrationCommit)
			if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads set merged_at = merged_at + interval '1 hour' where repo = $1 and number = 73`, repo); err != nil {
				t.Fatal(err)
			}
			exact := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", apitest.BaseMergeCommit)
			descendant := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", apitest.AfterMergeC1)
			landed := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", apitest.AfterMergeM)
			later := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "fail", apitest.IntegrationCommit)
			laterDescendant := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", apitest.NearHeadCommit)

			for _, route := range []struct {
				name string
				read func(*testing.T, http.Handler, string) apitest.IssueResults
			}{
				{"v1", apitest.ReadResults},
				{"v2", testserver.ReadChecksV2},
			} {
				t.Run(route.name, func(t *testing.T) {
					before := refused.Load()
					read := route.read(t, handler, issue)
					check := apitest.CheckOf(t, read, "k5")
					if (scenario == "mixed carriers" || scenario == "unreadable winner" || scenario == "unread only carrier") && refused.Load() == before {
						t.Fatal("the route did not reach the GitHub refusal")
					}
					if scenario == "complete" {
						if !slices.Equal(check.PassStands.Results, []string{landed}) || check.PassStands.Answer != "yes" || check.PassStands.Commit != apitest.AfterMergeM {
							t.Fatalf("complete delivery decided %+v, want the main pass", check.PassStands)
						}
						apitest.StandsAt(t, read, "k5", descendant, "descendant on the verified source", "at_basis", false)
					} else {
						if check.PassStands.Answer != "unknown" || check.PassStands.Reason != "not_placed" ||
							!slices.Equal(check.PassStands.Results, []string{landed}) ||
							len(check.ComparedWith) != 1 || check.ComparedWith[0].Branch != "main" || check.ComparedWith[0].MergeCommit != "" {
							t.Fatalf("incomplete delivery compared with %+v and decided %+v", check.ComparedWith, check.PassStands)
						}
						apitest.StandsAt(t, read, "k5", descendant, "descendant without a verified source", "other_commit", false)
					}
					stands := apitest.StandsAt(t, read, "k5", exact, "the exact recorded merge", "at_basis", false)
					if stands.Basis == nil || stands.Basis.Branch != branch || stands.Basis.MergeCommit != apitest.BaseMergeCommit {
						t.Errorf("the recorded merge lost its basis: %+v", stands)
					}
					if route.name == "v1" && apitest.ResultRead(t, read, "k5", exact).Currency != "current" {
						t.Error("v1 did not mark the exact recorded merge current")
					}
					apitest.StandsAt(t, read, "k5", laterDescendant, "the descendant of the later unrelated merge", "other_commit", false)
					if scenario == "complete" {
						apitest.StandsAt(t, read, "k5", later, "a later merge outside the verified landing", "other_commit", false)
					} else {
						stands := apitest.StandsAt(t, read, "k5", later, "a later merge on its own recorded branch", "at_basis", false)
						if stands.Basis == nil || stands.Basis.Branch != "other" || stands.Basis.MergeCommit != apitest.IntegrationCommit {
							t.Errorf("the unrelated merge is shown at %+v, want its own branch at %s", stands.Basis, apitest.IntegrationCommit)
						}
					}
				})
			}

			response := requestDeliveryClose(t, handler, issue)
			if scenario == "complete" {
				apitest.RequireTaken(t, "close after the verified main pass", response, http.StatusOK)
				apitest.CloseCheckStatus(t, database, issue, "done", true)
			} else {
				apitest.CloseCheckRefusal(t, response, http.StatusServiceUnavailable, apitest.CloseCheckUnreadable, "k5 (unknown, read_failed)")
				apitest.CloseCheckStatus(t, database, issue, "triage", false)
			}
		})
	}
}

func TestAnUnreadLastSquashKeepsTheRecordedMergeThroughAnIntermediate(t *testing.T) {
	t.Parallel()
	const repo, branch = "acme/widgets", "maintenance"
	for _, route := range []struct {
		name string
		read func(*testing.T, http.Handler, string) apitest.IssueResults
	}{
		{"v1", apitest.ReadResults},
		{"v2", testserver.ReadChecksV2},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			var refusals atomic.Int32
			handler, database, _ := testserver.ResultsGitHubServed(t, map[string]bool{repo: true}, nil, "main",
				func(base, commit string) (int, string) {
					switch {
					case base == apitest.AfterMergeC0 && commit == apitest.IntegrationCommit:
						refusals.Add(1)
						return http.StatusForbidden, ""
					case base == afterMergeH1 && commit == apitest.BaseMergeCommit,
						base == "main" && commit == apitest.AfterMergeM,
						base == branch && commit == apitest.AfterMergeC1,
						base == apitest.AfterMergeC1 && commit == apitest.BaseMergeCommit:
						return http.StatusOK, "behind"
					default:
						return http.StatusOK, "diverged"
					}
				})
			issue := testserver.IssueInRepository(t, handler, apitest.AfterMergeProject, repo, "An attributed squash after a verified intermediate merge").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k5", `when="after_merge"`))
			apitest.WriteKnownMergeOnBase(t, database, repo, 70, apitest.HeadCommit, issue, branch, apitest.BaseMergeCommit)
			writeKnownBranchLanding(t, database, 71, branch, "release", afterMergeH1, apitest.IntegrationCommit)
			writeKnownBranchLanding(t, database, 72, "release", "main", apitest.AfterMergeC0, apitest.AfterMergeM)
			if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads set issue_key = $2 where repo = $1 and number = 72`, repo, issue); err != nil {
				t.Fatal(err)
			}
			source := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", apitest.BaseMergeCommit)
			descendant := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", apitest.AfterMergeC1)
			apitest.CloseCheckRefusal(t, requestDeliveryClose(t, handler, issue), http.StatusConflict, apitest.CloseCheckNotPassing, "k5")
			landed := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", apitest.AfterMergeM)

			before := refusals.Load()
			read := route.read(t, handler, issue)
			check := apitest.CheckOf(t, read, "k5")
			if refusals.Load() == before || check.PassStands.Answer != "yes" ||
				!slices.Equal(check.PassStands.Results, []string{landed}) || check.PassStands.Commit != apitest.AfterMergeM {
				t.Fatalf("carrier refusals %d, delivery verdict %+v, want the attributed main pass", refusals.Load()-before, check.PassStands)
			}
			apitest.RequireTaken(t, "close after the verified squash pass", requestDeliveryClose(t, handler, issue), http.StatusOK)
			apitest.CloseCheckStatus(t, database, issue, "done", true)
			apitest.StandsAt(t, read, "k5", descendant, "the descendant across the unread comparison", "other_commit", false)
			stands := apitest.StandsAt(t, read, "k5", source, "the exact source behind the intermediate landing", "at_basis", false)
			if stands.Basis == nil || stands.Basis.Branch != branch || stands.Basis.MergeCommit != apitest.BaseMergeCommit {
				t.Errorf("the intermediate landing lost the source's recorded basis: %+v", stands)
			}
			if route.name == "v1" && apitest.ResultRead(t, read, "k5", source).Currency != "current" {
				t.Error("v1 did not mark the exact source current")
			}
		})
	}
}

func TestOneCommitHasSeparateMembershipOnMaintenanceAndMain(t *testing.T) {
	t.Parallel()
	const repo, branch = "acme/widgets", "maintenance"
	var branchReads atomic.Int32
	var refStatus atomic.Int32
	handler, database, _ := testserver.ResultsGitHubServed(t, map[string]bool{repo: true}, nil, "main",
		func(base, commit string) (int, string) {
			if base == apitest.AfterMergeC1 && commit == apitest.BaseMergeCommit {
				return http.StatusOK, "behind"
			}
			if base == "main" && commit == apitest.BaseMergeCommit {
				return http.StatusOK, "diverged"
			}
			if commit == apitest.AfterMergeC1 && (base == branch || base == "main") {
				branchReads.Add(1)
			}
			return http.StatusForbidden, ""
		}, currencyBranchRef(branch, apitest.AfterMergeC1, &refStatus), currencyBranchRef("main", apitest.AfterMergeM, nil))
	issue := testserver.IssueInRepository(t, handler, apitest.AfterMergeProject, repo, "A descendant only on maintenance").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.AfterMergeChecks)
	apitest.WriteKnownMergeOnBase(t, database, repo, 70, apitest.HeadCommit, issue, branch, apitest.BaseMergeCommit)
	writeKnownBranchLanding(t, database, 71, branch, "main", apitest.BaseMergeCommit, apitest.AfterMergeM)
	writeBranchAnswer(t, database, repo, branch, apitest.AfterMergeC1, true)
	writeBranchAnswer(t, database, repo, "main", apitest.AfterMergeC1, false)
	exact := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", apitest.BaseMergeCommit)
	after := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", apitest.AfterMergeC1)
	trunk := testserver.RecordAfterMerge(t, handler, issue, "k6", "tester", "pass", apitest.AfterMergeC1)
	for _, read := range []apitest.IssueResults{apitest.ReadResults(t, handler, issue), testserver.ReadChecksV2(t, handler, issue)} {
		result := apitest.StandsAt(t, read, "k5", after, "the cached maintenance descendant", model.CommitAtBasis, false)
		if result.Basis == nil || result.Basis.Branch != branch || result.Basis.MergeCommit != apitest.BaseMergeCommit {
			t.Fatalf("the maintenance descendant lost its base: %+v", result)
		}
		apitest.StandsAt(t, read, "k6", trunk, "the same commit on main", model.CommitOtherCommit, false)
		if got := apitest.CheckOf(t, read, "k5"); len(got.ComparedWith) != 1 || got.ComparedWith[0].MergeCommit != apitest.AfterMergeM || got.PassStands.Answer != "no" {
			t.Fatalf("the maintenance descendant displaced the squash: %+v", got)
		}
		if got := apitest.CheckOf(t, read, "k6"); len(got.ComparedWith) != 1 || got.ComparedWith[0].Branch != "main" || got.ComparedWith[0].MergeCommit != apitest.AfterMergeM || got.PassStands.Answer != "no" {
			t.Fatalf("the default-only check used maintenance: %+v", got)
		}
	}
	refStatus.Store(http.StatusNotFound)
	for _, read := range []apitest.IssueResults{apitest.ReadResults(t, handler, issue), testserver.ReadChecksV2(t, handler, issue)} {
		apitest.StandsAt(t, read, "k5", after, "the cached descendant of a deleted base", model.CommitOtherCommit, false)
		result := apitest.StandsAt(t, read, "k5", exact, "the exact recorded merge", model.CommitAtBasis, false)
		if result.Basis == nil || result.Basis.Branch != branch || result.Basis.MergeCommit != apitest.BaseMergeCommit {
			t.Fatalf("the exact merge lost its recorded base after deletion: %+v", result)
		}
	}
	if branchReads.Load() != 0 {
		t.Errorf("%d branch comparisons despite warm membership on both branches", branchReads.Load())
	}
}

func TestAfterMergeCurrencyDoesNotAuthorizeClose(t *testing.T) {
	t.Parallel()
	t.Run("unattributed landing", func(t *testing.T) { checkSquashClose(t, false) })
	t.Run("same issue landing", func(t *testing.T) { checkSquashClose(t, true) })
}

func checkSquashClose(t *testing.T, attributed bool) {
	t.Helper()
	const repo, branch = "acme/widgets", "maintenance"
	var refStatus atomic.Int32
	var missing atomic.Int32
	handler, database, _ := testserver.ResultsGitHubServed(t, map[string]bool{repo: true}, nil, "main",
		func(base, commit string) (int, string) {
			if base == branch && refStatus.Load() == http.StatusNotFound {
				missing.Add(1)
				return http.StatusNotFound, ""
			}
			if base == "main" && (commit == apitest.AfterMergeM || commit == apitest.AfterMergeC1) ||
				base == apitest.AfterMergeC1 && commit == apitest.AfterMergeM {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		}, currencyBranchRef(branch, apitest.BaseMergeCommit, &refStatus), currencyBranchRef("main", apitest.AfterMergeM, nil))
	issue := testserver.IssueInRepository(t, handler, apitest.AfterMergeProject, repo, "An intermediate merge followed by a squash").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k5", `when="after_merge"`))
	apitest.RecordMerge(t, database, repo, 70, issue, branch)
	early := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", apitest.BaseMergeCommit)
	apitest.CloseCheckRefusal(t, requestDeliveryClose(t, handler, issue), http.StatusConflict, apitest.CloseCheckNotPassing, "k5")
	apitest.CloseCheckStatus(t, database, issue, "triage", false)

	landed := time.Date(2026, time.November, 20, 13, 0, 0, 0, time.UTC)
	carrier := delivery.PullRequestHead{
		Repo: repo, Number: 71, HeadRef: branch, HeadSHA: apitest.BaseMergeCommit, BaseRef: "main", State: "merged",
		MergedAt: &landed, MergeCommitSHA: apitest.AfterMergeM,
	}
	if attributed {
		carrier.IssueKey, carrier.AttributionSource, carrier.AttributionComplete = &issue, "title", true
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, apitest.WithTestPullIDs(carrier)); err != nil {
		t.Fatal(err)
	}
	refStatus.Store(http.StatusNotFound)
	apitest.CloseCheckRefusal(t, requestDeliveryClose(t, handler, issue), http.StatusConflict, apitest.CloseCheckNotPassing, "k5")
	pass := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", apitest.AfterMergeC1)
	later := landed.Add(time.Hour)
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: repo, Number: 72, HeadRef: "another-part", HeadSHA: apitest.NewHeadCommit, BaseRef: "other", State: "merged",
		IssueKey: &issue, AttributionSource: "title", AttributionComplete: true, MergedAt: &later, MergeCommitSHA: apitest.StrayCommit,
	})); err != nil {
		t.Fatal(err)
	}
	side := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "fail", apitest.StrayCommit)
	for _, read := range []apitest.IssueResults{apitest.ReadResults(t, handler, issue), testserver.ReadChecksV2(t, handler, issue)} {
		original := apitest.StandsAt(t, read, "k5", early, "the recorded merge after a squash", model.CommitAtBasis, false)
		if original.Basis == nil || original.Basis.Branch != branch || original.Basis.MergeCommit != apitest.BaseMergeCommit {
			t.Errorf("the original merge lost its base: %+v", original)
		}
		apitest.StandsAt(t, read, "k5", side, "a later unrelated merge", model.CommitOtherCommit, false)
		check := apitest.CheckOf(t, read, "k5")
		if len(check.ComparedWith) != 1 || check.ComparedWith[0].Branch != "main" || check.ComparedWith[0].MergeCommit != apitest.AfterMergeM ||
			check.PassStands.Answer != "yes" || !slices.Equal(check.PassStands.Results, []string{pass}) {
			t.Errorf("the later side failure displaced the pass on main: %+v", check)
		}
	}
	if missing.Load() == 0 {
		t.Error("the recorded base was not checked after deletion")
	}
	apitest.RequireTaken(t, "close with a pass at the verified landing", requestDeliveryClose(t, handler, issue), http.StatusOK)
	apitest.CloseCheckStatus(t, database, issue, "done", true)
}

type knownLanding struct {
	handler              http.Handler
	database             *store.Store
	served               *api.ServerForTest
	issue, first, second string
	pass                 string
	entered              <-chan string
	release              func()
}

func holdLandingSources(t *testing.T) knownLanding {
	t.Helper()
	const repo, branch = "acme/widgets", "maintenance"
	entered, release := make(chan string), make(chan struct{})
	handler, database, served := testserver.ResultsGitHubServed(t, map[string]bool{repo: true}, nil, "main",
		func(base, commit string) (int, string) {
			switch {
			case base == afterMergeH1 && (commit == apitest.BaseMergeCommit || commit == apitest.IntegrationCommit):
				select {
				case entered <- commit:
					<-release
				case <-release:
				}
				return http.StatusOK, "behind"
			case base == "main" && commit == apitest.AfterMergeM:
				return http.StatusOK, "identical"
			}
			return http.StatusOK, "diverged"
		})
	issue := testserver.IssueInRepository(t, handler, apitest.AfterMergeProject, repo, "Two changes and their attributed squash").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k5", `when="after_merge"`))
	apitest.WriteKnownMergeOnBase(t, database, repo, 69, apitest.HeadCommit, issue, branch, apitest.BaseMergeCommit)
	apitest.WriteKnownMergeOnBase(t, database, repo, 70, apitest.NewHeadCommit, issue, branch, apitest.IntegrationCommit)
	landed, err := time.Parse(time.RFC3339, afterMergeT)
	if err != nil {
		t.Fatal(err)
	}
	landed = landed.Add(time.Hour)
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: repo, Number: 71, HeadRef: branch, HeadSHA: afterMergeH1, BaseRef: "main", State: "merged",
		MergedAt: &landed, MergeCommitSHA: apitest.AfterMergeM, IssueKey: &issue, AttributionSource: "title", AttributionComplete: true,
	})); err != nil {
		t.Fatal(err)
	}
	first := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", apitest.BaseMergeCommit)
	second := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", apitest.IntegrationCommit)
	pass := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", apitest.AfterMergeM)

	unblock := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, unblock)
	return knownLanding{
		handler: handler, database: database, served: served,
		issue: issue, first: first, second: second, pass: pass,
		entered: entered, release: unblock,
	}
}

func (r knownLanding) checkSources(t *testing.T, read apitest.IssueResults) {
	t.Helper()
	for id, merge := range map[string]string{r.first: apitest.BaseMergeCommit, r.second: apitest.IntegrationCommit} {
		stands := apitest.StandsAt(t, read, "k5", id, "the squash source", "at_basis", false)
		if stands.Basis == nil || stands.Basis.Branch != "maintenance" || stands.Basis.MergeCommit != merge {
			t.Fatalf("the squash source stands at %+v, want maintenance at %s", stands.Basis, merge)
		}
	}
	if stands := apitest.CheckOf(t, read, "k5").PassStands; stands.Answer != "yes" || !slices.Equal(stands.Results, []string{r.pass}) {
		t.Fatalf("the squash pass did not decide the check: %+v", stands)
	}
}

func TestCloseDoesNotWaitForTheSourcesOfAKnownLanding(t *testing.T) {
	t.Parallel()
	r := holdLandingSources(t)
	ctx := testwait.Context(t)
	closes := apitest.StartJSONRequest(t, ctx, r.handler, http.MethodPatch, "/api/v1/issues/"+r.issue, map[string]any{"status": "done"})
	select {
	case commit := <-r.entered:
		r.release()
		response := testwait.Receive(t, "close after releasing the source comparison", closes)
		t.Fatalf("close waited for the display-only comparison of %s with %s and returned %d after release", afterMergeH1, commit, response.Code)
	case response := <-closes:
		r.release()
		apitest.RequireTaken(t, "close with the attributed landing pass", response, http.StatusOK)
	case <-ctx.Done():
		t.Fatal("close did not answer")
	}
	apitest.CloseCheckStatus(t, r.database, r.issue, "done", true)
	r.checkSources(t, apitest.ReadResults(t, r.handler, r.issue))
	r.checkSources(t, testserver.ReadChecksV2(t, r.handler, r.issue))
}

func TestCloseWhileResultsReadsFillTheirLimit(t *testing.T) {
	t.Parallel()
	r := holdLandingSources(t)
	ctx := testwait.Context(t)
	path := "/api/v1/issues/" + r.issue
	var reads [core.ResultsComputationConcurrencyForTest]<-chan *httptest.ResponseRecorder
	for i := range reads {
		reads[i] = apitest.StartJSONRequest(t, ctx, r.handler, http.MethodGet, path+"/results", nil)
	}
	for range reads {
		testwait.Receive(t, "a display read reached the held comparison", r.entered)
	}
	closes := apitest.StartJSONRequest(t, ctx, r.handler, http.MethodPatch, path, map[string]any{"status": "done"})
	response := testwait.Receive(t, "close before releasing the display comparisons", closes)
	for _, read := range reads {
		select {
		case reply := <-read:
			t.Fatalf("a display read returned %d while its comparison was still held", reply.Code)
		default:
		}
	}
	r.release()
	apitest.RequireTaken(t, "close while results reads fill their limit", response, http.StatusOK)
	apitest.CloseCheckStatus(t, r.database, r.issue, "done", true)
	for _, read := range reads {
		reply := testwait.Receive(t, "results after releasing the comparison", read)
		apitest.RequireTaken(t, "results with both sources", reply, http.StatusOK)
		r.checkSources(t, apitest.DecodeBody[apitest.IssueResults](t, reply))
	}
}

func TestCheckOnlyReadCanPassResultsCapacityWaiter(t *testing.T) {
	t.Parallel()
	r := holdLandingSources(t)
	ctx := testwait.Context(t)
	defer r.release()
	path := "/api/v1/issues/" + r.issue + "/results"

	atCapacity, checkQueued := make(chan struct{}), make(chan struct{})
	waitingForSlot := sync.OnceFunc(func() { close(atCapacity) })
	waitingForTurn := sync.OnceFunc(func() { close(checkQueued) })
	r.served.SetResultsReadWaitForTest(func(ctx context.Context) {
		if ctx.Value(raceReadKey{}) == raceA {
			waitingForSlot()
		}
	})
	r.served.Hooks.ResultsLearningWait = func(ctx context.Context, issue string) {
		if issue == r.issue && ctx.Value(raceReadKey{}) == raceB {
			waitingForTurn()
		}
	}

	var held [8]<-chan *httptest.ResponseRecorder
	for i := range held {
		held[i] = apitest.StartJSONRequest(t, ctx, r.handler, http.MethodGet, path, nil)
	}
	for range held {
		testwait.Receive(t, "a full results read to reach the held display comparison", r.entered)
	}
	ninth := apitest.StartJSONRequest(t, raceRead(ctx, raceA), r.handler, http.MethodGet, path, nil)
	testwait.Receive(t, "the ninth full results read to wait for capacity", atCapacity)

	checks := apitest.StartJSONRequest(t, raceRead(ctx, raceB), r.handler, http.MethodGet, path+"?exclude=results", nil)
	select {
	case <-checkQueued:
		t.Fatal("the check-only read queued behind the writer waiting for results capacity")
	case reply := <-checks:
		apitest.RequireTaken(t, "check-only read while the results limit is full", reply, http.StatusOK)
		check := apitest.CheckOf(t, apitest.DecodeBody[apitest.IssueResults](t, reply), "k5")
		if len(check.Results) != 0 || check.PassStands.Answer != "yes" || !slices.Equal(check.PassStands.Results, []string{r.pass}) {
			t.Fatalf("want the deciding pass without result rows, got %+v", check)
		}
	case <-ctx.Done():
		t.Fatal("the check-only read did not answer while the results limit was full")
	}
	select {
	case reply := <-ninth:
		t.Fatalf("the ninth full results read returned %d before capacity was released", reply.Code)
	default:
	}
	r.release()
	for _, read := range held {
		apitest.RequireTaken(t, "held full results read", testwait.Receive(t, "results after release", read), http.StatusOK)
	}
	apitest.RequireTaken(t, "ninth full results read", testwait.Receive(t, "the ninth read after release", ninth), http.StatusOK)
}

func TestCheckVerdictsKeepDeliveryWithoutReadingDisplayAncestry(t *testing.T) {
	t.Parallel()
	r := holdLandingSources(t)
	ctx := testwait.Context(t)
	path := "/api/v1/issues/" + r.issue + "/results?exclude=results"
	read := apitest.StartJSONRequest(t, ctx, r.handler, http.MethodGet, path, nil)
	select {
	case <-r.entered:
		r.release()
		testwait.Receive(t, "checks after releasing the comparison", read)
		t.Fatal("a read excluding the result rows waited for display ancestry")
	case reply := <-read:
		apitest.RequireTaken(t, "read the check without its results", reply, http.StatusOK)
		check := apitest.CheckOf(t, apitest.DecodeBody[apitest.IssueResults](t, reply), "k5")
		if len(check.Results) != 0 || len(check.ComparedWith) != 1 || check.ComparedWith[0].MergeCommit != apitest.AfterMergeM ||
			check.PassStands.Answer != "yes" || !slices.Equal(check.PassStands.Results, []string{r.pass}) {
			t.Fatalf("want the deciding pass and landing without result rows, got %+v", check)
		}
	case <-ctx.Done():
		t.Fatal("the checks did not answer")
	}
	r.release()
	r.checkSources(t, apitest.ReadResults(t, r.handler, r.issue))
}

func TestAfterMergeKeepsEverySourceOfASquash(t *testing.T) {
	t.Parallel()
	const repo, branch = "acme/widgets", "maintenance"
	handler, database, _ := testserver.ResultsGitHubServed(t, map[string]bool{repo: true}, nil, "main",
		func(base, commit string) (int, string) {
			switch {
			case base == "main" && commit == apitest.BaseMergeCommit:
				return http.StatusForbidden, ""
			case base == afterMergeH1 && (commit == apitest.BaseMergeCommit || commit == apitest.IntegrationCommit),
				base == branch && commit == apitest.AfterMergeC1, base == apitest.AfterMergeC1 && commit == apitest.IntegrationCommit:
				return http.StatusOK, "behind"
			default:
				return http.StatusOK, "diverged"
			}
		}, currencyBranchRef(branch, apitest.AfterMergeC1, nil))
	issue := testserver.IssueInRepository(t, handler, apitest.AfterMergeProject, repo, "Two changes delivered in one squash").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k5", `when="after_merge"`))
	apitest.WriteKnownMergeOnBase(t, database, repo, 69, apitest.HeadCommit, issue, branch, apitest.BaseMergeCommit)
	apitest.WriteKnownMergeOnBase(t, database, repo, 70, apitest.NewHeadCommit, issue, branch, apitest.IntegrationCommit)
	writeKnownBranchLanding(t, database, 71, branch, "main", afterMergeH1, apitest.AfterMergeM)
	first := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", apitest.BaseMergeCommit)
	second := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", apitest.IntegrationCommit)
	descendant := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", apitest.AfterMergeC1)
	for _, read := range []apitest.IssueResults{apitest.ReadResults(t, handler, issue), testserver.ReadChecksV2(t, handler, issue)} {
		for id, merge := range map[string]string{first: apitest.BaseMergeCommit, second: apitest.IntegrationCommit, descendant: apitest.IntegrationCommit} {
			stands := apitest.StandsAt(t, read, "k5", id, "a result on the original base", model.CommitAtBasis, false)
			if stands.Basis == nil || stands.Basis.MergeCommit != merge || stands.Basis.Branch != branch {
				t.Errorf("result %s stands at %+v, want %s at %s", id, stands.Basis, branch, merge)
			}
		}
		check := apitest.CheckOf(t, read, "k5")
		if check.PassStands.Answer == "yes" || len(check.ComparedWith) != 1 || check.ComparedWith[0].MergeCommit != apitest.AfterMergeM {
			t.Fatalf("the source displaced the required squash: %+v", check)
		}
	}
}

func TestAnUnreadMergeCannotPlaceACommitOnNeitherBranch(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "A merge without a recorded commit", apitest.AfterMergeChecks)
	apitest.WriteHeadOnBase(t, rig.Database, "acme/widgets", 70, apitest.HeadCommit, "merged", issue, "maintenance")
	rig.Github.Carry("maintenance", apitest.IntegrationCommit)
	onBase := rig.Record(t, issue, "k5", "tester", "pass", apitest.IntegrationCommit)
	neither := rig.Record(t, issue, "k5", "tester", "pass", apitest.StrayCommit)
	for _, read := range []apitest.IssueResults{apitest.ReadResults(t, rig.Handler, issue), testserver.ReadChecksV2(t, rig.Handler, issue)} {
		apitest.StandsAt(t, read, "k5", onBase, "an unknown required merge", model.CommitUnknown, false)
		apitest.StandsAt(t, read, "k5", neither, "a commit on neither branch", model.CommitOtherCommit, false)
	}
}

func TestFailedHeadDiscoveryKeepsTheExactRecordedDeliveryMerge(t *testing.T) {
	t.Parallel()
	const repo, branch = "acme/widgets", "maintenance"
	for _, route := range []struct {
		name string
		read func(*testing.T, http.Handler, string) apitest.IssueResults
	}{
		{"v1", apitest.ReadResults},
		{"v2", testserver.ReadChecksV2},
	} {
		for _, failDiscovery := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/discovery_failure_%t", route.name, failDiscovery), func(t *testing.T) {
				t.Parallel()
				var refused atomic.Int32
				handler, database, _ := testserver.ResultsGitHubServed(t, map[string]bool{repo: true}, nil, "main",
					func(base, commit string) (int, string) {
						switch {
						case base == afterMergeH1 && commit == apitest.BaseMergeCommit:
							return http.StatusForbidden, ""
						case base == branch && commit == apitest.AfterMergeC1, base == apitest.AfterMergeC1 && commit == apitest.BaseMergeCommit:
							return http.StatusOK, "behind"
						default:
							return http.StatusOK, "diverged"
						}
					}, apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", Handler: func(w http.ResponseWriter, r *http.Request) {
						if failDiscovery && r.PathValue("sha") == apitest.StrayCommit {
							refused.Add(1)
							w.WriteHeader(http.StatusBadGateway)
							return
						}
						fmt.Fprint(w, "[]")
					}})
				issue := testserver.IssueInRepository(t, handler, apitest.AfterMergeProject, repo, "A stored delivery merge beside a failed head lookup").Key
				apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k5", `when="after_merge"`)+"\n"+apitest.CiCheckBlock("k7", `when="before_merge"`))
				apitest.WriteKnownMergeOnBase(t, database, repo, 70, apitest.HeadCommit, issue, branch, apitest.BaseMergeCommit)
				writeKnownBranchLanding(t, database, 71, branch, "main", afterMergeH1, apitest.AfterMergeM)
				exact := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", apitest.BaseMergeCommit)
				unplaced := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", apitest.AfterMergeC1)
				head := testserver.RecordAfterMerge(t, handler, issue, "k7", "tester", "pass", apitest.StrayCommit)

				before := refused.Load()
				read := route.read(t, handler, issue)
				if (refused.Load() > before) != failDiscovery {
					t.Fatalf("commit pull lookup refusals = %d, want failure %v", refused.Load()-before, failDiscovery)
				}
				if failDiscovery {
					for _, row := range []struct{ check, result string }{{"k5", unplaced}, {"k7", head}} {
						got := apitest.StandsAt(t, read, row.check, row.result, "the result without a recorded merge basis", "unknown", false)
						if got.Reason != "read_failed" {
							t.Errorf("%s result stands %+v, want read_failed", row.check, got)
						}
					}
					if pass := apitest.CheckOf(t, read, "k5").PassStands; pass.Answer != "unknown" || pass.Reason != "read_failed" {
						t.Fatalf("after-merge delivery answers %+v, want unknown/read_failed", pass)
					}
					apitest.CloseCheckRefusal(t, requestDeliveryClose(t, handler, issue), http.StatusServiceUnavailable, apitest.CloseCheckUnreadable, "k5 (unknown, read_failed)")
				} else {
					apitest.StandsAt(t, read, "k5", unplaced, "the descendant on the only recorded branch", "other_commit", false)
					apitest.CloseCheckRefusal(t, requestDeliveryClose(t, handler, issue), http.StatusConflict, apitest.CloseCheckNotPassing, "k5")
				}
				apitest.CloseCheckStatus(t, database, issue, "triage", false)
				got := apitest.StandsAt(t, read, "k5", exact, "the exact recorded delivery merge", "at_basis", false)
				if got.Basis == nil || got.Basis.Branch != branch || got.Basis.MergeCommit != apitest.BaseMergeCommit {
					t.Errorf("the exact recorded merge has basis %+v, want %s at %s", got.Basis, branch, apitest.BaseMergeCommit)
				}
				if route.name == "v1" && apitest.ResultRead(t, read, "k5", exact).Currency != "current" {
					t.Error("v1 did not mark the exact recorded merge current")
				}
			})
		}
	}
}

func TestAfterMergeUsesTheFinalBaseOfARetargetedPull(t *testing.T) {
	t.Parallel()
	const repo, defaultBranch, finalBase = "acme/widgets", "trunk", "maintenance"
	const merge, descendant, stale = apitest.BaseMergeCommit, apitest.AfterMergeC1, apitest.AfterMergeC0
	handler, database, _ := testserver.ResultsGitHubServed(t, map[string]bool{repo: true}, nil, defaultBranch,
		func(base, commit string) (int, string) {
			if (base == finalBase || base == "obsolete") && commit == descendant ||
				base == "obsolete" && commit == stale || commit == merge && (base == descendant || base == stale) {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		}, currencyBranchRef(finalBase, descendant, nil))
	issue := testserver.IssueInRepository(t, handler, apitest.AfterMergeProject, repo, "A pull request retargeted before merge").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.AfterMergeChecks)
	initialAt := apitest.MergedHeadsAt
	old := delivery.PullRequestHead{
		Repo: repo, Number: 70, HeadSHA: apitest.HeadCommit, HeadRef: "work/70", BaseRef: "obsolete",
		State: "open", IssueKey: &issue, AttributionSource: "title", AttributionComplete: true,
		EventAt: &initialAt,
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, apitest.WithTestPullIDs(old)); err != nil {
		t.Fatal(err)
	}
	landed := old
	landedAt := apitest.MergedHeadsAt.Add(time.Minute)
	landed.BaseRef, landed.State, landed.MergeCommitSHA, landed.MergedAt, landed.EventAt = finalBase, "merged", merge, &landedAt, &landedAt
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, apitest.WithTestPullIDs(landed)); err != nil {
		t.Fatal(err)
	}
	good := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", descendant)
	wrong := testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", stale)
	for _, read := range []apitest.IssueResults{apitest.ReadResults(t, handler, issue), testserver.ReadChecksV2(t, handler, issue)} {
		got := apitest.StandsAt(t, read, "k5", good, "a descendant on the final base", model.CommitAtBasis, false)
		if got.Basis == nil || got.Basis.Branch != finalBase || got.Basis.MergeCommit != merge {
			t.Errorf("the final base was lost: %+v", got)
		}
		apitest.StandsAt(t, read, "k5", wrong, "a descendant only on the former base", model.CommitOtherCommit, false)
		apitest.ComparedNothing(t, read, "k5", model.ReasonNotMerged, model.PassStandsNo)
	}
	apitest.CloseCheckRefusal(t, requestDeliveryClose(t, handler, issue), http.StatusConflict, apitest.CloseCheckNotPassing, "k5")
}

func TestAfterMergeCurrencyUsesTheNewestIntermediateDelivery(t *testing.T) {
	t.Parallel()
	const repo, former, current = "acme/widgets", "maintenance", "release"
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "Work superseded by a second intermediate merge", apitest.AfterMergeChecks)
	apitest.WriteKnownMergeOnBase(t, rig.Database, repo, 70, apitest.HeadCommit, issue, former, apitest.BaseMergeCommit)
	apitest.WriteKnownMergeOnBase(t, rig.Database, repo, 71, apitest.NewHeadCommit, issue, current, apitest.IntegrationCommit)
	rig.Github.Carry(former, apitest.BaseMergeCommit)
	rig.Github.Carry(current, apitest.IntegrationCommit)
	old := rig.Record(t, issue, "k5", "tester", "pass", apitest.BaseMergeCommit)
	newest := rig.Record(t, issue, "k5", "tester", "pass", apitest.IntegrationCommit)
	for _, read := range []apitest.IssueResults{apitest.ReadResults(t, rig.Handler, issue), testserver.ReadChecksV2(t, rig.Handler, issue)} {
		apitest.StandsAt(t, read, "k5", old, "the superseded intermediate merge", model.CommitOtherCommit, false)
		got := apitest.StandsAt(t, read, "k5", newest, "the newest intermediate merge", model.CommitAtBasis, false)
		if got.Basis == nil || got.Basis.Branch != current || got.Basis.MergeCommit != apitest.IntegrationCommit {
			t.Errorf("the newest merge lost its recorded base: %+v", got)
		}
		apitest.ComparedNothing(t, read, "k5", model.ReasonNotMerged, model.PassStandsNo)
	}
}

func TestAfterMergeCurrencyKeepsTheRecordedMergeAtTheLandingWalkLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		hops     int
		delivery bool
	}{
		{name: "eight hops", hops: 8, delivery: true},
		{name: "nine hops", hops: 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			issue := rig.Issue(t, "Work carried by a sequence of squash merges", apitest.AfterMergeChecks)
			branch, merge := "maintenance", apitest.BaseMergeCommit
			apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 70, apitest.HeadCommit, issue, branch, merge)
			for i := range tc.hops {
				base := fmt.Sprintf("release/%d", i)
				if i == tc.hops-1 {
					base = "main"
				}
				next := fmt.Sprintf("%040x", 100+i)
				writeKnownBranchLanding(t, rig.Database, 71+i, branch, base, merge, next)
				branch, merge = base, next
			}
			rig.Github.Carry("main", merge)
			source := rig.Record(t, issue, "k5", "tester", "pass", apitest.BaseMergeCommit)
			landing := rig.Record(t, issue, "k5", "tester", "pass", merge)
			for _, read := range []apitest.IssueResults{apitest.ReadResults(t, rig.Handler, issue), testserver.ReadChecksV2(t, rig.Handler, issue)} {
				sourceBasis := apitest.StandsAt(t, read, "k5", source, "the recorded source merge", model.CommitAtBasis, false)
				if sourceBasis.Basis == nil || sourceBasis.Basis.Branch != "maintenance" || sourceBasis.Basis.MergeCommit != apitest.BaseMergeCommit {
					t.Errorf("the recorded merge lost its source basis: %+v", sourceBasis)
				}
				stands := apitest.CheckOf(t, read, "k5").PassStands
				if tc.delivery {
					if stands.Answer != "yes" || !slices.Equal(stands.Results, []string{landing}) || stands.Commit != merge {
						t.Errorf("the landing within the bound did not decide the check: %+v", stands)
					}
				} else {
					apitest.ComparedNothing(t, read, "k5", model.ReasonNotMerged, model.PassStandsNo)
				}
			}
		})
	}
}

func TestADefaultBranchPassStandsOverAnOlderSideMerge(t *testing.T) {
	t.Parallel()
	const repo, branch = "acme/widgets", "maintenance"
	for _, landing := range []string{"unread", "later"} {
		t.Run(landing, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.ResultsGitHubServed(t, map[string]bool{repo: true}, nil, "main",
				func(base, commit string) (int, string) {
					switch {
					case landing == "unread" && base == afterMergeH1 && commit == apitest.BaseMergeCommit:
						return http.StatusBadGateway, ""
					case base == afterMergeH1 && commit == apitest.BaseMergeCommit,
						base == "main" && commit == apitest.AfterMergeM,
						base == "main" && commit == apitest.IntegrationCommit:
						return http.StatusOK, "behind"
					default:
						return http.StatusOK, "diverged"
					}
				})
			issue := testserver.IssueInRepository(t, handler, apitest.AfterMergeProject, repo, "A side merge, then a direct one").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k6", `when="default_branch"`))
			apitest.WriteKnownMergeOnBase(t, database, repo, 70, apitest.HeadCommit, issue, branch, apitest.BaseMergeCommit)
			apitest.WriteKnownMergeOnBase(t, database, repo, 72, apitest.MergeCommit, issue, "main", apitest.IntegrationCommit)
			writeKnownBranchLanding(t, database, 71, branch, "main", afterMergeH1, apitest.AfterMergeM)
			if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads set merged_at = now() - make_interval(hours => case number when 70 then 3 when 72 then 2 else 1 end) where repo = $1`, repo); err != nil {
				t.Fatal(err)
			}
			pass := testserver.RecordAfterMerge(t, handler, issue, "k6", "tester", "pass", apitest.IntegrationCommit)
			for _, read := range []apitest.IssueResults{apitest.ReadResults(t, handler, issue), testserver.ReadChecksV2(t, handler, issue)} {
				check := apitest.CheckOf(t, read, "k6")
				if check.PassStands.Answer != "yes" || !slices.Equal(check.PassStands.Results, []string{pass}) ||
					len(check.ComparedWith) != 1 || check.ComparedWith[0].MergeCommit != apitest.IntegrationCommit {
					t.Fatalf("the default branch check compared with %+v and decided %+v, want the direct merge and its pass", check.ComparedWith, check.PassStands)
				}
			}
			apitest.RequireTaken(t, "close after the pass at the direct merge", requestDeliveryClose(t, handler, issue), http.StatusOK)
		})
	}
}
