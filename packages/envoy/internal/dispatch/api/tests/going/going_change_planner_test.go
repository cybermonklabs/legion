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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const plannerOnlyReply = "I can only make changes for now. Say what to change."

type panickingRenewals struct{ goingagent.Wire }

func (panickingRenewals) Renew(_ context.Context, request agentwire.RenewRequest) (agentwire.RenewAnswer, error) {
	var renewed []agentwire.RenewAnswer
	return renewed[len(request.Leases)], nil
}

type failingTitles struct{ err error }

func (f failingTitles) Write(context.Context, changeplan.Bound, string, string) (changeplan.Written, error) {
	if f.err == nil {
		panic(apitest.PlantedCanary())
	}
	return changeplan.Written{}, f.err
}

func TestAPlannersFaultReachesItsLogWithoutItsText(t *testing.T) {
	t.Parallel()
	canary := apitest.PlantedCanary()
	for _, tc := range []struct {
		name, reason, line string
		fault              error
	}{
		{"a failed write of the words", "CALL_FAILED", "reason=CALL_FAILED error_types=", errors.New(canary)},
		{"a model's fault", "MODEL_REFUSED", `model_fault=refusal`, changeplan.ModelFault{Fault: agentloop.FaultRefusal, Detail: canary}},
		{"a panic", "AGENT_KILLED", "refusal_code=CALL_PANICKED", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			var logs logtest.Buffer
			logger := slog.New(slog.NewTextHandler(&logs, nil))
			testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:create"},
				Picks: map[string]string{"project:$0": apitest.CommandWitnessProject}})
			api.ServerDepsForTest(w.Server).ChangeWriter = failingTitles{tc.fault}
			api.ServerDepsForTest(w.Server).Logger = logger
			testserver.RunPlanner(t, w.Server, func(agent *goingagent.Agent, _ *going.AgentListener) { agent.Log = logger })
			path := w.Ask(t, going.GoingRunInputForTest{Words: "file a beacon test for " + apitest.CommandWitnessProject, Line: "do"})
			reason, known := going.GoingEndReason(tc.reason, "standard")
			var stopped string
			if run := w.Reaches(t, path, "failed"); run.StopReason != nil {
				stopped = *run.StopReason
			}
			if !known || stopped != reason {
				t.Fatalf("the run stops with %q, want %q", stopped, reason)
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
	broken := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Logger: slog.New(slog.DiscardHandler)}})
	broken.GoingRunEvents = going.NewGoingRunEventSignal()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	logs := &logtest.Buffer{}
	agent, _ := testserver.AgentOf(broken, ctx)
	agent.Log = slog.New(slog.NewTextHandler(logs, nil))
	claiming := make(chan error, 1)
	go func() { claiming <- agent.Run(ctx) }()
	logtest.AwaitLogged(t, logs, "the agent to answer a claim that panics",
		"dispatch: claim a command-bar run", apicode.AgentCallPanicked.FrameName())
	stop()
	if err := testwait.Receive(t, "the agent's loop to stop after a claim panicked", claiming); err != nil {
		t.Fatalf("after a claim panicked the loop ended with %v", err)
	}
	renewing, release := context.WithCancel(t.Context())
	defer release()
	holder, _ := testserver.AgentOf(broken, renewing)
	holder.Log = slog.New(slog.NewTextHandler(logs, nil))
	holder.Wire = panickingRenewals{Wire: holder.Wire}
	held := make(chan error, 1)
	go func() { held <- holder.Run(renewing) }()
	if err := testwait.Receive(t, "the agent to stop after its renewal panicked", held); err != nil {
		t.Fatalf("after a renewal panicked the loop ended with %v", err)
	}
	if renewing.Err() != nil {
		t.Fatal("the agent stopped because its own context ended, not because the renewal panicked")
	}
	logged := logs.String()
	panics := map[string]bool{}
	for line := range strings.Lines(logged) {
		_, doing, panicked := strings.Cut(line, `msg="dispatch: `)
		if doing, _, panicked = strings.Cut(doing, ` panicked"`); !panicked {
			continue
		}
		if !strings.Contains(line, " panic_type=runtime.") {
			t.Fatalf("the panic of %q logs no type of its value:\n%s", doing, logged)
		}
		panics[doing] = true
	}
	if !panics["claim a command-bar run"] || !panics["renew the command-bar leases"] {
		t.Fatalf("the two panics log no line each with the type of its value:\n%s", logged)
	}
}

const agentKilledPanicked = "AGENT_KILLED: planning the change panicked"

type panicOnce struct{ fired atomic.Int32 }

func (p *panicOnce) now() {
	if p.fired.Add(1) == 1 {
		panic(apitest.PlantedCanary())
	}
}

// TestAPanicInARunStopsNoRequest: a route that the server runs for a run panics once, in a read of the
// planning or in the approved write. The server recovers it and logs it, the run fails with AGENT_KILLED in
// the words that its planning panicked, the write that panicked leaves nothing behind, and the same
// server answers the next request and carries out the next run.
func TestAPanicInARunStopsNoRequest(t *testing.T) {
	t.Parallel()
	for _, at := range []string{"a read", "an approved write"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			logged, logger := apitest.ServerLog()
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			const words = "The ferry shipped on time."
			testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{
				Yes:   []string{"instructs", "touch:body"},
				Picks: map[string]string{"group": "issues", "route": "POST /api/v2/issues/{key}/comments", "path:key": issue},
			})
			deps, plant := api.ServerDepsForTest(w.Server), new(panicOnce)
			deps.Logger, deps.ChangeWriter = logger, apitest.ScriptedTitles(`{"body":"`+words+`"}`)
			switch at {
			case "a read":
				reads := *api.ServerAgentReadsForTest(w.Server)
				*api.ServerAgentReadsForTest(w.Server) = http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
					plant.now()
					reads.ServeHTTP(out, r)
				})
			case "an approved write":
				writes := testserver.GoingWritesOf(w.Server)
				routes := writes.Handler()
				writes.Put(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
					routes.ServeHTTP(out, r.WithContext(store.WithBeforeCommit(r.Context(), func(context.Context, pgx.Tx) error {
						plant.now()
						return nil
					})))
				}))
			}
			testserver.RunPlanner(t, w.Server)
			comments := func() int64 {
				t.Helper()
				return apitest.CountRows(t, w.Db, `select count(*) from comments where issue_key = $1 and body = $2 and deleted_at is null`, issue, words)
			}
			ask := func(approved bool) string {
				t.Helper()
				path := w.Ask(t, going.GoingRunInputForTest{Words: "comment on " + issue + " that the ferry shipped on time", Line: "do"})
				if approved {
					w.Approve(t, path)
				}
				return path
			}
			failed := w.Reaches(t, ask(at == "an approved write"), "failed")
			var stopped string
			if failed.StopReason != nil {
				stopped = *failed.StopReason
			}
			if stopped != agentKilledPanicked || plant.fired.Load() != 1 || comments() != 0 {
				t.Fatalf("after %s panicked the run stops with %q, the planted panic ran %d times and %d comments stand; want %q, once and none",
					at, stopped, plant.fired.Load(), comments(), agentKilledPanicked)
			}
			if !strings.Contains(logged.String(), `msg="dispatch: command-bar call panicked"`) {
				t.Errorf("the server logged no recovered panic of the call:\n%s", logged.String())
			}
			apitest.RequireCommandStatus(t, "read "+issue+" after the panic", apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+issue, nil, ""), http.StatusOK)
			w.RequireRowsDone(t, w.Reaches(t, ask(true), "done"), 1)
			if made := comments(); made != 1 {
				t.Fatalf("the next run after the panic made %d comments, want one", made)
			}
		})
	}
}

