package mergebot

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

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
				notReady, ready, judged, _ := b.notReadyAtConclusion(t.Context(), s, StagingPush{Run: 7, CompletedAt: at.Add(-admissionWait)}, at)
				if ready || !judged || len(notReady) != 1 || notReady[0].Number != 1 || notReady[0].Reason != LeftNotReady || notReady[0].Run != 7 || notReady[0].Test != tc.fact {
					t.Fatalf("conclusion = %+v, ready %t, judged %t; want #1 alone, not ready at run 7 for %q", notReady, ready, judged, tc.fact)
				}
				if !reflect.DeepEqual(notReady[0].Named, tc.named) {
					t.Errorf("the conclusion %q names %#v, want %#v", notReady[0].Test, notReady[0].Named, tc.named)
				}
				if _, named, err := b.landingMemberReady(t.Context(), s, b.latest[repo], s.Members[0], pr, "base", at); err == nil || !strings.Contains(err.Error(), tc.landing) || !reflect.DeepEqual(named, tc.named) {
					t.Fatalf("landing recheck = %v, which names %#v; want a refusal of %q that names %#v", err, named, tc.landing, tc.named)
				}
			})
		}
	}
}

// A member at its unchanged head with no admission row waits for the next window pass until
// admissionWait has passed since its run completed, then leaves, where the window's verdict there
// names no reason to leave it out (none, Free); a verdict that names one (a conflict with the
// default branch) makes it leave at once.
func TestAMemberWithNoAdmissionWaitsForTheWindowWithinItsBound(t *testing.T) {
	t.Parallel()
	const repo = "cybermonklabs/legion"
	at := time.Now()
	verdict := func(kind mergewindow.VerdictKind) []mergewindow.HeadVerdict {
		return []mergewindow.HeadVerdict{{Head: "head-1", PullRequests: []mergewindow.PullRequestVerdict{{Number: 1, Kind: kind}}}}
	}
	within := at.Add(-admissionWait + time.Second)
	for _, tc := range []struct {
		name      string
		heads     []mergewindow.HeadVerdict
		completed time.Time
		fact      string
		named     []int
	}{
		{"absent within the bound", nil, within, "", nil},
		{"absent within the bound, with a Free verdict", verdict(mergewindow.Free), within, "", nil},
		{"absent at the bound", nil, at.Add(-admissionWait), "no merge window admission at this head", []int{}},
		{"absent within the bound, with a verdict that names a reason", verdict(mergewindow.ConflictsWithBase), within, "no merge window admission at this head", []int{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := &Bot{Modes: Modes{repo: ModeStage}, Stagings: windowInputOnly{}, Now: func() time.Time { return at }}
			pr := mergewindow.PullRequest{Number: 1, Head: "head-1", BaseRef: "main", Rank: mergewindow.DeliveryRank{Known: true}}
			mergewindowtest.SetGitHubInputs(&pr, "base")
			StagingEvaluationForTest(b, repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: "base", PullRequests: []mergewindow.PullRequest{pr}, GitHubReadinessCompleteAt: &at},
				mergewindow.Evaluation{Judgement: 1, PassAt: at, InputFingerprint: "input", Heads: tc.heads})
			s := Staging{Repo: repo, Members: []Member{{Number: 1, Head: "head-1"}}}
			notReady, ready, judged, pending := b.notReadyAtConclusion(t.Context(), s, StagingPush{Run: 7, CompletedAt: tc.completed}, at)
			if tc.fact == "" {
				if ready || judged || !pending || len(notReady) != 0 {
					t.Fatalf("conclusion = %+v, ready %t, judged %t, pending %t; want a pending judgement and no departure", notReady, ready, judged, pending)
				}
				return
			}
			if ready || !judged || pending || len(notReady) != 1 || notReady[0].Number != 1 || notReady[0].Run != 7 || notReady[0].Test != tc.fact {
				t.Fatalf("conclusion = %+v, ready %t, judged %t, pending %t; want #1 alone, not ready at run 7 for %q", notReady, ready, judged, pending, tc.fact)
			}
			if !reflect.DeepEqual(notReady[0].Named, tc.named) {
				t.Errorf("the departure %q names %#v, want %#v", notReady[0].Test, notReady[0].Named, tc.named)
			}
		})
	}
}

