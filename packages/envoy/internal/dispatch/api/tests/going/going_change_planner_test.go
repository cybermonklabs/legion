//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/changeplan"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingplan"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/searchorigin"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type scriptedDecisions struct {
	yes    []string
	picks  map[string]string
	faults chan struct{}
	held   chan struct{}
	left   chan struct{}
}

type scriptedTitles string

func (s scriptedTitles) Write(context.Context, string, string) (string, int, error) {
	return string(s), 7, nil
}

func startChangePlanner(t *testing.T, served *api.ServerForTest, first *scriptedDecisions, titles string, limit ...func(*going.AgentListener)) *atomic.Pointer[scriptedDecisions] {
	t.Helper()
	var current atomic.Pointer[scriptedDecisions]
	current.Store(first)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		script := current.Load()
		var asked struct {
			Questions map[string]agentloop.Question
		}
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			t.Errorf("decode the decision request: %v", err)
		}
		select {
		case <-script.faults:
			_, _ = w.Write([]byte("{}"))
			return
		default:
		}
		if script.held != nil {
			select {
			case script.held <- struct{}{}:
			case <-r.Context().Done():
			}
			<-r.Context().Done()
			close(script.left)
			return
		}
		answers := make(map[string]agentloop.Decision)
		for id, question := range asked.Questions {
			answer := agentloop.Decision{Type: question.Type, Confidence: 1}
			if question.Type == "noul" {
				if slices.Contains(script.yes, id) {
					answer.Noul = 1
				}
				answers[id] = answer
				continue
			}
			var options map[string]string
			if err := json.Unmarshal(question.Criteria, &options); err != nil {
				t.Errorf("read the options of %s: %v", id, err)
			}
			answer.Choice = script.picks[id]
			for _, usual := range []string{"none", "unchanged", "nobody", "any", "open"} {
				if _, offered := options[usual]; offered && answer.Choice == "" {
					answer.Choice = usual
				}
			}
			if answer.Choice == "" {
				answer.Choice = slices.Sorted(maps.Keys(options))[0]
			}
			if _, offered := options[answer.Choice]; !offered {
				t.Errorf("%s offers no %q: %v", id, answer.Choice, options)
			}
			answers[id] = answer
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "jev-test", "answers": answers,
			"usage": map[string]int{"input_tokens": 1, "output_tokens": 1}})
	}))
	testcleanup.Add(t, provider.Close)
	api.ServerDepsForTest(served).Decider = core.NewDeciderForTest(core.DeciderFieldsForTest{Timeout: time.Second, Model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: provider.URL,
		Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
	}}})
	api.ServerDepsForTest(served).ChangeWriter = scriptedTitles(titles)
	ctx, stop := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	planner := going.ServerChangePlannerForTest(served.Server, ctx)
	for _, set := range limit {
		set(planner)
	}
	go func() {
		defer close(stopped)
		going.AgentListenerPlanChangesForTest(planner, ctx)
	}()
	testcleanup.Add(t, func() {
		stop()
		testwait.ReceiveInCleanup(t, "the change planner to stop", stopped)
	})
	return &current
}

type failingTitles struct{ err error }

func (f failingTitles) Write(context.Context, string, string) (string, int, error) {
	if f.err == nil {
		panic(apitest.PlantedCanary())
	}
	return "", 0, f.err
}

func TestAPlannersFaultReachesItsLogWithoutItsText(t *testing.T) {
	t.Parallel()
	canary := apitest.PlantedCanary()
	for _, tc := range []struct {
		name, reason, line string
		fault              error
	}{
		{"a failed write of the words", "CALL_FAILED", "reason=CALL_FAILED error_types=", errors.New(canary)},
		{"a model's fault", "MODEL_REFUSED: refusal", `model_fault=refusal`, changeplan.ModelFault{Fault: agentloop.FaultRefusal, Detail: canary}},
		{"a panic", "AGENT_KILLED: planning the change panicked", "refusal_code=CALL_PANICKED", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			var logs logtest.Buffer
			startChangePlanner(t, w.Server, &scriptedDecisions{yes: []string{"op:create"},
				picks: map[string]string{"project:$0": apitest.CommandWitnessProject}}, "", func(planner *going.AgentListener) {
				planner.S.Deps.ChangeWriter = failingTitles{tc.fault}
				planner.S.Deps.Logger = slog.New(slog.NewTextHandler(&logs, nil))
			})
			path := w.Ask(t, going.GoingRunInputForTest{Words: "file a beacon test for " + apitest.CommandWitnessProject, Line: "do"})
			if run := w.Reaches(t, path, "failed"); run.StopReason == nil || *run.StopReason != tc.reason {
				t.Fatalf("the run stops with %v, want %s", run.StopReason, tc.reason)
			}
			logged := logs.String()
			if strings.Contains(logged, canary) {
				t.Fatalf("the planner's log holds the fault's text:\n%s", logged)
			}
			for _, want := range []string{`msg="dispatch: a command-bar change did not finish"`, tc.line} {
				if !strings.Contains(logged, want) {
					t.Fatalf("the planner's log holds no %s:\n%s", want, logged)
				}
			}
		})
	}
}

