package mergebot_test

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// A required check counts only from the App that the rules name for it (spec, "Producers"). The
// rules here pin ci-ok and lint to GitHub Actions, so the Actions run of each alone decides it: a
// commit status of that name, and a run of it by another App, count for nothing, whatever they
// say. A required check that no rule pins to an App counts from every producer of its name, as
// GitHub counts it: a commit status alone passes it, and each producer must succeed. The window
// admits every head here, so the bot's own rule decides.
func TestMergeBotReadyRequiresEveryProducerOfAName(t *testing.T) {
	t.Parallel()
	actions := strconv.FormatInt(actionsApp, 10)
	other := strconv.FormatInt(mergebot.MergeBotApp, 10)
	run := func(name, app, conclusion string) cistore.Check {
		return cistore.Check{Name: name, AppID: app, Status: "completed", Conclusion: conclusion}
	}
	// ok is the Actions run of ci-ok that passed, which each row has but those of ci-ok's own.
	ok := run(mergebot.CIOKCheck, actions, "success")
	lint := func(app, conclusion string) []cistore.Check { return []cistore.Check{ok, run("lint", app, conclusion)} }
	for _, tc := range []struct {
		name           string
		runs           []cistore.Check // the head's check runs beside pr-title and private-names
		context, state string          // the head's one commit status
		unpinned       string          // a required check beside ci-ok and lint that no rule pins, "" for none
		lacksCIOK      bool            // the head's first record holds no run of ci-ok
		check          string          // the check that keeps #1 out, "" where #1 is ready
	}{
		{name: "lint success beside pending lint status", runs: lint(actions, "success"), context: "lint", state: "pending"},
		{name: "lint success beside failed lint status", runs: lint(actions, "success"), context: "lint", state: "failure"},
		{name: "skipped required run beside successful status", runs: lint(actions, "skipped"), context: "lint", state: "success", check: "lint"},
		{name: "neutral required run beside successful status", runs: lint(actions, "neutral"), context: "lint", state: "success", check: "lint"},
		{name: "distinct successful names remain ready", runs: lint(actions, "success"), context: "legacy", state: "success"},
		{name: "distinct pending status leaves head ready", runs: lint(actions, "success"), context: "legacy", state: "pending"},
		{name: "distinct failed status leaves head ready", runs: lint(actions, "success"), context: "legacy", state: "failure"},
		{name: "same-name successes remain ready", runs: lint(actions, "success"), context: "lint", state: "success"},
		{name: "only a lint status passes", runs: []cistore.Check{ok}, context: "lint", state: "success", check: "lint"},
		{name: "only another App's lint run passes", runs: lint(other, "success"), context: "legacy", state: "success", check: "lint"},
		{name: "only a ci-ok status passes", runs: []cistore.Check{run("lint", actions, "success")}, context: mergebot.CIOKCheck, state: "success",
			lacksCIOK: true, check: mergebot.CIOKCheck},
		{name: "only another App's ci-ok run passes", runs: []cistore.Check{run(mergebot.CIOKCheck, other, "success"), run("lint", actions, "success")},
			context: "legacy", state: "success", check: mergebot.CIOKCheck},
		{name: "ci-ok success from Actions beside a failed ci-ok status", runs: lint(actions, "success"), context: mergebot.CIOKCheck, state: "failure"},
		{name: "an unpinned required check passes as a status alone", runs: lint(actions, "success"), context: "legacy", state: "success", unpinned: "legacy"},
		{name: "an unpinned required check's run passes beside its failed status",
			runs: append(lint(actions, "success"), run("legacy", actions, "success")), context: "legacy", state: "failure", unpinned: "legacy", check: "legacy"},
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
			required := []string{mergebot.CIOKCheck, "lint"}
			if tc.unpinned != "" {
				required = append(required, tc.unpinned)
			}
			w.h.Exec(`update merge_window_repositories set required_checks = $1, required_check_apps = $2::jsonb, merge_queue = false where repo = $3`,
				required, `{"ci-ok": [`+actions+`], "lint": [`+actions+`]}`, mergewindowtest.Repo)
			state, present, err := w.h.CI.Head(t.Context(), "o", "r", "1", w.head)
			if err != nil || !present {
				t.Fatalf("initial CI record: present=%v, err=%v", present, err)
			}
			state.Number = "1"
			state.Checks["pr-title"] = cistore.Check{Name: "pr-title", CheckRunID: 3, Status: "completed", Conclusion: "success", AppID: actions}
			state.Checks["private-names"] = cistore.Check{Name: "private-names", CheckRunID: 4, Status: "completed", Conclusion: "success", AppID: actions}
			// Each of the row's runs gets an id above every run the record held.
			ids := cistore.Check{CheckRunID: 10}
			for _, check := range tc.runs {
				ids.CheckRunID++
				check.CheckRunID = ids.CheckRunID
				state.Checks[check.Name] = check
			}
			state.Statuses = map[string]cistore.Status{tc.context: {
				Context: tc.context, State: tc.state, CreatedAt: w.h.Clock.Now().UTC().Format(time.RFC3339Nano),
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
			w.h.Deliver(payload)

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

// A known limit, on the safe side: the CI record keeps one run per check name
// (cistore.Store.applyCheckRun keys runs by name) and the window's view the run of highest id of
// each name (delivery.applyWindowChecks), so a newer run of lint by another App replaces the
// Actions run that passed. The head then reads not ready, though GitHub's ruleset, which takes
// lint from Actions alone, would accept it. Plan task t-ci-record-app keeps the newest run per
// name and App, and turns the second group's want to #1 as a member. The first group is the
// control: with the Actions run alone, #1 is ready.
func TestMergeBotReadyLosesThePinnedRunToANewerRunOfAnotherApp(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	w := newBotWindow(t, mergebot.ModePrint)
	actions := strconv.FormatInt(actionsApp, 10)
	w.h.Exec(`update merge_window_repositories set required_checks = $1, required_check_apps = $2::jsonb, merge_queue = false where repo = $3`,
		[]string{"lint"}, `{"lint": [`+actions+`]}`, mergewindowtest.Repo)
	state, present, err := w.h.CI.Head(t.Context(), "o", "r", "1", w.head)
	if err != nil || !present {
		t.Fatalf("initial CI record: present=%v, err=%v", present, err)
	}
	state.Number = "1"
	var snapshot mergewindow.Snapshot
	onEvaluation := w.h.Evaluator.OnEvaluation
	w.h.Evaluator.OnEvaluation = func(ctx context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
		snapshot = s
		onEvaluation(ctx, repo, s, e)
	}
	// judge delivers the record with lint's run, then runs a pass and a step of the bot, and
	// answers the group the step recorded.
	judge := func(lint cistore.Check, passes int32) mergebot.Group {
		t.Helper()
		state.Checks["lint"] = lint
		state.Generation++
		body, err := json.Marshal(cistore.SummaryOf(state))
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatal(err)
		}
		w.h.Deliver(payload)
		w.h.Pass()
		w.requireHooked(t, "a pass after lint's run", passes)
		w.bot.Step(t.Context())
		groups := w.groups(t)
		if len(groups) != int(passes) {
			t.Fatalf("recorded groups = %+v, want %d", groups, passes)
		}
		return groups[len(groups)-1]
	}
	if g := judge(cistore.Check{Name: "lint", CheckRunID: 11, AppID: actions, Status: "completed", Conclusion: "success"}, 1); !slices.Equal(botMembers(g), []int{1}) {
		t.Fatalf("control: with the Actions run of lint alone, #1 must be ready: %+v", g)
	}
	other := strconv.FormatInt(mergebot.MergeBotApp, 10)
	g := judge(cistore.Check{Name: "lint", CheckRunID: 12, AppID: other, Status: "completed", Conclusion: "success"}, 2)
	pr := snapshot.PullRequests[0]
	requireLeftOut(t, g, mergebot.LeftOut{Number: 1, Head: pr.Head, Rank: pr.Rank, Reason: mergebot.LeftOutCheckNotPassed, Check: "lint"})
}
