package mergewindow_test

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMergeWindowReadyTakesARequiredCheckOnlyFromItsApp(t *testing.T) {
	t.Parallel()
	const actions, other int64 = 15368, 5341240
	run := func(name string, app int64, conclusion string) cievidence.CheckRun {
		return cievidence.CheckRun{Name: name, AppID: app, CheckSuiteID: 1, Status: cievidence.RunCompleted, Conclusion: cievidence.Conclusion(conclusion)}
	}
	ok := run("ci-ok", actions, "success")
	lint := func(app int64, conclusion string) []cievidence.CheckRun {
		return []cievidence.CheckRun{ok, run("lint", app, conclusion)}
	}
	const noLint, noCIOK, strictLint = "lint has no run from App 15368", "ci-ok has no run from App 15368", "lint has no successful run"
	for _, tc := range []struct {
		name           string
		runs           []cievidence.CheckRun
		context, state string
		unpinned       string
		lacksCIOK      bool
		window, strict string
	}{
		{name: "lint success beside pending lint status", runs: lint(actions, "success"), context: "lint", state: "pending"},
		{name: "lint success beside failed lint status", runs: lint(actions, "success"), context: "lint", state: "failure"},
		{name: "skipped required run beside successful status", runs: lint(actions, "skipped"), context: "lint", state: "success", strict: strictLint},
		{name: "neutral required run beside successful status", runs: lint(actions, "neutral"), context: "lint", state: "success", strict: strictLint},
		{name: "distinct successful names remain ready", runs: lint(actions, "success"), context: "legacy", state: "success"},
		{name: "distinct pending status leaves head ready", runs: lint(actions, "success"), context: "legacy", state: "pending"},
		{name: "distinct failed status leaves head ready", runs: lint(actions, "success"), context: "legacy", state: "failure"},
		{name: "same-name successes remain ready", runs: lint(actions, "success"), context: "lint", state: "success"},
		{name: "only a lint status passes", runs: []cievidence.CheckRun{ok}, context: "lint", state: "success", window: noLint, strict: noLint},
		{name: "only another App's lint run passes", runs: lint(other, "success"), context: "legacy", state: "success", window: noLint, strict: noLint},
		{name: "only a ci-ok status passes", runs: []cievidence.CheckRun{run("lint", actions, "success")}, context: "ci-ok", state: "success",
			lacksCIOK: true, window: noCIOK, strict: noCIOK},
		{name: "only another App's ci-ok run passes", runs: []cievidence.CheckRun{run("ci-ok", other, "success"), run("lint", actions, "success")},
			context: "legacy", state: "success", window: noCIOK, strict: noCIOK},
		{name: "ci-ok success from Actions beside a failed ci-ok status", runs: lint(actions, "success"), context: "ci-ok", state: "failure"},
		{name: "an unpinned required check passes as a status alone", runs: lint(actions, "success"), context: "legacy", state: "success", unpinned: "legacy"},
		{name: "an unpinned required check's run passes beside its failed status",
			runs: append(lint(actions, "success"), run("legacy", actions, "success")), context: "legacy", state: "failure", unpinned: "legacy",
			window: "legacy failed", strict: "legacy failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			requireDatabaseInCI(t)
			h := mergewindowtest.NewHarness(t, storetest.Open(t))
			head := h.Commit(h.Origin.SHA("main"), "p edits p", map[string]string{"p.txt": "p\n"})
			h.Issue("ACME-1", "ACME", 2, "M")
			h.Open(1, "ACME-1", head, "b1", "main")
			h.Approve(1, head)
			if tc.lacksCIOK {
				h.CI.Lacks(head, "ci-ok")
				h.SettleAsRecorded(1, head)
			} else {
				h.Settle(1, head)
			}
			h.Reconcile()
			required := []string{"ci-ok", "lint"}
			if tc.unpinned != "" {
				required = append(required, tc.unpinned)
			}
			pinned := strconv.FormatInt(actions, 10)
			h.Exec(`update merge_window_repositories set required_checks = $1, required_check_apps = $2::jsonb, merge_queue = false where repo = $3`,
				required, `{"ci-ok": [`+pinned+`], "lint": [`+pinned+`]}`, mergewindowtest.Repo)
			record, err := h.CI.Read(t.Context(), mergewindowtest.Repo, head)
			if err != nil || !record.Known {
				t.Fatalf("initial CI record: known=%v, err=%v", record.Known, err)
			}
			record.Runs = slices.DeleteFunc(record.Runs, func(held cievidence.CheckRun) bool {
				return slices.ContainsFunc(tc.runs, func(r cievidence.CheckRun) bool { return r.Name == held.Name })
			})
			for i, r := range tc.runs {
				r.ID = 1001 + int64(i)
				record.Runs = append(record.Runs, r)
			}
			record.Generation++
			view := cievents.WindowView(record, "")
			view.MergeStatuses([]cievents.WindowStatus{{Context: tc.context, State: tc.state, CreatedAt: h.Clock.Now().UTC()}})
			h.RecordChecks(1, head, view)

			attributor := delivery.NewAttributor()
			var strict bool
			h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
				s, err := attributor.LoadWindowSnapshot(ctx, h.Store.Pool, repo, now)
				s.BotHeadChecks = strict
				return s, err
			}
			var snapshots []mergewindow.Snapshot
			var evaluations []mergewindow.Evaluation
			h.Evaluator.OnEvaluation = func(_ context.Context, _ string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
				snapshots, evaluations = append(snapshots, s), append(evaluations, e)
			}
			for _, rule := range []struct {
				strict bool
				name   string
				stands string
			}{{false, "the window's rule", tc.window}, {true, "the bot's strict rule", tc.strict}} {
				strict = rule.strict
				h.Pass()
				if len(evaluations) == 0 || snapshots[len(snapshots)-1].BotHeadChecks != rule.strict {
					t.Fatalf("no pass judged the repository by %s: %d evaluations", rule.name, len(evaluations))
				}
				s, e := snapshots[len(snapshots)-1], evaluations[len(evaluations)-1]
				if len(s.PullRequests) != 1 || len(s.Rules.CheckApps) != 2 || !slices.Equal(s.Rules.CheckApps["lint"], []int64{15368}) ||
					!slices.Equal(s.Rules.CheckApps["ci-ok"], []int64{15368}) {
					t.Fatalf("fixture must have one head and ci-ok and lint alone pinned to Actions: %+v", s)
				}
				if len(e.Admissions) != 1 || e.Admissions[0].Number != 1 {
					t.Fatalf("%s: the window must list #1 among its admissions: %+v", rule.name, e.Admissions)
				}
				got := e.Admissions[0].Readiness
				if rule.stands == "" {
					if want := "approved at " + head[:7]; got != want {
						t.Fatalf("%s reads #1 as %q, want %q", rule.name, got, want)
					}
					continue
				}
				if want := "not ready: the required check " + rule.stands + " at " + head[:7]; got != want {
					t.Fatalf("%s reads #1 as %q, want %q", rule.name, got, want)
				}
			}
		})
	}
}

