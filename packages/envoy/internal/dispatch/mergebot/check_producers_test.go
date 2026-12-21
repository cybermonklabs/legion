package mergebot_test

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// A required check counts only from the App that the rules name for it (spec, "Producers"). The
// rules here pin ci-ok and lint to GitHub Actions, so the Actions run of each alone decides it: a
// commit status of that name, and a run of it by another App, count for nothing, whatever they
// say. A required check that no rule pins to an App counts from every producer of its name, as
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
		{name: "only another App's lint run passes", runs: lint(mergebot.MergeBotApp, "SUCCESS"), context: "legacy", state: "SUCCESS", check: "lint"},
		{name: "only a ci-ok status passes", runs: []mergewindow.GitHubCheckEvidence{run("lint", actionsApp, "SUCCESS")}, context: mergebot.CIOKCheck, state: "SUCCESS", check: mergebot.CIOKCheck},
		{name: "only another App's ci-ok run passes", runs: []mergewindow.GitHubCheckEvidence{run(mergebot.CIOKCheck, mergebot.MergeBotApp, "SUCCESS"), run("lint", actionsApp, "SUCCESS")},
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

// The App the rules name for a check decides it beside a newer run of the same name by another App
// (spec, "Producers"): the CI record keeps the newest run of each check name per App
// (cistore.State.ChecksByApp), its settlement names them in check_runs_by_app, and the window's
// view of the head carries each App's run (delivery.applyWindowChecks). The rules take lint from
// Actions alone. Another App's run of lint, 12, passed; Actions' run 11 of lint, older, still runs
// beside it, so #1 stays out of a group: the other App's pass does not pass lint. Once Actions' run
// 11 completes success, #1 is ready, as GitHub's ruleset, which takes lint from Actions alone,
// accepts it, though the other App's run of lint is still the newest.
func TestMergeBotReadyTakesThePinnedRunBesideANewerRunOfAnotherApp(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	w := newBotWindow(t, mergebot.ModePrint)
	w.h.Evaluator.Bot = mergebot.View{Bot: w.bot, Store: w.store, Takes: new(mergebot.TakeCache)}
	actions := strconv.FormatInt(actionsApp, 10)
	other := strconv.FormatInt(mergebot.MergeBotApp, 10)
	w.h.GitHub.PinCheck("lint", actionsApp)
	w.h.RequireChecks("lint")
	w.h.Reconcile()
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
	// judge delivers the record as the listener writes it, in the bucket's JSON: lint's run is the
	// other App's run 12, and actionsRun is kept beside it as the newest run of lint by Actions
	// (checks_by_app). It then runs a pass and a step of the bot, and answers the bot's latest group.
	// The bot records a group only where it differs from the one before, and a pass over facts that
	// did not change may give the bot no new judgement, so an unchanged outcome leaves the group
	// before latest: a group that holds #1 after one that left it out is the bot's judgement of this
	// pass.
	judge := func(actionsRun map[string]any, stateName, conclusion string) mergebot.Group {
		t.Helper()
		state.Checks["lint"] = cistore.Check{Name: "lint", CheckRunID: 12, AppID: other, Status: "completed", Conclusion: "success"}
		state.Generation++
		raw, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		var wire map[string]any
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		wire["checks_by_app"] = map[string]any{"lint": map[string]any{actions: actionsRun}}
		if raw, err = json.Marshal(wire); err != nil {
			t.Fatal(err)
		}
		var record cistore.State
		if err := json.Unmarshal(raw, &record); err != nil {
			t.Fatalf("decode the record %s: %v", raw, err)
		}
		body, err := json.Marshal(cistore.SummaryOf(record))
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatal(err)
		}
		w.h.Deliver(payload)
		w.h.GitHub.SetHeadRollup(w.head,
			mergewindow.GitHubCheckEvidence{Name: "lint", Run: 11, App: actionsApp, State: stateName, Conclusion: conclusion},
			mergewindow.GitHubCheckEvidence{Name: "lint", Run: 12, App: mergebot.MergeBotApp, State: "COMPLETED", Conclusion: "SUCCESS"})
		w.h.ReadGitHubSweep()
		w.h.Pass()
		w.bot.Step(t.Context())
		groups := w.groups(t)
		if len(groups) == 0 {
			t.Fatal("the bot recorded no group")
		}
		return groups[len(groups)-1]
	}
	g := judge(map[string]any{"check_run_id": 11, "status": "in_progress", "conclusion": "", "observed_at": "2026-12-20T09:03:00Z"}, "IN_PROGRESS", "")
	w.requireHooked(t, "the pass after the first record", 1)
	pr := snapshot.PullRequests[0]
	if len(g.Members) != 0 || len(g.LeftOut) != 0 {
		t.Fatalf("the window admitted the pending pinned check: %+v", g)
	}
	got := mergebot.Ready(pr, freeAdmission(pr), mergebot.IssueResults{Read: true}, snapshot.DefaultBranch, snapshot.BaseSHA)
	if got.Ready || got.Reason != mergebot.LeftOutCheckNotPassed || got.Check != "lint" {
		t.Fatalf("the bot accepted the pending pinned check beside another app's success: %+v", got)
	}
	if g := judge(map[string]any{"check_run_id": 11, "status": "completed", "conclusion": "success", "observed_at": "2026-12-20T09:06:00Z"}, "COMPLETED", "SUCCESS"); !slices.Equal(botMembers(g), []int{1}) {
		t.Fatalf("beside a newer run of lint by App %s, Actions' run that passed must decide lint and #1 be ready: group %+v, the window's pull requests %+v", other, g, snapshot.PullRequests)
	}
}