func TestAPanicOutsideThePlanningStopsNoServer(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	broken := &core.Server{Deps: core.Deps{Logger: slog.New(slog.NewTextHandler(&logs, nil))}, ServerGoingState: core.ServerGoingState{GoingRunEvents: going.NewGoingRunEventSignal()}}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	planner := going.ServerChangePlannerForTest(broken, ctx)
	if _, refusal := going.AgentListenerClaimChangeForTest(planner, ctx, "planner"); refusal == nil || refusal.Code != apicode.AgentCallPanicked.FrameName() {
		t.Fatalf("a claim that panics answers %+v, want %s", refusal, apicode.AgentCallPanicked.FrameName())
	}
	held, release := context.WithCancel(ctx)
	going.AgentListenerHoldChangeForTest(planner, held, release, "planner", agentwire.ClaimedRun{ID: "run"})
	if held.Err() == nil {
		t.Fatal("a hold that panics leaves its run at work")
	}
	if logged := logs.String(); strings.Count(logged, " panicked\"") != 2 || strings.Count(logged, " panic_type=runtime.") != 2 {
		t.Fatalf("the two panics log no line each with the type of its value:\n%s", logged)
	}
}

func TestCommandBarPlansCarriesOutAndReversesAChange(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	before := w.Issues(t)
	startChangePlanner(t, w.Server, &scriptedDecisions{
		yes:   []string{"op:priority", "op:create"},
		picks: map[string]string{"priority:" + issue: "1", "parent:$0": issue, "project:$0": apitest.CommandWitnessProject},
	}, `{"issues":[{"title":"Test the navigation beacon"}]}`)

	can := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v1/going/capability", nil, "")
	apitest.RequireCommandStatus(t, "read the capability", can, http.StatusOK)
	if !apitest.DecodeBody[struct {
		CanChange bool `json:"can_change"`
	}](t, can).CanChange {
		t.Fatalf("a server with both models says it plans no changes: %s", can.Body)
	}

	path := w.Ask(t, going.GoingRunInputForTest{Words: "set " + issue + " to P1 and file a beacon test under it", Line: "do"})
	plan := w.Reaches(t, path, "waiting").Plan
	w.Unchanged(t, before)
	if plan == nil || len(plan.Rows) != 2 || plan.Titles[issue] != "Original ferry work" {
		t.Fatalf("plan = %+v, want the new priority and the new issue, with the issue's title", plan)
	}
	var ticks []apitest.CommandTick
	create := -1
	for _, row := range plan.Rows {
		tick := apitest.CommandTick{Row: row.Number, Tick: true}
		if row.Tool == "dispatch_issue" {
			create = row.Number
			tick.Values = map[string]string{"title": "Test the harbour beacon"}
		}
		ticks = append(ticks, tick)
	}
	apitest.RequireCommandStatus(t, "approve the plan", w.Review(t, path, *plan, ticks...), http.StatusOK)
	done := w.Reaches(t, path, "done")
	made := done.Plan.Rows[create].Created
	if !done.Undoable || made == "" || done.Plan.Titles[made] != "Test the harbour beacon" {
		t.Fatalf("the carried-out run does not name what it made: %+v", done.Plan)
	}
	child := slices.IndexFunc(w.Issues(t), func(i apitest.CommandIssue) bool {
		return i.Key == made && i.Parent == issue && i.Title == "Test the harbour beacon"
	})
	if child < 0 {
		t.Fatalf("the approved issue was not made under %s: %+v", issue, w.Issues(t))
	}
	apitest.RequireCommandStatus(t, "undo", apitest.ReverseCommand(w.Alice, path), http.StatusOK)
	if undone := w.Issues(t)[child]; undone.Status != "done" {
		t.Fatalf("Undo left the new issue open: %+v", undone)
	}
}

