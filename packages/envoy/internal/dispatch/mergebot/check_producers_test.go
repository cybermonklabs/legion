package mergebot_test

import (
	"context"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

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
	got := mergebot.Ready(pr, freeAdmission(pr), mergebot.IssueResults{Read: true}, snapshot.DefaultBranch, snapshot.BaseSHA, 0)
	if got.Ready || got.Reason != mergebot.LeftOutCheckNotPassed || got.Check != "lint" {
		t.Fatalf("the bot accepted the pending pinned check beside another app's success: %+v", got)
	}
	completed := cievidence.CheckRun{ID: 11, Name: "lint", AppID: actionsApp, CheckSuiteID: 1, Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess}
	if g := judge(completed, "COMPLETED", "SUCCESS"); !slices.Equal(botMembers(g), []int{1}) {
		t.Fatalf("beside a newer run of lint by App %d, Actions' run that passed must decide lint and #1 be ready: group %+v, the window's pull requests %+v", mergewindow.MergeBotApp, g, snapshot.PullRequests)
	}
}
