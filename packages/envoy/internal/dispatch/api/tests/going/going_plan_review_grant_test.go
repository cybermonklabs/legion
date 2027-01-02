//go:build testhooks

package going_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
)

type planReviewGrant struct {
	kind, login string
	generation  *int64
	token       *string
}

func readPlanReviewGrant(t *testing.T, w testserver.CommandWitness, run string) planReviewGrant {
	t.Helper()
	var grant planReviewGrant
	if err := w.Db.Pool.QueryRow(t.Context(), `select kind, login, generation, token_id::text
		from going_run_grants where run_id = $1`, run).Scan(&grant.kind, &grant.login, &grant.generation, &grant.token); err != nil {
		t.Fatal(err)
	}
	return grant
}

func signInAgain(t *testing.T, w testserver.CommandWitness, login string) (http.Handler, int64) {
	t.Helper()
	sessions := peoplestore.NewPgSessionStore(w.Db.Pool)
	if err := sessions.RevokeSessions(t.Context(), login); err != nil {
		t.Fatal(err)
	}
	generation, err := sessions.EnsureSession(t.Context(), login)
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, apitest.TestSigningKey, false))
	if err != nil {
		t.Fatal(err)
	}
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		r.AddCookie(cookie)
		w.Handler.ServeHTTP(rw, r.WithContext(t.Context()))
	}), generation
}

func TestAnApprovalFromAnotherSignInMovesTheRunToItAndWritesItsRowsOnceAsThePerson(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		start func(t *testing.T, w testserver.CommandWitness, words string) string
		end   func(t *testing.T, w testserver.CommandWitness) (http.Handler, int64)
	}{
		{
			name: "the agent token that started the run is revoked",
			start: func(t *testing.T, w testserver.CommandWitness, words string) string {
				token := testserver.PersonalTokenOwnedBy(t, w.Db, apitest.CommandWitnessAlice, model.ScopePerson)
				started := apitest.AgentRequest(t, w.Handler, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: words}, token)
				apitest.RequireCommandStatus(t, "start the run with alice's agent token", started, http.StatusCreated)
				return apitest.DecodeBody[struct{ ID string }](t, started).ID
			},
			end: func(t *testing.T, w testserver.CommandWitness) (http.Handler, int64) {
				apitest.SeedExec(t, w.Db, "revoke alice's agent token", `update agent_tokens set revoked_at = now() where owner = $1`, apitest.CommandWitnessAlice)
				var generation int64
				if err := w.Db.Pool.QueryRow(t.Context(), `select generation from user_sessions where login = $1`, apitest.CommandWitnessAlice).Scan(&generation); err != nil {
					t.Fatal(err)
				}
				return w.Alice, generation
			},
		},
		{
			name: "the sign-in that started the run signed out",
			start: func(t *testing.T, w testserver.CommandWitness, words string) string {
				started := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: words}, "")
				apitest.RequireCommandStatus(t, "start the run with alice's sign-in", started, http.StatusCreated)
				return apitest.DecodeBody[struct{ ID string }](t, started).ID
			},
			end: func(t *testing.T, w testserver.CommandWitness) (http.Handler, int64) {
				return signInAgain(t, w, apitest.CommandWitnessAlice)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			id := tc.start(t, w, "rename "+issue)
			path := apitest.CommandBarRuns + "/" + id
			client, request := testserver.E4Lease(t, w.Server, id)
			request.Proposal = &agentwire.PlanProposal{Summary: "Rename the issue", Changes: []agentwire.PlanChange{
				apitest.E4Rename(t, issue, "Renamed ferry work"),
			}}
			if answer, err := client.Call(t.Context(), request); err != nil || answer.Status != http.StatusOK || answer.Cut {
				t.Fatalf("store the plan: HTTP %d %s, %v", answer.Status, answer.Body, err)
			}
			plan := w.ReadPlan(t, path)
			started := readPlanReviewGrant(t, w, id)
			alice, generation := tc.end(t, w)

			review := struct {
				Decision string                `json:"decision"`
				Plan     int                   `json:"plan"`
				Version  string                `json:"version"`
				Rows     []apitest.CommandTick `json:"rows"`
			}{"approve", plan.Number, plan.Version, []apitest.CommandTick{{Row: 0, Tick: true}}}
			refused := apitest.DispatchRequest(t, w.Bob, http.MethodPut, path+"/plan-review", review, "")
			apitest.RequireCommandStatus(t, "bob approves alice's plan", refused, http.StatusNotFound)
			if after := readPlanReviewGrant(t, w, id); after.kind != started.kind || after.login != started.login {
				t.Fatalf("bob's refused approval moved the run's grant: %+v, want %+v", after, started)
			}

			approved := apitest.DispatchRequest(t, alice, http.MethodPut, path+"/plan-review", review, "")
			apitest.RequireCommandStatus(t, "alice approves from another sign-in", approved, http.StatusOK)
			moved := readPlanReviewGrant(t, w, id)
			if moved.kind != core.GoingGrantSignInForTest || moved.login != apitest.CommandWitnessAlice || moved.generation == nil ||
				*moved.generation != generation || moved.token != nil {
				t.Fatalf("the run's grant after the approval = %+v; want alice's sign-in of generation %d", moved, generation)
			}

			apitest.ApplyCommandRows(t, client, id, []int{0})
			apitest.E4IssueTitle(t, alice, issue, "", "Renamed ferry work")
			var writes int
			var writer, token string
			if err := w.Db.Pool.QueryRow(t.Context(), `select count(*), coalesce(min(actor->>'id'), ''),
				coalesce(min(actor->'act'->>'token_id'), '') from events where issue_key = $1 and actor->'act'->>'run' = $2`,
				issue, id).Scan(&writes, &writer, &token); err != nil {
				t.Fatal(err)
			}
			if writes != 1 || writer != apitest.CommandWitnessAlice || token != "" {
				t.Fatalf("the run wrote %d events as %q with token %q; want one, as alice, with her sign-in", writes, writer, token)
			}
			if again, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "second-claim"}); err != nil || again.Run != nil {
				t.Fatalf("a second claim found %+v, %v; want no run", again.Run, err)
			}
		})
	}
}

