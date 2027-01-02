//go:build testhooks

package going_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCommandBarRunGrantResolvesWithAnActingMark(t *testing.T) {
	t.Parallel()
	handler, db, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	run := apitest.StartCommandBarRun(t, handler, "alice")
	var kind, login string
	var token *string
	if err := db.Pool.QueryRow(t.Context(), `select kind, login, token_id::text from going_run_grants where run_id = $1`, run).Scan(&kind, &login, &token); err != nil {
		t.Fatal(err)
	}
	if kind != "header" || login != "alice" || token != nil {
		t.Fatalf("grant = %q, %q, %v; want Alice's header identity and no token", kind, login, token)
	}
	caller, err := api.ServerGoingGrantCallerOnForTest(served, t.Context(), api.ServerDepsForTest(served).Store.Pool, run, time.Now().Add(time.Hour), false)
	if err != nil {
		t.Fatal(err)
	}
	actor := core.ResolvedCallerActorForTest(&caller).Recorded()
	if actor.Act == nil || actor.Act.Agent != model.ActAgentCommandBar || actor.Act.Run != run {
		t.Fatalf("recorded act = %+v, want command bar run %s", actor.Act, run)
	}
	unmarked := actor
	unmarked.Act = nil
	if !actor.SameCredential(unmarked) {
		t.Fatal("the acting mark changed the credential")
	}
}

func TestCommandBarWorkerChecksAStoredIAPGrant(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	run := apitest.StartCommandBarRun(t, w.Alice, "")
	client, lease := testserver.E4Lease(t, w.Server, run)
	call := agentwire.CallRequest{Run: run, LeaseToken: lease.LeaseToken, Kind: agentwire.KindRoute, Tool: "dispatch_whoami"}
	ctx, pool := t.Context(), w.Db.Pool
	updated, err := pool.Exec(ctx, `
		update going_run_grants set kind = 'iap', generation = null, expires_at = null
		where run_id = $1 and kind = 'sign_in' and login = $2`, run, apitest.CommandWitnessAlice)
	if err != nil || updated.RowsAffected() != 1 {
		t.Fatalf("record a legacy IAP grant for the run: changed %d rows, %v", updated.RowsAffected(), err)
	}
	t.Run("admitted within budget", func(t *testing.T) {
		answer, err := client.Call(t.Context(), call)
		if err != nil || answer.Status != http.StatusOK || !strings.Contains(string(answer.Body), apitest.CommandWitnessAlice) {
			t.Fatalf("stored grant's worker call: HTTP %d %s, %v; want 200 as %s", answer.Status, answer.Body, err, apitest.CommandWitnessAlice)
		}
	})
	t.Run("expired budget", func(t *testing.T) {
		updated, err := pool.Exec(t.Context(), `
			update going_runs set budget_used = budget_used || '{"working_ms": 1200000}'::jsonb
			where id = $1 and lease_token = $2 and lease_ends_at > clock_timestamp()`, run, lease.LeaseToken)
		if err != nil || updated.RowsAffected() != 1 {
			t.Fatalf("exhaust the leased run's work budget: changed %d rows, %v", updated.RowsAffected(), err)
		}
		answer, err := client.Call(t.Context(), call)
		var refusal *agentwire.Error
		if !errors.As(err, &refusal) || refusal.Code != apicode.AgentGrantEnded.FrameName() || refusal.Reason != "SIGN_IN_EXPIRED" || answer.Status != 0 || len(answer.Body) != 0 {
			t.Fatalf("expired grant's worker call: HTTP %d %s, %v; want GRANT_ENDED/SIGN_IN_EXPIRED with no payload", answer.Status, answer.Body, err)
		}
	})
}