func TestCommandBarAsksAndTakesTheAnswerAsAFollowUp(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	startChangePlanner(t, w.Server, &scriptedDecisions{yes: []string{"op:status", "key:" + apitest.CommandWitnessProject + "-999"},
		picks: map[string]string{"status:" + issue: "done"}}, "")

	first := w.Ask(t, going.GoingRunInputForTest{Words: "close " + apitest.CommandWitnessProject + "-999", Line: "do"})
	if run := w.Reaches(t, first, "done"); run.Plan != nil {
		t.Fatalf("a request for an unknown issue made a plan: %+v", run.Plan)
	}
	if got, want := w.Replies(t, first), "I cannot find "+apitest.CommandWitnessProject+"-999. Which issue do you mean?"; got != want {
		t.Fatalf("reply = %q, want %q", got, want)
	}
	second := w.Ask(t, going.GoingRunInputForTest{Words: "I meant " + issue, Line: "do", Continues: strings.TrimPrefix(first, apitest.CommandBarRuns+"/")})
	plan := w.Reaches(t, second, "waiting").Plan
	if plan == nil || len(plan.Rows) != 1 || plan.Rows[0].Item != issue || !strings.Contains(string(plan.Rows[0].After), `"done"`) {
		t.Fatalf("the follow-up did not plan the first request on %s: %+v", issue, plan)
	}
}

func TestCommandBarStopsPlanningWhenThePersonStopsTheRun(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	held, left := make(chan struct{}), make(chan struct{})
	script := startChangePlanner(t, w.Server, &scriptedDecisions{held: held, left: left}, "",
		func(a *going.AgentListener) { *going.AgentListenerDecisionTimeForTest(a) = time.Hour })
	path := w.Ask(t, going.GoingRunInputForTest{Words: "close " + issue, Line: "do"})
	testwait.Receive(t, "the planner to ask for a decision", held)
	apitest.RequireCommandStatus(t, "stop the run", apitest.DispatchRequest(t, w.Alice, http.MethodPut, path+"/state", map[string]string{"state": "stopped"}, ""), http.StatusOK)
	if run := w.Reaches(t, path, "stopped"); run.Plan != nil {
		t.Fatalf("a stopped run holds a plan: %+v", run.Plan)
	}
	stopped := time.Now()
	testwait.Receive(t, "the planner to give up its decision", left)
	if waited := time.Since(stopped); waited > going.GoingCallTimeForTest/2 {
		t.Fatalf("the planner held its decision for %s after the stop", waited)
	}
	script.Store(&scriptedDecisions{yes: []string{"op:status"}, picks: map[string]string{"status:" + issue: "done"}})
	if run := w.Reaches(t, w.Ask(t, going.GoingRunInputForTest{Words: "close " + issue, Line: "do"}), "waiting"); run.Plan == nil {
		t.Fatal("the planner took no run after a stopped one")
	}
}

func TestCommandBarAnswersNoQuestion(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	startChangePlanner(t, w.Server, &scriptedDecisions{}, "")
	path := w.Ask(t, going.GoingRunInputForTest{Words: "what changed this week?", Line: "ask"})
	w.Reaches(t, path, "done")
	if got := w.Replies(t, path); got != going.ChangeOnlyReplyForTest {
		t.Fatalf("reply = %q, want %q", got, going.ChangeOnlyReplyForTest)
	}
}

func TestAFaultWhileAPlanIsApprovedIsNotAnEndedSignIn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, plant, lift string }{
		{"before the review", `update going_run_grants set kind = 'unreadable'`, `update going_run_grants set kind = 'sign_in'`},
		{"after the review", `create function spoil_grant() returns trigger language plpgsql as $$
			begin
				update going_run_grants set kind = 'unreadable' where run_id = new.id;
				return new;
			end $$;
			create trigger spoil_grant after update on going_runs for each row execute function spoil_grant()`,
			`drop trigger spoil_grant on going_runs`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			startChangePlanner(t, w.Server, &scriptedDecisions{yes: []string{"op:status"}, picks: map[string]string{"status:" + issue: "done"}}, "")
			path := w.Ask(t, going.GoingRunInputForTest{Words: "close " + issue, Line: "do"})
			plan := w.Reaches(t, path, "waiting").Plan
			apitest.SeedExec(t, w.Db, "let the grant hold a kind no server reads", `alter table going_run_grants drop constraint going_run_grants_kind_check`)
			apitest.SeedExec(t, w.Db, "plant the fault", tc.plant)
			refused := w.Review(t, path, *plan, apitest.CommandTick{Row: 0, Tick: true})
			apitest.RequireCommandStatus(t, "approve while the grant cannot be read", refused, http.StatusInternalServerError)
			if strings.Contains(refused.Body.String(), "sign-in") || strings.Contains(refused.Body.String(), "credential") {
				t.Fatalf("a fault reads as an ended sign-in: %s", refused.Body)
			}
			apitest.SeedExec(t, w.Db, "lift the fault", tc.lift)
			w.Approve(t, path)
			w.RequireRowsDone(t, w.Reaches(t, path, "done"), 1)
		})
	}
}

