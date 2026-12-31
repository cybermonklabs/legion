package mergebot

import (
	"context"
	"errors"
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
				notReady, ready, judged, _ := b.notReadyAtConclusion(t.Context(), s, 7, time.Time{})
				if ready || !judged || len(notReady) != 1 || notReady[0].Number != 1 || notReady[0].Reason != LeftNotReady || notReady[0].Run != 7 || notReady[0].Test != tc.fact {
					t.Fatalf("conclusion = %+v, ready %t, judged %t; want #1 alone, not ready at run 7 for %q", notReady, ready, judged, tc.fact)
				}
				if !reflect.DeepEqual(notReady[0].Named, tc.named) {
					t.Errorf("the conclusion %q names %#v, want %#v", notReady[0].Test, notReady[0].Named, tc.named)
				}
				if _, named, err := b.landingMemberReady(t.Context(), s, b.latest[repo], s.Members[0], pr, "base", time.Time{}); err == nil || !strings.Contains(err.Error(), tc.landing) || !reflect.DeepEqual(named, tc.named) {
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

// A member whose checks the window has not read waits for them, not for a failing check that the
// group's own build proves: under the build tester the issue's staging target checks are left out
// before the bot asks whether a failed issue fact ends the wait, as for any read of the issue.
// Under the GitHub tester the same failure ends the wait at once.
func TestAMemberWithUnreadChecksWaitsForAStagingTargetCheckOnlyUnderTheBuildTester(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	for _, tc := range []struct {
		tester string
		wait   bool
	}{
		{TesterBuild, true},
		{TesterGitHub, false},
	} {
		t.Run(tc.tester, func(t *testing.T) {
			t.Parallel()
			b := &Bot{
				Modes: Modes{repo: ModePrint}, Stagings: windowInputOnly{},
				Results: func(context.Context, string, string, string, string, int) (IssueResults, error) {
					return IssueResults{
						Read: true, AcceptanceRequired: true, AcceptancePassed: true, Failing: []string{"staging-test"},
						GroupTargets: []GroupTargetCheck{{ID: "staging-test", Target: "//pkg:test"}},
					}, nil
				},
			}
			at := time.Now()
			pr := mergewindow.PullRequest{Number: 1, Head: "head-1", BaseRef: "main", Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "BUG-1"}}
			mergewindowtest.SetGitHubInputs(&pr, "base")
			pr.GitHubReadiness.HeadChecks = nil
			StagingEvaluationForTest(b, repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: "base", PullRequests: []mergewindow.PullRequest{pr}, GitHubReadinessCompleteAt: &at},
				mergewindow.Evaluation{Judgement: 1, PassAt: at, InputFingerprint: "input"})
			member := Member{Number: 1, Head: "head-1"}
			s := Staging{Repo: repo, Tester: tc.tester, Members: []Member{member}, Pushes: []StagingPush{{N: 1, CompletedAt: at}}}
			seen := b.latest[repo]
			r, _, err := b.readStagedMember(t.Context(), s, &seen, pr, member, "base", at.Add(time.Minute))
			if tc.wait {
				if !errors.Is(err, errPeerReadPending) {
					t.Fatalf("a minute into the wait, the read of #1 with unread checks and a failing staging target check = %+v, %v; want a wait for the window", r, err)
				}
				return
			}
			if err != nil || r.Ready || r.Reason != LeftOutIssueResultsNotPassed {
				t.Fatalf("a minute into the wait, the read of #1 with unread checks and a failing check = %+v, %v; want %s at once", r, err, LeftOutIssueResultsNotPassed)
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
	if _, named, err := b.landingMemberReady(t.Context(), Staging{Repo: repo, Members: []Member{member}}, b.latest[repo], member, pr, "base", time.Time{}); err == nil || !strings.Contains(err.Error(), "issue facts are unreadable") || named != nil {
		t.Fatalf("landing recheck = %v, which names %#v; want unreadable issue facts and names that are not known", err, named)
	}
}
