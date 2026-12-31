//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAgentSocketHandsOffCreatedRun(t *testing.T) {
	t.Parallel()
	mux, db, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	const rawPath = "/people/fixture-only-identity"
	const rawBlock = "dispatch://FIXTURE-1/spec#b-fixture-only-selection"
	created := apitest.DispatchRequest(t, mux, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{
		Words: "What changed?", Context: &api.GoingContextInputForTest{Path: rawPath, Block: rawBlock},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create run with raw context = %d %s", created.Code, created.Body)
	}
	id := apitest.DecodeBody[struct{ ID string }](t, created).ID
	ctx := t.Context()
	var path, block string
	if err := db.Pool.QueryRow(ctx, `select context->>'path', context->>'block' from going_runs where id = $1`, id).Scan(&path, &block); err != nil || path != rawPath || block != rawBlock {
		t.Fatalf("claim fixture did not persist both context markers: path=%q block=%q err=%v", path, block, err)
	}
	for _, secret := range [][]byte{nil, make([]byte, agentwire.SecretSize)} {
		stranger := agentwire.Client{Path: listener.Path(), Secret: secret}
		_, err := stranger.Claim(ctx, agentwire.ClaimRequest{Instance: "stranger"})
		apitest.RequireAgentCode(t, err, apicode.Unauthorized.V1Name())
	}
	if _, err := client.Hello(ctx, agentwire.HelloRequest{Instance: "s6-test"}); err != nil {
		t.Fatal(err)
	}
	claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "s6-test"})
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("claim = %+v, %v; want %s", claim.Run, err, id)
	}
	if len(claim.Run.Context) != 0 {
		t.Fatalf("claim exposed unresolved context: %s", claim.Run.Context)
	}
	req := agentwire.StepRequest{Run: id, LeaseToken: uuid.NewString(), Step: 1, Kind: agentwire.StepModel, Body: json.RawMessage(`{}`), Note: "first step"}
	_, err = client.Step(ctx, req)
	apitest.RequireAgentCode(t, err, apicode.AgentStaleLease.FrameName())
	req.LeaseToken = claim.Run.LeaseToken
	if _, err := client.Step(ctx, req); err != nil {
		t.Fatal(err)
	}
	var note string
	if err := db.Pool.QueryRow(ctx, `select note from going_run_steps where run_id = $1 and step = 1`, id).Scan(&note); err != nil || note != "first step" {
		t.Fatalf("read saved step = %q, %v", note, err)
	}
	res := apitest.DispatchRequest(t, mux, http.MethodPut, apitest.CommandBarRuns+"/"+id+"/state", map[string]string{"state": "stopped"}, "alice")
	if res.Code != http.StatusOK {
		t.Fatalf("stop = %d %s", res.Code, res.Body)
	}
	req.Step++
	_, err = client.Step(ctx, req)
	apitest.RequireAgentCode(t, err, apicode.AgentStaleLease.FrameName())
}