func TestCommandSignInFenceRefusesLapsedMembershipWithoutEndingTheSession(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	ctx, pool := t.Context(), w.Db.Pool
	cookieIdentity := api.ServerDepsForTest(w.Server).Identity.(identity.CookieIdentity)
	cookieIdentity.Membership.Rule = identity.DomainRule{}
	session, ok := auth.VerifySession(w.AliceCookie.Value, cookieIdentity.SigningKey)
	if !ok {
		t.Fatal("the fixture's session did not verify")
	}
	grant := *core.NewGoingGrantForTest(core.GoingGrantFieldsForTest{Kind: core.GoingGrantSignInForTest, Login: session.Login, Generation: &session.Generation, Expires: &session.Expires})
	if err := api.ServerConfirmGoingSignInOnForTest(w.Server, ctx, pool, grant); err != nil {
		t.Fatalf("fresh membership: %v", err)
	}
	broken, breakIt := context.WithCancel(ctx)
	breakIt()
	var refusal *apicode.Refused
	if err := api.ServerConfirmGoingSignInOnForTest(w.Server, broken, pool, grant); err == nil || errors.As(err, &refusal) {
		t.Fatalf("a read that failed: %v, want the fault itself and not an ended sign-in", err)
	}
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry timetable")
	path, _ := w.Propose(t, "Rename the ferry timetable", apitest.E4Rename(t, issue, "Approved ferry timetable"))
	plan := w.ReadPlan(t, path)
	if _, err := pool.Exec(ctx, `update people set sub = null, confirmed_at = now() - interval '2 hours' where email = $1`, session.Login); err != nil {
		t.Fatal(err)
	}
	if err := api.ServerConfirmGoingSignInOnForTest(w.Server, ctx, pool, grant); !errors.As(err, &refusal) || refusal.Code != apicode.GoingPlanChanged {
		t.Fatalf("lapsed membership: %v, want GOING_PLAN_CHANGED", err)
	}
	refusal = nil
	if _, err := api.ServerKeepGoingReviewForTest(w.Server, ctx, going.GoingCallTimeForTest, plan.Run, model.Actor{Kind: "user", ID: session.Login, Credential: core.PersonCredentialForTest}, grant,
		going.GoingReviewInputForTest{Decision: "approve", Plan: plan.Number, Version: plan.Version}); !errors.As(err, &refusal) || refusal.Code != apicode.GoingPlanChanged {
		t.Fatalf("review of a run whose person's membership lapsed: %v, want GOING_PLAN_CHANGED", err)
	}
	generation, found, err := cookieIdentity.Sessions.CurrentSessionGeneration(ctx, session.Login)
	if err != nil || !found || generation != session.Generation {
		t.Fatalf("the command fence changed the session generation: %d, found=%t, err=%v; want %d", generation, found, err, session.Generation)
	}
	membership, found, err := cookieIdentity.Membership.People.Membership(ctx, session.Login)
	if err != nil || !found || membership.RefreshToken != "fixture-refresh-token" {
		t.Fatalf("the command fence changed the recorded membership: found=%t, err=%v", found, err)
	}
}

func TestCommandBarRunGrantEndsWhenItsTokenExpires(t *testing.T) {
	t.Parallel()
	handler, db, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	token := apitest.MintPersonalToken(t, handler, "alice", "command runner", []string{model.ScopePerson})
	res := apitest.AgentRequest(t, handler, http.MethodPost, apitest.CommandBarRuns, map[string]string{"words": "What changed?"}, token.Token)
	if res.Code != http.StatusCreated {
		t.Fatalf("token starts run: HTTP %d %s", res.Code, res.Body)
	}
	run := apitest.DecodeBody[struct{ ID string }](t, res).ID
	budgetEnds := time.Now().Add(time.Hour)
	caller, err := api.ServerGoingGrantCallerOnForTest(served, t.Context(), api.ServerDepsForTest(served).Store.Pool, run, budgetEnds, false)
	if err != nil || core.ResolvedCallerActorForTest(&caller).Credential == nil || core.ResolvedCallerActorForTest(&caller).Credential.TokenID != token.ID {
		t.Fatalf("live token grant did not resolve the run's credential: %v", err)
	}
	ctx := t.Context()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := api.ServerGoingGrantCallerOnForTest(served, ctx, tx, run, budgetEnds, true); err != nil {
		t.Fatalf("live token did not resolve under the grant lock: %v", err)
	}
	var expiredAfterBegin bool
	err = tx.QueryRow(ctx, `update agent_tokens set expires_at = statement_timestamp()
		where id = $1 returning expires_at > transaction_timestamp()`, token.ID).Scan(&expiredAfterBegin)
	if err != nil || !expiredAfterBegin {
		t.Fatalf("expire the token after the transaction began: after=%t (%v)", expiredAfterBegin, err)
	}
	_, err = api.ServerGoingGrantCallerOnForTest(served, ctx, tx, run, budgetEnds, true)
	var heldEnded going.GoingGrantEndedForTest
	if !errors.As(err, &heldEnded) || heldEnded.Reason != "TOKEN_EXPIRED" {
		t.Fatalf("held token grant: got %v, want TOKEN_EXPIRED", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	_, err = api.ServerGoingGrantCallerOnForTest(served, t.Context(), api.ServerDepsForTest(served).Store.Pool, run, budgetEnds, false)
	var ended going.GoingGrantEndedForTest
	if !errors.As(err, &ended) || ended.Reason != "TOKEN_EXPIRED" {
		t.Fatalf("expired token grant: got %v, want TOKEN_EXPIRED", err)
	}

	if _, err := db.Pool.Exec(ctx, `update agent_tokens set expires_at = statement_timestamp() + interval '1 hour' where id = $1`, token.ID); err != nil {
		t.Fatal(err)
	}
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select id from agent_tokens where id = $1 for update`, token.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		waiter, err := db.Pool.Begin(ctx)
		if err != nil {
			done <- err
			return
		}
		defer waiter.Rollback(ctx)
		_, err = api.ServerGoingGrantCallerOnForTest(served, ctx, waiter, run, budgetEnds, true)
		done <- err
	}()
	apitest.WaitForDatabaseLocks(t, holder, 1)
	if _, err := holder.Exec(ctx, `update agent_tokens set expires_at = statement_timestamp() where id = $1`, token.ID); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	err = testwait.Receive(t, "the token grant after the row lock", done)
	var afterLock going.GoingGrantEndedForTest
	if !errors.As(err, &afterLock) || afterLock.Reason != "TOKEN_EXPIRED" {
		t.Fatalf("token grant after lock wait: got %v, want TOKEN_EXPIRED", err)
	}
}
