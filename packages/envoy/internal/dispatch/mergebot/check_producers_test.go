package mergebot_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// GitHub counts: a commit status alone can pass it, and each producer must satisfy it.
func TestMergeBotReadyRequiresEveryProducerOfAName(t *testing.T) {
	t.Parallel()
	run := func(name string, app int64, conclusion string) mergewindow.GitHubCheckEvidence {
		return mergewindow.GitHubCheckEvidence{Name: name, App: app, Run: 11, State: "COMPLETED", Conclusion: conclusion}
	}
	ok := run(mergebot.CIOKCheck, actionsApp, "SUCCESS")
	lint := func(app int64, conclusion string) []mergewindow.GitHubCheckEvidence {
		return []mergewindow.GitHubCheckEvidence{ok, run("lint", app, conclusion)}
	}
	for _, tc := range []struct {
		name           string
		runs           []mergewindow.GitHubCheckEvidence
		context, state string
		unpinned       string
		check          string // the check that keeps #1 out, "" where #1 is ready
	}{
		{name: "lint success beside pending lint status", runs: lint(actionsApp, "SUCCESS"), context: "lint", state: "PENDING"},
		{name: "lint success beside failed lint status", runs: lint(actionsApp, "SUCCESS"), context: "lint", state: "FAILURE"},
		{name: "skipped required run beside successful status", runs: lint(actionsApp, "SKIPPED"), context: "lint", state: "SUCCESS"},
		{name: "neutral required run beside successful status", runs: lint(actionsApp, "NEUTRAL"), context: "lint", state: "SUCCESS"},
		{name: "distinct successful names remain ready", runs: lint(actionsApp, "SUCCESS"), context: "legacy", state: "SUCCESS"},
		{name: "distinct pending status leaves head ready", runs: lint(actionsApp, "SUCCESS"), context: "legacy", state: "PENDING"},
		{name: "distinct failed status leaves head ready", runs: lint(actionsApp, "SUCCESS"), context: "legacy", state: "FAILURE"},
		{name: "same-name successes remain ready", runs: lint(actionsApp, "SUCCESS"), context: "lint", state: "SUCCESS"},
		{name: "only a lint status passes", runs: []mergewindow.GitHubCheckEvidence{ok}, context: "lint", state: "SUCCESS", check: "lint"},
		{name: "only another App's lint run passes", runs: lint(mergewindow.MergeBotApp, "SUCCESS"), context: "legacy", state: "SUCCESS", check: "lint"},
		{name: "only a ci-ok status passes", runs: []mergewindow.GitHubCheckEvidence{run("lint", actionsApp, "SUCCESS")}, context: mergebot.CIOKCheck, state: "SUCCESS", check: mergebot.CIOKCheck},
		{name: "only another App's ci-ok run passes", runs: []mergewindow.GitHubCheckEvidence{run(mergebot.CIOKCheck, mergewindow.MergeBotApp, "SUCCESS"), run("lint", actionsApp, "SUCCESS")},
			context: "legacy", state: "SUCCESS", check: mergebot.CIOKCheck},
		{name: "ci-ok success from Actions beside a failed ci-ok status", runs: lint(actionsApp, "SUCCESS"), context: mergebot.CIOKCheck, state: "FAILURE"},
		{name: "an unpinned required check passes as a status alone", runs: lint(actionsApp, "SUCCESS"), context: "legacy", state: "SUCCESS", unpinned: "legacy"},
		{name: "an unpinned required check's run passes beside its failed status",
			runs: append(lint(actionsApp, "SUCCESS"), run("legacy", actionsApp, "SUCCESS")), context: "legacy", state: "FAILURE", unpinned: "legacy", check: "legacy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := readyPull(1, 1)
			o := p.GitHubReadiness
			required := []string{mergebot.CIOKCheck, "lint"}
			if tc.unpinned != "" {
				required = append(required, tc.unpinned)
			}
			o.Rules.Required = required
			o.Rules.Checks.CheckApps = map[string][]int64{mergebot.CIOKCheck: {actionsApp}, "lint": {actionsApp}}
			o.HeadChecks.Contexts = append([]mergewindow.GitHubCheckEvidence{{Name: tc.context, State: tc.state}}, tc.runs...)
			in := botInput([]mergewindow.PullRequest{p}, 4)
			in.Snapshot.Bot = &mergewindow.BotFacts{}
			window := mergewindow.Evaluate(in.Snapshot, nil)
			free := len(window.Admissions) == 1 && window.Admissions[0].Kind == mergewindow.Free
			if free != (tc.check == "") {
				t.Fatalf("window free=%t, want %t: %+v", free, tc.check == "", window.Admissions)
			}
			// The bot must still check the observation if a previous window judgement freed it.
			group := mergebot.Build(in)
			if tc.check == "" {
				if !slices.Equal(botMembers(group), []int{1}) || len(group.LeftOut) != 0 {
					t.Fatalf("successful producers must leave #1 ready: %+v", group)
				}
				return
			}
			want := mergebot.LeftOut{Number: 1, Head: p.Head, Rank: p.Rank, Reason: mergebot.LeftOutCheckNotPassed, Check: tc.check}
			if tc.check == mergebot.CIOKCheck {
				want.Reason, want.Check = mergebot.LeftOutCIOKNotPassed, ""
			}
			requireLeftOut(t, group, want)
		})
	}
}