func TestAgentDecisionRefusesInvalidGrantAndLease(t *testing.T) {
	t.Parallel()
	mux, db, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	id := apitest.StartCommandBarRun(t, mux, "alice")
	foreign := apitest.StartCommandBarRun(t, mux, "bob")
	var replace atomic.Bool
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/systemone" || r.Header.Get("Authorization") != "Bearer dispatch-test-key" {
			t.Errorf("provider request path or authorization is wrong")
		}
		if replace.Load() {
			if _, err := db.Pool.Exec(r.Context(), `update going_runs set lease_token = gen_random_uuid() where id = $1`, id); err != nil {
				t.Errorf("replace the live lease: %v", err)
			}
		}
		_, _ = w.Write([]byte(`{"model":"jev-test","answers":{"answer":{"type":"noul","noul":0.9}},"usage":{"input_tokens":12,"output_tokens":1}}`))
	}))
	testcleanup.Add(t, provider.Close)
	api.ServerDepsForTest(served).Decider = core.NewDeciderForTest(core.DeciderFieldsForTest{Timeout: time.Second, Model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: provider.URL,
		Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
	}}})
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	ctx := t.Context()
	lease, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "s6-test"})
	if err != nil || lease.Run == nil || lease.Run.ID != id {
		t.Fatalf("claim = %+v, %v", lease.Run, err)
	}
	req := agentwire.CallRequest{Run: id, LeaseToken: lease.Run.LeaseToken, Kind: agentwire.KindDecision,
		Decision: &agentwire.DecisionRequest{State: json.RawMessage(`"fixture"`),
			Questions: map[string]agentloop.Question{"answer": {Type: "noul", Instructions: "Does it match?"}}}}
	answer, err := client.Call(ctx, req)
	if err != nil || answer.Decision == nil || answer.Decision.Answers["answer"].Noul != 0.9 {
		t.Fatalf("valid call = %+v, %v", answer, err)
	}
	foreignReq := req
	foreignReq.Run = foreign
	_, err = client.Call(ctx, foreignReq)
	apitest.RequireAgentCode(t, err, apicode.AgentStaleLease.FrameName())
	if _, err := db.Pool.Exec(ctx, `update going_run_grants set login = 'bob' where run_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	_, err = client.Call(ctx, req)
	apitest.RequireAgentCode(t, err, apicode.AgentGrantEnded.FrameName())
	if _, err := db.Pool.Exec(ctx, `delete from going_run_grants where run_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	_, err = client.Call(ctx, req)
	apitest.RequireAgentCode(t, err, apicode.AgentGrantEnded.FrameName())
	if _, err := db.Pool.Exec(ctx, `insert into going_run_grants (run_id, kind, login) values ($1, 'header', 'alice')`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	_, err = client.Call(ctx, req)
	apitest.RequireAgentCode(t, err, apicode.AgentStaleLease.FrameName())
	if got := calls.Load(); got != 1 {
		t.Fatalf("provider received %d calls; only the valid call may reach it", got)
	}
	if _, err := db.Pool.Exec(ctx, `update going_runs set lease_ends_at = now() + interval '20 seconds' where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	replace.Store(true)
	late, err := client.Call(ctx, req)
	apitest.RequireAgentCode(t, err, apicode.AgentStaleLease.FrameName())
	if got := calls.Load(); got != 2 || late.Decision != nil {
		t.Fatalf("late decision = %+v; total provider calls = %d, want two requests and no late answer", late.Decision, got)
	}
}

func TestAgentDecisionStopsInFlight(t *testing.T) {
	t.Parallel()
	mux, db, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	entered, canceled := make(chan struct{}), make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Errorf("provider request: %v", err)
		}
		close(entered)
		<-r.Context().Done()
		close(canceled)
	}))
	testcleanup.Add(t, provider.Close)
	api.ServerDepsForTest(served).Decider = core.NewDeciderForTest(core.DeciderFieldsForTest{Timeout: 30 * time.Second, Model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: provider.URL,
		Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
	}}})
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	id := apitest.StartCommandBarRun(t, mux, "alice")
	ctx, done := context.WithTimeout(t.Context(), 5*time.Second)
	defer done()
	lease, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "s6-stop"})
	if err != nil || lease.Run == nil || lease.Run.ID != id {
		t.Fatalf("claim = %+v, %v", lease.Run, err)
	}
	answered := make(chan error, 1)
	go func() {
		_, err := client.Call(ctx, agentwire.CallRequest{Run: id, LeaseToken: lease.Run.LeaseToken, Kind: agentwire.KindDecision,
			Decision: &agentwire.DecisionRequest{State: json.RawMessage(`"fixture"`),
				Questions: map[string]agentloop.Question{"answer": {Type: "noul", Instructions: "Does it match?"}}}})
		answered <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("provider did not see the valid call")
	}
	res := apitest.DispatchRequest(t, mux, http.MethodPut, apitest.CommandBarRuns+"/"+id+"/state", map[string]string{"state": "stopped"}, "alice")
	stopped, stopWait := context.WithTimeout(ctx, time.Second)
	defer stopWait()
	if res.Code != http.StatusOK {
		t.Fatalf("stop = %d %s", res.Code, res.Body)
	}
	select {
	case err := <-answered:
		apitest.RequireAgentCode(t, err, apicode.AgentStaleLease.FrameName())
	case <-stopped.Done():
		t.Fatal("the stopped decision did not answer")
	}
	select {
	case <-canceled:
	case <-stopped.Done():
		t.Fatal("the provider did not observe cancellation")
	}
	var steps int
	if err := db.Pool.QueryRow(ctx, `select count(*) from going_run_steps where run_id = $1`, id).Scan(&steps); err != nil || steps != 0 {
		t.Fatalf("stopped decision left %d steps: %v", steps, err)
	}
}

func TestAgentSocketRecoversRoutePanicAndLinksOnlyReadIssues(t *testing.T) {
	t.Parallel()
	mux, db, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	read := testserver.CreateTestIssue(t, mux, "LINK", "Inspect the ferry manifest")
	unread := testserver.CreateProjectIssue(t, mux, "LINK", "Rotate database credentials", "")
	under := (*api.ServerAgentReadsForTest(served))
	(*api.ServerAgentReadsForTest(served)) = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/priorities" {
			panic("test route panic")
		}
		under.ServeHTTP(w, r)
	})
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	ctx := t.Context()
	id := apitest.StartCommandBarRun(t, mux, "alice")
	claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "s6-links"})
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("claim = %+v, %v", claim.Run, err)
	}
	call := agentwire.CallRequest{Run: id, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindRoute, Tool: agentwire.ToolDispatch,
		Arguments: json.RawMessage(`{"method":"GET","path":"/api/v2/priorities"}`)}
	_, err = client.Call(ctx, call)
	apitest.RequireAgentCode(t, err, apicode.AgentCallPanicked.FrameName())
	call.Arguments = json.RawMessage(`{"method":"GET","path":"/api/v2/me"}`)
	answer, err := client.Call(ctx, call)
	if err != nil || answer.Status != http.StatusOK || !strings.Contains(string(answer.Body), "alice") {
		t.Fatalf("read after panic = %d %s, %v", answer.Status, answer.Body, err)
	}
	call.Tool, call.Arguments = "read_progress", json.RawMessage(`{"issue":"`+read+`"}`)
	answer, err = client.Call(ctx, call)
	if err != nil || answer.Status != http.StatusOK || !strings.Contains(string(answer.Body), read) {
		t.Fatalf("issue read = %d %s, %v", answer.Status, answer.Body, err)
	}
	toolResult, _ := json.Marshal(map[string]string{"result": string(answer.Body)})
	step := agentwire.StepRequest{Run: id, LeaseToken: claim.Run.LeaseToken, Step: 1, Kind: agentwire.StepTool, Body: toolResult}
	if _, err := client.Step(ctx, step); err != nil {
		t.Fatal(err)
	}
	reply, _ := json.Marshal(map[string]string{"text": read + " was returned; " + unread + " was not; UTF-8 is not an issue."})
	step.Step, step.Kind, step.Body = 2, agentwire.StepModel, json.RawMessage(`{}`)
	step.Frames = []agentwire.Frame{{Name: "reply", Data: reply}}
	if _, err := client.Step(ctx, step); err != nil {
		t.Fatal(err)
	}
	var text string
	want := "[" + read + "](dispatch://" + read + ") was returned; " + unread + " was not; UTF-8 is not an issue."
	if err := db.Pool.QueryRow(ctx, `select data->>'text' from going_run_events where run_id = $1 and name = 'reply'`, id).Scan(&text); err != nil || text != want {
		t.Fatalf("stored reply = %q, %v; want %q", text, err, want)
	}
}

// TestAnAgentReadIsChargedToTheRunsPerson: an agent's read of a route is a request the server makes
// for the run's person, whom the call already resolved, so its time is charged to that person and
// none of it to the empty address of a request no client sent.
func TestAnAgentReadIsChargedToTheRunsPerson(t *testing.T) {
	t.Parallel()
	shares := accesslog.NewShares(metrics.New(), nil)
	mux, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Shares: shares})
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	ctx := t.Context()
	id := apitest.StartCommandBarRun(t, mux, "alice")
	claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "s6-charge"})
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("claim = %+v, %v; want %s", claim.Run, err, id)
	}
	charged := apitest.ObserveCharges(shares)
	answer, err := client.Call(ctx, agentwire.CallRequest{Run: id, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindRoute, Tool: agentwire.ToolDispatch,
		Arguments: json.RawMessage(`{"method":"GET","path":"/api/v2/me"}`)})
	if err != nil || answer.Status != http.StatusOK {
		t.Fatalf("GET /api/v2/me = %d %s, %v; want 200", answer.Status, answer.Body, err)
	}
	if got := charged.All(); len(got) != 1 || got[0].Kind != "person" || got[0].Key != "alice" {
		t.Fatalf("the agent's read charged %+v, want one charge to person alice and none to address \"\"", got)
	}
}

func TestAnApprovedCommandWriteAndUndoAreChargedToTheRunsPerson(t *testing.T) {
	t.Parallel()
	shares := accesslog.NewShares(metrics.New(), nil)
	mux, db, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Shares: shares})
	asAlice := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set(identity.UserHeader, apitest.CommandWitnessAlice)
		mux.ServeHTTP(w, r)
	})
	w := testserver.CommandWitness{Db: db, Alice: asAlice, Handler: mux, Server: served}
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Unpublished chart")
	path, client := w.Propose(t, "Publish the chart title", apitest.E4Rename(t, issue, "Published chart"))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve plan", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})

	t.Run("approved_write", func(t *testing.T) {
		charged := apitest.ObserveCharges(shares)
		row := run.Rows[0]
		answer, err := client.Call(t.Context(), agentwire.CallRequest{
			Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Call: 1, Kind: agentwire.KindRoute,
			Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments,
		})
		if err != nil || answer.Status != http.StatusOK || answer.Cut {
			t.Fatalf("apply approved row: HTTP %d %s (%v)", answer.Status, answer.Body, err)
		}
		got := charged.All()
		for _, c := range got {
			if c.Kind == "address" {
				t.Errorf("approved command write charged address %q (%s), want none", c.Key, c.Spent)
			}
		}
		if len(got) != 1 || got[0].Kind != "person" || got[0].Key != apitest.CommandWitnessAlice || got[0].Spent <= 0 {
			t.Fatalf("approved command write charged %+v, want one positive charge to person %q", got, apitest.CommandWitnessAlice)
		}
	})

	if err := client.End(t.Context(), agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}

	t.Run("routed_reversal", func(t *testing.T) {
		const clientAddress = "198.51.100.42"
		charged := apitest.ObserveCharges(shares)
		req := httptest.NewRequestWithContext(auth.WithForwardedAddress(t.Context(), clientAddress), http.MethodPut, path+"/reversal", nil)
		req.RemoteAddr = clientAddress + ":44321"
		req.Header.Set(identity.UserHeader, apitest.CommandWitnessAlice)
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		apitest.RequireCommandStatus(t, "reverse approved command write", res, http.StatusOK)
		got := charged.All()
		for _, c := range got {
			if c.Kind == "address" {
				t.Errorf("routed reversal charged address %q (%s), want none", c.Key, c.Spent)
			}
		}
		if len(got) != 2 {
			t.Fatalf("routed reversal charged %+v, want 2 positive charges to person %q", got, apitest.CommandWitnessAlice)
		}
		for i, c := range got {
			if c.Kind != "person" || c.Key != apitest.CommandWitnessAlice || c.Spent <= 0 {
				t.Errorf("routed reversal charge[%d] = %+v, want positive charge to person %q", i, c, apitest.CommandWitnessAlice)
			}
		}
		apitest.E4IssueTitle(t, w.Alice, issue, "", "Unpublished chart")
	})
}

func TestAgentSocketFramesRenewEndAndBlock(t *testing.T) {
	t.Parallel()
	mux, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	ctx, done := context.WithTimeout(t.Context(), 8*time.Second)
	defer done()
	id := apitest.StartCommandBarRun(t, mux, "alice")
	claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "s6-frames"})
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("claim = %+v, %v", claim.Run, err)
	}
	token := claim.Run.LeaseToken
	frames, err := client.Frames(ctx, agentwire.FramesRequest{Run: id, LeaseToken: token,
		Frames: []agentwire.Frame{{Name: "call", Data: json.RawMessage(`{"step":1}`)}}})
	if err != nil || frames.Sequence != 1 {
		t.Fatalf("frames = %+v, %v", frames, err)
	}
	step, err := client.Step(ctx, agentwire.StepRequest{Run: id, LeaseToken: token, Kind: agentwire.StepTool, Step: 1,
		Body: json.RawMessage(`{"call":{"tool":"dispatch","arguments":{"method":"GET","path":"/api/v2/priorities"}},"result":"step 1, call 1: status 200\n[{\"priority\":1},{\"priority\":2}]"}`)})
	if err != nil || step.Sequence != 1 {
		t.Fatalf("step = %+v, %v", step, err)
	}
	block, err := client.Call(ctx, agentwire.CallRequest{Run: id, LeaseToken: token, Kind: agentwire.KindBlock,
		Block: json.RawMessage(`{"kind":"metric","title":"Issues","steps":[{"step":1,"call":1}],"chain":[{"op":"count"}],"field":"count"}`)})
	if err != nil || block.Status != http.StatusOK || !strings.Contains(string(block.Body), `"count":2`) {
		t.Fatalf("block = %d %s, %v", block.Status, block.Body, err)
	}
	for _, kind := range []string{agentwire.KindGitHub, agentwire.KindWeb, agentwire.KindPlan, agentwire.KindReview, agentwire.KindLine} {
		_, err := client.Call(ctx, agentwire.CallRequest{Run: id, LeaseToken: token, Kind: kind})
		apitest.RequireAgentCode(t, err, apicode.AgentBadRequest.FrameName())
	}
	stopped := apitest.StartCommandBarRun(t, mux, "bob")
	other, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "s6-frames"})
	if err != nil || other.Run == nil || other.Run.ID != stopped {
		t.Fatalf("claim run to stop = %+v, %v", other.Run, err)
	}
	res := apitest.DispatchRequest(t, mux, http.MethodPut, apitest.CommandBarRuns+"/"+stopped+"/state", map[string]string{"state": "stopped"}, "bob")
	if res.Code != http.StatusOK {
		t.Fatalf("stop = %d %s", res.Code, res.Body)
	}
	renew, err := client.Renew(ctx, agentwire.RenewRequest{Instance: "s6-frames", Leases: []agentwire.Lease{
		{Run: id, LeaseToken: token}, {Run: stopped, LeaseToken: other.Run.LeaseToken},
	}})
	if err != nil || len(renew.Renewed) != 1 || renew.Renewed[0].Run != id ||
		len(renew.Stopped) != 1 || renew.Stopped[0] != stopped {
		t.Fatalf("renew = %+v, %v", renew, err)
	}
	if err := client.End(ctx, agentwire.EndRequest{Run: id, LeaseToken: token, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	res = apitest.DispatchRequest(t, mux, http.MethodGet, apitest.CommandBarRuns+"/"+id, nil, "alice")
	if res.Code != http.StatusOK || apitest.DecodeBody[struct{ State string }](t, res).State != "done" {
		t.Fatalf("finished run = %d %s", res.Code, res.Body)
	}
}

func TestAgentDecisionChargesOneCallPerBatch(t *testing.T) {
	t.Parallel()
	mux, db, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var batch struct {
			Questions map[string]agentloop.Question `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil || len(batch.Questions) != 2 {
			t.Errorf("provider received %d questions: %v", len(batch.Questions), err)
		}
		calls.Add(1)
		_, _ = w.Write([]byte(`{"model":"jev-test","answers":{"a":{"type":"noul","noul":0.9},"b":{"type":"noul","noul":0.8}},"usage":{"input_tokens":12,"output_tokens":2}}`))
	}))
	testcleanup.Add(t, provider.Close)
	api.ServerDepsForTest(served).Decider = core.NewDeciderForTest(core.DeciderFieldsForTest{Timeout: time.Second, Model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: provider.URL,
		Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
	}}})
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	created := apitest.DispatchRequest(t, mux, http.MethodPost, apitest.CommandBarRuns, map[string]string{"words": "What changed?", "level": "fast"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create Fast run = %d %s", created.Code, created.Body)
	}
	id := apitest.DecodeBody[struct{ ID string }](t, created).ID
	ctx := t.Context()
	claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "s6-budget"})
	if err != nil || claim.Run == nil || claim.Run.ID != id || claim.Run.CallLimit != 6 || claim.Run.BudgetUsed.Calls != 0 {
		t.Fatalf("claim = %+v, %v; want a new Fast run with six calls", claim.Run, err)
	}
	token := claim.Run.LeaseToken
	req := agentwire.CallRequest{Run: id, LeaseToken: token, Kind: agentwire.KindDecision,
		Decision: &agentwire.DecisionRequest{State: json.RawMessage(`"fixture"`),
			Questions: map[string]agentloop.Question{"a": {Type: "noul"}, "b": {Type: "noul"}}}}
	for i := 1; i <= 6; i++ {
		answer, err := client.Call(ctx, req)
		if err != nil || answer.Decision == nil || len(answer.Decision.Answers) != 2 || answer.Decision.CallsUsed != i {
			t.Fatalf("call %d = %+v, %v", i, answer, err)
		}
	}
	_, err = client.Call(ctx, req)
	apitest.RequireAgentCode(t, err, apicode.AgentCallBudget.FrameName())
	if got := calls.Load(); got != 6 {
		t.Fatalf("provider calls = %d, want six", got)
	}
	if err := client.End(ctx, agentwire.EndRequest{Run: id, LeaseToken: token, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	var spent int
	if err := db.Pool.QueryRow(ctx, `select (budget_used->>'calls')::int from going_runs where id = $1`, id).Scan(&spent); err != nil || spent != 6 {
		t.Fatalf("persisted calls = %d, %v; want six, not double counted at End", spent, err)
	}
}

func TestAgentSocketDiscardsBufferedReadAfterAuthorityLoss(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ kind, loss, op string }{
		{agentwire.KindRoute, "stop", ""}, {agentwire.KindRoute, "revoke", ""},
		{agentwire.KindBlock, "stop", "count"}, {agentwire.KindBlock, "revoke", "count"},
		{agentwire.KindBlock, "revoke", "sum"}, {agentwire.KindBlock, "authorized", "sum"},
	} {
		name := tc.kind + "/" + tc.loss
		if tc.op == "sum" {
			name += "/refusal"
		}
		t.Run(name, func(t *testing.T) {
			mux, db, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
			entered, released := make(chan struct{}), make(chan struct{})
			(*api.ServerAgentReadsForTest(served)) = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				<-released
				_, _ = w.Write([]byte(`{"title":"undisclosed fixture"}`))
			})
			listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
			testcleanup.Add(t, func() { close(released) })
			ctx, done := context.WithTimeout(t.Context(), 10*time.Second)
			defer done()
			id := apitest.StartCommandBarRun(t, mux, "alice")
			client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
			claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "buffered-read"})
			if err != nil || claim.Run == nil {
				t.Fatalf("claim = %+v, %v", claim, err)
			}
			req := agentwire.CallRequest{Run: id, LeaseToken: claim.Run.LeaseToken, Kind: tc.kind, Tool: agentwire.ToolDispatch,
				Arguments: json.RawMessage(`{"method":"GET","path":"/api/v2/priorities"}`)}
			if tc.kind == agentwire.KindBlock {
				if _, err := client.Step(ctx, agentwire.StepRequest{Run: id, LeaseToken: claim.Run.LeaseToken,
					Step: 1, Kind: agentwire.StepTool,
					Body: json.RawMessage(`{"call":{"tool":"dispatch","arguments":{"method":"GET","path":"/api/v2/priorities"}},"result":"step 1, call 1: status 200\n[{\"title\":\"undisclosed fixture\"}]"}`),
				}); err != nil {
					t.Fatal(err)
				}
				chain, field := `[{"op":"count"}]`, "count"
				if tc.op == "sum" {
					chain, field = `[{"op":"sum","field":"title"}]`, "sum"
				}
				req.Block = json.RawMessage(`{"kind":"metric","title":"Issues","steps":[{"step":1,"call":1}],"chain":` + chain + `,"field":"` + field + `"}`)
			}
			result := make(chan error, 1)
			go func() {
				_, err := client.Call(ctx, req)
				result <- err
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("route did not start")
			}
			code := apicode.AgentStaleLease.FrameName()
			switch tc.loss {
			case "stop":
				if res := apitest.DispatchRequest(t, mux, http.MethodPut, apitest.CommandBarRuns+"/"+id+"/state", map[string]string{"state": "stopped"}, "alice"); res.Code != http.StatusOK {
					t.Fatalf("stop = %d %s", res.Code, res.Body)
				}
			case "revoke":
				code = apicode.AgentGrantEnded.FrameName()
				if _, err := db.Pool.Exec(ctx, `delete from going_run_grants where run_id = $1`, id); err != nil {
					t.Fatal(err)
				}
			case "authorized":
				code = apicode.AgentBlockRefused.FrameName()
			}
			released <- struct{}{}
			err = <-result
			if err == nil || strings.Contains(err.Error(), "undisclosed fixture") != (tc.loss == "authorized") {
				t.Fatalf("socket refusal = %v; offending value must be visible only with authority", err)
			}
			apitest.RequireAgentCode(t, err, code)
		})
	}
}