// A member whose window verdict is Not judged after its wait for another pull request's facts
// passed its bound leaves at the conclusion and at the landing named Not judged with the verdict's
// line, whether the window gave it no admission or kept its admission and turned it Not judged,
// whose own reason is that of its earlier state. The line can name any pull request, so the
// departure's names are not known.
func TestAMemberWhosePeerReadEndedLeavesWithTheWindowsLine(t *testing.T) {
	t.Parallel()
	const repo = "cybermonklabs/legion"
	at := time.Now()
	const peerLine = "Not judged: #1 waits for GitHub's conflict result for #3"
	heads := []mergewindow.HeadVerdict{{Head: "head-1", PullRequests: []mergewindow.PullRequestVerdict{{Number: 1, Kind: mergewindow.NotJudged,
		PeerReadUntil: at.Add(-time.Second), Line: peerLine}}}}
	for _, tc := range []struct {
		name       string
		admissions []mergewindow.Admission
	}{
		{"no admission", nil},
		{"an admission kept as Not judged", []mergewindow.Admission{{Number: 1, Head: "head-1", Kind: mergewindow.NotJudged, Reason: "the reason of its earlier state"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := &Bot{Modes: Modes{repo: ModeLand}, Stagings: windowInputOnly{}, Now: func() time.Time { return at }}
			pr := mergewindow.PullRequest{Number: 1, Head: "head-1", BaseRef: "main", Rank: mergewindow.DeliveryRank{Known: true}}
			mergewindowtest.SetGitHubInputs(&pr, "base")
			StagingEvaluationForTest(b, repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: "base", PullRequests: []mergewindow.PullRequest{pr}, GitHubReadinessCompleteAt: &at},
				mergewindow.Evaluation{Judgement: 1, PassAt: at, InputFingerprint: "input", Heads: heads, Admissions: tc.admissions})
			s := Staging{Repo: repo, Members: []Member{{Number: 1, Head: "head-1"}}, Verdict: StagingPassed, TestedAt: at}
			want := string(LeftOutNotJudged) + ": " + peerLine
			notReady, ready, judged, pending := b.notReadyAtConclusion(t.Context(), s, StagingPush{Run: 7, CompletedAt: at}, at)
			if ready || !judged || pending || len(notReady) != 1 || notReady[0].Test != want || notReady[0].Named != nil {
				t.Fatalf("conclusion = %+v, ready %t, judged %t, pending %t; want #1 alone, not ready for %q, naming no known pull requests", notReady, ready, judged, pending, want)
			}
			if _, named, err := b.landingMemberReady(t.Context(), s, b.latest[repo], s.Members[0], pr, "base", at); err == nil || errors.Is(err, errLandingWaits) || !strings.Contains(err.Error(), "is not ready: "+want) || named != nil {
				t.Fatalf("landing recheck = %v, which names %#v; want a refusal for %q, naming no known pull requests", err, named, want)
			}
		})
	}
}

