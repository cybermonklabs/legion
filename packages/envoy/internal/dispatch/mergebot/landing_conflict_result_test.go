package mergebot_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

const notMergeable = `HTTP 405: {"message":"Pull Request is not mergeable"}`

func (w *waitingLanding) noConflictResult(numbers ...int) {
	e := &w.readiness.Evaluation
	for _, number := range numbers {
		o := *w.pull(number).GitHubReadiness
		o.Conflict, o.MergeabilityPending, o.MergeCommit, o.MergeChecks = mergewindow.MergeableUnknown, true, "", nil
		w.pull(number).GitHubReadiness = &o
		e.Admissions = slices.DeleteFunc(slices.Clone(e.Admissions), func(a mergewindow.Admission) bool { return a.Number == number })
		e.Heads = append(e.Heads, mergewindow.HeadVerdict{Head: w.pull(number).Head, PullRequests: []mergewindow.PullRequestVerdict{
			{Number: number, Kind: mergewindow.NotJudged, Unread: []string{fmt.Sprintf("GitHub's conflict result for #%d", number)}}}})
	}
}

func (w *waitingLanding) requireMerges(t *testing.T, when string, want ...string) {
	t.Helper()
	if got := w.g.merges(); !slices.Equal(got, want) {
		t.Fatalf("%s: merge calls = %v, want %v; failure=%q\n%s", when, got, want, landingFailureOf(t, w.stagingRig, w.staging), w.logs.String())
	}
}

// GitHub can give no conflict result for a pull request for hours. The landing waits one minute for
// that of the unit it merges next, and then asks GitHub with the merge call itself.
func TestALandingMergesWithoutAConflictResultGitHubNeverGives(t *testing.T) {
	w := newWaitingLanding(t, 2)
	w.noConflictResult(1, 2)
	w.step(t)
	w.stepAfter(t, mergebot.MergeCallWait-time.Second)
	w.requireMerges(t, "in the first minute")
	w.stepAfter(t, time.Second)
	w.requireMerges(t, "after a minute", "merge #1 head-1")
	w.landSteps(t, w.g, 1)
	w.requireMerges(t, "right after the first merge", "merge #1 head-1")
	w.stepAfter(t, mergebot.MergeCallWait)
	w.requireMerges(t, "a minute after the first merge", "merge #1 head-1", "merge #2 head-2")
	if !landed(t, w.stagingRig) {
		t.Fatal("the landing did not end after its last merge")
	}
}

// Only the unit that merges next needs its conflict result: the one of a later member can change
// with each merge before it.
func TestALandingMergesWhileALaterMemberHasNoConflictResult(t *testing.T) {
	w := newWaitingLanding(t, 2)
	w.noConflictResult(2)
	w.step(t)
	w.requireMerges(t, "with no conflict result for the later member", "merge #1 head-1")
}