func TestAPinnedCheckRequiresEveryApp(t *testing.T) {
	t.Parallel()
	const actions, other = 15368, 5341240
	checks := []string{"lint"}
	apps := map[string][]int64{"lint": {actions, other}}
	for _, tc := range []struct {
		name       string
		other      mergewindow.CheckRun
		wantWindow bool
		wantStrict bool
	}{
		{name: "one of two required Apps", other: mergewindow.CheckRun{}},
		{name: "both required Apps passed", other: mergewindow.CheckRun{Name: "lint", App: other, Conclusion: "success"}, wantWindow: true, wantStrict: true},
		{name: "second App failed", other: mergewindow.CheckRun{Name: "lint", App: other, Conclusion: "failure", Failed: true}},
		{name: "second App was neutral", other: mergewindow.CheckRun{Name: "lint", App: other, Conclusion: "neutral"}, wantWindow: true},
		{name: "a different App passed instead", other: mergewindow.CheckRun{Name: "lint", App: 3, Conclusion: "success"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := pull(1, issueAt("ACME", 1))
			pr.Mergeable = mergewindow.MergeableYes
			pr.CheckRuns = []mergewindow.CheckRun{{Name: "lint", App: actions, Conclusion: "success"}}
			if tc.other.App != 0 {
				pr.CheckRuns = append(pr.CheckRuns, tc.other)
			}
			got := mergewindow.ReadyWithChecks(pr, checks, checks, apps, mergewindow.ApprovalCheck{})
			if got.Ready != tc.wantWindow || (!tc.wantWindow && got.Failed != "lint") {
				t.Errorf("window readiness = %+v, want ready=%t (lint decides)", got, tc.wantWindow)
			}
			name, failed := mergewindow.FirstUnsuccessfulCheck(pr, checks, apps)
			if failed == tc.wantStrict || (failed && name != "lint") {
				t.Errorf("strict check = %q, failed=%t, want ready=%t (lint decides)", name, failed, tc.wantStrict)
			}
		})
	}
}