func TestAgentDecisionRechecksAuthorityOnEveryProviderAttempt(t *testing.T) {
	t.Parallel()
	for _, revokeAt := range []string{"credential-read", "retry"} {
		t.Run(revokeAt, func(t *testing.T) {
			mux, db, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
			id := apitest.StartCommandBarRun(t, mux, "alice")
			revoke := func(ctx context.Context) error {
				_, err := db.Pool.Exec(ctx, `delete from going_run_grants where run_id = $1`, id)
				return err
			}
			var calls atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 && revokeAt == "retry" {
					if err := revoke(r.Context()); err != nil {
						t.Errorf("revoke during provider retry: %v", err)
					}
					w.Header().Set("Retry-After", "0")
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				_, _ = w.Write([]byte(`{"model":"jev-test","answers":{"fixture":{"type":"noul","noul":0.9}},"usage":{"input_tokens":1,"output_tokens":1}}`))
			}))
			testcleanup.Add(t, provider.Close)
			api.ServerDepsForTest(served).Decider = core.NewDeciderForTest(core.DeciderFieldsForTest{Timeout: 5 * time.Second, Model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
				Kind: agentloop.SystemOne, BaseURL: provider.URL, Token: func(ctx context.Context) (string, error) {
					if revokeAt == "credential-read" {
						return "fixture", revoke(ctx)
					}
					return "fixture", nil
				},
			}}})
			listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
			ctx, done := context.WithTimeout(t.Context(), 10*time.Second)
			defer done()
			client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
			claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "provider-attempt"})
			if err != nil || claim.Run == nil {
				t.Fatalf("claim = %+v, %v", claim, err)
			}
			_, err = client.Call(ctx, agentwire.CallRequest{Run: id, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindDecision,
				Decision: &agentwire.DecisionRequest{State: json.RawMessage(`"fixture"`),
					Questions: map[string]agentloop.Question{"fixture": {Type: "noul"}}}})
			apitest.RequireAgentCode(t, err, apicode.AgentGrantEnded.FrameName())
			var want int32
			if revokeAt == "retry" {
				want = 1
			}
			if got := calls.Load(); got != want {
				t.Fatalf("provider received %d attempts, want %d before authority ended", got, want)
			}
		})
	}
}

