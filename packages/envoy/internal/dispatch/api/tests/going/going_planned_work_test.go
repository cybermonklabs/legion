//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

// plannerAgents holds the agent wired to each planner listener that plannerOf made.
var plannerAgents sync.Map

// plannerOf gives a planner listener of the server with an agent wired to it, as the server runs
// its agent process.
func plannerOf(server *api.ServerForTest, ctx context.Context) *going.AgentListener {
	agent, listener := testserver.AgentOf(server, ctx)
	plannerAgents.Store(listener, agent)
	return listener
}

// plannedWork is a claimed run's work in the agent, with the listener it reaches the server by.
type plannedWork struct {
	*goingagent.Work
	planner *going.AgentListener
	run     agentwire.ClaimedRun
}

func workOf(planner *going.AgentListener, run agentwire.ClaimedRun) *plannedWork {
	agent, wired := plannerAgents.Load(planner)
	if !wired {
		panic("workOf: the planner was not made by plannerOf")
	}
	return &plannedWork{Work: goingagent.NewWork(agent.(*goingagent.Agent), run), planner: planner, run: run}
}

// request is a call of the run at the step after its last saved step.
func (w *plannedWork) request(ctx context.Context, kind string) (agentwire.CallRequest, error) {
	var step int
	err := w.planner.S.Deps.Store.Pool.QueryRow(ctx, `select coalesce(max(step), 0) + 1 from going_run_steps where run_id = $1::uuid`, w.run.ID).Scan(&step)
	return agentwire.CallRequest{Run: w.run.ID, LeaseToken: w.run.LeaseToken, Step: step, Call: 1, Kind: kind}, err
}

// read reads a path of the server as the run's planner does, and decodes the answer into into.
// It says false for a path the server does not find.
func (w *plannedWork) read(ctx context.Context, path string, query url.Values, into any) (bool, error) {
	request, err := w.request(ctx, agentwire.KindRoute)
	if err != nil {
		return false, err
	}
	call := goingapi.Call{Method: http.MethodGet, Path: path}
	if len(query) != 0 {
		call.Query = make(map[string]goingapi.QueryValues, len(query))
		for key, sent := range query {
			call.Query[key] = sent
		}
	}
	arguments, err := call.Raw()
	if err != nil {
		return false, err
	}
	request.Tool, request.Arguments = agentwire.ToolDispatch, arguments
	answer, refusal := going.AgentListenerCallForTest(w.planner, ctx, request)
	switch {
	case refusal != nil:
		return false, refusal
	case answer.Status == http.StatusNotFound || answer.Status == http.StatusGone:
		return false, nil
	case answer.Status != http.StatusOK || answer.Cut:
		return false, fmt.Errorf("read %s: status %d, cut %t", path, answer.Status, answer.Cut)
	}
	return true, json.Unmarshal(answer.Body, into)
}

// propose keeps a plan for the run as its planner does.
func (w *plannedWork) propose(t *testing.T, proposal *agentwire.PlanProposal) {
	t.Helper()
	request, err := w.request(t.Context(), agentwire.KindPlan)
	if err != nil {
		t.Fatal(err)
	}
	request.Proposal = proposal
	if _, refusal := going.AgentListenerCallForTest(w.planner, t.Context(), request); refusal != nil {
		t.Fatal(refusal)
	}
}
