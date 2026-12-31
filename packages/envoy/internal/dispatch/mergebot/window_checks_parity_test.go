//go:build testhooks

package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestWindowAndBotExcludeAFailedRulesetCheckBeforeHoldingOthers(t *testing.T) {
	t.Parallel()
	high, low := readyPull(1, 1), readyPull(2, 2)
	setRequiredGitHubCheck(&high, "check-metadata", "FAILURE")
	setRequiredGitHubCheck(&low, "check-metadata", "SUCCESS")
	in := botInput([]mergewindow.PullRequest{high, low}, 4)
	requireLowerFree(t, in.Snapshot)
	bot := mergebot.Build(in)
	if len(bot.LeftOut) != 1 || bot.LeftOut[0].Number != 1 || bot.LeftOut[0].Check != "check-metadata" {
		t.Fatalf("bot group = %+v", bot)
	}
}

func TestWindowAndBotShareObservedCheckPolicyAcrossModes(t *testing.T) {
	t.Parallel()
	for _, check := range []string{"check-metadata", "ci-ok"} {
		for _, mode := range []string{mergebot.ModeOff, mergebot.ModePrint, mergebot.ModeStage, mergebot.ModeLand} {
			t.Run(check+"/"+mode, func(t *testing.T) {
				high, low := readyPull(1, 1), readyPull(2, 2)
				setRequiredGitHubCheck(&high, check, "FAILURE")
				setRequiredGitHubCheck(&low, check, "SUCCESS")
				in := botInput([]mergewindow.PullRequest{high, low}, 4)
				in.Mode = mode
				in.Snapshot.Producer = mergewindow.AdmissionProducer{App: mergewindow.MergeBotApp, Check: checknames.MergeWindowCheck}
				if mode != mergebot.ModeOff {
					in.Snapshot.Producer = mergebot.CheckProducer()
					in.Snapshot.Admission, in.Snapshot.BotRoute = mergewindow.RequireHeadCIOK, true
				}
				requireLowerFree(t, in.Snapshot)
				bot := mergebot.Build(in)
				if !slices.ContainsFunc(bot.LeftOut, func(left mergebot.LeftOut) bool {
					return left.Number == 1 && (left.Check == check || check == "ci-ok" && left.Reason == mergebot.LeftOutCIOKNotPassed)
				}) {
					t.Fatalf("bot did not refuse %s: %+v", check, bot)
				}
			})
		}
	}
}

func TestBotChecksDoNotChangeTheApprovalSource(t *testing.T) {
	t.Parallel()
	high, low := readyPull(1, 1), readyPull(2, 2)
	for _, p := range []*mergewindow.PullRequest{&high, &low} {
		o := p.GitHubReadiness
		o.Rules.Required = append(o.Rules.Required, checknames.DispatchVerificationCheck)
		o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
			Name: checknames.DispatchVerificationCheck, Run: 10, App: mergewindowtest.DispatchApp, State: "COMPLETED", Conclusion: "SUCCESS",
		})
	}
	high.GitHubReadiness.Review = "REVIEW_REQUIRED"
	in := botInput([]mergewindow.PullRequest{high, low}, 4)
	in.Snapshot.Producer.DispatchApp = mergewindowtest.DispatchApp
	requireLowerFree(t, in.Snapshot)
	bot := mergebot.Build(in)
	if !slices.ContainsFunc(bot.LeftOut, func(left mergebot.LeftOut) bool {
		return left.Number == 1 && left.Reason == mergebot.LeftOutNotApproved
	}) {
		t.Fatalf("bot accepted a check in place of review approval: %+v", bot)
	}
}

func setRequiredGitHubCheck(p *mergewindow.PullRequest, name, conclusion string) {
	o := p.GitHubReadiness
	if !slices.Contains(o.Rules.Required, name) {
		o.Rules.Required = append(o.Rules.Required, name)
	}
	o.Rules.Checks.CheckApps[name] = []int64{15368}
	o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
		Name: name, Run: 10, App: 15368, State: "COMPLETED", Conclusion: conclusion,
	})
}

func requireLowerFree(t *testing.T, s mergewindow.Snapshot) {
	t.Helper()
	answers := make(mergewindow.Answers)
	for _, q := range mergewindow.Needed(s) {
		answers[mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{
			Question: q, Verdict: conflicts.VerdictConflict, Method: conflicts.MethodVersion,
		}
	}
	window := mergewindow.Evaluate(s, answers)
	if !slices.ContainsFunc(window.Admissions, func(a mergewindow.Admission) bool { return a.Number == 2 && a.Kind == mergewindow.Free }) {
		t.Fatalf("the unready higher head held the lower head: %+v", window.Admissions)
	}
}