func TestAgentSocketRechecksSavedEvidenceAndBoundsInlineBodies(t *testing.T) {
	t.Parallel()
	mux, db, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	var visible atomic.Bool
	visible.Store(true)
	var outage atomic.Bool
	var pauseRefusal atomic.Bool
	entered, released := make(chan struct{}), make(chan struct{})
	defer close(released)
	(*api.ServerAgentReadsForTest(served)) = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/projects/DEMO/issues" {
			http.NotFound(w, r)
			return
		}
		if pauseRefusal.Swap(false) {
			close(entered)
			<-released
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if outage.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if !visible.Load() {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`[]`))
	})
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	ctx, done := context.WithTimeout(t.Context(), 15*time.Second)
	defer done()
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	run := apitest.StartCommandBarRun(t, mux, "alice")
	claim := func(instance string) (*agentwire.ClaimedRun, error) {
		got, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: instance})
		return got.Run, err
	}
	held, err := claim("first")
	if err != nil || held == nil || held.ID != run {
		t.Fatalf("claim = %+v, %v", held, err)
	}
	read, err := client.Call(ctx, agentwire.CallRequest{Run: run, LeaseToken: held.LeaseToken, Kind: agentwire.KindRoute,
		Tool: "read_progress", Arguments: json.RawMessage(`{"project":"DEMO"}`)})
	if err != nil || read.Status != http.StatusOK || string(read.Body) != "[]" {
		t.Fatalf("read = %+v, %v", read, err)
	}
	save := func(number int, padding string) {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"call":   map[string]any{"tool": "read_progress", "arguments": map[string]string{"project": "DEMO"}},
			"result": "step 1, call 1: status 200\n" + string(read.Body), "padding": padding,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Step(ctx, agentwire.StepRequest{Run: run, LeaseToken: held.LeaseToken,
			Step: number, Kind: agentwire.StepTool, Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	save(1, "")
	block := func(steps string) (agentwire.CallAnswer, error) {
		return client.Call(ctx, agentwire.CallRequest{Run: run, LeaseToken: held.LeaseToken, Kind: agentwire.KindBlock,
			Block: json.RawMessage(`{"kind":"metric","title":"Issues","steps":` + steps +
				`,"chain":[{"op":"count"}],"field":"count"}`)})
	}
	single := `[{"step":1,"call":1}]`
	answer, err := block(single)
	if err != nil || !strings.Contains(string(answer.Body), `"count":0`) {
		t.Fatalf("authorized zero-row block = %+v, %v", answer, err)
	}
	expire := func() {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, `update going_runs set lease_ends_at = now() - interval '1 second', kills = 0 where id = $1`, run); err != nil {
			t.Fatal(err)
		}
	}
	expire()
	held, err = claim("authorized-takeover")
	if err != nil || held == nil || len(held.History) != 1 || len(held.History[0].Body) == 0 {
		t.Fatalf("authorized takeover failed to retain replay history: %+v %v", held, err)
	}
	visible.Store(false)
	_, err = block(single)
	apitest.RequireAgentCode(t, err, apicode.AgentCallRefused.FrameName())
	visible.Store(true)
	expire()
	held, err = claim("restored-takeover")
	if err != nil || held == nil {
		t.Fatalf("restored takeover = %+v %v", held, err)
	}
	expire()
	pauseRefusal.Store(true)
	stale := make(chan error, 1)
	go func() {
		_, err := claim("overtaken-during-replay")
		stale <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("claim did not reach the saved source")
	}
	expire()
	held, err = claim("new-owner")
	if err != nil || held == nil || held.ID != run {
		t.Fatalf("new owner's takeover = %+v %v", held, err)
	}
	released <- struct{}{}
	err = <-stale
	t.Run("lost-token", func(t *testing.T) {
		apitest.RequireAgentCode(t, err, apicode.AgentStaleLease.FrameName())
	})
	if _, err := client.Step(ctx, agentwire.StepRequest{Run: run, LeaseToken: held.LeaseToken,
		Step: 4, Kind: agentwire.StepModel, Body: json.RawMessage(`{}`)}); err != nil {
		t.Fatalf("the refusing claim changed the new owner's run: %v", err)
	}
	save(2, strings.Repeat("a", 600<<10))
	save(3, strings.Repeat("b", 600<<10))
	_, err = block(`[{"step":2,"call":1},{"step":3,"call":1}]`)
	apitest.RequireAgentCode(t, err, apicode.AgentBlockRefused.FrameName())
	if !strings.Contains(err.Error(), "saved step bodies and whole answers use") {
		t.Fatalf("block did not refuse before reading oversized payloads: %v", err)
	}
	visible.Store(false)
	expire()
	rejected, err := claim("inaccessible-takeover")
	apitest.RequireAgentCode(t, err, apicode.AgentCallRefused.FrameName())
	if rejected != nil {
		t.Fatal("inaccessible takeover returned history")
	}
	assertAgentClaimEnded(t, listener, run, "inaccessible-takeover", agentwire.StateFailed)
	t.Run("transient-reread", func(t *testing.T) {
		visible.Store(true)
		run = apitest.StartCommandBarRun(t, mux, "alice")
		held, err = claim("before-transient-takeover")
		if err != nil || held == nil || held.ID != run {
			t.Fatalf("claim before transient re-read = %+v, %v", held, err)
		}
		save(1, "")
		expire()
		outage.Store(true)
		const instance = "transient-takeover"
		rejected, err := claim(instance)
		outage.Store(false)
		if rejected != nil {
			t.Error("a failed re-read returned saved evidence")
		}
		var state string
		var unfinished, cleared bool
		var ends int
		if err := db.Pool.QueryRow(ctx, `
			select state, finished_at is null, lease_token is null and lease_owner is null and lease_ends_at is null,
			  (select count(*) from going_run_events where run_id = r.id and name = 'end')
			from going_runs r where id = $1`, run).Scan(&state, &unfinished, &cleared, &ends); err != nil {
			t.Fatal(err)
		}
		if state != "queued" || !unfinished || !cleared || ends != 0 {
			t.Errorf("after transient refusal: state=%q unfinished=%t cleared=%t end frames=%d; want queued, unfinished, no lease and no end frame",
				state, unfinished, cleared, ends)
		}
		apitest.RequireAgentCode(t, err, apicode.AgentCallFailed.FrameName())
		recovered, err := claim(instance)
		if err != nil || recovered == nil || recovered.ID != run || len(recovered.History) != 1 {
			t.Fatalf("claim after the source recovered = %+v %v; want the same run and history", recovered, err)
		}
	})
}

func TestAgentSocketEndsClaimWithRevokedGrantAndFreesSlot(t *testing.T) {
	t.Parallel()
	mux, db, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	listener.SetRunSlots(1)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	const instance = "claim-with-one-slot"
	run := apitest.StartCommandBarRun(t, mux, "alice")
	claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: instance})
	if err != nil || claim.Run == nil || claim.Run.ID != run {
		t.Fatalf("first claim = %+v, %v", claim, err)
	}
	if _, err := db.Pool.Exec(ctx, `delete from going_run_grants where run_id = $1`, run); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, run); err != nil {
		t.Fatal(err)
	}
	claim, err = client.Claim(ctx, agentwire.ClaimRequest{Instance: instance})
	apitest.RequireAgentCode(t, err, apicode.AgentGrantEnded.FrameName())
	if claim.Run != nil {
		t.Fatal("revoked takeover returned the run")
	}
	assertAgentClaimEnded(t, listener, run, instance, agentwire.StateStopped)
	var stopReason, endReason string
	if err := db.Pool.QueryRow(ctx, `select coalesce(stop_reason, ''),
		(select coalesce(data->>'reason', '') from going_run_events where run_id = r.id and name = 'end')
		from going_runs r where id = $1`, run).Scan(&stopReason, &endReason); err != nil {
		t.Fatal(err)
	}
	if want := "GRANT_ENDED: this run no longer holds the credential it acts with"; stopReason != want || endReason != want {
		t.Fatalf("a run whose grant is gone stopped with %q and an end event with %q; want %q in both", stopReason, endReason, want)
	}
	next := apitest.StartCommandBarRun(t, mux, "alice")
	claim, err = client.Claim(ctx, agentwire.ClaimRequest{Instance: instance})
	if err != nil || claim.Run == nil || claim.Run.ID != next {
		t.Fatalf("claim after refusal = %+v, %v; want the next run in the freed slot", claim, err)
	}
}

