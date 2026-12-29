package mergebot_test

import (
	"context"
	"slices"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestMergeBotReadyRequiresEveryProducerOfAName(t *testing.T) {
	t.Parallel()
	other := mergewindow.MergeBotApp
	run := func(name string, app int64, conclusion string) cievidence.CheckRun {
		return cievidence.CheckRun{Name: name, AppID: app, CheckSuiteID: 1, Status: cievidence.RunCompleted, Conclusion: cievidence.Conclusion(conclusion)}
	}
	ok := run(mergebot.CIOKCheck, actionsApp, "success")
	lint := func(app int64, conclusion string) []cievidence.CheckRun {
		return []cievidence.CheckRun{ok, run("lint", app, conclusion)}
	}
	for _, tc := range []struct {
		name           string
		runs           []cievidence.CheckRun
		context, state string
		unpinned       string
		lacksCIOK      bool
		check          string
	}{
		{name: "lint success beside pending lint status", runs: lint(actionsApp, "success"), context: "lint", state: "pending"},
		{name: "lint success beside failed lint status", runs: lint(actionsApp, "success"), context: "lint", state: "failure"},
		{name: "skipped required run beside successful status", runs: lint(actionsApp, "skipped"), context: "lint", state: "success", check: "lint"},
		{name: "neutral required run beside successful status", runs: lint(actionsApp, "neutral"), context: "lint", state: "success", check: "lint"},
		{name: "distinct successful names remain ready", runs: lint(actionsApp, "success"), context: "legacy", state: "success"},
		{name: "distinct pending status leaves head ready", runs: lint(actionsApp, "success"), context: "legacy", state: "pending"},
		{name: "distinct failed status leaves head ready", runs: lint(actionsApp, "success"), context: "legacy", state: "failure"},
		{name: "same-name successes remain ready", runs: lint(actionsApp, "success"), context: "lint", state: "success"},
		{name: "only a lint status passes", runs: []cievidence.CheckRun{ok}, context: "lint", state: "success", check: "lint"},
		{name: "only another App's lint run passes", runs: lint(other, "success"), context: "legacy", state: "success", check: "lint"},
		{name: "only a ci-ok status passes", runs: []cievidence.CheckRun{run("lint", actionsApp, "success")}, context: mergebot.CIOKCheck, state: "success",
			lacksCIOK: true, check: mergebot.CIOKCheck},
		{name: "only another App's ci-ok run passes", runs: []cievidence.CheckRun{run(mergebot.CIOKCheck, other, "success"), run("lint", actionsApp, "success")},
			context: "legacy", state: "success", check: mergebot.CIOKCheck},
		{name: "ci-ok success from Actions beside a failed ci-ok status", runs: lint(actionsApp, "success"), context: mergebot.CIOKCheck, state: "failure"},
		{name: "an unpinned required check passes as a status alone", runs: lint(actionsApp, "success"), context: "legacy", state: "success", unpinned: "legacy"},
		{name: "an unpinned required check's run passes beside its failed status",
			runs: append(lint(actionsApp, "success"), run("legacy", actionsApp, "success")), context: "legacy", state: "failure", unpinned: "legacy", check: "legacy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			requireDatabaseInCI(t)
			var lacks []string
			if tc.lacksCIOK {
				lacks = []string{mergebot.CIOKCheck}
			}
			w := newBotWindow(t, mergebot.ModePrint, lacks...)
			actions := strconv.FormatInt(actionsApp, 10)
			required := []string{mergebot.CIOKCheck, "lint"}
			if tc.unpinned != "" {
				required = append(required, tc.unpinned)
			}
			w.h.Exec(`update merge_window_repositories set required_checks = $1, required_check_apps = $2::jsonb, merge_queue = false where repo = $3`,
				required, `{"ci-ok": [`+actions+`], "lint": [`+actions+`]}`, mergewindowtest.Repo)
			record, err := w.h.CI.Read(t.Context(), mergewindowtest.Repo, w.head)
			if err != nil || !record.Known {
				t.Fatalf("initial CI record: known=%v, err=%v", record.Known, err)
			}
			given := append([]cievidence.CheckRun{run("pr-title", actionsApp, "success"), run("private-names", actionsApp, "success")}, tc.runs...)
			record.Runs = slices.DeleteFunc(record.Runs, func(held cievidence.CheckRun) bool {
				return slices.ContainsFunc(given, func(r cievidence.CheckRun) bool { return r.Name == held.Name })
			})
			for i, r := range given {
				r.ID = 1001 + int64(i)
				record.Runs = append(record.Runs, r)
			}
			record.Generation++
			view := cievents.WindowView(record, "")
			view.MergeStatuses([]cievents.WindowStatus{{Context: tc.context, State: tc.state, CreatedAt: w.h.Clock.Now().UTC()}})
			w.h.RecordChecks(1, w.head, view)

			var snapshot mergewindow.Snapshot
			var evaluation mergewindow.Evaluation
			onEvaluation := w.h.Evaluator.OnEvaluation
			w.h.Evaluator.OnEvaluation = func(ctx context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
				snapshot, evaluation = s, e
				onEvaluation(ctx, repo, s, e)
			}
			w.h.Pass()
			w.requireHooked(t, "mixed-producer judgement", 1)
			if len(snapshot.PullRequests) != 1 || !slices.Equal(snapshot.RequiredChecks, required) || len(snapshot.Rules.CheckApps) != 2 ||
				!slices.Equal(snapshot.Rules.CheckApps["lint"], []int64{actionsApp}) || !slices.Equal(snapshot.Rules.CheckApps[mergebot.CIOKCheck], []int64{actionsApp}) {
				t.Fatalf("fixture must have one head and %v required, ci-ok and lint alone from Actions: %+v", required, snapshot)
			}
			if len(evaluation.Admissions) != 1 || evaluation.Admissions[0].Kind != mergewindow.Free {
				t.Fatalf("the window must admit this head so the bot's strict rule is tested: %+v", evaluation.Admissions)
			}
			pr := snapshot.PullRequests[0]
			w.bot.Step(t.Context())
			groups := w.groups(t)
			if len(groups) != 1 {
				t.Fatalf("recorded groups = %+v, want one", groups)
			}
			if tc.check == "" {
				if !slices.Equal(botMembers(groups[0]), []int{1}) || len(groups[0].LeftOut) != 0 {
					t.Fatalf("successful producers must leave #1 ready: %+v", groups[0])
				}
				return
			}
			want := mergebot.LeftOut{Number: 1, Head: pr.Head, Rank: pr.Rank, Reason: mergebot.LeftOutCheckNotPassed, Check: tc.check}
			if tc.check == mergebot.CIOKCheck {
				want.Reason, want.Check = mergebot.LeftOutCIOKNotPassed, ""
			}
			requireLeftOut(t, groups[0], want)
		})
	}
}

