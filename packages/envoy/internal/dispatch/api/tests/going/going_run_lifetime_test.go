//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestStopCancelsAStreamInFlight(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mux, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	var asked atomic.Int32
	held, left := make(chan struct{}), make(chan time.Time, 1)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The server cancels r.Context() at the client's close only once the body is read.
		_, _ = io.Copy(io.Discard, r.Body)
		if asked.Add(1) == 2 {
			close(held)
			<-r.Context().Done()
			left <- time.Now()
			return
		}
		_, _ = w.Write([]byte(`{"model":"jev-test","answers":{"answer":{"type":"noul","noul":0.9}},"usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	testcleanup.Add(t, provider.Close)
	api.ServerDepsForTest(served).Decider = core.NewDeciderForTest(core.DeciderFieldsForTest{Timeout: time.Hour, Model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: provider.URL,
		Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
	}}})
	start := func(words string) string {
		t.Helper()
		res := apitest.DispatchRequest(t, mux, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: words, Level: "fast"}, "alice")
		apitest.RequireCommandStatus(t, "start a Fast run", res, http.StatusCreated)
		return apitest.DecodeBody[struct{ ID string }](t, res).ID
	}
	_, planner := testserver.AgentOf(served, ctx)
	(*apiMoveGoing.AgentListenerDecisionTimeForTest(planner)) = time.Hour
	claim := func(want string) agentwire.ClaimedRun {
		t.Helper()
		claim, refusal := apiMoveGoing.AgentListenerClaimForTest(planner, ctx, agentwire.ClaimRequest{Instance: "stream-witness"})
		if refusal != nil || claim.Run == nil || claim.Run.ID != want {
			t.Fatalf("claim %s: %+v, %v", want, claim.Run, refusal)
		}
		return *claim.Run
	}
	decide := func(run agentwire.ClaimedRun, step int) *apirefusal.AgentRefusal {
		_, refusal := apiMoveGoing.AgentListenerCallForTest(planner, ctx, agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1, Kind: agentwire.KindDecision,
			Decision: &agentwire.DecisionRequest{State: json.RawMessage(`"fixture"`),
				Questions: map[string]agentloop.Question{"answer": {Type: "noul", Instructions: "Does it match?"}}}})
		return refusal
	}

	a := start("What changed on the ferry?")
	runA := claim(a)
	if refusal := decide(runA, 1); refusal != nil {
		t.Fatalf("A's first model call: %v", refusal)
	}
	second := make(chan *apirefusal.AgentRefusal, 1)
	go func() { second <- decide(runA, 2) }()
	testwait.Receive(t, "A's second model call to reach the model", held)
	b := start("What changed on the harbour?")
	type renewal struct {
		answer agentwire.RenewAnswer
		at     time.Time
	}
	renewed := make(chan renewal, 1)
	go func() {
		answer, refusal := apiMoveGoing.AgentListenerRenewForTest(planner, ctx, agentwire.RenewRequest{Instance: "stream-witness",
			Leases: []agentwire.Lease{{Run: a, LeaseToken: runA.LeaseToken}}})
		if refusal != nil {
			t.Errorf("the renewal of A's lease: %v", refusal)
		}
		renewed <- renewal{answer: answer, at: time.Now()}
	}()
	testwait.Quiet(t, "the renewal of A's lease", renewed, 500*time.Millisecond,
		"a renewal with nothing to say waits, and only its silence over a span shows that it waits")
	stopping := time.Now()
	apitest.RequireCommandStatus(t, "stop A by its run ID",
		apitest.DispatchRequest(t, mux, http.MethodPut, apitest.CommandBarRuns+"/"+a+"/state", map[string]string{"state": "stopped"}, "alice"), http.StatusOK)
	if late := testwait.Receive(t, "A's model call to end", left).Sub(stopping); late > time.Second {
		t.Fatalf("A's model call ended %s after the stop, want within 1 s", late.Round(time.Millisecond))
	}
	answered := testwait.Receive(t, "the renewal that waited", renewed)
	if late := answered.at.Sub(stopping); late > time.Second || !slices.Equal(answered.answer.Stopped, []string{a}) {
		t.Fatalf("the renewal that waited answered %+v %s after the stop, want A stopped within 1 s", answered.answer, late.Round(time.Millisecond))
	}
	if refusal := testwait.Receive(t, "A's held call to return", second); refusal == nil {
		t.Fatal("A's held model call answered after the stop")
	}
	if refusal := decide(runA, 3); refusal == nil || refusal.Code != apicode.AgentStaleLease.FrameName() {
		t.Errorf("a model call of A after the stop is answered %v, want %s", refusal, apicode.AgentStaleLease.FrameName())
	}
	if _, refusal := apiMoveGoing.AgentListenerStepForTest(planner, ctx, agentwire.StepRequest{Run: a, LeaseToken: runA.LeaseToken, Step: 3, Kind: agentwire.StepModel,
		Body: json.RawMessage(`{}`), Note: "After the stop"}); refusal == nil || refusal.Code != apicode.AgentStaleLease.FrameName() {
		t.Errorf("a step of A after the stop is answered %v, want %s", refusal, apicode.AgentStaleLease.FrameName())
	}

	runB := claim(b)
	for call := 1; call <= 6; call++ {
		if refusal := decide(runB, call); refusal != nil {
			t.Fatalf("B's model call %d of its six: %v", call, refusal)
		}
	}
	if refusal := decide(runB, 7); refusal == nil || refusal.Code != apicode.AgentCallBudget.FrameName() {
		t.Fatalf("B's seventh model call is answered %v, want %s", refusal, apicode.AgentCallBudget.FrameName())
	}
	if _, refusal := apiMoveGoing.AgentListenerEndForTest(planner, ctx, agentwire.EndRequest{Run: b, LeaseToken: runB.LeaseToken, State: agentwire.StateStopped,
		Reason: apicode.AgentCallBudget.FrameName(), Used: agentwire.Budget{Calls: 6}}); refusal != nil {
		t.Fatalf("B's end at its bound, after A was stopped: %v", refusal)
	}
	bound, _ := apiMoveGoing.GoingEndReason(apicode.AgentCallBudget.FrameName(), "fast")
	for _, want := range []struct{ id, name, reason string }{{a, "A", ""}, {b, "B", bound}} {
		read := apitest.DispatchRequest(t, mux, http.MethodGet, apitest.CommandBarRuns+"/"+want.id, nil, "alice")
		apitest.RequireCommandStatus(t, "read "+want.name, read, http.StatusOK)
		run := apitest.DecodeBody[apiMoveGoing.GoingRunWithPlanForTest](t, read).Run
		reason := ""
		if run.StopReason != nil {
			reason = *run.StopReason
		}
		if run.State != "stopped" || (want.reason != "" && (reason != want.reason || run.FinishedAt == nil)) {
			t.Errorf("%s reads %s %q, finished at %v; want it stopped, with its own end %q", want.name, run.State, reason, run.FinishedAt, want.reason)
		}
	}

	follow := apitest.DispatchRequest(t, mux, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: "And on the quay?", Level: "fast", Continues: a}, "alice")
	apitest.RequireCommandStatus(t, "continue A's conversation after the stop", follow, http.StatusCreated)
	runC := claim(apitest.DecodeBody[struct{ ID string }](t, follow).ID)
	for call := 1; call <= 6; call++ {
		if refusal := decide(runC, call); refusal != nil {
			t.Fatalf("the follow-up's model call %d of its six, after A was stopped mid-call: %v", call, refusal)
		}
	}
	if refusal := decide(runC, 7); refusal == nil || refusal.Code != apicode.AgentCallBudget.FrameName() {
		t.Fatalf("the follow-up's seventh model call is answered %v, want %s", refusal, apicode.AgentCallBudget.FrameName())
	}
}

func TestPanelFollowUpReadsSavedTurns(t *testing.T) {
	t.Parallel()
	const marker = "zebra-crossing-7731"
	before := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, before.Alice, apitest.CommandWitnessProject, "Original ferry work")
	unknown := apitest.CommandWitnessProject + "-999"
	testserver.ScriptDecisions(t, before.Server, &apitest.ScriptedDecisions{Yes: []string{"op:status", "key:" + unknown}})
	api.ServerDepsForTest(before.Server).ChangeWriter = apitest.ScriptedTitles("")
	running, restart := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	agent, _ := testserver.AgentOf(before.Server, running)
	go func() {
		defer close(stopped)
		if err := agent.Run(running); err != nil {
			t.Errorf("the first server's planner ended with %v", err)
		}
	}()
	first := before.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "close " + unknown + " beside the " + marker, Line: "do"})
	before.Reaches(t, first, "done")
	restart()
	testwait.Receive(t, "the first server's planner to stop", stopped)

	after := testserver.NewCookieCommandWitness(t, before.Db, false)
	var told sync.Mutex
	var bodies []string
	seen := func() []string {
		told.Lock()
		defer told.Unlock()
		taken := bodies
		bodies = nil
		return taken
	}
	testserver.StartChangePlanner(t, after.Server, &apitest.ScriptedDecisions{Yes: []string{"op:status"}, Seen: func(body []byte) {
		told.Lock()
		defer told.Unlock()
		bodies = append(bodies, string(body))
	}}, "")
	followUp := after.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "I meant the ferry work", Line: "do", Continues: apitest.RunIDOf(first)})
	if followUp == first {
		t.Fatal("the follow-up has the first run's ID")
	}
	waitEnded := func(path string) {
		t.Helper()
		testwait.Until(t, "the run to end or wait", func() (string, bool) {
			state := testserver.ReadRunLease(t, after, apitest.RunIDOf(path)).State
			return state, state == "done" || state == "waiting" || state == "failed" || state == "stopped"
		})
	}
	waitEnded(followUp)
	asked := seen()
	if len(asked) == 0 || !strings.Contains(strings.Join(asked, "\n"), marker) {
		t.Fatalf("after the restart, the follow-up's %d model calls do not hold the earlier turn's %q", len(asked), marker)
	}
	other := after.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "close " + apitest.CommandWitnessProject + "-998", Line: "do"})
	waitEnded(other)
	if asked := seen(); len(asked) == 0 || strings.Contains(strings.Join(asked, "\n"), marker) {
		t.Fatalf("a run in another conversation made %d model calls, and they hold %q: %t; want calls without it",
			len(asked), marker, strings.Contains(strings.Join(asked, "\n"), marker))
	}
}

func TestThePlannerTakesNoRunWithoutADecisionModel(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	before := w.Issues(t)
	api.ServerDepsForTest(w.Server).ChangeWriter = apitest.ScriptedTitles("")
	if api.ServerBackgroundForTest(w.Server).PlansChanges() {
		t.Fatal("a server with the command-bar model and no decision model says it plans changes, so its process starts the agent")
	}
	can := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v1/going/capability", nil, "")
	apitest.RequireCommandStatus(t, "read the capability", can, http.StatusOK)
	if apitest.DecodeBody[apiMoveGoing.GoingCapabilityForTest](t, can).CanChange {
		t.Fatalf("a server with the command-bar model and no decision model says it plans changes: %s", can.Body)
	}
	path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "close " + issue, Line: "do"})
	testwait.Span(t, 3*time.Second, "a planner that takes no run sends no signal, so only a span shows it took none")
	if lease := testserver.ReadRunLease(t, w, apitest.RunIDOf(path)); lease.State != "queued" || lease.Owner != "" || lease.Kills != 0 {
		t.Fatalf("with no decision model the run is %+v; want it queued and never claimed", lease)
	}
	if plans := testserver.RunCount(t, w, `select count(*) from going_plans where run_id = $1::uuid`, apitest.RunIDOf(path)); plans != 0 {
		t.Fatalf("with no decision model the run got %d plans", plans)
	}
	w.Unchanged(t, before)

	restarted := testserver.NewCookieCommandWitness(t, w.Db, false)
	testserver.StartChangePlanner(t, restarted.Server, &apitest.ScriptedDecisions{Yes: []string{"op:status"}, Picks: map[string]string{"status:" + issue: "done"}}, "")
	if run := restarted.Reaches(t, path, "waiting"); run.Plan == nil || len(run.Plan.Rows) != 1 {
		t.Fatalf("after a restart with the decision model, the queued run has the plan %+v; want its one change", run.Plan)
	}
}

// TestTheAgentHasNoToolForFilesOrProcesses: each route that a write tool of the agent names is a
// row of Dispatch's own route table under /api/, and every read is a dispatch call the catalogue
// of that table resolves. So no tool of the agent reads a file or a process. A tool that names no
// route would pass that loop unseen, so each one is named below with its reason, and any other
// fails.
func TestTheAgentHasNoToolForFilesOrProcesses(t *testing.T) {
	t.Parallel()
	served := map[string]bool{}
	for _, route := range api.ServerRoutesForTest((api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{TestHooks: core.TestHooks{Enabled: true}}}))) {
		served[route.Method+" "+route.Pattern] = true
	}
	// These writes have no v2 route yet (goingtools.WritesV2 holds nil for them). A call picks its
	// route from tool.Routes (going_tools_adapter.go, going_plan_caller.go), so a call of one finds none.
	noRouteYet := map[string]bool{"dispatch_finding": true, "dispatch_risk": true, "dispatch_constraint": true, "dispatch_pointer": true}
	named := 0
	var tools []goingtools.Tool
	for _, spec := range toolspec.DispatchTools {
		if tool, bound := goingtools.Lookup(spec.Name); bound {
			tools = append(tools, tool)
		}
	}
	for _, tool := range tools {
		switch {
		case len(tool.Routes) == 0 && !noRouteYet[tool.Spec.Name]:
			t.Errorf("%s names no route, so this test cannot see what it reads; give it its routes or name it in noRouteYet with the reason", tool.Spec.Name)
		case len(tool.Routes) != 0 && noRouteYet[tool.Spec.Name]:
			t.Errorf("%s now names routes; take it out of noRouteYet", tool.Spec.Name)
		}
		for _, route := range tool.Routes {
			named++
			if !strings.HasPrefix(route.Pattern, "/api/") || !served[route.Method+" "+route.Pattern] {
				t.Errorf("%s names %s %s, which is no route of Dispatch's table", tool.Spec.Name, route.Method, route.Pattern)
			}
		}
	}
	if named < 20 {
		t.Fatalf("the test read %d routes of the agent's tools; want the whole catalogue", named)
	}
}

type callsOfARun struct {
	goingagent.Wire
	mu    sync.Mutex
	calls []agentwire.CallRequest
}

func (c *callsOfARun) Call(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
	c.mu.Lock()
	c.calls = append(c.calls, request)
	c.mu.Unlock()
	return c.Wire.Call(ctx, request)
}

func (c *callsOfARun) sent() []agentwire.CallRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.calls)
}

// TestEveryCallOfARunIsARouteOfDispatch: the agent plans and answers a question and plans and carries out an
// approved comment, and each call it sends its server is kept as it leaves the agent. Each dispatch call, a
// fixed read of the planning, a read the model picked or the approved write, is a request that Dispatch's own
// router serves under /api/, and each other call is a verb of the server that names no path and no address.
// So no call of a run reads a file, a process or another address of the machine.
func TestEveryCallOfARunIsARouteOfDispatch(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	router := http.NewServeMux()
	for _, route := range api.ServerRoutesForTest(w.Server) {
		if strings.HasPrefix(route.Pattern, "/api/") {
			router.HandleFunc(route.Method+" "+route.Pattern, func(http.ResponseWriter, *http.Request) {})
		}
	}
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	writer, wire := &apitest.RecordedWriter{}, new(callsOfARun)
	script := testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, "", testserver.AgentWrites(writer), func(agent *goingagent.Agent, _ *apiMoveGoing.AgentListener) {
		wire.Wire, agent.Wire = agent.Wire, wire
	})
	defer func() { requireOnlyDispatchRoutes(t, router, wire.sent()) }()
	script.Store(&apitest.ScriptedDecisions{Yes: []string{"records"}, Picks: map[string]string{
		"read_group": "projects", "route": "GET /api/v2/projects/{key}/access", "path:key": apitest.CommandWitnessProject,
	}})
	writer.Say("Alice owns " + apitest.CommandWitnessProject + ".")
	asked := w.Settled(t, w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "who may see the " + apitest.CommandWitnessProject + " project, and who works on " + issue, Line: "ask", Level: "fast"}))
	if asked.State != "done" {
		t.Fatalf("the question ended %s %q, want done", asked.State, testserver.StopReason(asked))
	}
	script.Store(&apitest.ScriptedDecisions{Yes: []string{"instructs", "touch:body"}, Picks: map[string]string{
		"group": "issues", "route": "POST /api/v2/issues/{key}/comments", "path:key": issue,
	}})
	writer.Say(`{"body":"The ferry shipped on time."}`)
	changed := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "comment on " + issue + " that the ferry shipped on time", Line: "do"})
	w.Approve(t, changed)
	w.RequireRowsDone(t, w.Reaches(t, changed, "done"), 1)
}

// requireOnlyDispatchRoutes fails the test for each call that is no request that router serves, and
// when the calls hold no read and no write that it serves.
func requireOnlyDispatchRoutes(t *testing.T, router *http.ServeMux, calls []agentwire.CallRequest) {
	t.Helper()
	served := map[string]int{}
	for _, call := range calls {
		if call.Kind != agentwire.KindRoute {
			if call.Path != "" || call.URL != "" {
				t.Errorf("the run sent a %s call that names the path %q and the address %q; only a dispatch call names a path", call.Kind, call.Path, call.URL)
			}
			continue
		}
		var sent goingapi.Call
		if call.Tool != agentwire.ToolDispatch || json.Unmarshal(call.Arguments, &sent) != nil {
			t.Errorf("the run sent the tool %q with %s, which is no dispatch call", call.Tool, call.Arguments)
			continue
		}
		request, err := http.NewRequestWithContext(t.Context(), sent.Method, sent.Path, nil)
		if err != nil {
			t.Errorf("the run called %s %s, which is no request of Dispatch: %v", sent.Method, sent.Path, err)
			continue
		}
		if _, pattern := router.Handler(request); pattern == "" {
			t.Errorf("the run called %s %s, which Dispatch's router does not serve under /api/", sent.Method, sent.Path)
			continue
		}
		served[sent.Method]++
	}
	if served[http.MethodGet] == 0 || served[http.MethodPost] == 0 {
		t.Errorf("the runs sent %d reads and %d writes that Dispatch serves, want at least one of each: the test saw nothing it checks", served[http.MethodGet], served[http.MethodPost])
	}
	t.Logf("%d calls of the two runs, of them %d reads and %d writes of Dispatch's routes", len(calls), served[http.MethodGet], served[http.MethodPost])
}
