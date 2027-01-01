package mergewindow_test

import (
	"testing"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestMergeWindowReadyTakesARequiredCheckOnlyFromItsApp(t *testing.T) {
	t.Parallel()
	const actions, other = 15368, 5341240
	run := func(name string, app int64, conclusion string) mergewindow.GitHubCheckEvidence {
		return mergewindow.GitHubCheckEvidence{Name: name, App: app, Run: 1, State: "COMPLETED", Conclusion: conclusion}
	}
	ok := run("ci-ok", actions, "SUCCESS")
	lint := func(app int64, conclusion string) []mergewindow.GitHubCheckEvidence {
		return []mergewindow.GitHubCheckEvidence{ok, run("lint", app, conclusion)}
	}
	for _, tc := range []struct {
		name           string
		runs           []mergewindow.GitHubCheckEvidence
		context, state string
		unpinned       string
		failed         string
	}{
		{name: "lint success beside pending lint status", runs: lint(actions, "SUCCESS"), context: "lint", state: "PENDING"},
		{name: "lint success beside failed lint status", runs: lint(actions, "SUCCESS"), context: "lint", state: "FAILURE"},
		{name: "skipped required run beside successful status", runs: lint(actions, "SKIPPED"), context: "lint", state: "SUCCESS"},
		{name: "neutral required run beside successful status", runs: lint(actions, "NEUTRAL"), context: "lint", state: "SUCCESS"},
		{name: "distinct successful names remain ready", runs: lint(actions, "SUCCESS"), context: "legacy", state: "SUCCESS"},
		{name: "distinct pending status leaves head ready", runs: lint(actions, "SUCCESS"), context: "legacy", state: "PENDING"},
		{name: "distinct failed status leaves head ready", runs: lint(actions, "SUCCESS"), context: "legacy", state: "FAILURE"},
		{name: "same-name successes remain ready", runs: lint(actions, "SUCCESS"), context: "lint", state: "SUCCESS"},
		{name: "only a lint status passes", runs: []mergewindow.GitHubCheckEvidence{ok}, context: "lint", state: "SUCCESS", failed: "lint"},
		{name: "only another App's lint run passes", runs: lint(other, "SUCCESS"), context: "legacy", state: "SUCCESS", failed: "lint"},
		{name: "only a ci-ok status passes", runs: []mergewindow.GitHubCheckEvidence{run("lint", actions, "SUCCESS")}, context: "ci-ok", state: "SUCCESS", failed: "ci-ok"},
		{name: "only another App's ci-ok run passes", runs: []mergewindow.GitHubCheckEvidence{run("ci-ok", other, "SUCCESS"), run("lint", actions, "SUCCESS")}, context: "legacy", state: "SUCCESS", failed: "ci-ok"},
		{name: "ci-ok success from Actions beside a failed ci-ok status", runs: lint(actions, "SUCCESS"), context: "ci-ok", state: "FAILURE"},
		{name: "an unpinned required check passes as a status alone", runs: lint(actions, "SUCCESS"), context: "legacy", state: "SUCCESS", unpinned: "legacy"},
		{name: "an unpinned required check's run passes beside its failed status", runs: append(lint(actions, "SUCCESS"), run("legacy", actions, "SUCCESS")), context: "legacy", state: "FAILURE", unpinned: "legacy", failed: "legacy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := pull(1, issueAt("ACME", 1))
			o := p.GitHubReadiness
			o.Rules.Required = []string{"ci-ok", "lint"}
			o.Rules.Checks.CheckApps["lint"] = []int64{actions}
			if tc.unpinned != "" {
				o.Rules.Required = append(o.Rules.Required, tc.unpinned)
			}
			o.HeadChecks.Contexts = append(tc.runs, mergewindow.GitHubCheckEvidence{Name: tc.context, State: tc.state})
			got := mergewindow.WindowReadiness(p, "base", mergewindow.AdmissionProducer{}, mergewindow.BranchRulesAdmission)
			if got.Ready != (tc.failed == "") || got.Failed != tc.failed {
				t.Fatalf("GitHub observations produced %+v; want failed check %q", got, tc.failed)
			}
		})
	}
}

