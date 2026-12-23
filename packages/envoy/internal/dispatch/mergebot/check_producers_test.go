package mergebot_test

import (
	"context"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// A required check counts only from the App that the rules name for it (spec, "Producers"). The
// rules here pin ci-ok and lint to GitHub Actions, so the Actions run of each alone decides it: a
// commit status of that name, and a run of it by another App, count for nothing, whatever they
// say. A required check that no rule pins to an App counts from every producer of its name, as
// GitHub counts it: a commit status alone passes it, and each producer must succeed. The window's
// view of the head's checks (cievents.WindowView) merges each status with the runs of its name
// (cievents.WindowChecks.MergeStatuses) and keeps each App's newest run (AppRuns), and the harness
// writes that view (RecordChecks). The window admits every head here, so the bot's own rule
// decides.
func TestMergeBotReadyRequiresEveryProducerOfAName(t *testing.T) {
	t.Parallel()
	other := mergebot.MergeBotApp
	run := func(name string, app int64, conclusion string) cievidence.CheckRun {
		return cievidence.CheckRun{Name: name, AppID: app, CheckSuiteID: 1, Status: cievidence.RunCompleted, Conclusion: cievidence.Conclusion(conclusion)}
	}
	// ok is the Actions run of ci-ok that passed, which each row has but those of ci-ok's own.
	ok := run(mergebot.CIOKCheck, actionsApp, "success")
	lint := func(app int64, conclusion string) []cievidence.CheckRun {
		return []cievidence.CheckRun{ok, run("lint", app, conclusion)}
	}
	for _, tc := range []struct {
		name           string
		runs           []cievidence.CheckRun // the head's check runs beside pr-title and private-names
		context, state string                // the head's one commit status
		unpinned       string                // a required check beside ci-ok and lint that no rule pins, "" for none
		lacksCIOK      bool                  // the head's first record holds no run of ci-ok
		check          string                // the check that keeps #1 out, "" where #1 is ready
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
			// The ruleset's checks, which the bot requires at the head, ci-ok and lint from Actions alone.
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
			// pr-title and private-names pass, and each run of the row takes the place of the record's
			// runs of its name, with an id above every run the record held.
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

// The App the rules name for a check decides it beside a newer run of the same name by another App
// (spec, "Producers"): the window's view of Dispatch's CI record keeps the newest run of each check
// name by each App (cievents.WindowChecks.AppRuns), and the window's facts carry each App's run
// (delivery.windowPullRequestCheckRuns). The rules take lint from Actions alone. Another App's run
// of lint, 12, passed; Actions' run 11 of lint, older, still runs beside it, so #1 stays out of a
// group: the other App's pass does not pass lint. Once Actions' run 11 completes success, #1 is
// ready, as GitHub's ruleset, which takes lint from Actions alone, accepts it, though the other
// App's run of lint is still the newest.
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
	// judge records the window's view of the record with lint's runs: the other App's run 12, which
	// passed, and actionsRun, Actions' run 11 beside it. It then runs a pass and a step of the bot,
	// and answers the bot's latest group. The bot records a group only where it differs from the one
	// before, and a pass over facts that did not change may give the bot no new judgement, so an
	// unchanged outcome leaves the group before latest: a group that holds #1 after one that left it
	// out is the bot's judgement of this pass.
	judge := func(actionsRun cievidence.CheckRun) mergebot.Group {
		t.Helper()
		held := record
		held.Runs = append(slices.Clone(record.Runs), actionsRun, cievidence.CheckRun{ID: 12, Name: "lint", AppID: mergebot.MergeBotApp, CheckSuiteID: 2,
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
			mergebot.MergeBotApp, g, snapshot.PullRequests)
	}
}