func TestCommandBarMakesTwoChangesToOneIssueOnOneApproval(t *testing.T) {
	t.Parallel()
	for words, script := range map[string]scriptedDecisions{
		"claim %s and start it":        {yes: []string{"op:claim", "op:status", "claim:%s"}, picks: map[string]string{"status:%s": "in_progress"}},
		"close %s with the label late": {yes: []string{"op:status", "op:label_add", "add:%s:late"}, picks: map[string]string{"status:%s": "done"}},
	} {
		t.Run(words, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			named := scriptedDecisions{picks: map[string]string{}}
			for _, id := range script.yes {
				named.yes = append(named.yes, strings.ReplaceAll(id, "%s", issue))
			}
			for id, pick := range script.picks {
				named.picks[strings.ReplaceAll(id, "%s", issue)] = pick
			}
			startChangePlanner(t, w.Server, &named, "")
			path := w.Ask(t, going.GoingRunInputForTest{Words: strings.ReplaceAll(words, "%s", issue), Line: "do"})
			w.Approve(t, path)
			w.RequireRowsDone(t, w.Reaches(t, path, "done"), 2)
		})
	}
}

func TestCommandBarWritesApprovedChangesOnceTheDatabaseTakesThem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		fault   string
		refused int
		rowTime time.Duration
		writes  int
		kills   int
	}{
		{"within the time of one change", pgerrcode.RaiseException, 1, time.Hour, 2, 0},
		{"after the run went back to the queue", pgerrcode.RaiseException, 1, 0, 2, 1},
		{"after its write met another at each attempt", pgerrcode.SerializationFailure, 3, 0, 4, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.fault == pgerrcode.SerializationFailure {
				apitest.ExpectConflict(t)
			}
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			refuseFirst(t, w, "insert on going_plan_landings", tc.fault, tc.refused)
			startChangePlanner(t, w.Server, &scriptedDecisions{yes: []string{"op:status"}, picks: map[string]string{"status:" + issue: "done"}}, "",
				func(a *going.AgentListener) { *going.AgentListenerRowTimeForTest(a) = tc.rowTime })
			path := w.Ask(t, going.GoingRunInputForTest{Words: "close " + issue, Line: "do"})
			w.Approve(t, path)
			w.RequireRowsDone(t, w.Reaches(t, path, "done"), 1)
			var tries, kills int
			if err := w.Db.Pool.QueryRow(t.Context(), `select (select last_value from refused_writes), kills from going_runs where id = $1::uuid`,
				strings.TrimPrefix(path, apitest.CommandBarRuns+"/")).Scan(&tries, &kills); err != nil {
				t.Fatal(err)
			}
			if tries != tc.writes || kills != tc.kills {
				t.Fatalf("the change took %d writes and %d returns to the queue, want %d and %d", tries, kills, tc.writes, tc.kills)
			}
		})
	}
}

func TestCommandBarWaitsLongerBeforeEachTryOfAWriteUpToFiveSeconds(t *testing.T) {
	t.Parallel()
	served := clocktest.New(time.Now())
	w := testserver.NewCookieCommandWitnessOn(t, testserver.TestServerOptions{Store: storetest.Open(t), Clock: served})
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	path := w.ApproveClose(t, issue)
	pauses := []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second, 5 * time.Second}
	refuseFirst(t, w, "insert on going_plan_landings", pgerrcode.RaiseException, len(pauses))
	written := w.PlannerCarriesOutAside(t, time.Hour)
	for i, pause := range pauses {
		served.AwaitArmedAt(t, fmt.Sprintf("the pause of %v after refused write %d", pause, i+1), served.Now().Add(pause))
		served.Advance(pause)
	}
	testwait.Receive(t, "the planner to carry out the change", written)
	w.RequireClosedOnce(t, path, issue)
}