func TestAPinnedCheckRequiresEveryApp(t *testing.T) {
	t.Parallel()
	const actions, other = 15368, 5341240
	for _, tc := range []struct {
		name       string
		app        int64
		conclusion string
		ready      bool
	}{
		{name: "one of two required Apps"},
		{name: "both required Apps passed", app: other, conclusion: "SUCCESS", ready: true},
		{name: "second App failed", app: other, conclusion: "FAILURE"},
		{name: "second App was neutral", app: other, conclusion: "NEUTRAL", ready: true},
		{name: "a different App passed instead", app: 3, conclusion: "SUCCESS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := pull(1, issueAt("ACME", 1))
			o := p.GitHubReadiness
			o.Rules.Required = []string{"lint"}
			o.Rules.Checks.CheckApps = map[string][]int64{"lint": {actions, other}}
			o.HeadChecks.Contexts = []mergewindow.GitHubCheckEvidence{{Name: "lint", Run: 1, App: actions, State: "COMPLETED", Conclusion: "SUCCESS"}}
			if tc.app != 0 {
				o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{Name: "lint", Run: 2, App: tc.app, State: "COMPLETED", Conclusion: tc.conclusion})
			}
			got := mergewindow.WindowReadiness(p, "base", mergewindow.AdmissionProducer{}, mergewindow.BranchRulesAdmission)
			if got.Ready != tc.ready || (!tc.ready && got.Failed != "lint") {
				t.Errorf("window readiness = %+v, want ready=%t (lint decides)", got, tc.ready)
			}
		})
	}
}

func TestOnlyTheBotsOwnMergeBotHoldsNoReadiness(t *testing.T) {
	t.Parallel()
	const actions = 15368
	bot := mergewindow.MergeBotApp
	mergeBot := func(app int64, conclusion string) mergewindow.GitHubCheckEvidence {
		return mergewindow.GitHubCheckEvidence{Name: checknames.MergeBotCheck, App: app, Run: app, State: "COMPLETED", Conclusion: conclusion}
	}
	for _, tc := range []struct {
		name  string
		pins  []int64
		runs  []mergewindow.GitHubCheckEvidence
		ready bool
	}{
		{"the bot's own merge-bot failed under rules that take it from the bot", []int64{bot}, []mergewindow.GitHubCheckEvidence{mergeBot(bot, "FAILURE")}, true},
		{"the bot's own merge-bot failed under rules that take it from any App", nil, []mergewindow.GitHubCheckEvidence{mergeBot(bot, "FAILURE")}, true},
		{"no merge-bot run under rules that take it from the bot", []int64{bot}, nil, true},
		{"merge-bot from another App failed", []int64{actions}, []mergewindow.GitHubCheckEvidence{mergeBot(actions, "FAILURE")}, false},
		{"merge-bot from another App has no run", []int64{actions}, nil, false},
		{"merge-bot from another App failed beside the bot's success", []int64{bot, actions},
			[]mergewindow.GitHubCheckEvidence{mergeBot(bot, "SUCCESS"), mergeBot(actions, "FAILURE")}, false},
		{"merge-bot from another App passed beside the bot's failure", []int64{bot, actions},
			[]mergewindow.GitHubCheckEvidence{mergeBot(bot, "FAILURE"), mergeBot(actions, "SUCCESS")}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pr := pull(1, issueAt("ACME", 1))
			o := pr.GitHubReadiness
			o.Rules.Required = append(o.Rules.Required, checknames.MergeBotCheck)
			o.Rules.Checks.CheckApps[checknames.MergeBotCheck] = tc.pins
			o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, tc.runs...)
			producer := mergewindow.AdmissionProducer{App: bot, Check: checknames.MergeBotCheck}
			for _, policy := range []mergewindow.AdmissionPolicy{mergewindow.BranchRulesAdmission, mergewindow.RequireHeadCIOK} {
				got := mergewindow.WindowReadiness(pr, "base", producer, policy)
				if got.Ready != tc.ready || (!tc.ready && got.Failed != checknames.MergeBotCheck) {
					t.Errorf("policy %v reads #1 as %+v, want ready=%t (merge-bot decides)", policy, got, tc.ready)
				}
			}
		})
	}
}