// GitHub's refusal of a merge call ends nothing while main stands: the bot takes its success back
// and calls again a minute later, with or without a conflict result.
func TestALandingCallsAgainAfterGitHubRefusesItsMerge(t *testing.T) {
	for _, row := range []struct {
		name     string
		noResult bool
		refusal  string
	}{
		{"with no conflict result", true, notMergeable},
		{"with a conflict result", false, `HTTP 405: {"message":"Repository rule violations found"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 2)
			if row.noResult {
				w.noConflictResult(1)
			}
			w.g.refuse[1] = row.refusal
			w.step(t)
			if row.noResult {
				w.requireMerges(t, "before a minute")
				w.stepAfter(t, mergebot.MergeCallWait)
			}
			w.requireMerges(t, "at the first call", "merge #1 head-1")
			w.requireOpen(t, "after a refusal")
			if w.g.check("head-1") != "failure" || !strings.Contains(w.g.text("head-1"), row.refusal) {
				t.Fatalf("the head keeps a success, or does not show GitHub's words: %q %q", w.g.check("head-1"), w.g.text("head-1"))
			}
			w.stepAfter(t, mergebot.MergeCallWait-time.Second)
			w.requireMerges(t, "in the minute after the refusal", "merge #1 head-1")
			delete(w.g.refuse, 1)
			w.stepAfter(t, time.Second)
			w.requireMerges(t, "a minute after the refusal", "merge #1 head-1", "merge #1 head-1")
			w.landSteps(t, w.g, 1)
			if !landed(t, w.stagingRig) || len(w.all(t)) != 1 {
				t.Fatalf("the landing did not go on after GitHub accepted the merge: %v", w.g.calls)
			}
		})
	}
}

// Where GitHub refuses each call, the landing calls once per LandingWaitLimit after the second one,
// and warns in GitHub's words. It ends once the bot's next group goes on without the member.
func TestALandingThatGitHubRefusesEachTimeEndsForItsMemberAlone(t *testing.T) {
	const call = "merge #1 head-1"
	w := newWaitingLanding(t, 2)
	w.g.refuse[1] = notMergeable
	w.step(t)
	w.stepAfter(t, mergebot.MergeCallWait)
	w.requireMerges(t, "after a minute", call, call)
	w.stepAfter(t, mergebot.LandingWaitLimit-time.Second)
	w.requireMerges(t, "less than the limit after the second refusal", call, call)
	w.stepAfter(t, time.Second)
	w.requireMerges(t, "at the limit after the second refusal", call, call, call)
	w.requireOpen(t, "after three refusals, with every member in the next group,")
	if len(logLines(w.logs.String(), "landing stands still", "GitHub refused the merge of #1")) == 0 {
		t.Fatalf("the bot did not warn in GitHub's words:\n%s", w.logs.String())
	}
	w.nextGroup(t, 2)
	w.stepAfter(t, time.Second)
	w.requireMerges(t, "once the next group goes without the member", call, call, call)
	w.requireLeft(t, 1, "no merge for 10 minutes: GitHub refused the merge of #1: "+notMergeable)
	if len(w.told) != 1 || w.told[0].Number != 1 || w.told[0].Head != "head-1" || w.told[0].Refused != notMergeable {
		t.Fatalf("the issues were told %+v, want one notice of #1 in GitHub's words for three refusals", w.told)
	}
}

// A conflict that GitHub reports after it refused a call takes the member out at the next step, with
// no second call.
func TestALandingEndsForAMemberThatGitHubFindsInConflictAfterARefusal(t *testing.T) {
	w := newWaitingLanding(t, 2)
	w.noConflictResult(1)
	w.g.refuse[1] = notMergeable
	w.step(t)
	w.stepAfter(t, mergebot.MergeCallWait)
	w.requireOpen(t, "after a refusal with no conflict result")
	o := *w.pull(1).GitHubReadiness
	o.Conflict, o.MergeabilityPending = mergewindow.MergeableConflicting, false
	w.pull(1).GitHubReadiness = &o
	w.stepAfter(t, time.Second)
	w.requireMerges(t, "after the conflict", "merge #1 head-1")
	w.requireLeft(t, 1, "member #1 is not ready: ")
}

// The journal holds the refusals, so a bot that restarts after one waits a minute again and then
// counts its call as the second.
func TestALandingCountsARefusalAcrossARestart(t *testing.T) {
	const call = "merge #1 head-1"
	w := newWaitingLanding(t, 2)
	w.g.refuse[1] = notMergeable
	w.step(t)
	mergebot.RestartForTest(w.b)
	w.step(t)
	w.stepAfter(t, mergebot.MergeCallWait-time.Second)
	w.requireMerges(t, "in the minute after the restart", call)
	w.stepAfter(t, time.Second)
	w.requireMerges(t, "a minute after the restart", call, call)
	w.stepAfter(t, mergebot.LandingWaitLimit-time.Second)
	w.requireMerges(t, "less than the limit after the second refusal", call, call)
}

// A required check can stand on GitHub's test merge alone, which comes with the conflict result. With
// no result the head cannot show whether it passed, so the landing sends no merge call for it.
func TestALandingWaitsForARequiredCheckThatOnlyTheTestMergeShows(t *testing.T) {
	const check = "merge-ref-check"
	w := newWaitingLanding(t, 2)
	for _, number := range []int{1, 2} {
		o := w.pull(number).GitHubReadiness
		o.Rules.Required = append(slices.Clone(o.Rules.Required), check)
		o.Rules.Checks.CheckApps[check] = []int64{mergewindowtest.RequiredCheckApp}
		o.MergeChecks.Contexts = append(o.MergeChecks.Contexts, mergewindow.GitHubCheckEvidence{Name: check, Run: 9, App: mergewindowtest.RequiredCheckApp, State: "COMPLETED", Conclusion: "SUCCESS"})
	}
	w.noConflictResult(1)
	w.step(t)
	w.nextGroup(t, 2)
	w.stepAfter(t, mergebot.LandingWaitLimit-time.Second)
	w.requireOpen(t, "before the limit")
	w.stepAfter(t, time.Second)
	w.requireMerges(t, "at the limit")
	w.requireLeft(t, 1, "no merge for 10 minutes: the head of #1 does not show the required check "+check)
}
