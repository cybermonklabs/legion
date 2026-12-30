//go:build testhooks

package going_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestCommandClaimOfAClosedIssueWaitsForItsReopen(t *testing.T) {
	t.Parallel()
	closed := func(t *testing.T, w testserver.CommandWitness) string {
		t.Helper()
		issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Finished ferry survey")
		res := apitest.DispatchRequest(t, w.Alice, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": "done"}, "")
		apitest.RequireCommandStatus(t, "close the issue", res, http.StatusOK)
		return issue
	}
	state := func(t *testing.T, w testserver.CommandWitness, issue string) (status, holder string) {
		t.Helper()
		if err := w.Db.Pool.QueryRow(t.Context(), `select status, coalesce(claimed_by->>'id', '') from issues where key = $1`, issue).Scan(&status, &holder); err != nil {
			t.Fatal(err)
		}
		return status, holder
	}
	claim := func(t *testing.T, issue string, needs ...int) agentwire.PlanChange {
		return agentwire.PlanChange{Tool: "dispatch_claim", Arguments: apitest.CommandJSON(t, map[string]string{"issue": issue}), Needs: needs}
	}

	t.Run("without_the_reopen_the_claim_is_refused", func(t *testing.T) {
		w := testserver.NewCommandWitness(t)
		issue := closed(t, w)
		created := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{Words: "claim it"}, "")
		apitest.RequireCommandStatus(t, "start command run", created, http.StatusCreated)
		client, request := testserver.E4Lease(t, w.Server, apitest.DecodeBody[struct{ ID string }](t, created).ID)
		request.Proposal = &agentwire.PlanProposal{Summary: "claim it", Changes: []agentwire.PlanChange{claim(t, issue)}}
		reply, err := client.Call(t.Context(), request)
		e4RequirePlanRefusal(t, reply, err, agentwire.CodeCallRefused, "")
	})

	t.Run("after_the_reopen_the_claim_lands_and_undoes", func(t *testing.T) {
		w := testserver.NewCommandWitness(t)
		issue := closed(t, w)
		reopen := agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: apitest.CommandJSON(t, map[string]string{"issue": issue, "status": "todo"})}
		path, client := w.Propose(t, "reopen it and claim it", reopen, claim(t, issue, 0))
		plan := w.ReadPlan(t, path)
		if status, holder := state(t, w, issue); status != "done" || holder != "" {
			t.Fatalf("the plan wrote before approval: status %s, claim %q", status, holder)
		}
		res := apitest.DispatchRequest(t, w.Bob, http.MethodPut, path+"/plan-review", map[string]any{"decision": "approve", "plan": plan.Number, "version": plan.Version}, "")
		if res.Code < 400 {
			t.Fatalf("another person approved the plan: HTTP %d %s", res.Code, res.Body)
		}
		res = w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true})
		apitest.RequireCommandStatus(t, "approve the reopen and the claim", res, http.StatusOK)
		apitest.ApplyCommandRows(t, client, plan.Run, []int{0, 1})
		if status, holder := state(t, w, issue); status != "todo" || holder != apitest.CommandWitnessAlice {
			t.Fatalf("after the run: status %s, claim %q; want todo, claimed by %s", status, holder, apitest.CommandWitnessAlice)
		}
		apitest.RequireCommandStatus(t, "Undo", apitest.ReverseCommand(w.Alice, path), http.StatusOK)
		if status, holder := state(t, w, issue); status != "done" || holder != "" {
			t.Fatalf("after Undo: status %s, claim %q; want done and no claim", status, holder)
		}
	})
}