func assertAgentClaimEnded(t *testing.T, listener *core.AgentListener, run, instance, state string) {
	t.Helper()
	ctx := t.Context()
	var persisted string
	var finished, released bool
	var frames int
	if err := api.ServerDepsForTest(api.AgentListenerSForTest(listener)).Store.Pool.QueryRow(ctx, `
		select state, finished_at is not null, lease_token is null and lease_owner is null and lease_ends_at is null,
		  (select count(*) from going_run_events where run_id = r.id and name = 'end' and data->>'state' = $2)
		from going_runs r where id = $1`, run, state).Scan(&persisted, &finished, &released, &frames); err != nil {
		t.Fatal(err)
	}
	if persisted != state || !finished || !released || frames != 1 {
		t.Fatalf("refused claim persisted state=%q finished=%t released=%t end_frames=%d; want %q, finished, released, and one end frame",
			persisted, finished, released, frames, state)
	}
	if got, err := core.AgentListenerClaimOneForTest(listener, ctx, instance); err != nil || got != nil {
		t.Fatalf("terminal run was reclaimable: %+v %v", got, err)
	}
}

func TestAgentSocketReplaysRosterAcrossHeartbeatsButNotLostRows(t *testing.T) {
	t.Parallel()
	var roster atomic.Value
	const first = `{"session_id":"ses-first","title":"First fixture","last_seen":100}`
	const second = `{"session_id":"ses-second","title":"Second fixture","last_seen":99}`
	roster.Store("[" + first + "," + second + "]")
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(roster.Load().(string)))
	}))
	testcleanup.Add(t, envoy.Close)
	mux, db, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: envoy.URL})
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	issue := apitest.CreateInteractionIssue(t, mux, "RSTR", "Fixture claim", "Fixture spec").Key
	apitest.CreateReferenceAPIProject(t, mux, "ROST")
	apitest.CreateReferenceAPIProject(t, mux, "RSALT")
	if _, err := db.Pool.Exec(ctx, `
		insert into session_projects_filled default values on conflict do nothing;
		insert into session_projects (session_id, project_key) values
			('ses-first', 'ROST'), ('ses-second', 'ROST'), ('ses-second', 'RSALT')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `
		update issues set claimed_by = '{"kind":"session","id":"ses-first"}', claimed_at = now() where key = $1`, issue); err != nil {
		t.Fatal(err)
	}
	run := apitest.StartCommandBarRun(t, mux, "alice")
	claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "before-heartbeat"})
	if err != nil || claim.Run == nil || claim.Run.ID != run {
		t.Fatalf("initial claim = %+v %v", claim, err)
	}
	token := claim.Run.LeaseToken
	read := func(t *testing.T) string {
		t.Helper()
		got, err := client.Call(ctx, agentwire.CallRequest{Run: run, LeaseToken: token, Kind: agentwire.KindRoute, Tool: agentwire.ReadRoster})
		if err != nil || got.Status != http.StatusOK || got.Cut {
			t.Fatalf("read roster = %+v, %v", got, err)
		}
		return string(got.Body)
	}
	original := read(t)
	if !strings.Contains(original, issue) || !strings.Contains(original, "Second fixture") {
		t.Fatalf("initial roster lacks the claim or the second session: %s", original)
	}
	body, err := json.Marshal(map[string]any{
		"call":   map[string]string{"tool": agentwire.ReadRoster},
		"result": "step 1, call 1: status 200\n" + original,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Step(ctx, agentwire.StepRequest{Run: run, LeaseToken: token, Step: 1,
		Kind: agentwire.StepTool, Body: body, Note: "read_roster {}: " + original}); err != nil {
		t.Fatal(err)
	}
	block := func() (agentwire.CallAnswer, error) {
		return client.Call(ctx, agentwire.CallRequest{Run: run, LeaseToken: token, Kind: agentwire.KindBlock,
			Block: json.RawMessage(`{"kind":"metric","title":"Sessions","steps":[{"step":1,"call":1,"rows":"sessions"}],"chain":[{"op":"count"}],"field":"count"}`)})
	}
	wantCount := func(t *testing.T) {
		t.Helper()
		answer, err := block()
		if err != nil || !strings.Contains(string(answer.Body), `"count":2`) {
			t.Fatalf("roster block = %+v %v; want two sessions", answer, err)
		}
	}
	t.Run("unchanged", wantCount)

	newSecond := strings.Replace(second, `"last_seen":99`, `"last_seen":101`, 1)
	roster.Store("[" + first + "," + newSecond + "]")
	testserver.ExpireStoredRoster(t, served)
	if current := read(t); !strings.Contains(current, `"last_seen":101`) || strings.Index(current, "Second fixture") > strings.Index(current, "First fixture") {
		t.Fatalf("listener heartbeat did not reorder the current roster: %s", current)
	}
	t.Run("heartbeat-only-block", wantCount)

	t.Run("removed-session", func(t *testing.T) {
		roster.Store("[" + first + "]")
		testserver.ExpireStoredRoster(t, served)
		if current := read(t); strings.Contains(current, "Second fixture") || !strings.Contains(current, issue) {
			t.Fatalf("current roster must omit the removed session but keep the claim: %s", current)
		}
		_, err := block()
		apitest.RequireAgentCode(t, err, apicode.AgentCallRefused.FrameName())
	})
	roster.Store("[" + first + "," + newSecond + "]")
	testserver.ExpireStoredRoster(t, served)
	t.Run("removed-private-claim", func(t *testing.T) {
		if _, err := db.Pool.Exec(ctx, `update projects set visibility = 'private', owner = 'bob' where key = 'RSTR'`); err != nil {
			t.Fatal(err)
		}
		if current := read(t); strings.Contains(current, issue) || !strings.Contains(current, "First fixture") || !strings.Contains(current, "Second fixture") {
			t.Fatalf("current roster must omit the private claim but keep both sessions: %s", current)
		}
		_, err := block()
		apitest.RequireAgentCode(t, err, apicode.AgentCallRefused.FrameName())
	})
	if _, err := db.Pool.Exec(ctx, `update projects set visibility = 'public' where key = 'RSTR'`); err != nil {
		t.Fatal(err)
	}
	t.Run("removed-private-session", func(t *testing.T) {
		if _, err := db.Pool.Exec(ctx, `update projects set visibility = 'private', owner = 'bob' where key = 'RSALT'`); err != nil {
			t.Fatal(err)
		}
		if current := read(t); strings.Contains(current, "Second fixture") || !strings.Contains(current, issue) {
			t.Fatalf("current roster must omit the private session but keep the public claim: %s", current)
		}
		_, err := block()
		apitest.RequireAgentCode(t, err, apicode.AgentCallRefused.FrameName())
	})
	t.Run("heartbeat-only-takeover", func(t *testing.T) {
		if _, err := db.Pool.Exec(ctx, `update projects set visibility = 'public' where key = 'RSALT'`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool.Exec(ctx, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, run); err != nil {
			t.Fatal(err)
		}
		claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "after-heartbeat"})
		if err != nil || claim.Run == nil || claim.Run.ID != run || len(claim.Run.History) != 1 {
			t.Fatalf("heartbeat-only takeover = %+v %v; want the same run and its saved roster", claim, err)
		}
		token = claim.Run.LeaseToken
	})

	t.Run("heartbeat-at-cap", func(t *testing.T) {
		rows := []string{first, second}
		for i := range 49 {
			rows = append(rows, fmt.Sprintf(`{"session_id":"ses-filler-%02d","last_seen":200}`, i))
		}
		if _, err := db.Pool.Exec(ctx, `
			insert into session_projects (session_id, project_key)
			select 'ses-filler-' || lpad(n::text, 2, '0'), 'ROST' from generate_series(0, 48) as n`); err != nil {
			t.Fatal(err)
		}
		roster.Store("[" + strings.Join(rows, ",") + "]")
		testserver.ExpireStoredRoster(t, served)
		snapshot := read(t)
		var initial core.GoingRosterForTest
		if err := json.Unmarshal([]byte(snapshot), &initial); err != nil || initial.Total != 51 || len(initial.Sessions) != 50 || !strings.Contains(snapshot, issue) {
			t.Fatalf("initial capped roster: total=%d returned=%d contains claim=%t error=%v",
				initial.Total, len(initial.Sessions), strings.Contains(snapshot, issue), err)
		}
		saved, err := json.Marshal(map[string]any{
			"call":   map[string]string{"tool": agentwire.ReadRoster},
			"result": "step 2, call 1: status 200\n" + snapshot,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Step(ctx, agentwire.StepRequest{Run: run, LeaseToken: token, Step: 2,
			Kind: agentwire.StepTool, Body: saved}); err != nil {
			t.Fatal(err)
		}
		rows[1] = newSecond
		roster.Store("[" + strings.Join(rows, ",") + "]")
		testserver.ExpireStoredRoster(t, served)
		live := apitest.DispatchRequest(t, mux, http.MethodGet, "/api/v1/agents", nil, "alice")
		var public []core.AgentResponseForTest
		if err := json.Unmarshal(live.Body.Bytes(), &public); live.Code != http.StatusOK || err != nil ||
			len(public) != 51 || public[49].SessionID != "ses-second" || public[50].SessionID != "ses-first" {
			t.Fatalf("heartbeat did not cross the public roster's command-bar cap: status=%d rows=%d err=%v", live.Code, len(public), err)
		}
		draw := func() (agentwire.CallAnswer, error) {
			return client.Call(ctx, agentwire.CallRequest{Run: run, LeaseToken: token, Kind: agentwire.KindBlock,
				Block: json.RawMessage(`{"kind":"metric","title":"Sessions","steps":[{"step":2,"call":1,"rows":"sessions"}],"chain":[{"op":"count"}],"field":"count"}`)})
		}
		answer, err := draw()
		if err != nil || !strings.Contains(string(answer.Body), `"count":50`) {
			t.Errorf("block after heartbeat crossed cap = %+v %v; want the same 50 sessions", answer, err)
		}
		if _, err := db.Pool.Exec(ctx, `update projects set visibility = 'private', owner = 'bob' where key = 'RSTR'`); err != nil {
			t.Fatal(err)
		}
		if current := read(t); strings.Contains(current, issue) {
			t.Fatal("live roster still exposes the newly private claim")
		}
		_, err = draw()
		apitest.RequireAgentCode(t, err, apicode.AgentCallRefused.FrameName())
	})

	t.Run("projected-old-roster-is-note-only", func(t *testing.T) {
		for number := 3; number < 3+agentwire.WholeTurns; number++ {
			if _, err := client.Step(ctx, agentwire.StepRequest{Run: run, LeaseToken: token, Step: number,
				Kind: agentwire.StepModel, Body: json.RawMessage(`{}`)}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.Pool.Exec(ctx, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, run); err != nil {
			t.Fatal(err)
		}
		claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "after-roster-aged-out"})
		if err != nil || claim.Run == nil || claim.Run.ID != run || len(claim.Run.History) != 2+agentwire.WholeTurns {
			t.Fatalf("claim with note-only roster = %+v %v; want the same run and projected history", claim, err)
		}
		old := claim.Run.History[0]
		if strings.Contains(old.Note, issue) || old.Note != "Read the roster" || len(old.Body) != 0 {
			t.Fatalf("old roster must return only a fixed note, without the now-private claim %q: %+v", issue, old)
		}
	})
}

func TestTheCommandBarReadsOnlyTheRoutesOfItsCatalogue(t *testing.T) {
	t.Parallel()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	signedIn := httptest.NewRequest(http.MethodGet, "/api/v2/me", nil)
	signedIn.Header.Set("X-Dispatch-User", "alice")
	actor, human, err := api.ServerOptionalActorForTest(served, signedIn)
	if err != nil {
		t.Fatal(err)
	}
	caller := *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: actor, Human: human})
	if answer := api.ServerServeAgentReadForTest(served, t.Context(), caller, "/api/v2/me"); answer.Status != http.StatusOK || !strings.Contains(string(answer.Body), "alice") {
		t.Fatalf("GET /api/v2/me = %d %s, want the person", answer.Status, answer.Body)
	}
	for _, path := range []string{"/api/v1/whoami", "/api/v1/limits", "/api/v1/people", "/api/v1/agents", "/api/v2/covered-repositories"} {
		if answer := api.ServerServeAgentReadForTest(served, t.Context(), caller, path); answer.Status != http.StatusNotFound {
			t.Errorf("GET %s = %d %s, want 404: the catalogue holds no such read", path, answer.Status, answer.Body)
		}
	}
}

func TestTheCommandBarRosterHoldsEverySessionPastOnePage(t *testing.T) {
	t.Parallel()
	const sessions = core.MaxListLimit + 1
	listed := make([]string, sessions)
	ids := make([]string, sessions)
	for i := range listed {
		ids[i] = fmt.Sprintf("ses-page-%03d", i)
		listed[i] = fmt.Sprintf(`{"session_id":%q,"title":"Fixture %d","last_seen":%d}`, ids[i], i, 1000-i)
	}
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("[" + strings.Join(listed, ",") + "]"))
	}))
	testcleanup.Add(t, envoy.Close)
	mux, db, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: envoy.URL})
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	apitest.CreateReferenceAPIProject(t, mux, "RPAGE")
	if _, err := db.Pool.Exec(ctx, `insert into session_projects_filled default values on conflict do nothing`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into session_projects (session_id, project_key) select unnest($1::text[]), 'RPAGE'`, ids); err != nil {
		t.Fatal(err)
	}
	run := apitest.StartCommandBarRun(t, mux, "alice")
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "roster-pages"})
	if err != nil || claim.Run == nil || claim.Run.ID != run {
		t.Fatalf("claim = %+v %v", claim, err)
	}
	got, err := client.Call(ctx, agentwire.CallRequest{Run: run, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindRoute, Tool: agentwire.ReadRoster})
	if err != nil || got.Status != http.StatusOK || got.Cut {
		t.Fatalf("read roster = %+v, %v", got, err)
	}
	var told core.GoingRosterForTest
	if err := json.Unmarshal(got.Body, &told); err != nil {
		t.Fatal(err)
	}
	if told.Total != sessions || len(told.Sessions) != 50 {
		t.Fatalf("roster total %d with %d sessions told, want %d with 50", told.Total, len(told.Sessions), sessions)
	}
}

