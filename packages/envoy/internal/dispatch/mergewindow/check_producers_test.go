package mergewindow_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The window takes a required check that the rules pin to an App only from that App's check run
// (spec, "Producers"), by its own rule and by the bot's strict rule, which it applies where the
// bot's mode judges head checks (Snapshot.BotHeadChecks). The rows are those of the bot's
// TestMergeBotReadyRequiresEveryProducerOfAName: the rules pin ci-ok and lint to GitHub Actions, so
// a commit status of either, or a run of it by another App, counts for nothing, and a required
// check that no rule pins counts from every producer of its name, as GitHub counts it. Each
// refusal names the check and how it stands, a pinned check with no run of its App included.
// The window's own rule passes a skipped or a neutral run, as GitHub does; the strict rule does not.
func TestMergeWindowReadyTakesARequiredCheckOnlyFromItsApp(t *testing.T) {
	t.Parallel()
	const actions, other = "15368", "5341240"
	run := func(name, app, conclusion string) cistore.Check {
		return cistore.Check{Name: name, AppID: app, Status: "completed", Conclusion: conclusion}
	}
	// ok is the Actions run of ci-ok that passed, which each row has but those of ci-ok's own.
	ok := run("ci-ok", actions, "success")
	lint := func(app, conclusion string) []cistore.Check { return []cistore.Check{ok, run("lint", app, conclusion)} }
	// The strict rule applies only to a head the window's own rule takes, so where that rule
	// refuses, the strict rule's answer is the same refusal.
	const noLint, noCIOK, strictLint = "lint has no run from App 15368", "ci-ok has no run from App 15368", "lint has no successful run"
	for _, tc := range []struct {
		name           string
		runs           []cistore.Check // the head's check runs
		context, state string          // the head's one commit status
		unpinned       string          // a required check beside ci-ok and lint that no rule pins, "" for none
		lacksCIOK      bool            // the head's first record holds no run of ci-ok
		window, strict string          // how each rule's refusal says the check stands, "" where #1 is ready
	}{
		{name: "lint success beside pending lint status", runs: lint(actions, "success"), context: "lint", state: "pending"},
		{name: "lint success beside failed lint status", runs: lint(actions, "success"), context: "lint", state: "failure"},
		{name: "skipped required run beside successful status", runs: lint(actions, "skipped"), context: "lint", state: "success", strict: strictLint},
		{name: "neutral required run beside successful status", runs: lint(actions, "neutral"), context: "lint", state: "success", strict: strictLint},
		{name: "distinct successful names remain ready", runs: lint(actions, "success"), context: "legacy", state: "success"},
		{name: "distinct pending status leaves head ready", runs: lint(actions, "success"), context: "legacy", state: "pending"},
		{name: "distinct failed status leaves head ready", runs: lint(actions, "success"), context: "legacy", state: "failure"},
		{name: "same-name successes remain ready", runs: lint(actions, "success"), context: "lint", state: "success"},
		{name: "only a lint status passes", runs: []cistore.Check{ok}, context: "lint", state: "success", window: noLint, strict: noLint},
		{name: "only another App's lint run passes", runs: lint(other, "success"), context: "legacy", state: "success", window: noLint, strict: noLint},
		{name: "only a ci-ok status passes", runs: []cistore.Check{run("lint", actions, "success")}, context: "ci-ok", state: "success",
			lacksCIOK: true, window: noCIOK, strict: noCIOK},
		{name: "only another App's ci-ok run passes", runs: []cistore.Check{run("ci-ok", other, "success"), run("lint", actions, "success")},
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
				// The window's view keeps a run it saw, so ci-ok's run stays out of the first record.
				h.CI.Lacks(head, "ci-ok")
				h.SettleAsRecorded(1, head)
			} else {
				h.Settle(1, head)
			}
			h.Reconcile()
			// The ruleset's checks, with ci-ok and lint from Actions alone.
			required := []string{"ci-ok", "lint"}
			if tc.unpinned != "" {
				required = append(required, tc.unpinned)
			}
			h.Exec(`update merge_window_repositories set required_checks = $1, required_check_apps = $2::jsonb, merge_queue = false where repo = $3`,
				required, `{"ci-ok": [`+actions+`], "lint": [`+actions+`]}`, mergewindowtest.Repo)
			state, present, err := h.CI.Head(t.Context(), "o", "r", "1", head)
			if err != nil || !present {
				t.Fatalf("initial CI record: present=%v, err=%v", present, err)
			}
			state.Number = "1"
			// Each of the row's runs gets an id above every run the record held.
			ids := cistore.Check{CheckRunID: 10}
			for _, check := range tc.runs {
				ids.CheckRunID++
				check.CheckRunID = ids.CheckRunID
				state.Checks[check.Name] = check
			}
			state.Statuses = map[string]cistore.Status{tc.context: {
				Context: tc.context, State: tc.state, CreatedAt: h.Clock.Now().UTC().Format(time.RFC3339Nano),
			}}
			state.Generation++
			body, err := json.Marshal(cistore.SummaryOf(state))
			if err != nil {
				t.Fatal(err)
			}
			var payload map[string]any
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Fatal(err)
			}
			h.Deliver(payload)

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

// The first App always passes. The second App still decides whether both
// rules pass, and strict readiness does not count a neutral run.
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
		pins  []int64                // the Apps the rules take merge-bot from alone, none for any App
		runs  []mergewindow.CheckRun // the head's runs of merge-bot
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
			// The lists of names merge every producer of a name, as delivery.windowCheckResults does.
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
