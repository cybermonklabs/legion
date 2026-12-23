package mergebot_test

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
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
			body, err := json.Marshal(cistore.SummaryOf(state, true))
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
	actions := strconv.FormatInt(actionsApp, 10)
	other := strconv.FormatInt(mergebot.MergeBotApp, 10)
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
	// judge delivers the record as the listener writes it, in the bucket's JSON: lint's run is the
	// other App's run 12, and actionsRun is kept beside it as the newest run of lint by Actions
	// (checks_by_app). It then runs a pass and a step of the bot, and answers the bot's latest group.
	// The bot records a group only where it differs from the one before, and a pass over facts that
	// did not change may give the bot no new judgement, so an unchanged outcome leaves the group
	// before latest: a group that holds #1 after one that left it out is the bot's judgement of this
	// pass.
	judge := func(actionsRun map[string]any) mergebot.Group {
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
		body, err := json.Marshal(cistore.SummaryOf(record, true))
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatal(err)
		}
		w.h.Deliver(payload)
		w.h.Pass()
		w.bot.Step(t.Context())
		groups := w.groups(t)
		if len(groups) == 0 {
			t.Fatal("the bot recorded no group")
		}
		return groups[len(groups)-1]
	}
	g := judge(map[string]any{"check_run_id": 11, "status": "in_progress", "conclusion": "", "observed_at": "2026-12-20T09:03:00Z"})
	w.requireHooked(t, "the pass after the first record", 1)
	pr := snapshot.PullRequests[0]
	requireLeftOut(t, g, mergebot.LeftOut{Number: 1, Head: pr.Head, Rank: pr.Rank, Reason: mergebot.LeftOutCheckNotPassed, Check: "lint"})
	if g := judge(map[string]any{"check_run_id": 11, "status": "completed", "conclusion": "success", "observed_at": "2026-12-20T09:06:00Z"}); !slices.Equal(botMembers(g), []int{1}) {
		t.Fatalf("beside a newer run of lint by App %s, Actions' run that passed must decide lint and #1 be ready: group %+v, the window's pull requests %+v", other, g, snapshot.PullRequests)
	}
}

func TestWindowAndBotReadThePinnedVerificationAppAfterCutover(t *testing.T) {
	t.Parallel()
	w := newBotWindow(t, mergebot.ModePrint)
	const name, first, second = "Dispatch verification", "5341305", "5341240"
	w.h.Exec(`update merge_window_repositories set required_checks = $1, required_check_apps = $2::jsonb, merge_queue = false where repo = $3`,
		[]string{name}, `{"Dispatch verification":[5341305]}`, mergewindowtest.Repo)
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	records, err := cistore.Open(t.Context(), bustest.Fixture(conn), logging.New("cutover"), cistore.WithVerificationApps([]string{first, second}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(records.StopWatch)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	reader, err := cistore.OpenReader(conn, js)
	if err != nil {
		t.Fatal(err)
	}
	base, present, err := w.h.CI.Head(t.Context(), "o", "r", "1", w.head)
	if err != nil || !present {
		t.Fatalf("initial CI record: present=%v, err=%v", present, err)
	}
	base.Number = "1"
	generation := base.Generation + 1
	var evaluation mergewindow.Evaluation
	onEvaluation := w.h.Evaluator.OnEvaluation
	w.h.Evaluator.OnEvaluation = func(ctx context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
		evaluation = e
		onEvaluation(ctx, repo, s, e)
	}
	deliver := func(wantReady bool) {
		t.Helper()
		record, found, err := reader.Head(t.Context(), "o", "r", "1", w.head)
		if err != nil || !found {
			t.Fatalf("verification record: found=%t, err=%v", found, err)
		}
		base.Checks[name] = record.Checks[name]
		base.ChecksByApp = record.ChecksByApp
		base.Generation = generation + record.Generation
		body, err := json.Marshal(cistore.SummaryOf(base, true))
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatal(err)
		}
		w.h.Deliver(payload)
		w.h.Pass()
		w.bot.Step(t.Context())
		if len(evaluation.Admissions) != 1 {
			t.Fatalf("window admissions = %+v, want one decision", evaluation.Admissions)
		}
		wantWindow := "approved at " + w.head[:7]
		if !wantReady {
			wantWindow = "not ready: the required check Dispatch verification failed at " + w.head[:7]
		}
		if got := evaluation.Admissions[0].Readiness; got != wantWindow {
			t.Errorf("window readiness = %q, want %q", got, wantWindow)
		}
		groups := w.groups(t)
		if len(groups) == 0 || slices.Contains(botMembers(groups[len(groups)-1]), 1) != wantReady {
			t.Errorf("bot groups = %+v, want head admitted=%t", groups, wantReady)
		}
	}
	run := contracts.CIObservation{Owner: "o", Repo: "r", Number: "1", SHA: w.head, CheckName: name,
		AppID: first, CheckRunID: 200, Status: "completed", Conclusion: "success", ObservedAt: "2026-11-22T00:10:00Z"}
	newer := run
	newer.AppID, newer.CheckRunID = second, 300
	for _, observation := range []contracts.CIObservation{run, newer} {
		if err := records.Record(t.Context(), observation); err != nil {
			t.Fatal(err)
		}
	}
	deliver(true)
	run.Conclusion = "failure"
	if err := records.Record(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	deliver(false)
	run.Conclusion = "success"
	if err := records.Record(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	deliver(false)
	run.ObservedAt = "2026-11-22T00:10:01Z"
	if err := records.Record(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	deliver(true)
}
