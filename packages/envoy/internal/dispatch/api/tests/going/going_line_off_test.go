//go:build testhooks

package going_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/testwait"
)

type countedAnswerer struct{ calls atomic.Int64 }

func (c *countedAnswerer) Run(_ context.Context, _ going.Request, emit func(going.Event) error) error {
	c.calls.Add(1)
	return emit(going.Fault(contracts.GoingErrorAnswerFailed))
}

func TestWithTheDecisionModelOffTheBarOnlySearches(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	for _, words := range []string{
		"how many open bugs are there",
		"close FERRY-1",
		"the ramp sticks in frost, make it a bug",
		"why is FERRY-1 late, and close it",
	} {
		res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, commandBarLines, apiMoveGoing.GoingLineInputForTest{Words: words,
			Context: &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject}}, "")
		apitest.RequireCommandStatus(t, "read the first line", res, http.StatusOK)
		if got := apitest.DecodeBody[apiMoveGoing.GoingLineForTest](t, res); got.Line != question.LineSearch || !got.Decided {
			t.Errorf("with no decision model, %q gives the line %+v, want search, decided: the first hit stays on top", words, got)
		}
	}
}

func TestWithTheDecisionModelOffTheCardAnswersNothingAndCallsNoModel(t *testing.T) {
	t.Parallel()
	answerer := &countedAnswerer{}
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: answerer, PlanningOff: true, Clock: clocktest.Held()})
	rig := testserver.GoingRoutesRig{Handler: handler, Server: testserver.DirectServer(deps), Database: database}
	if api.ServerDepsForTest(rig.Server).Decider != nil {
		t.Fatal("this test needs a server with no decision model")
	}
	response := rig.Ask(t, "alice", map[string]any{"words": "which issues are open?"})
	if response.Code != http.StatusCreated {
		t.Fatalf("ask with no decision model: status=%d body=%s", response.Code, response.Body.String())
	}
	run := apitest.DecodeBody[apitest.AskedRun](t, response)
	testwait.Eventually(t, "the card to store its ending at once (with the planning off it calls no model and ends with its one frame)", func() bool {
		stored, _, err := api.ServerReadGoingStreamForTest(rig.Server, t.Context(), run.ID, 0)
		return err == nil && len(stored) > 0 && stored[len(stored)-1].Event.Terminal()
	})
	frames := rig.AwaitTerminal(t, run.ID)
	if called := answerer.calls.Load(); called != 0 {
		t.Errorf("the card called the chat model %d times with the planning off, want none", called)
	}
	if len(frames) != 1 || frames[0] != fmt.Sprintf(`1 %s {"code":"%s"}`, contracts.GoingEventError, contracts.GoingErrorNoModelConfigured) {
		t.Errorf("the record holds %v, want the one no-model-configured frame", frames)
	}
}

// TestWithTheDecisionModelOffTheCapabilitySaysTheCardIsNotAnswered: with the answer model set and
// the decision model off, the card ends each run with no model called, so the capability routes say
// that no model answers it, and the page offers no card. TestTheCapabilityRouteNamesTheGroupsModel
// holds the same routes with both models set.
func TestWithTheDecisionModelOffTheCapabilitySaysTheCardIsNotAnswered(t *testing.T) {
	t.Parallel()
	handler, _, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: &countedAnswerer{}, AnswerModel: "claude-opus-5-5", PlanningOff: true})
	if api.ServerDepsForTest(testserver.DirectServer(deps)).Decider != nil {
		t.Fatal("this test needs a server with no decision model")
	}
	for path, want := range map[string]string{
		"/api/v1/going/capability":    `{"model_configured":false,"answer":{"configured":false,"model":"claude-opus-5-5"},"can_change":false,"can_answer":false}`,
		"/api/v2/settings/text-model": `{"model_configured":false}`,
	} {
		if response := apitest.SessionRequest(t, handler, http.MethodGet, path, nil); response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != want {
			t.Errorf("%s with the decision model off: status=%d body=%s, want %s", path, response.Code, response.Body.String(), want)
		}
	}
}