func TestAgentSocketDistinguishesEmptyAndPrivateCutRosterHistory(t *testing.T) {
	t.Parallel()
	cutNote := fmt.Sprintf("\n[The server cut this answer at %d bytes: what it holds past them is not here.]", agentwire.CallBodyLimit)
	const privateNote = "read_roster {}: private empty-cut note fixture"
	const privateArgument = "private empty-cut call argument fixture"
	for _, tc := range []struct {
		name, result string
		safe         bool
	}{
		{"empty-cut", "step 1, call 1: status 200\n" + cutNote, true},
		{"nonempty-cut", "step 1, call 1: status 200\n" + `{"sessions":[{"title":"private fixture"` + cutNote, false},
		{"malformed", `private fixture not encoded as a call answer`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux, db, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
			listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
			run := apitest.StartCommandBarRun(t, mux, "alice")
			claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "before-roster-replay"})
			if err != nil || claim.Run == nil || claim.Run.ID != run {
				t.Fatalf("initial claim = %+v %v", claim, err)
			}
			call := map[string]any{"tool": agentwire.ReadRoster}
			if tc.safe {
				call["arguments"] = map[string]string{"query": privateArgument}
			}
			body, err := json.Marshal(map[string]any{"call": call, "result": tc.result})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.Step(ctx, agentwire.StepRequest{Run: run, LeaseToken: claim.Run.LeaseToken, Step: 1,
				Kind: agentwire.StepTool, Body: body, Note: privateNote}); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(ctx, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, run); err != nil {
				t.Fatal(err)
			}
			const instance = "after-roster-replay"
			claim, err = client.Claim(ctx, agentwire.ClaimRequest{Instance: instance})
			if tc.safe {
				if err != nil || claim.Run == nil || claim.Run.ID != run || len(claim.Run.History) != 1 {
					t.Fatalf("an empty cut returned no private evidence and must not end the run: %+v %v", claim, err)
				}
				if note := claim.Run.History[0].Note; note != "Read the roster" {
					t.Fatalf("empty-cut roster must return a fixed note, not the saved note: %q", note)
				}
				if body := claim.Run.History[0].Body; len(body) != 0 {
					t.Errorf("empty-cut roster claim replayed a body containing private call arguments: %s", body)
				}
				var unchanged bool
				if err := db.Pool.QueryRow(ctx, `select body = $2::jsonb from going_run_steps where run_id = $1 and step = 1`, run, body).Scan(&unchanged); err != nil || !unchanged {
					t.Errorf("stored empty-cut roster body unchanged = %t, want true: %v", unchanged, err)
				}
				return
			}
			apitest.RequireAgentCode(t, err, apicode.AgentCallRefused.FrameName())
			if claim.Run != nil {
				t.Fatal("the claim returned an unverifiable private roster")
			}
			assertAgentClaimEnded(t, listener, run, instance, agentwire.StateFailed)
		})
	}
}

