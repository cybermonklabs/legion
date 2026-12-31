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
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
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
		res := apitest.DispatchRequest(t, mux, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{Words: words, Level: "fast"}, "alice")
		apitest.RequireCommandStatus(t, "start a Fast run", res, http.StatusCreated)
		return apitest.DecodeBody[struct{ ID string }](t, res).ID
	}
	_, planner := testserver.AgentOf(served, ctx)
	(*core.AgentListenerDecisionTimeForTest(planner)) = time.Hour
	claim := func(want string) agentwire.ClaimedRun {
		t.Helper()
		claim, refusal := core.AgentListenerClaimForTest(planner, ctx, agentwire.ClaimRequest{Instance: "stream-witness"})
		if refusal != nil || claim.Run == nil || claim.Run.ID != want {
			t.Fatalf("claim %s: %+v, %v", want, claim.Run, refusal)
		}
		return *claim.Run
	}
	decide := func(run agentwire.ClaimedRun, step int) *apirefusal.AgentRefusal {
		_, refusal := core.AgentListenerCallForTest(planner, ctx, agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1, Kind: agentwire.KindDecision,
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
		answer, refusal := core.AgentListenerRenewForTest(planner, ctx, agentwire.RenewRequest{Instance: "stream-witness",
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
	if _, refusal := core.AgentListenerStepForTest(planner, ctx, agentwire.StepRequest{Run: a, LeaseToken: runA.LeaseToken, Step: 3, Kind: agentwire.StepModel,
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

	follow := apitest.DispatchRequest(t, mux, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{Words: "And on the quay?", Level: "fast", Continues: a}, "alice")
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
	first := before.Ask(t, api.GoingRunInputForTest{Words: "close " + unknown + " beside the " + marker, Line: "do"})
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
	followUp := after.Ask(t, api.GoingRunInputForTest{Words: "I meant the ferry work", Line: "do", Continues: apitest.RunIDOf(first)})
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
	other := after.Ask(t, api.GoingRunInputForTest{Words: "close " + apitest.CommandWitnessProject + "-998", Line: "do"})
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
	if apitest.DecodeBody[api.GoingCapabilityForTest](t, can).CanChange {
		t.Fatalf("a server with the command-bar model and no decision model says it plans changes: %s", can.Body)
	}
	path := w.Ask(t, api.GoingRunInputForTest{Words: "close " + issue, Line: "do"})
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

// TestTheAgentHasNoToolForFilesOrProcesses: each route that a tool of the agent names, and each
// fixed read of the planner, is a row of Dispatch's own route table under /api/. So no tool of the
// agent reads a file or a process. A tool that names no route would pass that loop unseen, so each
// one is named below with its reason, and any other fails.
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
	tools := append(goingtools.Reads(), goingtools.Writes()...)
	for name, rows := range goingtools.WritesV2() {
		tools = append(tools, goingtools.Tool{Routes: rows})
		tools[len(tools)-1].Spec.Name = name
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
	planner := &core.AgentListener{}
	for _, read := range []struct {
		path   string
		served bool
	}{
		{"/api/v2/me", true}, {"/api/v2/priorities?limit=5", true}, {"/etc/passwd", false}, {"file:///etc/passwd", false},
		{"https://example.com/api/v2/me", false}, {"//example.com/api/v2/me", false}, {"../etc/passwd", false},
	} {
		path, refusal := core.AgentListenerReadPathForTest(planner, t.Context(), agentwire.CallRequest{Tool: agentwire.ReadTool,
			Arguments: apitest.CommandJSON(t, map[string]string{"path": read.path})})
		named++
		pattern, _, _ := strings.Cut(path, "?")
		switch {
		case read.served && (refusal != nil || !served[http.MethodGet+" "+pattern]):
			t.Errorf("the planner's read of %s goes to %q (%v), which is no route of Dispatch's table", read.path, path, refusal)
		case !read.served && refusal == nil:
			t.Errorf("the planner reads %s as %q, which is no path of Dispatch's routes", read.path, path)
		}
	}
	for _, tool := range []string{"dispatch_whoami", "dispatch_limits", "dispatch_priorities", "read_file", "run_command"} {
		if path, refusal := core.AgentListenerReadPathForTest(planner, t.Context(), agentwire.CallRequest{Tool: tool}); refusal == nil ||
			refusal.Code != apicode.AgentUnknownTool.FrameName() {
			t.Errorf("the planner's read %s goes to %q (%v), want %s", tool, path, refusal, apicode.AgentUnknownTool.FrameName())
		}
	}
	if !served[http.MethodGet+" /api/v2/agents"] {
		t.Errorf("the planner's roster (%s) reads GET /api/v2/agents, which is no route of Dispatch's table", agentwire.ReadRoster)
	}
	if named < 20 {
		t.Fatalf("the test read %d routes of the agent's tools; want the whole catalogue", named)
	}
}
