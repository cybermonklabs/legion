package mergebot

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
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
	const numbered = "Compatibility with PR #42"
	for _, mode := range []string{ModeStage, ModeLand} {
		for _, tc := range []struct {
			name    string
			heads   []mergewindow.HeadVerdict
			failed  string
			fact    string
			landing string
			named   []int
			ownCI   *OwnCI
			noRun   bool
		}{
			{"held", held, "", string(LeftOutHeld), "is not ready: held", []int{}, nil, false},
			{"absent", nil, "", "no merge window admission at this head", "has no current window admission", []int{}, nil, false},
			{"failed a required ci check", nil, CICheck, "check_not_passed: ci", "is not ready: check_not_passed: ci", nil, nil, false},
			{"failed a required ci-ok check", nil, CIOKCheck, "ci_ok_not_passed", "is not ready: ci_ok_not_passed", nil, nil, false},
			{"failed a required check whose name holds a number", nil, numbered, "check_not_passed: " + numbered, "is not ready: check_not_passed: " + numbered, nil, nil, false},
			{"required ci has no run", nil, CICheck, "check_not_passed: ci", "is not ready: check_not_passed: ci", nil, nil, true},
			{"required ci-ok has no run", nil, CIOKCheck, "ci_ok_not_passed", "is not ready: ci_ok_not_passed", nil, nil, true},
			{"a required check whose name holds a number has no run", nil, numbered, "check_not_passed: " + numbered, "is not ready: check_not_passed: " + numbered, nil, nil, true},
			{"failed its own ci", nil, "", "check_not_passed: ci", "is not ready: check_not_passed: ci", []int{}, &OwnCI{State: OwnCINotPassed}, false},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				b := &Bot{Modes: Modes{repo: mode}, Stagings: windowInputOnly{}}
				if tc.ownCI != nil {
					b.OwnCI = func(context.Context, string, int, string, string) OwnCI {
						return *tc.ownCI
					}
				}
				at := time.Now()
				pr := mergewindow.PullRequest{Number: 1, Head: "head-1", BaseRef: "main", Rank: mergewindow.DeliveryRank{Known: true},
					GitHubReadiness: &mergewindow.GitHubReadiness{Head: "head-1", BaseRef: "main", Base: "base", Review: "NONE", Conflict: mergewindow.MergeableYes,
						Rules: &mergewindow.GitHubReadinessRules{Ref: "main", Checks: mergewindow.BranchRules{Read: true}}}}
				evaluation := mergewindow.Evaluation{Judgement: 1, PassAt: at, InputFingerprint: "input", Heads: tc.heads}
				if tc.failed != "" || tc.ownCI != nil {
					mergewindowtest.SetGitHubInputs(&pr, "base")
					if tc.failed != "" {
						o := pr.GitHubReadiness
						o.Rules.Required = []string{tc.failed}
						o.Rules.Checks.CheckApps = map[string][]int64{tc.failed: {mergewindowtest.RequiredCheckApp}}
						o.HeadChecks.Contexts = nil
						if !tc.noRun {
							o.HeadChecks.Contexts = []mergewindow.GitHubCheckEvidence{{Name: tc.failed, Run: 1, App: mergewindowtest.RequiredCheckApp, State: "COMPLETED", Conclusion: "FAILURE"}}
						}
					}
					evaluation.Admissions = []mergewindow.Admission{{Number: 1, Head: "head-1", Kind: mergewindow.Free}}
				}
				StagingEvaluationForTest(b, repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: "base", PullRequests: []mergewindow.PullRequest{pr}, GitHubReadinessCompleteAt: &at}, evaluation)
				s := Staging{Repo: repo, Members: []Member{{Number: 1, Head: "head-1"}}}
				notReady, ready, judged, _ := b.notReadyAtConclusion(t.Context(), s, 7)
				if ready || !judged || len(notReady) != 1 || notReady[0].Number != 1 || notReady[0].Reason != LeftNotReady || notReady[0].Run != 7 || notReady[0].Test != tc.fact {
					t.Fatalf("conclusion = %+v, ready %t, judged %t; want #1 alone, not ready at run 7 for %q", notReady, ready, judged, tc.fact)
				}
				if !reflect.DeepEqual(notReady[0].Named, tc.named) {
					t.Errorf("the conclusion %q names %#v, want %#v", notReady[0].Test, notReady[0].Named, tc.named)
				}
				if _, named, err := b.landingMemberReady(t.Context(), s, b.latest[repo], s.Members[0], pr, "base"); err == nil || !strings.Contains(err.Error(), tc.landing) || !reflect.DeepEqual(named, tc.named) {
					t.Fatalf("landing recheck = %v, which names %#v; want a refusal of %q that names %#v", err, named, tc.landing, tc.named)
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

func TestALandingDoesNotKnowWhomAFailedReadOfItsIssueNames(t *testing.T) {
	t.Parallel()
	const repo = "cybermonklabs/legion"
	b := &Bot{Modes: Modes{repo: ModePrint}, Stagings: windowInputOnly{}}
	at := time.Now()
	pr := mergewindow.PullRequest{Number: 1, Head: "head-1", BaseRef: "main", Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "TEST-1"}}
	mergewindowtest.SetGitHubInputs(&pr, "base")
	StagingEvaluationForTest(b, repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: "base", PullRequests: []mergewindow.PullRequest{pr}, GitHubReadinessCompleteAt: &at},
		mergewindow.Evaluation{Judgement: 1, PassAt: at, InputFingerprint: "input", Admissions: []mergewindow.Admission{{Number: 1, Head: "head-1", Kind: mergewindow.Free}}})
	member := Member{Number: 1, Head: "head-1"}
	if _, named, err := b.landingMemberReady(t.Context(), Staging{Repo: repo, Members: []Member{member}}, b.latest[repo], member, pr, "base"); err == nil || !strings.Contains(err.Error(), "issue facts are unreadable") || named != nil {
		t.Fatalf("landing recheck = %v, which names %#v; want unreadable issue facts and names that are not known", err, named)
	}
}