func TestCommandBarPlansCarriesOutAndReversesAChange(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	before := w.Issues(t)
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{
		Yes:   []string{"op:priority", "op:create"},
		Picks: map[string]string{"priority:" + issue: "1", "parent:$0": issue, "project:$0": apitest.CommandWitnessProject},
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
	var tokens int
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce((budget_used->>'tokens')::int, 0) from going_runs where id = $1::uuid`,
		strings.TrimPrefix(path, apitest.CommandBarRuns+"/")).Scan(&tokens); err != nil {
		t.Fatal(err)
	}
	if tokens < 7 {
		t.Fatalf("after its plan was parked the run counts %d tokens, want at least the 7 its titles took", tokens)
	}
	if plan == nil || len(plan.Rows) != 2 || plan.Titles[issue] != "Original ferry work" {
		t.Fatalf("plan = %+v, want the new priority and the new issue, with the issue's title", plan)
	}
	var ticks []apitest.CommandTick
	create := -1
	for _, row := range plan.Rows {
		tick := apitest.CommandTick{Row: row.Number, Tick: true}
		if row.Class == "create_plain" {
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

func TestCommandBarPlansACommentByTheRouteItChoseAndPostsIt(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	const words = "The ferry shipped on time."
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{
		Yes:   []string{"instructs", "touch:body"},
		Picks: map[string]string{"group": "issues", "route": "POST /api/v2/issues/{key}/comments", "path:key": issue},
	}, `{"body":"`+words+`"}`)
	path := w.Ask(t, going.GoingRunInputForTest{Words: "comment on " + issue + " that the ferry shipped on time", Line: "do"})
	run := testwait.Until(t, "the run to plan or answer", func() (going.GoingRunWithPlanForTest, bool) {
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
		apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
		run := apitest.DecodeBody[going.GoingRunWithPlanForTest](t, res)
		return run, run.State != "queued" && run.State != "working"
	})
	if run.State != "waiting" || run.Plan == nil || len(run.Plan.Rows) != 1 {
		t.Fatalf("the run is %s with plan %+v and reply %q; want it waiting on the comment's row alone", run.State, run.Plan, w.Replies(t, path))
	}
	if row := run.Plan.Rows[0]; row.Class != "call" || row.Says != "Comment on: issue "+issue+"; comment "+words {
		t.Fatalf("the row is a %q row that says %q; want the comment route's call with the words the writer wrote", row.Class, row.Says)
	}
	if !run.Plan.Rows[0].Undoable {
		t.Fatalf("the comment's row says it cannot be undone, and its route declares an Undo")
	}
	w.Approve(t, path)
	w.RequireRowsDone(t, w.Reaches(t, path, "done"), 1)
	var posted int
	if err := w.Db.Pool.QueryRow(t.Context(), `select count(*) from comments where issue_key = $1 and body = $2 and author->>'id' = $3`,
		issue, words, apitest.CommandWitnessAlice).Scan(&posted); err != nil {
		t.Fatal(err)
	}
	if posted != 1 {
		t.Fatalf("%d comments by Alice on %s say %q; want the one the plan posted", posted, issue, words)
	}
	w.RequireRunOffersUndo(t, path)
	apitest.RequireCommandStatus(t, "undo the comment", apitest.ReverseCommand(w.Alice, path), http.StatusOK)
	if err := w.Db.Pool.QueryRow(t.Context(), `select count(*) from comments where issue_key = $1 and body = $2 and deleted_at is null`,
		issue, words).Scan(&posted); err != nil {
		t.Fatal(err)
	}
	if posted != 0 {
		t.Fatalf("after Undo %d comments on %s still say %q; want the plan's comment deleted", posted, issue, words)
	}
}

func TestCommandBarAsksAndTakesTheAnswerAsAFollowUp(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:status", "key:" + apitest.CommandWitnessProject + "-999"},
		Picks: map[string]string{"status:" + issue: "done"}}, "")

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
	script := testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Held: held, Left: left}, "",
		func(_ *goingagent.Agent, a *going.AgentListener) {
			*going.AgentListenerDecisionTimeForTest(a) = time.Hour
		})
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
	script.Store(&apitest.ScriptedDecisions{Yes: []string{"op:status"}, Picks: map[string]string{"status:" + issue: "done"}})
	if run := w.Reaches(t, w.Ask(t, going.GoingRunInputForTest{Words: "close " + issue, Line: "do"}), "waiting"); run.Plan == nil {
		t.Fatal("the planner took no run after a stopped one")
	}
}

func TestCommandBarFilesNoNewIssueYet(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, "")
	path := w.Ask(t, going.GoingRunInputForTest{Words: "the ferry ramp sticks in frost", Line: "file"})
	w.Reaches(t, path, "done")
	if got := w.Replies(t, path); got != plannerOnlyReply {
		t.Fatalf("reply = %q, want %q", got, plannerOnlyReply)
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
			testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:status"}, Picks: map[string]string{"status:" + issue: "done"}}, "")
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
	for words, script := range map[string]apitest.ScriptedDecisions{
		"claim %s and start it":        {Yes: []string{"op:claim", "op:status", "claim:%s"}, Picks: map[string]string{"status:%s": "in_progress"}},
		"close %s with the label late": {Yes: []string{"op:status", "op:label_add"}, Picks: map[string]string{"status:%s": "done", "word:%s": "late"}},
	} {
		t.Run(words, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			named := apitest.ScriptedDecisions{Picks: map[string]string{}}
			for _, id := range script.Yes {
				named.Yes = append(named.Yes, strings.ReplaceAll(id, "%s", issue))
			}
			for id, pick := range script.Picks {
				named.Picks[strings.ReplaceAll(id, "%s", issue)] = pick
			}
			testserver.StartChangePlanner(t, w.Server, &named, "")
			path := w.Ask(t, going.GoingRunInputForTest{Words: strings.ReplaceAll(words, "%s", issue), Line: "do"})
			w.Approve(t, path)
			w.RequireRowsDone(t, w.Reaches(t, path, "done"), 2)
		})
	}
}

func TestCommandBarWritesApprovedChangesOnceTheDatabaseTakesThem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		fault           string
		refused, writes int
	}{
		{"on its second try", pgerrcode.RaiseException, 1, 2},
		{"on its third try", pgerrcode.RaiseException, 2, 3},
		{"after its write met another at its first two tries", pgerrcode.SerializationFailure, 2, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.fault == pgerrcode.SerializationFailure {
				apitest.ExpectConflict(t)
			}
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			refuseFirst(t, w, "insert on going_plan_landings", tc.fault, tc.refused)
			logs := &logtest.Buffer{}
			testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:status"}, Picks: map[string]string{"status:" + issue: "done"}}, "",
				func(agent *goingagent.Agent, _ *going.AgentListener) {
					agent.Clock, agent.Log = testserver.PausesUpTo(agent.Clock, 0), slog.New(slog.NewTextHandler(logs, nil))
				})
			path := w.Ask(t, going.GoingRunInputForTest{Words: "close " + issue, Line: "do"})
			w.Approve(t, path)
			w.RequireRowsDone(t, w.Reaches(t, path, "done"), 1)
			var tries, kills int
			if err := w.Db.Pool.QueryRow(t.Context(), `select (select last_value from refused_writes), kills from going_runs where id = $1::uuid`,
				strings.TrimPrefix(path, apitest.CommandBarRuns+"/")).Scan(&tries, &kills); err != nil {
				t.Fatal(err)
			}
			if tries != tc.writes || kills != 0 {
				t.Fatalf("the change took %d writes and %d returns to the queue, want %d and none", tries, kills, tc.writes)
			}
			if refused := logs.Lines("dispatch: end a command-bar run"); refused != "" {
				t.Fatalf("the server refused an end of the agent's turn: %s", refused)
			}
		})
	}
}

func TestCommandBarWaitsFiveSecondsThenTwentyBeforeTheTriesOfAWrite(t *testing.T) {
	t.Parallel()
	served := clocktest.New(time.Now())
	w := testserver.NewCookieCommandWitnessOn(t, testserver.TestServerOptions{Store: storetest.Open(t), Clock: served})
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	path := w.ApproveClose(t, issue)
	pauses := []time.Duration{5 * time.Second, 20 * time.Second}
	refuseFirst(t, w, "insert on going_plan_landings", pgerrcode.RaiseException, len(pauses))
	written := w.PlannerCarriesOutAside(t, time.Hour)
	for i, pause := range pauses {
		served.AwaitArmedAt(t, fmt.Sprintf("the pause of %v after refused write %d", pause, i+1), served.Now().Add(pause))
		served.Advance(pause)
	}
	testwait.Receive(t, "the planner to carry out the change", written)
	w.RequireClosedOnce(t, path, issue)
}

// A change refused on each of its three tries fails with the words of the last, and the run
// carries out the change after it. A claim after a crash goes on from the tries the server stored.
func TestCommandBarFailsAChangeOnItsThirdTryAndGoesOn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		stored, refuse int
	}{
		{"three tries in one claim", 0, 3},
		{"the third try on a claim after two", 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			keys := []string{testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.FileIssue(t, "Harbour work")}
			path := w.ApproveAll(t, "close both", keys...)
			run := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
			apitest.SeedExec(t, w.Db, "count the tries of an earlier claim", `update going_plan_rows set tries = $2 where run_id = $1::uuid and row = 0`, run, tc.stored)
			refuseFirst(t, w, "insert on going_plan_landings", pgerrcode.RaiseException, tc.refuse)
			w.PlannerCarriesOut(t, 0)
			plan := w.ReadPlan(t, path)
			if row := plan.Rows[0]; row.State != "failed" || row.Reason != going.GoingRowUnwrittenWordsForTest {
				t.Errorf("the first change is %s %q, want failed %q", row.State, row.Reason, going.GoingRowUnwrittenWordsForTest)
			}
			if row := plan.Rows[1]; row.State != "done" {
				t.Errorf("the second change is %s %q, want done", row.State, row.Reason)
			}
			var tries []int
			var kills int
			if err := w.Db.Pool.QueryRow(t.Context(), `select array_agg(r.tries order by r.row), g.kills from going_plan_rows r join going_runs g on g.id = r.run_id
				where r.run_id = $1::uuid group by g.kills`, run).Scan(&tries, &kills); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(tries, []int{3, 1}) || kills != 0 {
				t.Errorf("the changes were tried %v times and the run went back to the queue %d times, want [3 1] and never", tries, kills)
			}
		})
	}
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
			testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:status"}, Picks: map[string]string{"status:" + issue: "done"}, Faults: faults}, "")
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
	apitest.SeedExec(t, w.Db, "more people than one page lists", `insert into people (email, name)
		select 'crew' || n || '@d.example', 'Crew member ' || n from generate_series(1, 210) n`)
	res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, going.GoingRunInputForTest{Words: "repaint", Line: "do"}, "")
	apitest.RequireCommandStatus(t, "start a command-bar run", res, http.StatusCreated)
	agent, listener := testserver.AgentOf(w.Server, ctx)
	claim, refusal := going.AgentListenerClaimForTest(listener, ctx, agentwire.ClaimRequest{Instance: "source-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	work := goingagent.NewWork(agent, *claim.Run)

	issues, total, err := work.Issues(ctx, changeplan.Filter{Project: apitest.CommandWitnessProject})
	if err != nil || len(issues) != 251 || total != 251 {
		t.Fatalf("read %d of %d issues, %v; want all 251", len(issues), total, err)
	}
	told, err := work.Text(ctx, issue)
	if err != nil || !strings.HasPrefix(told, "\ncomment by "+apitest.CommandWitnessBob+": Remark 52.") || !strings.Contains(told, "Remark 3.") || strings.Contains(told, "Remark 2.") {
		t.Fatalf("the issue's text is %q, %v; want its newest 50 comments, the newest first", told, err)
	}
	people, everyone, err := work.People(ctx)
	named := slices.IndexFunc(people, func(person changeplan.Person) bool {
		return person.Email == "crew7@d.example" && person.Name == "Crew member 7"
	})
	var stored int
	if err := w.Db.Pool.QueryRow(ctx, `select count(*) from people`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if err != nil || !everyone || len(people) != stored || stored <= core.MaxListLimit || named < 0 {
		t.Fatalf("read %d people, every one %t, %v, crew7 at %d; want all %d with their names", len(people), everyone, err, named, stored)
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
	if _, err := work.Closest(ctx, "lower", "unsaid"); err == nil || strings.Contains(err.Error(), "unsaid") {
		t.Fatalf("a refused read says %v, want an error without the person's words", err)
	}

	for owner, readable := range map[string]bool{apitest.CommandWitnessAlice: true, apitest.CommandWitnessBob: false} {
		apitest.SeedExec(t, w.Db, "make the project private", `update projects set visibility = 'private', owner = $2 where key = $1`, apitest.CommandWitnessProject, owner)
		if _, found, err := work.Issue(ctx, issue); err != nil || found != readable {
			t.Errorf("in a private project of %s the planner finds the issue: %t, %v; want %t", owner, found, err, readable)
		}
	}
}

func seedPersonPastRow200(t *testing.T, database *store.Store) (name, email string) {
	t.Helper()
	apitest.SeedExec(t, database, "more people than one page holds", `insert into people (email, name)
		select 'person-' || lpad(n::text, 3, '0') || '@example.test', 'Reader ' || n from generate_series(1, 230) n`)
	name, email = "Grace Hopper", "zz-harbour@example.test"
	apitest.SeedExec(t, database, "the last person", `insert into people (email, name) values ($1, $2)`, email, name)
	return name, email
}

func TestGoingChangePlannerReadsEveryPageOfPeople(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	name, email := seedPersonPastRow200(t, w.Db)
	w.Ask(t, going.GoingRunInputForTest{Words: "assign the ferry work to Grace Hopper", Line: "do"})
	agent, listener := testserver.AgentOf(w.Server, ctx)
	claim, refusal := going.AgentListenerClaimForTest(listener, ctx, agentwire.ClaimRequest{Instance: "source-witness"})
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
	work := goingagent.NewWork(agent, *claim.Run)
	people, _, err := work.People(ctx)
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
	agent, listener := testserver.AgentOf(w.Server, ctx)
	claim, refusal := going.AgentListenerClaimForTest(listener, ctx, agentwire.ClaimRequest{Instance: "source-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	work := goingagent.NewWork(agent, *claim.Run)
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
	agent, listener := testserver.AgentOf(w.Server, ctx)
	claim, refusal := going.AgentListenerClaimForTest(listener, ctx, agentwire.ClaimRequest{Instance: "before-restart"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	if err := goingagent.NewWork(agent, *claim.Run).Reply(ctx, "Said before the restart."); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Db.Pool.Exec(ctx, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, claim.Run.ID); err != nil {
		t.Fatal(err)
	}
	agent.Instance = "after-restart"
	claim, refusal = going.AgentListenerClaimForTest(listener, ctx, agentwire.ClaimRequest{Instance: agent.Instance})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run after the restart: %+v, %v", claim, refusal)
	}
	agent.Work(ctx, *claim.Run)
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
			testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:create"}}, string(written))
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

func TestARestrictedMembersChangeIsPlannedAsAFullMembersIs(t *testing.T) {
	t.Parallel()
	for _, restricted := range []bool{false, true} {
		t.Run(fmt.Sprintf("restricted %t", restricted), func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			if restricted {
				apitest.SeedExec(t, w.Db, "who owns the project", `update projects set owner = $1 where key = $2`, apitest.CommandWitnessAlice, apitest.CommandWitnessProject)
				apitest.SeedExec(t, w.Db, "a restricted member", `update people set member_kind = 'restricted' where email = $1`, apitest.CommandWitnessAlice)
			}
			testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:status"}, Picks: map[string]string{"status:" + issue: "done"}}, "")
			path := w.Ask(t, going.GoingRunInputForTest{Words: "close " + issue, Line: "do"})
			if plan := w.Reaches(t, path, "waiting").Plan; plan == nil || len(plan.Rows) != 1 {
				t.Fatalf("closing %s planned %+v, want one row", issue, plan)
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
	agent, listener := testserver.AgentOf(w.Server, ctx)
	claim, refusal := going.AgentListenerClaimForTest(listener, ctx, agentwire.ClaimRequest{Instance: "token-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	work := goingagent.NewWork(agent, *claim.Run)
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

func unseenIssue(t *testing.T, w testserver.CommandWitness) string {
	t.Helper()
	return hiddenProjectIssue(t, w, "MOAT")
}

func runTells(t *testing.T, w testserver.CommandWitness, path string, ended bool) (planCode int, said string) {
	t.Helper()
	run := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
	apitest.RequireCommandStatus(t, "read the run", run, http.StatusOK)
	plan := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, "")
	said = run.Body.String() + "\n" + plan.Body.String()
	if ended {
		said += "\n" + strings.Join(replayEvents(t, w.Alice, path, ""), "\n")
	}
	return plan.Code, said
}

func requireRunGoneTo(t *testing.T, reader http.Handler, path string, ended bool, what string, lost ...string) {
	t.Helper()
	reads := []string{path, path + "/plan"}
	if ended {
		reads = append(reads, path+"/events")
	}
	for _, read := range reads {
		requireRunNotFoundWithout(t, what+": GET "+read, apitest.DispatchRequest(t, reader, http.MethodGet, read, nil, ""), lost...)
	}
}

func endPlanned(t *testing.T, planner *going.AgentListener, run agentwire.ClaimedRun, state string) {
	t.Helper()
	if _, refusal := going.AgentListenerEndForTest(planner, t.Context(), agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: state}); refusal != nil {
		t.Fatal(refusal)
	}
}

func proposeFrom(t *testing.T, planner *going.AgentListener, run agentwire.ClaimedRun, work *plannedWork, change agentwire.PlanChange) {
	t.Helper()
	work.propose(t, &agentwire.PlanProposal{Summary: "rename it", Changes: []agentwire.PlanChange{change}})
	endPlanned(t, planner, run, agentwire.StateWaiting)
}

func claimPlanned(t *testing.T, w testserver.CommandWitness, planner *going.AgentListener, says, instance string) (string, agentwire.ClaimedRun, *plannedWork) {
	t.Helper()
	return claimAsked(t, w, planner, going.GoingRunInputForTest{Words: says, Line: "do"}, instance)
}

func claimAsked(t *testing.T, w testserver.CommandWitness, planner *going.AgentListener, input going.GoingRunInputForTest, instance string) (string, agentwire.ClaimedRun, *plannedWork) {
	t.Helper()
	path := w.Ask(t, input)
	claim, refusal := going.AgentListenerClaimForTest(planner, t.Context(), agentwire.ClaimRequest{Instance: instance})
	if refusal != nil || claim.Run == nil || apitest.CommandBarRuns+"/"+claim.Run.ID != path {
		t.Fatalf("claim %s: %+v, %v", path, claim, refusal)
	}
	return path, *claim.Run, workOf(planner, *claim.Run)
}

func workerReplied(t *testing.T, w testserver.CommandWitness, says, words string, steps ...agentwire.StepRequest) string {
	t.Helper()
	ctx := t.Context()
	path := w.Ask(t, going.GoingRunInputForTest{Words: says, Line: "do"})
	client, lease := testserver.E4Lease(t, w.Server, strings.TrimPrefix(path, apitest.CommandBarRuns+"/"))
	for at, step := range steps {
		step.Run, step.LeaseToken, step.Step = lease.Run, lease.LeaseToken, at+1
		if _, err := client.Step(ctx, step); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := client.Frames(ctx, agentwire.FramesRequest{Run: lease.Run, LeaseToken: lease.LeaseToken,
		Frames: []agentwire.Frame{{Name: "reply", Data: apitest.CommandJSON(t, map[string]string{"text": words})}}}); err != nil {
		t.Fatal(err)
	}
	if err := client.End(ctx, agentwire.EndRequest{Run: lease.Run, LeaseToken: lease.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	return path
}

func readStep(t *testing.T, key, result string) agentwire.StepRequest {
	t.Helper()
	return agentwire.StepRequest{Kind: agentwire.StepTool, Note: "Read " + key, Body: apitest.CommandJSON(t, map[string]any{
		"call":   map[string]any{"tool": agentwire.ToolDispatch, "arguments": map[string]string{"method": http.MethodGet, "path": "/api/v2/issues/" + key}},
		"result": result})}
}

func TestARunThatReadANameItsReaderNeverSawStillTellsHerItsWords(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	unseen, private := unseenIssue(t, w), w.VaultIssue(t)
	naming := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work after "+unseen)
	created := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues", map[string]string{"project": apitest.CommandWitnessProject, "title": "Ferry work"}, "")
	apitest.RequireCommandStatus(t, "create the issue to rename", created, http.StatusCreated)
	renamed := apitest.DecodeBody[struct{ Key string }](t, created).Key
	planner := plannerOf(w.Server, ctx)
	planned := func(says string, keys ...string) (string, agentwire.ClaimedRun, *plannedWork) {
		path, run, work := claimPlanned(t, w, planner, says, "planner-names")
		for _, key := range keys {
			if _, found, err := work.Issue(ctx, key); err != nil || !found {
				t.Fatalf("control: the planner reads %s: found %t, %v", key, found, err)
			}
		}
		return path, run, work
	}
	replied := func(says, words string, keys ...string) string {
		path, run, work := planned(says, keys...)
		if err := work.Reply(ctx, words); err != nil {
			t.Fatal(err)
		}
		endPlanned(t, planner, run, agentwire.StateDone)
		return path
	}
	worked := func(says, words string, keys ...string) string {
		paths := make([]string, len(keys))
		for at, key := range keys {
			paths[at] = "/api/v2/issues/" + key
		}
		path, _ := workerRead(t, w, says, words, true, func() {}, paths...)
		return path
	}
	type told struct {
		path, words string
		vault       bool
	}
	runs := []told{
		{replied("what is the ferry work", "The planner read the ferry work", naming), "The planner read the ferry work", false},
		{replied("what is the vault work", "The planner read the vault work", naming, private), "The planner read the vault work", true},
		{worked("what is the ferry work", "The agent read the ferry work", naming), "The agent read the ferry work", false},
		{worked("what is the vault work", "The agent read the vault work", naming, private), "The agent read the vault work", true},
	}
	proposed, run, proposer := planned("rename the ferry work", naming)
	const title = "Ferry work renamed"
	proposeFrom(t, planner, run, proposer, apitest.E4Rename(t, renamed, title))
	check := func(lost bool) {
		for _, run := range runs {
			if lost && run.vault {
				requireRunGoneTo(t, w.Alice, run.path, true, fmt.Sprintf("with VAULT lost, a run that read %s and %s", naming, private), run.words, "VAULT")
				continue
			}
			if _, said := runTells(t, w, run.path, true); !strings.Contains(said, run.words) {
				t.Errorf("with VAULT lost %t, a run that read %s (and %s %t) tells alice %s; want %q shown",
					lost, naming, private, run.vault, said, run.words)
			}
		}
		if code, said := runTells(t, w, proposed, false); code != http.StatusOK || !strings.Contains(said, title) {
			t.Errorf("with VAULT lost %t, the plan made from a read of %s answers HTTP %d and the run tells %s, want the plan with %q", lost, naming, code, said, title)
		}
	}
	check(false)
	w.LeaveVault(t, private)
	check(true)
}

func TestThePlannerKeepsWhatItReadOfFiveThousandIssues(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	apitest.SeedExec(t, w.Db, "five thousand issues", `insert into issues (key, project_key, number, title, created_by, rank)
		select $1 || '-' || n, $1, n, 'Ferry task ' || n, '{"kind":"user","id":"alice@d.example"}', 'U' || lpad(n::text, 5, '0')
		from generate_series(2, 5000) as n`, apitest.CommandWitnessProject)
	unseenIssue(t, w)
	moved, kept := apitest.CommandWitnessProject+"-7", apitest.CommandWitnessProject+"-8"
	planner := plannerOf(w.Server, ctx)
	path, run, work := claimPlanned(t, w, planner, "close every ferry task", "planner-five-thousand")
	started := time.Now()
	issues, total, err := work.Issues(ctx, changeplan.Filter{Project: apitest.CommandWitnessProject})
	read := time.Since(started)
	if err != nil || len(issues) != 5000 || total != 5000 {
		t.Fatalf("the planner reads %d of %d issues, %v; want 5000", len(issues), total, err)
	}
	words := "Read every ferry task and " + moved
	started = time.Now()
	if err := work.Reply(ctx, words); err != nil {
		t.Fatal(err)
	}
	keptIn := time.Since(started)
	endPlanned(t, planner, run, agentwire.StateDone)
	var size, names int
	if err := w.Db.Pool.QueryRow(ctx, `select coalesce(sum(octet_length(body->>'made_from')), 0), coalesce(sum(jsonb_array_length(coalesce(body->'made_from'->'issue', '[]'))), 0)
		from going_run_steps where run_id = $1::uuid and body ? 'made_from'`, run.ID).Scan(&size, &names); err != nil {
		t.Fatal(err)
	}
	started = time.Now()
	_, said := runTells(t, w, path, true)
	checked := time.Since(started)
	t.Logf("5000 issues: read in %s; kept %d names in %d bytes in %s; the run and its events read back in %s", read, names, size, keptIn, checked)
	if names < 5000 || !strings.Contains(said, words) {
		t.Errorf("the planner kept %d names in %d bytes, and the run tells %s; want every key it read and its reply", names, size, said)
	}
	apitest.SeedExec(t, w.Db, "move "+moved+" to MOAT", `with resolved as (delete from issue_resolved where issue_key = $1), state as (delete from user_issue_state where issue_key = $1)
		update issues set key = 'MOAT-100', project_key = 'MOAT', number = 100 where key = $1`, moved)
	if _, said := runTells(t, w, path, true); strings.Contains(said, words) {
		t.Errorf("after %s moved to MOAT, which alice cannot see, the run that read it among 5000 tells her %s; want %q withheld", moved, said, words)
	}
	path, run, work = claimPlanned(t, w, planner, "close every ferry task again", "planner-five-thousand-after")
	if issues, total, err := work.Issues(ctx, changeplan.Filter{Project: apitest.CommandWitnessProject}); err != nil || len(issues) != 4999 || total != 4999 {
		t.Fatalf("control: after the move the planner reads %d of %d issues, %v; want 4999", len(issues), total, err)
	}
	after := "Read every ferry task and " + kept
	if err := work.Reply(ctx, after); err != nil {
		t.Fatal(err)
	}
	endPlanned(t, planner, run, agentwire.StateDone)
	if _, said := runTells(t, w, path, true); !strings.Contains(said, after) {
		t.Errorf("a run that read the 4999 issues alice still sees and names %s tells her %s; want %q shown", kept, said, after)
	}
}

func TestWhatThePlannerWroteFromAProjectsLabelsReachesOnlyAReaderWhoStillSeesIt(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	private := w.VaultIssue(t)
	const label = "quartz lantern signal"
	apitest.SeedExec(t, w.Db, "label the private issue", `update issues set labels = array[$2] where key = $1`, private, label)
	planner := plannerOf(w.Server, ctx)
	path, run, work := claimPlanned(t, w, planner, "what labels does the vault use", "planner-labels")
	if labels, err := work.Labels(ctx, "VAULT"); err != nil || !slices.Contains(labels, label) {
		t.Fatalf("control: the planner reads the labels of VAULT as %q, %v; want %q", labels, err, label)
	}
	if err := work.Reply(ctx, "Read "+label); err != nil {
		t.Fatal(err)
	}
	endPlanned(t, planner, run, agentwire.StateDone)
	if _, said := runTells(t, w, path, true); !strings.Contains(said, label) {
		t.Fatalf("control: the run tells %s, want its reply", said)
	}
	w.LeaveVault(t, private)
	requireRunGoneTo(t, w.Alice, path, true, "after alice lost VAULT, the run whose planner read the labels of VAULT", label, "VAULT")
}

func TestARunMayRepeatANameThatStoodInTextItsReaderMayRead(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	renamed := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	unseen, source := unseenIssue(t, w), w.VaultIssue(t)
	filed := apitest.DispatchRequest(t, w.Bob, http.MethodPost, "/api/v1/issues", map[string]string{"project": "MOAT", "title": "Drain the north cistern"}, "")
	apitest.RequireCommandStatus(t, "bob files a second MOAT issue", filed, http.StatusCreated)
	never := apitest.DecodeBody[struct{ Key string }](t, filed).Key
	title := "Public report about " + unseen
	apitest.SeedExec(t, w.Db, "the readable issue names the unseen one", `update issues set title = $2 where key = $1`, source, title)
	read := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+source, nil, "")
	if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), title) {
		t.Fatalf("control: alice reads %s as HTTP %d %s, want %q", source, read.Code, read.Body, title)
	}
	planner := plannerOf(w.Server, ctx)
	planned := func(says string) (string, agentwire.ClaimedRun, *plannedWork) {
		path, run, work := claimPlanned(t, w, planner, says, "planner-mentions")
		if got, found, err := work.Issue(ctx, source); err != nil || !found || got.Title != title {
			t.Fatalf("control: the planner reads %s as %+v (found %t, %v), want %q", source, got, found, err, title)
		}
		return path, run, work
	}
	replied := func(words string) string {
		path, run, work := planned("what does the report say")
		if err := work.Reply(ctx, words); err != nil {
			t.Fatal(err)
		}
		endPlanned(t, planner, run, agentwire.StateDone)
		return path
	}
	worked := func(step agentwire.StepRequest, words string) string {
		return workerReplied(t, w, "what does the report say", words, step)
	}
	type told struct {
		name, path, words string
		readable, read    bool
	}
	runs := []told{
		{"the planner repeats the title it read", replied(title), title, true, true},
		{"a worker's step repeats the title it read", worked(readStep(t, source, "step 1, call 1: status 200\n"+read.Body.String()), "Read "+title), "Read " + title, false, false},
		{"the planner names an issue that stood in nothing it read", replied("Read " + never), "Read " + never, false, true},
		{"a worker's model step claims to have read about an issue", worked(agentwire.StepRequest{Kind: agentwire.StepModel, Note: "Read the report",
			Body: apitest.CommandJSON(t, map[string]any{"read": "", "mentioned": never})}, "Read "+never), "Read " + never, false, false},
		{"a worker's tool step claims to have read about an issue", worked(agentwire.StepRequest{Kind: agentwire.StepTool, Note: "Read the report",
			Body: apitest.CommandJSON(t, map[string]any{
				"call":   map[string]any{"tool": agentwire.ToolDispatch, "arguments": map[string]string{"method": http.MethodGet, "path": "/api/v2/issues/" + renamed}},
				"result": "step 1, call 1: status 200\nnothing", "mentioned": never})}, "Read "+never), "Read " + never, false, false},
	}
	proposed, run, proposer := planned("rename the ferry work after the report")
	proposeFrom(t, planner, run, proposer, apitest.E4Rename(t, renamed, title))
	check := func(lost bool) {
		for _, run := range runs {
			if lost && run.read {
				requireRunGoneTo(t, w.Alice, run.path, true, "after alice lost VAULT, "+run.name+" from "+source, run.words, title, "VAULT")
				continue
			}
			want := run.readable && !lost
			if _, said := runTells(t, w, run.path, true); strings.Contains(said, run.words) != want {
				t.Errorf("with VAULT lost %t, %s: the run tells %s; want %q shown %t", lost, run.name, said, run.words, want)
			}
		}
		if lost {
			requireRunGoneTo(t, w.Alice, proposed, false, "after alice lost VAULT, the plan made from the report "+source, title, "VAULT")
			return
		}
		if code, said := runTells(t, w, proposed, false); code != http.StatusOK || !strings.Contains(said, title) {
			t.Errorf("the plan that renames %s to the report's title answers HTTP %d and the run tells %s, want the plan with %q", renamed, code, said, title)
		}
	}
	check(false)
	w.LeaveVault(t, source)
	check(true)
}

func TestAWorkersStepReleasesNoNameItsReaderCannotSee(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		planner bool
		legacy  bool
		step    func(t *testing.T, unseen, public string) agentwire.StepRequest
	}{
		{name: "the planner read it in a public report", planner: true},
		{name: "direct server fields", step: func(t *testing.T, unseen, _ string) agentwire.StepRequest {
			return agentwire.StepRequest{Kind: agentwire.StepModel, Body: apitest.CommandJSON(t, map[string]string{"read": "", "mentioned": unseen})}
		}},
		{name: "hidden call argument only", step: func(t *testing.T, unseen, _ string) agentwire.StepRequest {
			return readStep(t, unseen, "step 1, call 1: status 404\nissue not found")
		}},
		{name: "invented result only", step: func(t *testing.T, unseen, public string) agentwire.StepRequest {
			return readStep(t, public, "step 1, call 1: status 200\nPublic report about "+unseen)
		}},
		{name: "legacy stored step", legacy: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, w := t.Context(), testserver.NewCommandWitness(t)
			unseen := unseenIssue(t, w)
			public := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Public source")
			report := w.FileIssue(t, "Public report about "+unseen)
			words := "Read " + unseen
			var path string
			switch {
			case row.planner:
				planner := plannerOf(w.Server, ctx)
				var run agentwire.ClaimedRun
				var work *plannedWork
				path, run, work = claimPlanned(t, w, planner, "inspect public work", "planner-report")
				if got, found, err := work.Issue(ctx, report); err != nil || !found || !strings.Contains(got.Title, unseen) {
					t.Fatalf("control: the planner reads %s as %+v (found %t, %v), want a title that names %s", report, got, found, err, unseen)
				}
				if err := work.Reply(ctx, words); err != nil {
					t.Fatal(err)
				}
				endPlanned(t, planner, run, agentwire.StateDone)
			case row.legacy:
				path = w.Ask(t, going.GoingRunInputForTest{Words: "inspect public work", Line: "do"})
				client, lease := testserver.E4Lease(t, w.Server, strings.TrimPrefix(path, apitest.CommandBarRuns+"/"))
				apitest.SeedExec(t, w.Db, "keep a raw tool step an earlier build wrote", `insert into going_run_steps (run_id, step, kind, body, note)
					values ($1::uuid, 1, $2, jsonb_build_object('result', $3::text), 'Read an issue')`, lease.Run, agentwire.StepTool, "step 1, call 1: status 200\n"+unseen)
				if _, err := client.Frames(ctx, agentwire.FramesRequest{Run: lease.Run, LeaseToken: lease.LeaseToken,
					Frames: []agentwire.Frame{{Name: "reply", Data: apitest.CommandJSON(t, map[string]string{"text": words})}}}); err != nil {
					t.Fatal(err)
				}
				if err := client.End(ctx, agentwire.EndRequest{Run: lease.Run, LeaseToken: lease.LeaseToken, State: agentwire.StateDone}); err != nil {
					t.Fatal(err)
				}
			default:
				path = workerReplied(t, w, "inspect public work", words, row.step(t, unseen, public))
			}
			var allowed string
			if err := w.Db.Pool.QueryRow(ctx, `select coalesce(string_agg(body->>'mentioned', ' '), '') from going_run_steps where run_id = $1::uuid`,
				strings.TrimPrefix(path, apitest.CommandBarRuns+"/")).Scan(&allowed); err != nil {
				t.Fatal(err)
			}
			if held := strings.Contains(allowed, unseen); held != row.planner {
				t.Errorf("the run's steps allow %q, want %s allowed %t", allowed, unseen, row.planner)
			}
			if _, said := runTells(t, w, path, true); strings.Contains(said, words) != row.planner {
				t.Errorf("the run tells alice %s; want %q shown %t", said, words, row.planner)
			}
		})
	}
}

func TestANameThePlannerOnlyAskedWithIsNoNameItRead(t *testing.T) {
	t.Parallel()
	for _, labelled := range []bool{false, true} {
		t.Run(fmt.Sprintf("an issue holds the label %t", labelled), func(t *testing.T) {
			t.Parallel()
			ctx, w := t.Context(), testserver.NewCommandWitness(t)
			unseen := unseenIssue(t, w)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			if labelled {
				apitest.SeedExec(t, w.Db, "label the ferry work with the hidden key", `update issues set labels = array[$2] where key = $1`, issue, unseen)
			}
			planner := plannerOf(w.Server, ctx)
			path, run, work := claimPlanned(t, w, planner, "list the ferry work labelled "+unseen, "planner-asked")
			issues, _, err := work.Issues(ctx, changeplan.Filter{Project: apitest.CommandWitnessProject, Labels: []string{unseen}})
			if err != nil || (len(issues) == 1) != labelled {
				t.Fatalf("control: the planner lists %+v, %v; want the labelled issue listed %t", issues, err, labelled)
			}
			words := "Read the ferry work labelled " + unseen
			if err := work.Reply(ctx, words); err != nil {
				t.Fatal(err)
			}
			endPlanned(t, planner, run, agentwire.StateDone)
			if _, said := runTells(t, w, path, true); strings.Contains(said, words) != labelled {
				t.Errorf("the run whose planner asked with %s tells alice %s; want %q shown %t", unseen, said, words, labelled)
			}
		})
	}
}

func aroundRead(t *testing.T, w testserver.CommandWitness, path string, first, then func()) {
	t.Helper()
	reads := api.ServerAgentReadsForTest(w.Server)
	served := *reads
	t.Cleanup(func() { *reads = served })
	var done atomic.Bool
	*reads = http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path || !done.CompareAndSwap(false, true) {
			served.ServeHTTP(out, r)
			return
		}
		first()
		served.ServeHTTP(out, r)
		then()
	})
}

func TestANameThePlannerReadIsReadByWhereItStoodAndWhenItsReaderSawIt(t *testing.T) {
	t.Parallel()
	const secret = "Unannounced moon launch"
	for _, row := range []struct {
		name, read                        string
		only                              bool
		seenBefore, seenDuring, seenAfter bool
	}{
		{name: "returned while she held it only during the read", read: "list", seenDuring: true},
		{name: "returned, lost between the read and the record", read: "list", seenBefore: true, seenDuring: true},
		{name: "named in a title, lost between the read and the record", read: "issue", seenBefore: true, seenDuring: true},
		{name: "named in a title, gained between the read and the record", read: "issue", seenAfter: true},
		{name: "named in a title she never saw", read: "issue"},
		{name: "a title that is only the name she never saw", read: "issue", only: true},
		{name: "a comment that is only the name she never saw", read: "text", only: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, w := t.Context(), testserver.NewCommandWitness(t)
			private := w.VaultIssue(t)
			apitest.SeedExec(t, w.Db, "title the vault work", `update issues set title = $2 where key = $1`, private, secret)
			if !row.seenBefore {
				w.LeaveVault(t, private)
			}
			title := "Ferry work after " + private
			if row.only {
				title = private
			}
			if row.read == "text" {
				title = "Ferry work"
			}
			naming := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, title)
			if row.read == "text" {
				apitest.RequireCommandStatus(t, "comment the name alone", apitest.DispatchRequest(t, w.Alice, http.MethodPost,
					"/api/v1/issues/"+naming+"/comments", map[string]string{"body": private}, ""), http.StatusCreated)
			}
			planner := plannerOf(w.Server, ctx)
			path, run, work := claimPlanned(t, w, planner, "what comes before the ferry work", "planner-race")
			grant := func() {
				testserver.SeedMember(t, w.Db, *api.ServerDepsForTest(w.Server), apitest.CommandWitnessAlice, "full", "VAULT")
			}
			read := "/api/v2/issues/" + naming
			if row.read == "list" {
				read = "/api/v2/issues"
			}
			aroundRead(t, w, read, func() {
				if row.seenDuring && !row.seenBefore {
					grant()
				}
			}, func() {
				switch {
				case row.seenDuring && !row.seenAfter:
					w.LeaveVault(t, private)
				case !row.seenDuring && row.seenAfter:
					grant()
				}
			})
			switch row.read {
			case "list":
				issues, _, err := work.Issues(ctx, changeplan.Filter{})
				if err != nil {
					t.Fatal(err)
				}
				listed := map[string]string{}
				for _, issue := range issues {
					listed[issue.Key] = issue.Title
				}
				if _, held := listed[naming]; !held || (listed[private] == secret) != row.seenDuring {
					t.Fatalf("control: the planner lists %v; want %s, and %s with its title %t", listed, naming, private, row.seenDuring)
				}
			case "issue":
				if issue, found, err := work.Issue(ctx, naming); err != nil || !found || issue.Title != title {
					t.Fatalf("control: the planner reads %s as %+v, found %t, %v; want the title %q", naming, issue, found, err, title)
				}
			case "text":
				if said, err := work.Text(ctx, naming); err != nil || !strings.Contains(said, private) {
					t.Fatalf("control: the planner reads the text of %s as %q, %v; want the comment %s", naming, said, err, private)
				}
			}
			words := "The ferry work comes after " + private
			if row.read == "list" && row.seenDuring {
				words = "Read " + secret
			}
			if err := work.Reply(ctx, words); err != nil {
				t.Fatal(err)
			}
			endPlanned(t, planner, run, agentwire.StateDone)
			if row.seenBefore && !row.seenAfter {
				requireRunGoneTo(t, w.Alice, path, true, fmt.Sprintf("the run read %s while alice saw it and she lost it before the record", private), words, secret)
				return
			}
			shown := row.seenAfter || !row.seenDuring
			if _, said := runTells(t, w, path, true); strings.Contains(said, words) != shown {
				t.Errorf("seen before the read %t, during it %t, after it %t: the run tells alice %s; want %q shown %t",
					row.seenBefore, row.seenDuring, row.seenAfter, said, words, shown)
			}
			if row.seenAfter {
				w.LeaveVault(t, private)
				requireRunGoneTo(t, w.Alice, path, true, fmt.Sprintf("once alice loses VAULT, the run that read %s while she gained it", private), words, secret)
			}
		})
	}
}

func TestABlockerOrAListedProjectItsReaderCouldSeeNeitherBeforeNorAfterTheReadIsNotNamedToTheRun(t *testing.T) {
	t.Parallel()
	for _, seen := range []bool{false, true} {
		t.Run(fmt.Sprintf("she sees VAULT while the planner reads %t", seen), func(t *testing.T) {
			t.Parallel()
			ctx, w := t.Context(), testserver.NewCommandWitness(t)
			private := w.VaultIssue(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			filed := func(what string, fields map[string]any) string {
				fields["project"], fields["force"] = apitest.CommandWitnessProject, true
				return apitest.CreatedIssue(t, what, apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues", fields, "")).Key
			}
			waiting := filed("file the ferry work waiting on the vault", map[string]any{"title": "Waiting on the vault", "blocked_by": []string{private}})
			under := filed("file the ferry work under the vault", map[string]any{"title": "Under the vault", "parent": private})
			if !seen {
				w.LeaveVault(t, private)
			}
			planner := plannerOf(w.Server, ctx)
			path, run, work := claimPlanned(t, w, planner, "what waits on the vault", "planner-blocked")
			limit := url.Values{"limit": {"200"}}
			for _, read := range []struct {
				path  string
				query url.Values
			}{
				{"/api/v2/issues/" + waiting, nil},
				{"/api/v2/issues/" + under, nil},
				{"/api/v2/issues", limit},
				{"/api/v2/projects/" + apitest.CommandWitnessProject + "/issues", limit},
				{"/api/v2/projects", limit},
			} {
				var answer json.RawMessage
				if found, err := work.read(ctx, read.path, read.query, &answer); err != nil || !found {
					t.Fatalf("the planner reads %s: found %t, %v", read.path, found, err)
				}
				if seen || read.path == "/api/v2/projects" {
					continue
				}
				var decoded any
				if err := json.Unmarshal(answer, &decoded); err != nil {
					t.Fatalf("GET %s: %v", read.path, err)
				}
				eachAnswerString(decoded, "", func(field, value string) {
					if strings.Contains(value, private) {
						t.Errorf("GET %s names %s, which alice cannot see, in %q", read.path, private, field)
					}
				})
			}
			plain, named := waiting+" waits on an issue that you cannot see", waiting+" waits on "+private
			for _, words := range []string{plain, named} {
				if err := work.Reply(ctx, words); err != nil {
					t.Fatal(err)
				}
			}
			endPlanned(t, planner, run, agentwire.StateDone)
			if seen {
				w.LeaveVault(t, private)
				requireRunGoneTo(t, w.Alice, path, true, fmt.Sprintf("a run that read %s and %s while alice saw their blocker and parent %s, after she lost it", waiting, under, private),
					named, private)
				return
			}
			_, said := runTells(t, w, path, true)
			if strings.Contains(said, named) {
				t.Errorf("a run that read %s and %s, whose blocker and parent %s alice never saw, tells her %s; want %q withheld", waiting, under, private, said, named)
			}
			if !strings.Contains(said, plain) {
				t.Errorf("a run that read %s and %s, whose blocker and parent %s alice never saw, tells her %s; want %q shown",
					waiting, under, private, said, plain)
			}
		})
	}
}

func TestASearchOfAProjectItsReaderNeverSawOnlyMentionsIt(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	w.LeaveVault(t, w.VaultIssue(t))
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	planner := plannerOf(w.Server, ctx)
	path, run, work := claimPlanned(t, w, planner, "find the moon work", "planner-search-unseen")
	if keys, err := work.Closest(ctx, "VAULT", "moon launch"); err != nil || len(keys) != 0 {
		t.Fatalf("the planner searches VAULT, which alice cannot see, and finds %v, %v; want nothing", keys, err)
	}
	words := "I found nothing you can read about the moon launch"
	if err := work.Reply(ctx, words); err != nil {
		t.Fatal(err)
	}
	endPlanned(t, planner, run, agentwire.StateDone)
	if _, said := runTells(t, w, path, true); !strings.Contains(said, words) {
		t.Errorf("a run whose planner searched only VAULT, which alice never saw, tells her %s; want %q shown", said, words)
	}
}

func TestASearchAnswersFiltersAreAnEchoAndItsResultsAreIdentities(t *testing.T) {
	t.Parallel()
	answer := []byte(`{"filters":{"project":["MOAT"],"author":"MOAT-2"},"results":[{"key":"VAULT-1","project":"VAULT"}]}`)
	if names := going.GoingIdentityNamesForTest("/api/v2/search-results", answer); !slices.Equal(names, []string{"VAULT", "VAULT-1"}) {
		t.Errorf("a search answer gives the identities %v; want its result VAULT-1 and its project VAULT, and not the filters it echoes", names)
	}
}

func TestAWorkersListReadKeepsAnIssueItsReaderLostBeforeTheStep(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	const secret = "Unannounced moon launch"
	private := w.VaultIssue(t)
	apitest.SeedExec(t, w.Db, "title the vault work", `update issues set title = $2 where key = $1`, private, secret)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	listed := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues", nil, "")
	apitest.RequireCommandStatus(t, "alice lists her issues", listed, http.StatusOK)
	if !strings.Contains(listed.Body.String(), secret) {
		t.Fatalf("control: alice's list holds no %q: %s", secret, listed.Body)
	}
	w.LeaveVault(t, private)
	step := agentwire.StepRequest{Kind: agentwire.StepTool, Note: "Listed the issues", Body: apitest.CommandJSON(t, map[string]any{
		"call":   map[string]any{"tool": agentwire.ToolDispatch, "arguments": map[string]string{"method": http.MethodGet, "path": "/api/v2/issues"}},
		"result": "step 1, call 1: status 200\n" + listed.Body.String()})}
	words := "Read " + secret
	path := workerReplied(t, w, "what is in my issues", words, step)
	if _, said := runTells(t, w, path, true); strings.Contains(said, words) {
		t.Errorf("a worker that listed %s before alice lost VAULT tells her %s; want %q withheld", private, said, words)
	}
}

func eachAnswerString(value any, field string, each func(field, value string)) {
	switch value := value.(type) {
	case string:
		each(field, value)
	case []any:
		for _, one := range value {
			eachAnswerString(one, field, each)
		}
	case map[string]any:
		for name, one := range value {
			eachAnswerString(one, name, each)
		}
	}
}

func TestThePlannersAnswersHoldTextOnlyInTextFields(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	unseen := unseenIssue(t, w)
	issue := apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, unseen, unseen)
	apitest.RequireCommandStatus(t, "comment the name alone", apitest.DispatchRequest(t, w.Alice, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/comments", map[string]string{"body": unseen}, ""), http.StatusCreated)
	apitest.SeedExec(t, w.Db, "label the issue MOAT", `update issues set labels = array['MOAT'] where key = $1`, issue.Key)
	apitest.SeedExec(t, w.Db, "name the project MOAT-1", `update projects set name = $2 where key = $1`, apitest.CommandWitnessProject, unseen)
	planner := plannerOf(w.Server, ctx)
	_, _, work := claimPlanned(t, w, planner, "what is the moat work", "planner-fields")
	reads := api.ServerAgentReadsForTest(w.Server)
	served := *reads
	t.Cleanup(func() { *reads = served })
	var held sync.Mutex
	answers := map[string][]byte{}
	*reads = http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		answered := httptest.NewRecorder()
		served.ServeHTTP(answered, r)
		held.Lock()
		answers[r.URL.Path] = answered.Body.Bytes()
		held.Unlock()
		maps.Copy(out.Header(), answered.Header())
		out.WriteHeader(answered.Code)
		_, _ = out.Write(answered.Body.Bytes())
	})
	if _, _, err := work.Issues(ctx, changeplan.Filter{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := work.Issues(ctx, changeplan.Filter{Project: apitest.CommandWitnessProject}); err != nil {
		t.Fatal(err)
	}
	if said, err := work.Text(ctx, issue.Key); err != nil || !strings.Contains(said, unseen) {
		t.Fatalf("control: the planner reads the text of %s as %q, %v", issue.Key, said, err)
	}
	if _, err := work.Closest(ctx, apitest.CommandWitnessProject, unseen); err != nil {
		t.Fatal(err)
	}
	if _, err := work.Labels(ctx, apitest.CommandWitnessProject); err != nil {
		t.Fatal(err)
	}
	if _, _, err := work.Projects(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := work.People(ctx); err != nil {
		t.Fatal(err)
	}
	project := "/api/v2/projects/" + apitest.CommandWitnessProject
	for _, path := range []string{"/api/v2/issues", project + "/issues", "/api/v2/issues/" + issue.Key, "/api/v2/issues/" + issue.Key + "/comments",
		"/api/v2/artifacts/" + issue.PrimaryArtifactID, "/api/v2/search-results", project + "/labels", "/api/v2/projects", "/api/v2/users"} {
		if _, read := answers[path]; !read {
			t.Errorf("control: the planner never read %s; it read %v", path, slices.Sorted(maps.Keys(answers)))
		}
	}
	for path, answer := range answers {
		identity := going.GoingIdentityNamesForTest(path, answer)
		for _, name := range []string{unseen, "MOAT"} {
			if slices.Contains(identity, name) {
				t.Errorf("GET %s takes %s, which it holds only in text or in its list of projects, for an identity: %s", path, name, answer)
			}
		}
		if path == "/api/v2/issues" && !slices.Contains(identity, issue.Key) {
			t.Errorf("control: GET %s gives the identities %v, without the key %s it lists", path, identity, issue.Key)
		}
		var decoded any
		if err := json.Unmarshal(answer, &decoded); err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		eachAnswerString(decoded, "", func(field, value string) {
			if strings.ContainsAny(value, " \n") && !going.GoingAnswerTextForTest(field) {
				t.Errorf("GET %s holds text in %q, which is no text field: %q", path, field, value)
			}
		})
	}
}
