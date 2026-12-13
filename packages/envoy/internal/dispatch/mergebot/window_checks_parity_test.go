package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

func TestWindowAndBotExcludeFailedPrivateNamesBeforeHoldingOthers(t *testing.T) {
	high, low := readyPull(1, 1), readyPull(2, 2)
	high.PassedChecks = []string{"ci-ok", "pr-title", "legion-verdict"}
	high.SuccessfulChecks = []string{"ci-ok", "pr-title", "legion-verdict"}
	high.FailedChecks = []string{"private-names"}
	low.PassedChecks = []string{"ci-ok", "pr-title", "private-names", "legion-verdict"}
	low.SuccessfulChecks = append([]string(nil), low.PassedChecks...)
	in := botInput([]mergewindow.PullRequest{high, low}, 4)
	in.Snapshot.RequiredChecks = []string{"pr-title", "legion-verdict", "merge-bot"}
	in.Snapshot.BotHeadChecks = true
	answers := mergewindow.Answers{}
	for _, q := range mergewindow.Needed(in.Snapshot) {
		answers[mergewindow.ConflictKey{Base: in.Snapshot.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{Question: q, Verdict: conflicts.VerdictConflict, Method: conflicts.MethodVersion}
	}
	window := mergewindow.Evaluate(in.Snapshot, answers)
	found := false
	for _, a := range window.Admissions {
		if a.Number == 2 {
			found = true
			if a.Kind != mergewindow.Free {
				t.Fatalf("failed private-names held the lower head: %+v", window.Admissions)
			}
		}
	}
	if !found {
		t.Fatalf("the lower head has no admission: %+v", window.Admissions)
	}
	bot := mergebot.Build(in)
	if len(bot.LeftOut) != 1 || bot.LeftOut[0].Number != 1 || bot.LeftOut[0].Check != "private-names" {
		t.Fatalf("bot group = %+v", bot)
	}
}

func TestWindowStrictChecksApplyOnlyInStageOrLand(t *testing.T) {
	for _, check := range []string{"private-names", "ci-ok"} {
		for _, tc := range []struct {
			mode    string
			enabled bool
		}{
			{mergebot.ModeOff, false}, {mergebot.ModePrint, false}, {mergebot.ModeStage, true}, {mergebot.ModeLand, true},
		} {
			t.Run(check+"/"+tc.mode, func(t *testing.T) {
				high, low := readyPull(1, 1), readyPull(2, 2)
				high.PassedChecks = []string{"ci-ok", "pr-title", "private-names", "legion-verdict"}
				high.SuccessfulChecks = []string{"ci-ok", "pr-title", "private-names", "legion-verdict"}
				high.SuccessfulChecks = slices.DeleteFunc(high.SuccessfulChecks, func(name string) bool { return name == check })
				low.PassedChecks = []string{"ci-ok", "pr-title", "private-names", "legion-verdict"}
				low.SuccessfulChecks = append([]string(nil), low.PassedChecks...)
				in := botInput([]mergewindow.PullRequest{high, low}, 4)
				in.Snapshot.RequiredChecks = []string{"pr-title", "legion-verdict", "merge-bot"}
				in.Snapshot.BotHeadChecks = (mergebot.Modes{botRepo: tc.mode}).HeadChecksEnabled(botRepo)
				answers := mergewindow.Answers{}
				for _, q := range mergewindow.Needed(in.Snapshot) {
					answers[mergewindow.ConflictKey{Base: in.Snapshot.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{Question: q, Verdict: conflicts.VerdictConflict, Method: conflicts.MethodVersion}
				}
				window := mergewindow.Evaluate(in.Snapshot, answers)
				free := slices.ContainsFunc(window.Admissions, func(a mergewindow.Admission) bool { return a.Number == 2 && a.Kind == mergewindow.Free })
				if free != tc.enabled {
					t.Fatalf("lower free=%t, want %t: %+v", free, tc.enabled, window.Admissions)
				}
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

func TestBotHeadPolicyDoesNotChangeOtherRepositories(t *testing.T) {
	high, low := readyPull(1, 1), readyPull(2, 2)
	high.FailedChecks = []string{"ci-ok"}
	high.PassedChecks = []string{"pr-title"}
	high.SuccessfulChecks = []string{"pr-title"}
	low.PassedChecks = []string{"ci-ok", "pr-title"}
	low.SuccessfulChecks = []string{"ci-ok", "pr-title"}
	for _, tc := range []struct {
		modes     mergebot.Modes
		lowerFree bool
	}{
		{mergebot.Modes{botRepo: mergebot.ModeLand}, false},
		{mergebot.Modes{"example-org/example-repo": mergebot.ModeStage}, true},
	} {
		in := botInput([]mergewindow.PullRequest{high, low}, 4)
		in.Snapshot.Repo = "example-org/example-repo"
		in.Snapshot.RequiredChecks = []string{"pr-title"}
		in.Snapshot.BotHeadChecks = tc.modes.HeadChecksEnabled(in.Snapshot.Repo)
		answers := mergewindow.Answers{}
		for _, q := range mergewindow.Needed(in.Snapshot) {
			answers[mergewindow.ConflictKey{Base: in.Snapshot.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{Question: q, Verdict: conflicts.VerdictConflict, Method: conflicts.MethodVersion}
		}
		got := mergewindow.Evaluate(in.Snapshot, answers)
		free := slices.ContainsFunc(got.Admissions, func(a mergewindow.Admission) bool { return a.Number == 2 && a.Kind == mergewindow.Free })
		if free != tc.lowerFree {
			t.Fatalf("modes=%v lower free=%t, want %t: %+v", tc.modes, free, tc.lowerFree, got.Admissions)
		}
	}
}

func TestBotChecksDoNotChangeTheApprovalSource(t *testing.T) {
	high, low := readyPull(1, 1), readyPull(2, 2)
	high.Approvals = nil
	high.ApprovalCheck = &mergewindow.ApprovalCheckRun{Head: high.Head, AppID: 123, ID: 9, Conclusion: "success", CompletedAt: botPassAt}
	in := botInput([]mergewindow.PullRequest{high, low}, 4)
	in.Snapshot.RequiredChecks = []string{"pr-title"}
	in.Snapshot.ApprovalCheck = mergewindow.ApprovalCheck{Name: "ci-ok", AppID: 123}
	in.Snapshot.BotHeadChecks = true
	answers := mergewindow.Answers{}
	for _, q := range mergewindow.Needed(in.Snapshot) {
		answers[mergewindow.ConflictKey{Base: in.Snapshot.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{Question: q, Verdict: conflicts.VerdictConflict, Method: conflicts.MethodVersion}
	}
	window := mergewindow.Evaluate(in.Snapshot, answers)
	if !slices.ContainsFunc(window.Admissions, func(a mergewindow.Admission) bool { return a.Number == 2 && a.Kind == mergewindow.Free }) {
		t.Fatalf("a passing bot check replaced review approval: %+v", window.Admissions)
	}
	bot := mergebot.Build(in)
	if !slices.ContainsFunc(bot.LeftOut, func(left mergebot.LeftOut) bool {
		return left.Number == 1 && left.Reason == mergebot.LeftOutNotApproved
	}) {
		t.Fatalf("bot accepted a check in place of review approval: %+v", bot)
	}
}