func TestCommandBarEndsItsTriesOfAWriteOnTheServersClock(t *testing.T) {
	t.Parallel()
	served := clocktest.New(time.Now())
	w := testserver.NewCookieCommandWitnessOn(t, testserver.TestServerOptions{Store: storetest.Open(t), Clock: served})
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	path := w.ApproveClose(t, issue)
	apitest.SeedExec(t, w.Db, "make this the run's last try", `update going_runs set kills = 2 where id = $1::uuid`, strings.TrimPrefix(path, apitest.CommandBarRuns+"/"))
	refuseFirst(t, w, "insert on going_plan_landings", pgerrcode.RaiseException, 2)
	written := w.PlannerCarriesOutAside(t, time.Minute)
	served.AwaitArmedAt(t, "the pause after the first refused write", served.Now().Add(500*time.Millisecond))
	served.Advance(time.Minute)
	testwait.Receive(t, "the planner to make its final try once the write's minute is over", written)
	w.RequireClosedOnce(t, path, issue) // a write that never came to its final try ends unwritten with the run's own limit
}

func TestThePlannerPausesOnTheServersClockBeforeItTriesAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		after, refused string
		faults         int
		pause          time.Duration
	}{
		{after: "a refused claim", refused: "update on going_runs", pause: time.Second},
		{after: "a failed call", refused: "insert on going_plans", pause: 500 * time.Millisecond},
		{after: "a fault of the model", faults: 1, pause: 500 * time.Millisecond},
	} {
		t.Run(tc.after, func(t *testing.T) {
			t.Parallel()
			served := clocktest.New(time.Now())
			w := testserver.NewCookieCommandWitnessOn(t, testserver.TestServerOptions{Store: storetest.Open(t), Clock: served})
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			path := w.Ask(t, going.GoingRunInputForTest{Words: "close " + issue, Line: "do"})
			if tc.refused != "" {
				refuseFirst(t, w, tc.refused, pgerrcode.RaiseException, 1)
			}
			faults := make(chan struct{}, 1)
			for range tc.faults {
				faults <- struct{}{}
			}
			startChangePlanner(t, w.Server, &scriptedDecisions{yes: []string{"op:status"}, picks: map[string]string{"status:" + issue: "done"}, faults: faults}, "")
			served.AwaitArmedAt(t, fmt.Sprintf("the pause of %v after %s", tc.pause, tc.after), served.Now().Add(tc.pause))
			served.Advance(tc.pause)
			w.Reaches(t, path, "waiting")
		})
	}
}

func refuseFirst(t *testing.T, w testserver.CommandWitness, write, fault string, count int) {
	t.Helper()
	apitest.SeedExec(t, w.Db, "count refused writes", `create sequence refused_writes`)
	apitest.SeedExec(t, w.Db, "make the refusal", fmt.Sprintf(`create function refuse_write() returns trigger language plpgsql as $$
		begin
			if nextval('refused_writes') <= %d then raise exception 'planted fault' using errcode = '%s'; end if;
			return new;
		end $$`, count, fault))
	apitest.SeedExec(t, w.Db, "refuse the first writes", `create trigger refuse_write before `+write+`
		for each row execute function refuse_write()`)
}