func TestMergeBotReadyTakesThePinnedRunBesideANewerRunOfAnotherApp(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	w := newBotWindow(t, mergebot.ModePrint)
	actions := strconv.FormatInt(actionsApp, 10)
	w.h.Exec(`update merge_window_repositories set required_checks = $1, required_check_apps = $2::jsonb, merge_queue = false where repo = $3`,
		[]string{"lint"}, `{"lint": [`+actions+`]}`, mergewindowtest.Repo)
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
	judge := func(actionsRun cievidence.CheckRun) mergebot.Group {
		t.Helper()
		held := record
		held.Runs = append(slices.Clone(record.Runs), actionsRun, cievidence.CheckRun{ID: 12, Name: "lint", AppID: mergewindow.MergeBotApp, CheckSuiteID: 2,
			Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess})
		record.Generation++
		held.Generation = record.Generation
		w.h.RecordChecks(1, w.head, cievents.WindowView(held, ""))
		w.h.Pass()
		w.bot.Step(t.Context())
		groups := w.groups(t)
		if len(groups) == 0 {
			t.Fatal("the bot recorded no group")
		}
		return groups[len(groups)-1]
	}
	g := judge(cievidence.CheckRun{ID: 11, Name: "lint", AppID: actionsApp, CheckSuiteID: 1, Status: cievidence.RunInProgress})
	w.requireHooked(t, "the pass after the first record", 1)
	pr := snapshot.PullRequests[0]
	requireLeftOut(t, g, mergebot.LeftOut{Number: 1, Head: pr.Head, Rank: pr.Rank, Reason: mergebot.LeftOutCheckNotPassed, Check: "lint"})
	completed := cievidence.CheckRun{ID: 11, Name: "lint", AppID: actionsApp, CheckSuiteID: 1, Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess}
	if g := judge(completed); !slices.Equal(botMembers(g), []int{1}) {
		t.Fatalf("beside a newer run of lint by App %d, Actions' run that passed must decide lint and #1 be ready: group %+v, the window's pull requests %+v",
			mergewindow.MergeBotApp, g, snapshot.PullRequests)
	}
}