func TestAnApprovalFromAnEndedSignInARemovedMemberOrAnAgentTokenOfThePersonLeavesTheRunAsItWas(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		code   string
		send   func(t *testing.T, w testserver.CommandWitness, path string, review any) *httptest.ResponseRecorder
	}{
		{
			name: "a sign-in of the person that ended", status: http.StatusUnauthorized,
			send: func(t *testing.T, w testserver.CommandWitness, path string, review any) *httptest.ResponseRecorder {
				if err := peoplestore.NewPgSessionStore(w.Db.Pool).RevokeSessions(t.Context(), apitest.CommandWitnessAlice); err != nil {
					t.Fatal(err)
				}
				return apitest.DispatchRequest(t, w.Alice, http.MethodPut, path+"/plan-review", review, "")
			},
		},
		{
			name: "a sign-in of a person who is no longer a member", status: http.StatusUnauthorized, code: apicode.NoIdentity.Name(),
			send: func(t *testing.T, w testserver.CommandWitness, path string, review any) *httptest.ResponseRecorder {
				apitest.SeedExec(t, w.Db, "end alice's membership", `update people set refresh_token = null, confirmed_at = null where email = $1`, apitest.CommandWitnessAlice)
				return apitest.DispatchRequest(t, w.Alice, http.MethodPut, path+"/plan-review", review, "")
			},
		},
		{
			name: "an agent token of the person that holds every scope the route asks", status: http.StatusForbidden,
			code: apicode.OAuthScopeRequired.Name(),
			send: func(t *testing.T, w testserver.CommandWitness, path string, review any) *httptest.ResponseRecorder {
				token := testserver.PersonalTokenOwnedBy(t, w.Db, apitest.CommandWitnessAlice, model.ScopePerson, model.ScopeApprove)
				return apitest.AgentRequest(t, w.Handler, http.MethodPut, path+"/plan-review", review, token)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			token := testserver.PersonalTokenOwnedBy(t, w.Db, apitest.CommandWitnessAlice, model.ScopePerson)
			started := apitest.AgentRequest(t, w.Handler, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: "rename " + issue}, token)
			apitest.RequireCommandStatus(t, "start the run with alice's agent token", started, http.StatusCreated)
			id := apitest.DecodeBody[struct{ ID string }](t, started).ID
			path := apitest.CommandBarRuns + "/" + id
			client, request := testserver.E4Lease(t, w.Server, id)
			request.Proposal = &agentwire.PlanProposal{Summary: "Rename the issue", Changes: []agentwire.PlanChange{
				apitest.E4Rename(t, issue, "Renamed ferry work"),
			}}
			if answer, err := client.Call(t.Context(), request); err != nil || answer.Status != http.StatusOK || answer.Cut {
				t.Fatalf("store the plan: HTTP %d %s, %v", answer.Status, answer.Body, err)
			}
			plan := w.ReadPlan(t, path)
			before := readPlanReviewGrant(t, w, id)

			refused := tc.send(t, w, path, struct {
				Decision string                `json:"decision"`
				Plan     int                   `json:"plan"`
				Version  string                `json:"version"`
				Rows     []apitest.CommandTick `json:"rows"`
			}{"approve", plan.Number, plan.Version, []apitest.CommandTick{{Row: 0, Tick: true}}})
			if tc.code == "" {
				apitest.RequireCommandStatus(t, "approve from "+tc.name, refused, tc.status)
			} else {
				apitest.RequireRefused(t, refused, tc.status, tc.code)
			}
			after := readPlanReviewGrant(t, w, id)
			if after.kind != before.kind || after.login != before.login || after.token == nil || before.token == nil || *after.token != *before.token {
				t.Fatalf("the refused approval changed the run's grant: %+v, want %+v", after, before)
			}
			var planState string
			if err := w.Db.Pool.QueryRow(t.Context(), `select state from going_plans where run_id = $1 and plan = $2`, id, plan.Number).Scan(&planState); err != nil || planState != "waiting" {
				t.Fatalf("the refused approval left the plan %q (%v); want waiting", planState, err)
			}
			apitest.E4IssueTitle(t, w.Bob, issue, "", "Original ferry work")
		})
	}
}