func TestAgentRefusalCodesAreReadBackByTheirFrameNames(t *testing.T) {
	t.Parallel()
	for _, code := range []apicode.Code{apicode.AgentStaleLease, apicode.AgentGrantEnded, apicode.AgentCallRefused} {
		if got, ok := core.AgentFrameCodesForTest[apirefusal.AgentError(code, "a refusal", "").Code]; !ok || got != code {
			t.Errorf("the refusal of %s reads back as %s (%t)", code, got, ok)
		}
	}
}

// A claim that waits for a run ends with the agent that asked it and with the server that holds it:
// once either goes, no goroutine of the server serves it any more, well before the claim's own wait
// would have ended it.
//
//nolint:paralleltest // it counts the goroutines of the process that serve an agent call, so no other test may serve one meanwhile.
func TestAClaimLeftOpenEndsWithItsAgentAndWithItsServer(t *testing.T) {
	for _, row := range []struct {
		name string
		end  func(listener *core.AgentListener, leave context.CancelFunc)
	}{
		{"the agent goes", func(_ *core.AgentListener, leave context.CancelFunc) { leave() }},
		{"the server stops", func(listener *core.AgentListener, _ context.CancelFunc) {
			listener.Close(clock.Real(), time.Now().Add(core.GoingClaimWaitForTest))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
			listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
			before, _ := agentCallGoroutines()
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			asked := time.Now()
			answered := make(chan error, 1)
			go func() {
				_, err := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}.Claim(ctx, agentwire.ClaimRequest{Instance: "left-open"})
				answered <- err
			}()
			testwait.Until(t, "a claim that the server holds open", func() (string, bool) {
				calls, claims := agentCallGoroutines()
				return fmt.Sprintf("%d goroutines serve an agent call, %d of them in a claim, %d before", calls, claims, before), calls > before && claims > 0
			})
			row.end(listener, leave)
			testwait.Until(t, "no goroutine serving the claim", func() (string, bool) {
				calls, _ := agentCallGoroutines()
				return fmt.Sprintf("%d goroutines serve an agent call, %d before", calls, before), calls == before
			})
			if waited := time.Since(asked); waited >= core.GoingClaimWaitForTest {
				t.Fatalf("UNKNOWN: the claim ended %s after it was asked, when its own wait of %s could have ended it", waited, core.GoingClaimWaitForTest)
			}
			<-answered
		})
	}
}

func agentCallGoroutines() (calls, claims int) {
	stacks := make([]byte, 1<<20)
	for {
		written := runtime.Stack(stacks, true)
		if written < len(stacks) {
			stacks = stacks[:written]
			break
		}
		stacks = make([]byte, 2*len(stacks))
	}
	for goroutine := range strings.SplitSeq(string(stacks), "\n\n") {
		if strings.Contains(goroutine, "core.(*AgentListener).serve") {
			calls++
			if strings.Contains(goroutine, "core.(*AgentListener).claim(") {
				claims++
			}
		}
	}
	return calls, claims
}