// R1 omits only the bot's own producer of merge-bot (spec, "Required checks and conflict"). The
// bot posts merge-bot from its App (mergewindow.MergeBotApp) only right before it merges, so that
// App's run holds no readiness, nor does merge-bot that the rules pin to no App, which the bot's
// run satisfies, whatever either says. Merge-bot that the rules take from another App is a check
// the bot does not post: that App's run decides it as any pinned check's run does, by the window's
// rule over the rules' checks and over those the bot's mode judges (RequiredHeadChecks), and by
// the strict rule.
func TestOnlyTheBotsOwnMergeBotHoldsNoReadiness(t *testing.T) {
	t.Parallel()
	const actions = 15368
	bot := mergewindow.MergeBotApp
	rules := []string{"ci-ok", checknames.MergeBotCheck}
	mergeBot := func(app int64, conclusion string) mergewindow.CheckRun {
		return mergewindow.CheckRun{Name: checknames.MergeBotCheck, App: app, Conclusion: conclusion, Failed: conclusion == "failure"}
	}
	for _, tc := range []struct {
		name  string
		pins  []int64
		runs  []mergewindow.CheckRun
		ready bool
	}{
		{"the bot's own merge-bot failed under rules that take it from the bot", []int64{bot}, []mergewindow.CheckRun{mergeBot(bot, "failure")}, true},
		{"the bot's own merge-bot failed under rules that take it from any App", nil, []mergewindow.CheckRun{mergeBot(bot, "failure")}, true},
		{"no merge-bot run under rules that take it from the bot", []int64{bot}, nil, true},
		{"merge-bot from another App failed", []int64{actions}, []mergewindow.CheckRun{mergeBot(actions, "failure")}, false},
		{"merge-bot from another App has no run", []int64{actions}, nil, false},
		{"merge-bot from another App failed beside the bot's success", []int64{bot, actions},
			[]mergewindow.CheckRun{mergeBot(bot, "success"), mergeBot(actions, "failure")}, false},
		{"merge-bot from another App passed beside the bot's failure", []int64{bot, actions},
			[]mergewindow.CheckRun{mergeBot(bot, "failure"), mergeBot(actions, "success")}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pr := pull(1, issueAt("ACME", 1))
			pr.Mergeable = mergewindow.MergeableYes
			pr.SuccessfulChecks = []string{"ci-ok"}
			pr.CheckRuns = tc.runs
			if slices.ContainsFunc(tc.runs, func(run mergewindow.CheckRun) bool { return run.Failed }) {
				pr.FailedChecks = []string{checknames.MergeBotCheck}
			} else if len(tc.runs) != 0 {
				pr.PassedChecks = append(pr.PassedChecks, checknames.MergeBotCheck)
				pr.SuccessfulChecks = append(pr.SuccessfulChecks, checknames.MergeBotCheck)
			}
			apps := map[string][]int64{}
			if tc.pins != nil {
				apps[checknames.MergeBotCheck] = tc.pins
			}
			headChecks := mergewindow.RequiredHeadChecks(rules)
			for _, rule := range []struct {
				name   string
				checks []string
			}{{"the window's rule over the rules' checks", rules}, {"the window's rule over the checks the bot's mode judges", headChecks}} {
				got := mergewindow.ReadyWithChecks(pr, rules, rule.checks, apps, mergewindow.ApprovalCheck{})
				if got.Ready != tc.ready || (!tc.ready && got.Failed != checknames.MergeBotCheck) {
					t.Errorf("%s reads #1 as %+v, want ready=%t (merge-bot decides)", rule.name, got, tc.ready)
				}
			}
			name, failed := mergewindow.FirstUnsuccessfulCheck(pr, headChecks, apps)
			if failed == tc.ready || (failed && name != checknames.MergeBotCheck) {
				t.Errorf("the strict rule answers %q, failed=%t, want ready=%t (merge-bot decides)", name, failed, tc.ready)
			}
		})
	}
}

func TestWeeklyRedFromTheMergeAppDoesNotHoldStaging(t *testing.T) {
	pr := pull(1, issueAt("ACME", 1))
	pr.Mergeable = mergewindow.MergeableYes
	pr.SuccessfulChecks = []string{"ci-ok"}
	pr.CheckRuns = []mergewindow.CheckRun{{Name: checknames.WeeklyRedCheck, App: mergewindow.MergeBotApp, Conclusion: "failure", Failed: true}}
	rules := []string{"ci-ok", checknames.WeeklyRedCheck}
	for _, app := range []int64{mergewindow.MergeBotApp, 15368} {
		apps := map[string][]int64{checknames.WeeklyRedCheck: {app}}
		checked := mergewindow.RequiredHeadChecks(rules)
		got := mergewindow.ReadyWithChecks(pr, rules, checked, apps, mergewindow.ApprovalCheck{})
		if want := app == mergewindow.MergeBotApp; got.Ready != want {
			t.Errorf("required weekly-red pinned to App %d: readiness %+v, want %t", app, got, want)
		}
		if name, failed := mergewindow.FirstUnsuccessfulCheck(pr, checked, apps); failed == (app == mergewindow.MergeBotApp) {
			t.Errorf("strict readiness pinned to App %d: name %q, failed %v", app, name, failed)
		}
	}
}