// A landing's recheck of a member at its unchanged head with no admission row waits for the
// next window pass until the window's read bound (mergewindow.GitHubReadBound) has passed since
// its staging's run passed (Staging.TestedAt), by the database's clock whatever the bot's own
// clock says, then refuses the member; a staging with no stored pass time, a window verdict that
// names why it leaves the member out, or a read place in the merge queue at its head refuses it at
// once, also where another fact of it is not read.
func TestALandingWaitsForAMissingAdmissionWithinItsBound(t *testing.T) {
	t.Parallel()
	const repo = "cybermonklabs/legion"
	at := time.Now()
	within := at.Add(-mergewindow.GitHubReadBound + time.Second)
	queued := []mergewindow.HeadVerdict{{Head: "head-1", PullRequests: []mergewindow.PullRequestVerdict{{Number: 1, Kind: mergewindow.Queued}}}}
	for _, tc := range []struct {
		name       string
		heads      []mergewindow.HeadVerdict
		inQueue    bool
		rankUnread bool
		tested     time.Time
		waits      bool
	}{
		{"within the bound", nil, false, false, within, true},
		{"at the bound", nil, false, false, at.Add(-mergewindow.GitHubReadBound), false},
		{"no stored pass time", nil, false, false, time.Time{}, false},
		{"within the bound, with a verdict that names a reason", queued, false, false, within, false},
		{"within the bound, in the merge queue at its head", nil, true, false, within, false},
		{"within the bound, in the merge queue at its head, its rank not read", nil, true, true, within, false},
	} {
		for _, skew := range []time.Duration{-time.Hour, time.Hour} {
			t.Run(fmt.Sprintf("%s/bot clock %s", tc.name, skew), func(t *testing.T) {
				t.Parallel()
				b := &Bot{Modes: Modes{repo: ModeLand}, Stagings: windowInputOnly{}, Now: func() time.Time { return at.Add(skew) }}
				pr := mergewindow.PullRequest{Number: 1, Head: "head-1", BaseRef: "main", Rank: mergewindow.DeliveryRank{Known: !tc.rankUnread}}
				mergewindowtest.SetGitHubInputs(&pr, "base")
				if tc.inQueue {
					pr.Queued, pr.QueueHead = true, pr.Head
				}
				StagingEvaluationForTest(b, repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: "base", PullRequests: []mergewindow.PullRequest{pr}, GitHubReadinessCompleteAt: &at},
					mergewindow.Evaluation{Judgement: 1, PassAt: at, InputFingerprint: "input", Heads: tc.heads})
				s := Staging{Repo: repo, Members: []Member{{Number: 1, Head: "head-1"}}, Verdict: StagingPassed, TestedAt: tc.tested}
				_, named, err := b.landingMemberReady(t.Context(), s, b.latest[repo], s.Members[0], pr, "base", at)
				if tc.waits {
					if !errors.Is(err, errLandingWaits) {
						t.Fatalf("landing recheck %s after the run passed = %v, which names %#v; want the landing to wait for the next window pass", at.Sub(tc.tested), err, named)
					}
					return
				}
				if err == nil || errors.Is(err, errLandingWaits) || !strings.Contains(err.Error(), "has no current window admission") || !reflect.DeepEqual(named, []int{}) {
					t.Fatalf("landing recheck = %v, which names %#v; want a refusal for no current window admission that names no one", err, named)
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
	if _, named, err := b.landingMemberReady(t.Context(), Staging{Repo: repo, Members: []Member{member}}, b.latest[repo], member, pr, "base", at); err == nil || !strings.Contains(err.Error(), "issue facts are unreadable") || named != nil {
		t.Fatalf("landing recheck = %v, which names %#v; want unreadable issue facts and names that are not known", err, named)
	}
}

// A failure post's title is cut at GitHub's bound of 255 bytes, at a character's start, and its
// summary holds the whole reason where it fits GitHub's summary bound, else the reason cut there
// at a character's start, before the summary's fixed end.
func TestAFailurePostFitsGitHubsBounds(t *testing.T) {
	t.Parallel()
	const prefix = "not merged: member #1 has no current window admission: "
	reason := "member #1 has no current window admission: x" + strings.Repeat("é", 200)
	post := notMergedPost("head-1", "merge-bot-staging-x-1", reason)
	if want := prefix + "x" + strings.Repeat("é", 99); post.Title != want {
		t.Errorf("failure post title = %q (%d bytes); want %q (%d bytes), cut before the character that crosses byte 255", post.Title, len(post.Title), want, len(want))
	}
	if !strings.Contains(post.Summary, reason) {
		t.Errorf("failure post summary = %q; want the whole reason", post.Summary)
	}
	long := "x" + strings.Repeat("é", mergewindow.MaxSummaryBytes)
	post = notMergedPost("head-1", "merge-bot-staging-x-1", long)
	if len(post.Summary) > mergewindow.MaxSummaryBytes || !utf8.ValidString(post.Summary) || !strings.HasPrefix(post.Summary, "not merged: x") || !strings.HasSuffix(post.Summary, "the merge bot posts merge-bot success on its head only right before it merges it.") {
		t.Errorf("failure post summary of %d bytes, valid text %t; want at most %d bytes of valid text that starts with the reason and ends with its fixed end",
			len(post.Summary), utf8.ValidString(post.Summary), mergewindow.MaxSummaryBytes)
	}
}

// A member that leaves for want of a window admission names why the window leaves it out: the
// Reason of its Unadmitted row at its head, else the line of a verdict there that names a reason,
// after the fact "no merge window admission at this head". Such a reason copies text that can name
// any pull request, so the departure's names are not known (nil). A landing that stops for the
// same want names the same reason. With neither, the fact stands alone and names no one. A reason
// too long for a GitHub check title still gives a failure post GitHub takes (notMergedPost).
func TestADepartureForAMissingAdmissionNamesTheWindowsReason(t *testing.T) {
	t.Parallel()
	const repo = "cybermonklabs/legion"
	at := time.Now()
	const why = "it shares its head with #9, which its head's check does not free"
	const line = "Conflicts with main: #1's change conflicts with main"
	rows := []mergewindow.Unadmitted{{Number: 1, Head: "head-0", Kind: mergewindow.NotJudged, Reason: "its head moved from head-0 to head-1", Refused: true},
		{Number: 1, Head: "head-1", Kind: mergewindow.Free, Reason: why}}
	conflict := []mergewindow.HeadVerdict{{Head: "head-1", PullRequests: []mergewindow.PullRequestVerdict{{Number: 1, Kind: mergewindow.ConflictsWithBase, Line: line}}}}
	long := "x" + strings.Repeat("é", 200)
	for _, tc := range []struct {
		name       string
		heads      []mergewindow.HeadVerdict
		unadmitted []mergewindow.Unadmitted
		completed  time.Time
		reason     string
	}{
		{"an unadmitted row", nil, rows, at.Add(-admissionWait), why},
		{"a verdict that names a reason", conflict, nil, at, line},
		{"a reason too long for a check title", nil, []mergewindow.Unadmitted{{Number: 1, Head: "head-1", Reason: long}}, at.Add(-admissionWait), long},
		{"neither", nil, nil, at.Add(-admissionWait), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := &Bot{Modes: Modes{repo: ModeLand}, Stagings: windowInputOnly{}, Now: func() time.Time { return at }}
			pr := mergewindow.PullRequest{Number: 1, Head: "head-1", BaseRef: "main", Rank: mergewindow.DeliveryRank{Known: true}}
			mergewindowtest.SetGitHubInputs(&pr, "base")
			StagingEvaluationForTest(b, repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: "base", PullRequests: []mergewindow.PullRequest{pr}, GitHubReadinessCompleteAt: &at},
				mergewindow.Evaluation{Judgement: 1, PassAt: at, InputFingerprint: "input", Heads: tc.heads, Unadmitted: tc.unadmitted})
			s := Staging{Repo: repo, Members: []Member{{Number: 1, Head: "head-1"}}}
			fact, landing, named := "no merge window admission at this head", "member #1 has no current window admission", []int{}
			if tc.reason != "" {
				fact, landing, named = fact+": "+tc.reason, landing+": "+tc.reason, nil
			}
			notReady, ready, judged, pending := b.notReadyAtConclusion(t.Context(), s, StagingPush{Run: 7, CompletedAt: tc.completed}, at)
			if ready || !judged || pending || len(notReady) != 1 || notReady[0].Test != fact || !reflect.DeepEqual(notReady[0].Named, named) {
				t.Fatalf("conclusion = %+v, ready %t, judged %t, pending %t; want #1 alone, not ready for %q, naming %#v", notReady, ready, judged, pending, fact, named)
			}
			_, gotNamed, err := b.landingMemberReady(t.Context(), s, b.latest[repo], s.Members[0], pr, "base", at)
			if err == nil || err.Error() != landing || !reflect.DeepEqual(gotNamed, named) {
				t.Fatalf("landing recheck = %v, which names %#v; want %q, naming %#v", err, gotNamed, landing, named)
			}
			post := notMergedPost("head-1", "merge-bot-staging-x-1", err.Error())
			if len(post.Title) > 255 || !utf8.ValidString(post.Title) || !strings.HasPrefix(post.Title, "not merged: member #1") {
				t.Errorf("failure post title = %q (%d bytes); want at most 255 bytes of valid text that names the member", post.Title, len(post.Title))
			}
			if !strings.Contains(post.Summary, err.Error()) {
				t.Errorf("failure post summary = %q; want the whole reason %q", post.Summary, err.Error())
			}
		})
	}
}

// A member with no admission at its unchanged head, within the bound by both the run's
// completion and the staging's pass time, leaves the staging and the landing at once where its
// Unadmitted row there is Refused, naming the row's reason, and waits for a later pass where it is
// not: a fact the window could not read, or no rule named.
func TestAMemberWaitsForAnAdmissionOnlyWhereItsUnadmittedRowRefusesNothing(t *testing.T) {
	t.Parallel()
	const repo = "cybermonklabs/legion"
	at := time.Now()
	within := at.Add(-admissionWait + time.Second)
	const trunk = "its stack lands on dev, not on main"
	for _, tc := range []struct {
		name  string
		row   mergewindow.Unadmitted
		waits bool
	}{
		{"a refused row", mergewindow.Unadmitted{Number: 1, Head: "head-1", Kind: mergewindow.Free, Reason: trunk, Refused: true}, false},
		{"a row of a fact not read", mergewindow.Unadmitted{Number: 1, Head: "head-1", Kind: mergewindow.NotJudged,
			Reason: "its head keeps its published check as it is: the recorded merge queue names a pull request at it whose place is not read"}, true},
		{"a row that names no rule", mergewindow.Unadmitted{Number: 1, Head: "head-1", Kind: mergewindow.Free,
			Reason: "no rule of the window's pass names why the admission list leaves it out"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := &Bot{Modes: Modes{repo: ModeLand}, Stagings: windowInputOnly{}, Now: func() time.Time { return at }}
			pr := mergewindow.PullRequest{Number: 1, Head: "head-1", BaseRef: "main", Rank: mergewindow.DeliveryRank{Known: true}}
			mergewindowtest.SetGitHubInputs(&pr, "base")
			heads := []mergewindow.HeadVerdict{{Head: "head-1", PullRequests: []mergewindow.PullRequestVerdict{{Number: 1, Kind: tc.row.Kind}}}}
			StagingEvaluationForTest(b, repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: "base", PullRequests: []mergewindow.PullRequest{pr}, GitHubReadinessCompleteAt: &at},
				mergewindow.Evaluation{Judgement: 1, PassAt: at, InputFingerprint: "input", Heads: heads, Unadmitted: []mergewindow.Unadmitted{tc.row}})
			s := Staging{Repo: repo, Members: []Member{{Number: 1, Head: "head-1"}}, Verdict: StagingPassed, TestedAt: within}
			notReady, ready, judged, pending := b.notReadyAtConclusion(t.Context(), s, StagingPush{Run: 7, CompletedAt: within}, at)
			_, named, err := b.landingMemberReady(t.Context(), s, b.latest[repo], s.Members[0], pr, "base", at)
			if tc.waits {
				if ready || judged || !pending || len(notReady) != 0 {
					t.Errorf("conclusion = %+v, ready %t, judged %t, pending %t; want a pending judgement and no departure", notReady, ready, judged, pending)
				}
				if !errors.Is(err, errLandingWaits) {
					t.Errorf("landing recheck = %v, which names %#v; want the landing to wait for the next window pass", err, named)
				}
				return
			}
			if fact := "no merge window admission at this head: " + tc.row.Reason; ready || !judged || pending || len(notReady) != 1 || notReady[0].Test != fact || notReady[0].Named != nil {
				t.Errorf("conclusion = %+v, ready %t, judged %t, pending %t; want #1 alone, not ready for %q, naming names not known", notReady, ready, judged, pending, fact)
			}
			if want := "member #1 has no current window admission: " + tc.row.Reason; err == nil || err.Error() != want || named != nil {
				t.Errorf("landing recheck = %v, which names %#v; want %q, naming names not known", err, named, want)
			}
		})
	}
}

// A landing that stops for a member whose head moved names both heads.
func TestALandingNamesBothHeadsOfAMemberWhoseHeadMoved(t *testing.T) {
	t.Parallel()
	const repo = "cybermonklabs/legion"
	at := time.Now()
	b := &Bot{Modes: Modes{repo: ModeLand}, Stagings: windowInputOnly{}, Now: func() time.Time { return at }}
	pr := mergewindow.PullRequest{Number: 1, Head: "head-2", BaseRef: "main", Rank: mergewindow.DeliveryRank{Known: true}}
	mergewindowtest.SetGitHubInputs(&pr, "base")
	StagingEvaluationForTest(b, repo, mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: "base", PullRequests: []mergewindow.PullRequest{pr}, GitHubReadinessCompleteAt: &at},
		mergewindow.Evaluation{Judgement: 1, PassAt: at, InputFingerprint: "input"})
	s := Staging{Repo: repo, Members: []Member{{Number: 1, Head: "head-1"}}}
	const want = "member #1 head changed: its head moved from head-1 to head-2"
	if _, named, err := b.landingMemberReady(t.Context(), s, b.latest[repo], s.Members[0], pr, "base", at); err == nil || err.Error() != want || !reflect.DeepEqual(named, []int{}) {
		t.Fatalf("landing recheck = %v, which names %#v; want %q, naming no one", err, named, want)
	}
}