func TestALayerThatWaitsForItsGitHubStackStaysForTheLandingAtTheConclusionOfItsTestInLandMode(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	at := time.Now()
	lower := mergewindow.PullRequest{Number: 1, Head: "head-1", BaseRef: "main", HeadRef: "branch-1", StackKnown: true, Rank: mergewindow.DeliveryRank{Known: true}}
	mergewindowtest.SetGitHubInputs(&lower, "base")
	upper := mergewindow.PullRequest{Number: 2, Head: "head-2", BaseRef: "branch-1", HeadRef: "branch-2", StackKnown: true, Rank: mergewindow.DeliveryRank{Known: true}}
	mergewindowtest.SetGitHubInputs(&upper, "head-1")
	upper.GitHubReadiness.Review = "NONE"
	rules := *upper.GitHubReadiness.Rules
	rules.Ref, rules.Reviews = "main", mergewindow.ReviewRules{Approvals: 1}
	rules.Checks.Version = mergewindowtest.RulesVersion(rules)
	upper.GitHubReadiness.Rules = &rules
	for _, mode := range []string{ModeLand, ModeStage} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			b := &Bot{Modes: Modes{repo: mode}, Stagings: windowInputOnly{}}
			StagingEvaluationForTest(b, repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: "base",
				PullRequests: []mergewindow.PullRequest{lower, upper}, GitHubReadinessCompleteAt: &at},
				mergewindow.Evaluation{Judgement: 1, PassAt: at, InputFingerprint: "input",
					Admissions: []mergewindow.Admission{{Number: 1, Head: "head-1", Kind: mergewindow.Free}},
					Heads: []mergewindow.HeadVerdict{{Head: "head-2", Conclusion: "action_required", PullRequests: []mergewindow.PullRequestVerdict{{
						Number: 2, Kind: mergewindow.NotJudged, Line: "Not judged: #2 waits for its review decision under main's rules, which GitHub gives once #2 is a layer of a GitHub stack"}}}}})
			s := Staging{Repo: repo, Members: []Member{{Number: 1, Head: "head-1"}, {Number: 2, Head: "head-2", Lower: 1}}}
			notReady, ready, judged, _ := b.notReadyAtConclusion(t.Context(), s, 7)
			if mode == ModeLand && (!ready || !judged || len(notReady) != 0) {
				t.Fatalf("in land mode the conclusion = %+v, ready %t, judged %t; want #2, which waits only for the review decision of its GitHub stack, kept for the landing to make the stack", notReady, ready, judged)
			}
			if mode == ModeStage && (ready || len(notReady) != 1 || notReady[0].Number != 2) {
				t.Fatalf("in stage mode the conclusion = %+v, ready %t; want #2 not ready", notReady, ready)
			}
		})
	}
}
