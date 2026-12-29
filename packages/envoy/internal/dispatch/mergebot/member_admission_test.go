package mergebot

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type windowInputOnly struct {
	StagingStore
}

func (windowInputOnly) StagingWindowInput(context.Context, string) (string, error) {
	return "input", nil
}

func TestAMemberTheWindowHoldsLeavesItsStagingAndItsLanding(t *testing.T) {
	t.Parallel()
	const repo = "cybermonklabs/legion"
	held := []mergewindow.HeadVerdict{{Head: "head-1", PullRequests: []mergewindow.PullRequestVerdict{{Number: 1, Kind: mergewindow.Held}}}}
	for _, mode := range []string{ModeStage, ModeLand} {
		for _, tc := range []struct {
			name    string
			heads   []mergewindow.HeadVerdict
			fact    string
			landing string
		}{
			{"held", held, string(LeftOutHeld), "is not ready: held"},
			{"absent", nil, "no merge window admission at this head", "has no current window admission"},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				b := &Bot{Modes: Modes{repo: mode}, Stagings: windowInputOnly{}}
				at := time.Now()
				pr := mergewindow.PullRequest{Number: 1, Head: "head-1", BaseRef: "main", Rank: mergewindow.DeliveryRank{Known: true},
					GitHubReadiness: &mergewindow.GitHubReadiness{Head: "head-1", BaseRef: "main", Base: "base", Review: "NONE", Conflict: mergewindow.MergeableYes,
						Rules: &mergewindow.GitHubReadinessRules{Ref: "main", Checks: mergewindow.BranchRules{Read: true}}}}
				StagingEvaluationForTest(b, repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: "base", PullRequests: []mergewindow.PullRequest{pr}, GitHubReadinessCompleteAt: &at},
					mergewindow.Evaluation{Judgement: 1, PassAt: at, InputFingerprint: "input", Heads: tc.heads})
				s := Staging{Repo: repo, Members: []Member{{Number: 1, Head: "head-1"}}}
				notReady, ready, judged, _ := b.notReadyAtConclusion(t.Context(), s, 7)
				if ready || !judged || len(notReady) != 1 || notReady[0].Number != 1 || notReady[0].Reason != LeftNotReady || notReady[0].Run != 7 || notReady[0].Test != tc.fact {
					t.Fatalf("conclusion = %+v, ready %t, judged %t; want #1 alone, not ready at run 7 for %q", notReady, ready, judged, tc.fact)
				}
				if _, err := b.landingMemberReady(t.Context(), s, b.latest[repo], s.Members[0], pr, "base"); err == nil || !strings.Contains(err.Error(), tc.landing) {
					t.Fatalf("landing recheck = %v, want a refusal naming %q", err, tc.landing)
				}
			})
		}
	}
}

func TestOnlyBuildAdmissionDefersStagingTargetChecks(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	pr := mergewindow.PullRequest{Number: 7, Rank: mergewindow.DeliveryRank{IssueKey: "BUG-1", HasIssue: true}}
	for _, tc := range []struct {
		tester string
		want   []string
	}{
		{TesterGitHub, []string{"staging-test", "direct-check"}},
		{TesterBuild, []string{"direct-check"}},
	} {
		t.Run(tc.tester, func(t *testing.T) {
			t.Parallel()
			b := &Bot{
				Modes: Modes{repo: ModePrint}, NewStagingTester: tc.tester, BuildTester: &BuildTester{},
				Results: func(context.Context, string, string, string, string, int) (IssueResults, error) {
					return IssueResults{
						Read: true, Failing: []string{"staging-test", "direct-check"},
						GroupTargets: []GroupTargetCheck{{ID: "staging-test", Target: "//pkg:test"}},
					}, nil
				},
			}
			results, err := b.readIssue(t.Context(), repo, false, pr, "head", "base")
			if err != nil || !results.Read || !slices.Equal(results.Failing, tc.want) {
				t.Fatalf("read issueresults = %+v, %v; want failures %v", results, err, tc.want)
			}
		})
	}
}
