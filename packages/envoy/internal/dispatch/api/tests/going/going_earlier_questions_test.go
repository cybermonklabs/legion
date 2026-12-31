//go:build testhooks

package going_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

// TestAnEarlierTurnSaysWhetherTheBarAnsweredItAsAQuestion: the planner of a follow-up learns which
// earlier turns the bar answered as questions, which asked for no change, and which asked for one.
func TestAnEarlierTurnSaysWhetherTheBarAnsweredItAsAQuestion(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	start := func(what string, input apiMoveGoing.GoingRunInputForTest) goingrun.Run {
		t.Helper()
		answer := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, input, "")
		apitest.RequireCommandStatus(t, what, answer, http.StatusCreated)
		return apitest.DecodeBody[goingrun.Run](t, answer)
	}
	end := func(run goingrun.Run, reply string) {
		t.Helper()
		apitest.SeedExec(t, w.Db, "the bar's reply", `insert into going_run_events (run_id, sequence, name, data)
			select $1::uuid, coalesce(max(sequence), 0) + 1, 'reply', jsonb_build_object('text', $2::text)
			from going_run_events where run_id = $1::uuid`, run.ID, reply)
		apitest.SeedExec(t, w.Db, "end the run", `update going_runs set state = 'done', finished_at = now() where id = $1`, run.ID)
	}
	asked := start("ask who owns the work", apiMoveGoing.GoingRunInputForTest{Words: "Who owns FERRY-1?", Line: "ask"})
	end(asked, "Nobody owns FERRY-1.")
	change := start("ask for a change", apiMoveGoing.GoingRunInputForTest{Words: "set it to P1", Line: "do", Continues: asked.ID})
	end(change, "Which issue do you mean?")
	start("follow up", apiMoveGoing.GoingRunInputForTest{Words: "FERRY-1, and assign it to me", Line: "do", Continues: change.ID})
	_, listener := testserver.AgentOf(w.Server, t.Context())
	claim, refusal := core.AgentListenerClaimForTest(listener, t.Context(), agentwire.ClaimRequest{Instance: "earlier-questions"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the follow-up: %+v, %v", claim, refusal)
	}
	earlier := claim.Run.Earlier
	if len(earlier) != 2 || earlier[0].Words != "Who owns FERRY-1?" || earlier[1].Words != "set it to P1" {
		t.Fatalf("the follow-up's earlier turns are %+v, want the question and then the change", earlier)
	}
	if !earlier[0].Question || earlier[1].Question {
		t.Errorf("the earlier turns say question %t and %t; want the answered question marked, and the change that was asked back not", earlier[0].Question, earlier[1].Question)
	}
}