func TestAPlanApprovedWhileThePlannerIsOffWaitsQueuedAndIsCarriedOutOnceThePlannerIsOn(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	started := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: "rename " + issue}, "")
	apitest.RequireCommandStatus(t, "start the run", started, http.StatusCreated)
	id := apitest.DecodeBody[struct{ ID string }](t, started).ID
	path := apitest.CommandBarRuns + "/" + id
	worker, err := api.ServerListenAgentAtItsDirectoryForTest(w.Server, "")
	if err != nil {
		t.Fatal(err)
	}
	client := agentwire.Client{Path: worker.Path(), Secret: worker.Secret()}
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "the-only-worker"})
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("lease = %+v, %v; want run %s", claim.Run, err, id)
	}
	proposed, err := client.Call(t.Context(), agentwire.CallRequest{Run: id, LeaseToken: claim.Run.LeaseToken, Step: 1, Call: 1,
		Kind: agentwire.KindPlan, Proposal: &agentwire.PlanProposal{Summary: "Rename the issue",
			Changes: []agentwire.PlanChange{apitest.E4Rename(t, issue, "Renamed ferry work")}}})
	if err != nil || proposed.Status != http.StatusOK || proposed.Cut {
		t.Fatalf("store the plan: HTTP %d %s, %v", proposed.Status, proposed.Body, err)
	}
	worker.Close(clock.Real(), time.Now().Add(time.Second))
	can := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v1/going/capability", nil, "")
	apitest.RequireCommandStatus(t, "read the capability", can, http.StatusOK)
	if apitest.DecodeBody[struct {
		CanChange bool `json:"can_change"`
	}](t, can).CanChange {
		t.Fatalf("control: a server that holds no decision model and no writer, so that only a planner's claim carries a plan out, says that it plans changes: %s", can.Body)
	}

	approved := w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true})
	apitest.RequireCommandStatus(t, "approve the plan while the planner is off", approved, http.StatusOK)
	if plan := w.ReadPlan(t, path); plan.State != "approved" || plan.Rows[0].State != "approved" {
		t.Fatalf("the approval while the planner is off left the plan %s with the change %s, want both approved", plan.State, plan.Rows[0].State)
	}
	requireCommandRunState(t, w, id, "queued")
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Original ferry work")

	w.PlannerCarriesOut(t, time.Hour)
	w.RequireRowsDone(t, w.Reaches(t, path, "done"), 1)
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Renamed ferry work")
}

func requireCommandRunState(t *testing.T, w testserver.CommandWitness, id, want string) {
	t.Helper()
	var state string
	if err := w.Db.Pool.QueryRow(t.Context(), `select state from going_runs where id = $1`, id).Scan(&state); err != nil || state != want {
		t.Fatalf("the run is %q (%v); want %q", state, err, want)
	}
}