func TestMergeBotReadyTakesThePinnedRunBesideANewerRunOfAnotherApp(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	w := newBotWindow(t, mergebot.ModePrint)
	w.h.Evaluator.Bot = mergebot.View{Bot: w.bot, Store: w.store, Takes: new(mergebot.TakeCache)}
	w.h.GitHub.PinCheck("lint", actionsApp)
	w.h.RequireChecks("lint")
	w.h.Reconcile()
	record, err := w.h.CI.Read(t.Context(), mergewindowtest.Repo, w.head)
	if err != nil || !record.Known {
		t.Fatalf("initial CI record: known=%v, err=%v", record.Known, err)
	}
	var snapshot mergewindow.Snapshot
	onEvaluation := w.h.Evaluator.OnEvaluation
	w.h.Evaluator.OnEvaluation = func(ctx context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
		snapshot = s
		onEvaluation(ctx, repo, s, e)
	}
	judge := func(actionsRun cievidence.CheckRun, stateName, conclusion string) mergebot.Group {
		t.Helper()
		held := record
		held.Runs = append(slices.Clone(record.Runs), actionsRun, cievidence.CheckRun{ID: 12, Name: "lint", AppID: mergewindow.MergeBotApp, CheckSuiteID: 2,
			Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess})
		record.Generation++
		held.Generation = record.Generation
		w.h.RecordChecks(1, w.head, cievents.WindowView(held, ""))
		w.h.GitHub.SetHeadRollup(w.head,
			mergewindow.GitHubCheckEvidence{Name: "lint", Run: 11, App: actionsApp, State: stateName, Conclusion: conclusion},
			mergewindow.GitHubCheckEvidence{Name: "lint", Run: 12, App: mergewindow.MergeBotApp, State: "COMPLETED", Conclusion: "SUCCESS"})
		w.h.ReadGitHubSweep()
		w.h.Pass()
		w.bot.Step(t.Context())
		groups := w.groups(t)
		if len(groups) == 0 {
			t.Fatal("the bot recorded no group")
		}
		return groups[len(groups)-1]
	}
	g := judge(cievidence.CheckRun{ID: 11, Name: "lint", AppID: actionsApp, CheckSuiteID: 1, Status: cievidence.RunInProgress}, "IN_PROGRESS", "")
	w.requireHooked(t, "the pass after the first record", 1)
	pr := snapshot.PullRequests[0]
	if len(g.Members) != 0 || len(g.LeftOut) != 0 {
		t.Fatalf("the window admitted the pending pinned check: %+v", g)
	}
	got := mergebot.Ready(pr, freeAdmission(pr), mergebot.IssueResults{Read: true}, snapshot.DefaultBranch, snapshot.BaseSHA)
	if got.Ready || got.Reason != mergebot.LeftOutCheckNotPassed || got.Check != "lint" {
		t.Fatalf("the bot accepted the pending pinned check beside another app's success: %+v", got)
	}
	completed := cievidence.CheckRun{ID: 11, Name: "lint", AppID: actionsApp, CheckSuiteID: 1, Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess}
	if g := judge(completed, "COMPLETED", "SUCCESS"); !slices.Equal(botMembers(g), []int{1}) {
		t.Fatalf("beside a newer run of lint by App %d, Actions' run that passed must decide lint and #1 be ready: group %+v, the window's pull requests %+v", mergewindow.MergeBotApp, g, snapshot.PullRequests)
	}
}