// TestAResultCountsForNothingWhereTheAdmissionCountsItForNothing: CountsForNothing, by which the
// reader of GitHub's facts lets a new result of a check ask nothing of readiness, answers as the
// admission does. Each row puts one failing result of a required check beside a passing run of
// every other App the rules take it from, and asks the admission under the window's producer, the
// bot's and the reader's (DispatchApp alone). Where CountsForNothing says the result counts for
// nothing the pull request is ready; where it says the result counts, the pull request fails on that
// check. The rows where a result counts are the controls.
func TestAResultCountsForNothingWhereTheAdmissionCountsItForNothing(t *testing.T) {
	t.Parallel()
	const dispatchApp, other, actions = 555, 777, 15368
	producers := map[string]mergewindow.AdmissionProducer{
		"window": {App: dispatchApp, Check: checknames.MergeWindowCheck, DispatchApp: dispatchApp},
		"bot":    {App: mergewindow.MergeBotApp, Check: checknames.MergeBotCheck, DispatchApp: dispatchApp},
		"reader": {DispatchApp: dispatchApp},
	}
	for _, tc := range []struct {
		name  string
		check string
		app   int64
		pins  []int64
		want  bool
	}{
		{"the window's run from Dispatch's App", checknames.MergeWindowCheck, dispatchApp, nil, true},
		{"the window's run under its merge order name", checknames.MergeOrderCheck, dispatchApp, nil, true},
		{"merge-bot's run from the bot's App", checknames.MergeBotCheck, mergewindow.MergeBotApp, nil, true},
		{"a check pinned to Dispatch's App alone, from another App", checknames.MergeWindowCheck, other, []int64{dispatchApp}, true},
		{"the window's run beside another pinned App", checknames.MergeWindowCheck, dispatchApp, []int64{dispatchApp, other}, true},
		{"the window's name from another App", checknames.MergeWindowCheck, other, nil, false},
		{"the window's name from another pinned App", checknames.MergeWindowCheck, other, []int64{dispatchApp, other}, false},
		{"the window's name as a commit status", checknames.MergeWindowCheck, 0, nil, false},
		{"merge-bot's name from another App", checknames.MergeBotCheck, other, nil, false},
		{"another check from Dispatch's App", "lint", dispatchApp, nil, false},
	} {
		for name, producer := range producers {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				if got := producer.CountsForNothing(tc.check, tc.app, tc.pins); got != tc.want {
					t.Fatalf("CountsForNothing(%q, %d, %v) = %t, want %t", tc.check, tc.app, tc.pins, got, tc.want)
				}
				pr := pull(1, issueAt("ACME", 1))
				o := pr.GitHubReadiness
				o.Rules.Required = []string{"ci-ok", tc.check}
				o.Rules.Checks.CheckApps[tc.check] = tc.pins
				runs := []mergewindow.GitHubCheckEvidence{{Name: "ci-ok", App: actions, Run: 1, State: "COMPLETED", Conclusion: "SUCCESS"}}
				for _, app := range tc.pins {
					if app != tc.app {
						runs = append(runs, mergewindow.GitHubCheckEvidence{Name: tc.check, App: app, Run: 1, State: "COMPLETED", Conclusion: "SUCCESS"})
					}
				}
				failed := mergewindow.GitHubCheckEvidence{Name: tc.check, State: "FAILURE"}
				if tc.app > 0 {
					failed = mergewindow.GitHubCheckEvidence{Name: tc.check, App: tc.app, Run: 2, State: "COMPLETED", Conclusion: "FAILURE"}
				}
				o.HeadChecks.Contexts = append(runs, failed)
				got := mergewindow.WindowReadiness(pr, "base", producer, mergewindow.BranchRulesAdmission)
				if got.Ready != tc.want || !tc.want && got.Failed != tc.check {
					t.Fatalf("the admission reads the failing %s as %+v; CountsForNothing says %t", tc.check, got, tc.want)
				}
			})
		}
	}
	if (mergewindow.AdmissionProducer{}).CountsForNothing(checknames.MergeWindowCheck, dispatchApp, nil) {
		t.Fatal("a reader that knows no Dispatch App counted the window's name from an App for nothing")
	}
}