func TestThePlannerReadsAsItsPerson(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	apitest.SeedExec(t, w.Db, "more issues than one page lists", `insert into issues (key, project_key, number, title, created_by, rank)
		select $1 || '-' || n, $1, n, 'Repaint the hull', '{"kind":"user","id":"alice@d.example"}', 'U' || n from generate_series(100, 349) n`, apitest.CommandWitnessProject)
	apitest.SeedExec(t, w.Db, "more comments than one read holds", `insert into comments (id, issue_key, author, body, created_at)
		select gen_random_uuid(), $1, '{"kind":"user","id":"bob@d.example"}', 'Remark ' || n || '.', now() - (100 - n) * interval '1 minute'
		from generate_series(1, 52) n`, issue)
	res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, going.GoingRunInputForTest{Words: "repaint", Line: "do"}, "")
	apitest.RequireCommandStatus(t, "start a command-bar run", res, http.StatusCreated)
	planner := going.ServerChangePlannerForTest(w.Server.Server, ctx)
	claim, refusal := going.AgentListenerClaimForTest(planner, ctx, agentwire.ClaimRequest{Instance: "source-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	work := going.NewChangeWorkForTest(going.ChangeWorkFieldsForTest{A: planner, Run: *claim.Run})

	issues, total, err := work.Issues(ctx, changeplan.Filter{Project: apitest.CommandWitnessProject})
	if err != nil || len(issues) != 251 || total != 251 {
		t.Fatalf("read %d of %d issues, %v; want all 251", len(issues), total, err)
	}
	told, err := work.Text(ctx, issue)
	if err != nil || !strings.HasPrefix(told, "\ncomment by "+apitest.CommandWitnessBob+": Remark 52.") || !strings.Contains(told, "Remark 3.") || strings.Contains(told, "Remark 2.") {
		t.Fatalf("the issue's text is %q, %v; want its newest 50 comments, the newest first", told, err)
	}

	if _, err := work.Closest(ctx, apitest.CommandWitnessProject, "hull paint"); err != nil {
		t.Fatal(err)
	}
	records := testserver.SearchRecordsWhere(t, w.Db, "words = $1", "hull paint")
	for _, record := range records {
		if record.Source != searchorigin.AnswererSource || record.CallerID != apitest.CommandWitnessAlice {
			t.Errorf("the planner's search is recorded for %q from %q, want %s from the bar", record.CallerID, record.Source, apitest.CommandWitnessAlice)
		}
	}
	if len(records) == 0 {
		t.Error("the planner's search left no record")
	}
	if _, err := going.ChangeWorkReadForTest(work, ctx, "/api/v2/search-results", url.Values{"q": {"unsaid"}, "limit": {"-1"}}, new(struct{})); err == nil || strings.Contains(err.Error(), "unsaid") {
		t.Fatalf("a refused read says %v, want an error without the person's words", err)
	}

	for owner, readable := range map[string]bool{apitest.CommandWitnessAlice: true, apitest.CommandWitnessBob: false} {
		apitest.SeedExec(t, w.Db, "make the project private", `update projects set visibility = 'private', owner = $2 where key = $1`, apitest.CommandWitnessProject, owner)
		if _, found, err := work.Issue(ctx, issue); err != nil || found != readable {
			t.Errorf("in a private project of %s the planner finds the issue: %t, %v; want %t", owner, found, err, readable)
		}
	}
}

func TestGoingChangePlannerReadsEveryPageOfPeople(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	name, email := seedPersonPastRow200(t, w.Db)
	w.Ask(t, going.GoingRunInputForTest{Words: "assign the ferry work to Grace Hopper", Line: "do"})
	planner := going.ServerChangePlannerForTest(w.Server.Server, ctx)
	claim, refusal := going.AgentListenerClaimForTest(planner, ctx, agentwire.ClaimRequest{Instance: "source-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	routes := *api.ServerAgentReadsForTest(w.Server)
	*api.ServerAgentReadsForTest(w.Server) = http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/v2/") {
			t.Errorf("the planner reads %s, want /api/v2 alone", r.URL.Path)
		}
		routes.ServeHTTP(rw, r)
	})
	work := going.NewChangeWorkForTest(going.ChangeWorkFieldsForTest{A: planner, Run: *claim.Run})
	people, err := work.People(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var stored int
	if err := w.Db.Pool.QueryRow(ctx, `select count(*) from people`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if last := (changeplan.Person{Email: email, Name: name}); len(people) != stored || !slices.Contains(people, last) {
		t.Fatalf("the planner reads %d of %d people, with %+v among them: %t", len(people), stored, last, slices.Contains(people, last))
	}
}

func TestThePlannerFindsSubIssuesInEachProjectThePersonMaySee(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	parent := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	for project, owner := range map[string]*string{"SHOAL": nil, "HIDDEN": new(apitest.CommandWitnessBob)} {
		apitest.SeedExec(t, w.Db, "another project", `insert into projects (key, name, default_assignee, visibility, owner)
			select $1, $1, $2, case when $3::text is null then 'public' else 'private' end, $3`, project, apitest.CommandWitnessAlice, owner)
	}
	for _, project := range []string{apitest.CommandWitnessProject, "SHOAL", "HIDDEN"} {
		apitest.SeedExec(t, w.Db, "a sub-issue", `insert into issues (key, project_key, number, title, created_by, rank, parent_key)
			values ($1 || '-50', $1, 50, 'Paint the hull', '{"kind":"user","id":"alice@d.example"}', 'U50', $2)`, project, parent)
	}
	w.Ask(t, going.GoingRunInputForTest{Words: "close its sub-issues", Line: "do"})
	planner := going.ServerChangePlannerForTest(w.Server.Server, ctx)
	claim, refusal := going.AgentListenerClaimForTest(planner, ctx, agentwire.ClaimRequest{Instance: "source-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	work := going.NewChangeWorkForTest(going.ChangeWorkFieldsForTest{A: planner, Run: *claim.Run})
	children, _, err := work.Issues(ctx, changeplan.Filter{Parent: parent})
	var keys []string
	for _, child := range children {
		keys = append(keys, child.Key)
	}
	slices.Sort(keys)
	if want := []string{apitest.CommandWitnessProject + "-50", "SHOAL-50"}; err != nil || !slices.Equal(keys, want) {
		t.Fatalf("the sub-issues are %q, %v; want %q", keys, err, want)
	}
	if _, _, err := work.Issues(ctx, changeplan.Filter{Project: "HIDDEN"}); err == nil {
		t.Fatal("a list the person may not read answers as an empty one")
	}
}

func TestARunThatRepliedBeforeARestartRepliesOnce(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	path := w.Ask(t, going.GoingRunInputForTest{Words: "what changed this week?", Line: "ask"})
	planner := going.ServerChangePlannerForTest(w.Server.Server, ctx)
	claim, refusal := going.AgentListenerClaimForTest(planner, ctx, agentwire.ClaimRequest{Instance: "before-restart"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	if err := going.ChangeWorkReplyForTest(going.NewChangeWorkForTest(going.ChangeWorkFieldsForTest{A: planner, Run: *claim.Run}), ctx, "Said before the restart."); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Db.Pool.Exec(ctx, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, claim.Run.ID); err != nil {
		t.Fatal(err)
	}
	claim, refusal = going.AgentListenerClaimForTest(planner, ctx, agentwire.ClaimRequest{Instance: "after-restart"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run after the restart: %+v, %v", claim, refusal)
	}
	going.AgentListenerWorkChangeForTest(planner, ctx, "after-restart", *claim.Run)
	w.Reaches(t, path, "done")
	if got := w.Replies(t, path); got != "Said before the restart." {
		t.Fatalf("replies = %q, want the one from before the restart", got)
	}
}

func TestCommandBarFilesLikeTitlesOfOnePlanButNoCopyOfAnOlderIssue(t *testing.T) {
	t.Parallel()
	const basket = "Checkout loses basket after voucher redemption"
	for name, tc := range map[string]struct {
		older  string
		titles []string
	}{
		"two like titles": {"Dashboard: slow first load", []string{"CSV export: quote comma-containing fields in parser",
			"CSV export: quote comma-containing fields in writer", "Dashboard: slow first load"}},
		"five closer titles before the copy": {basket, []string{basket + " Safari iPhone", basket + " Chrome Android",
			basket + " Firefox Linux", basket + " Edge Windows", basket + " Opera macOS", basket}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			older := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, tc.older)
			var issues []map[string]string
			for _, title := range tc.titles {
				issues = append(issues, map[string]string{"title": title})
			}
			written, err := json.Marshal(map[string]any{"issues": issues})
			if err != nil {
				t.Fatal(err)
			}
			startChangePlanner(t, w.Server, &scriptedDecisions{yes: []string{"op:create"}}, string(written))
			path := w.Ask(t, going.GoingRunInputForTest{Words: "file these for " + apitest.CommandWitnessProject, Line: "do"})
			w.Approve(t, path)
			rows := w.Reaches(t, path, "done").Plan.Rows
			if len(rows) != len(tc.titles) {
				t.Fatalf("the plan has %d rows, want %d", len(rows), len(tc.titles))
			}
			for at, row := range rows[:len(rows)-1] {
				if row.State != "done" || row.Created == "" {
					t.Errorf("row %d, like the others of its plan, is %s %q, want it filed", at, row.State, row.Reason)
				}
			}
			if last := rows[len(rows)-1]; last.State != "failed" || !strings.HasPrefix(last.Reason, "possible duplicate of "+older) {
				t.Errorf("the copy of %s is %s %q, want it refused as its duplicate", older, last.State, last.Reason)
			}
		})
	}
}

func TestARunOfAPersonalTokenReadsOnlyTheTokensProjects(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	listed := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	other := testserver.CreateTestIssue(t, w.Alice, "HARBOUR", "Repaint the pier")
	apitest.SeedExec(t, w.Db, "a restricted member", `update people set member_kind = 'restricted' where email = $1`, apitest.CommandWitnessAlice)
	apitest.SeedExec(t, w.Db, "who owns both projects", `update projects set owner = $1`, apitest.CommandWitnessAlice)
	minted := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/me/agent-tokens",
		map[string]any{"name": "command starter", "projects": []string{apitest.CommandWitnessProject}}, "")
	apitest.RequireCommandStatus(t, "make a token for one of them", minted, http.StatusCreated)
	token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted)
	created := apitest.AgentRequest(t, w.Handler, http.MethodPost, apitest.CommandBarRuns, going.GoingRunInputForTest{Words: "close " + listed, Line: "do"}, token.Token)
	apitest.RequireCommandStatus(t, "start a run with the token", created, http.StatusCreated)
	planner := going.ServerChangePlannerForTest(w.Server.Server, ctx)
	claim, refusal := going.AgentListenerClaimForTest(planner, ctx, agentwire.ClaimRequest{Instance: "token-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	work := going.NewChangeWorkForTest(going.ChangeWorkFieldsForTest{A: planner, Run: *claim.Run})
	for key, readable := range map[string]bool{listed: true, other: false} {
		if _, found, err := work.Issue(ctx, key); err != nil || found != readable {
			t.Errorf("the token's run finds %s: %t, %v; want %t", key, found, err, readable)
		}
	}
}

func TestAFaultInARowsChecksIsNotAMissingApproval(t *testing.T) {
	t.Parallel()
	server := &core.Server{Deps: core.Deps{Logger: slog.New(slog.DiscardHandler)}}
	for want, faults := range map[string][]error{
		apicode.AgentWriteNotApproved.FrameName():  {goingplan.Refusal{Reason: "gone"}, going.GoingGrantEndedForTest{Reason: going.GoingGrantSessionEndedForTest}, core.ErrorfForTest(apicode.GoingPlanChanged, "your sign-in ended")},
		apicode.AgentSignInUnavailable.FrameName(): {fmt.Errorf("confirm: %w", identity.ErrSignInUnavailable)},
		apicode.AgentCallFailed.FrameName():        {errors.New("connection reset"), context.DeadlineExceeded},
	} {
		for _, fault := range faults {
			if refusal := going.ServerGoingRowCheckRefusalForTest(server, "run", "gone", fault); refusal.Code != want {
				t.Errorf("%v is %s, want %s", fault, refusal.Code, want)
			}
		}
	}
}

func TestAnEndedGrantAndAUsedUpBudgetStopACommandBarRun(t *testing.T) {
	t.Parallel()
	ended := apirefusal.AgentError(apicode.AgentGrantEnded, "the grant ended", going.GoingGrantSessionEndedForTest)
	for _, tc := range []struct {
		name          string
		fault         error
		state, reason string
	}{
		{"an ended grant", ended, agentwire.StateStopped, going.GoingGrantSessionEndedForTest},
		{"an ended grant inside another fault", fmt.Errorf("plan the change: %w", ended), agentwire.StateStopped, going.GoingGrantSessionEndedForTest},
		{"an ended grant with no reason", going.GoingAgentRefusal(apicode.AgentGrantEnded, "the grant ended"), agentwire.StateFailed, "GRANT_ENDED"},
		{"the call budget", going.GoingAgentRefusal(apicode.AgentCallBudget, "no calls are left"), agentwire.StateStopped, "CALL_BUDGET"},
		{"the time budget", going.GoingAgentRefusal(apicode.AgentTimeBudget, "no time is left"), agentwire.StateStopped, "TIME_BUDGET"},
		{"a panicked call", going.GoingAgentRefusal(apicode.AgentCallPanicked, "planning the change panicked"), agentwire.StateFailed, "AGENT_KILLED: planning the change panicked"},
		{"another refusal", going.GoingAgentRefusal(apicode.AgentStaleLease, "the lease moved"), agentwire.StateFailed, "STALE_LEASE"},
		{"a fault with no refusal", errors.New("connection reset"), agentwire.StateFailed, "CALL_FAILED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if state, reason := going.ChangeEndingForTest(tc.fault); state != tc.state || reason != tc.reason {
				t.Fatalf("a run that ends with %v is %s %q, want %s %q", tc.fault, state, reason, tc.state, tc.reason)
			}
		})
	}
}
