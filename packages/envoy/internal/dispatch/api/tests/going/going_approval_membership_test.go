//go:build testhooks

package going_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	commandApproverSubject  = "command-approver-subject"
	commandApproverRedirect = "https://dispatch.example/auth/callback"
)

func newRenewableCommandWitness(t *testing.T) (testserver.CommandWitness, *oidctest.Issuer) {
	t.Helper()
	w := testserver.NewCommandWitness(t)
	ctx := t.Context()
	const domain = "d.example"
	issuer := oidctest.New(t)
	key := apitest.DocumentSocketSigningKey(t)
	issuer.Publish(key)
	issuer.EnableCodeFlow(key, "dispatch-client", "dispatch-secret", commandApproverRedirect)
	issuer.SignInByDefault(map[string]any{
		"sub": commandApproverSubject, "email": apitest.CommandWitnessAlice, "email_verified": true, "hd": domain,
	})
	flow := oidc.NewCodeFlow(issuer.URL(), "dispatch-client", "dispatch-secret", domain, oidc.WithWaitArm(testwait.BoundArm(t)))
	signedIn := signInWithIssuer(t, issuer, flow)
	person := api.ServerDepsForTest(w.Server).Identity.(identity.CookieIdentity)
	rule := identity.DomainRule{Domain: domain}
	person.Membership.SignIn, person.Membership.Rule = &hookedFlow{CodeFlow: flow}, rule
	if err := rule.WriteSignIn(ctx, person.Membership.People, apitest.CommandWitnessAlice, signedIn.Claims.Subject, signedIn.RefreshToken, signedIn.Claims.Name); err != nil {
		t.Fatalf("fixture: record issuer sign-in: %v", err)
	}
	generation, found, err := person.Sessions.CurrentSessionGeneration(ctx, apitest.CommandWitnessAlice)
	if err != nil || !found {
		t.Fatalf("fixture: read issuer sign-in generation: found=%t, err=%v", found, err)
	}
	w.AliceCookie, err = http.ParseSetCookie(auth.IssueSessionCookie(apitest.CommandWitnessAlice, generation, person.SigningKey, false))
	if err != nil {
		t.Fatalf("fixture: issue browser cookie: %v", err)
	}
	w.Alice = http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		r.AddCookie(w.AliceCookie)
		w.Handler.ServeHTTP(out, r.WithContext(ctx))
	})
	return w, issuer
}

func signInWithIssuer(t *testing.T, issuer *oidctest.Issuer, flow *oidc.CodeFlow) oidc.Session {
	t.Helper()
	authURL, err := flow.AuthURL(t.Context(), commandApproverRedirect, "state", "nonce")
	if err != nil {
		t.Fatalf("fixture: start issuer sign-in: %v", err)
	}
	code, _ := issuer.Authorize(t, authURL)
	signedIn, err := flow.Exchange(t.Context(), commandApproverRedirect, code, "nonce")
	if err != nil || signedIn.RefreshToken == "" {
		t.Fatalf("fixture: exchange for an issuer refresh token: %v", err)
	}
	return signedIn
}

type hookedFlow struct {
	*oidc.CodeFlow
	beforeRefresh atomic.Pointer[func()]
}

func (f *hookedFlow) Refresh(ctx context.Context, refreshToken string) (oidc.Session, error) {
	if before := f.beforeRefresh.Swap(nil); before != nil {
		(*before)()
	}
	return f.CodeFlow.Refresh(ctx, refreshToken)
}

func TestCommandApprovalRenewsLapsedMembership(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		tokenStarted  bool
		lapseAtClaim  bool
		endBeforeCall bool
		outage        string
		signsInAgain  string
		againLapsed   bool
	}{
		{name: "cookie_started", lapseAtClaim: true},
		{name: "ended_approver", tokenStarted: true, endBeforeCall: true},
		{name: "token_started_claim", tokenStarted: true, lapseAtClaim: true},
		{name: "token_started_call", tokenStarted: true},
		{name: "issuer_unavailable_at_claim", tokenStarted: true, lapseAtClaim: true, outage: "claim"},
		{name: "issuer_unavailable_at_call", tokenStarted: true, outage: "call"},
		{name: "signs_in_again_at_cookie_started_claim", lapseAtClaim: true, signsInAgain: "claim"},
		{name: "signs_in_again_at_token_started_claim", tokenStarted: true, lapseAtClaim: true, signsInAgain: "claim"},
		{name: "signs_in_again_at_call", tokenStarted: true, signsInAgain: "call"},
		{name: "newer_sign_in_lapsed_at_claim", tokenStarted: true, lapseAtClaim: true, signsInAgain: "claim", againLapsed: true},
		{name: "newer_sign_in_lapsed_at_call", tokenStarted: true, signsInAgain: "call", againLapsed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, issuer := newRenewableCommandWitness(t)
			ctx := t.Context()
			person := api.ServerDepsForTest(w.Server).Identity.(identity.CookieIdentity)
			session, ok := auth.VerifySession(w.AliceCookie.Value, person.SigningKey)
			if !ok || session.Login != apitest.CommandWitnessAlice || !session.Expires.After(time.Now()) {
				t.Fatal("fixture: the approver's cookie is not valid")
			}
			requireMembership := func(stage string, lapsed bool) {
				t.Helper()
				generation, found, err := person.Sessions.CurrentSessionGeneration(ctx, session.Login)
				if err != nil || !found || generation != session.Generation {
					t.Fatalf("%s: approver generation=%d, found=%t, err=%v; want %d", stage, generation, found, err, session.Generation)
				}
				member, found, err := person.Membership.People.Membership(ctx, session.Login)
				if err != nil || !found || member.Subject != commandApproverSubject || member.RefreshToken == "" || !member.Confirmed {
					t.Fatalf("%s: missing the approver's confirmed subject or refresh token: found=%t, err=%v", stage, found, err)
				}
				if (member.ConfirmedAge >= identity.MembershipMaxAge) != lapsed {
					t.Fatalf("%s: membership age=%s, want lapsed=%t", stage, member.ConfirmedAge, lapsed)
				}
			}
			age := func() error {
				tag, err := w.Db.Pool.Exec(ctx, `update people set confirmed_at = now() - interval '2 hours' where email = $1`, session.Login)
				if err != nil || tag.RowsAffected() != 1 {
					return fmt.Errorf("age the confirmation: updated %d rows, err=%w", tag.RowsAffected(), err)
				}
				return nil
			}
			lapse := func(stage string) {
				t.Helper()
				if err := age(); err != nil {
					t.Fatalf("fixture: %s: %v", stage, err)
				}
				requireMembership("fixture: "+stage, true)
			}
			requireMembership("fixture: before approval", false)

			const original, revised = "Original ferry timetable", "Approved ferry timetable"
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, original)
			before := w.Issues(t)
			input := going.GoingRunInputForTest{Words: "Rename the ferry timetable"}
			var started string
			wantGrant := "sign_in"
			var token apitest.AgentTokenResponse
			if tc.tokenStarted {
				token = apitest.MintPersonalToken(t, w.Alice, "", "command starter", nil)
				if token.Token == "" || token.ID == "" {
					t.Fatal("fixture: mint returned no personal token")
				}
				res := apitest.AgentRequest(t, w.Handler, http.MethodPost, apitest.CommandBarRuns, input, token.Token)
				apitest.RequireCommandStatus(t, "fixture: start a run with the personal token", res, http.StatusCreated)
				started = apitest.DecodeBody[struct{ ID string }](t, res).ID
				wantGrant = "token"
			} else {
				res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, input, "")
				apitest.RequireCommandStatus(t, "fixture: start a run in the browser", res, http.StatusCreated)
				started = apitest.DecodeBody[struct{ ID string }](t, res).ID
			}
			var grant, tokenID string
			if err := w.Db.Pool.QueryRow(ctx, `select kind, coalesce(token_id::text, '') from going_run_grants where run_id = $1`, started).Scan(&grant, &tokenID); err != nil || grant != wantGrant || tokenID != token.ID {
				t.Fatalf("fixture: run grant = %q, token match=%t, err=%v; want %q", grant, tokenID == token.ID, err, wantGrant)
			}
			change := apitest.E4Rename(t, issue, revised)
			client, proposal := testserver.E4Lease(t, w.Server, started)
			proposal.Proposal = &agentwire.PlanProposal{Summary: input.Words, Changes: []agentwire.PlanChange{change}}
			answer, err := client.Call(ctx, proposal)
			if err != nil || answer.Status != http.StatusOK || answer.Cut {
				t.Fatalf("fixture: propose the rename: HTTP %d %s, %v", answer.Status, answer.Body, err)
			}
			path := apitest.CommandBarRuns + "/" + started
			plan := w.ReadPlan(t, path)
			if plan.State != "waiting" || len(plan.Rows) != 1 || plan.Number != 1 {
				t.Fatalf("fixture: want one waiting row on the first plan, got %+v", plan)
			}
			tick := apitest.CommandTick{Row: 0, Tick: true}
			if tc.tokenStarted {
				res := apitest.AgentRequest(t, w.Handler, http.MethodPut, path+"/plan-review", map[string]any{
					"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []apitest.CommandTick{tick},
				}, token.Token)
				apitest.RequireRefused(t, res, http.StatusForbidden, apicode.OAuthScopeRequired.Name())
			}
			approved := w.Review(t, path, plan, tick)
			apitest.RequireCommandStatus(t, "fixture: approve the rename in the browser", approved, http.StatusOK)
			if saved := apitest.DecodeBody[goingplan.Plan](t, approved); saved.State != "approved" || len(saved.Rows) != 1 || saved.Rows[0].State != "approved" {
				t.Fatalf("fixture: browser review did not approve row 0: %s", approved.Body)
			}
			w.Unchanged(t, before)

			refreshes := issuer.Refreshes()
			if tc.lapseAtClaim {
				lapse("after approval, before claim")
				refreshes++
			}
			requireUnavailable := func(stage string, err error) {
				t.Helper()
				var refusal *agentwire.Error
				if !errors.As(err, &refusal) || refusal.Code != apicode.AgentSignInUnavailable.FrameName() {
					t.Fatalf("%s: got %v, want temporary sign-in refusal", stage, err)
				}
				if got := issuer.Refreshes(); got != refreshes {
					t.Fatalf("%s: issuer got %d attempts before recovery, want %d", stage, got, refreshes)
				}
				refreshes++
				requireMembership(stage, true)
				w.Unchanged(t, before)
			}
			signInAgainDuringTheRefresh := func() {
				t.Helper()
				flow := person.Membership.SignIn.(*hookedFlow)
				issuer.RevokeGrants()
				again := signInWithIssuer(t, issuer, flow.CodeFlow)
				signInAgain := func() {
					if err := person.Membership.Rule.WriteSignIn(ctx, person.Membership.People, session.Login, again.Claims.Subject, again.RefreshToken, again.Claims.Name); err != nil {
						t.Errorf("fixture: record the newer sign-in: %v", err)
					}
					if tc.againLapsed {
						if err := age(); err != nil {
							t.Errorf("fixture: the newer sign-in: %v", err)
						}
					}
				}
				flow.beforeRefresh.Store(&signInAgain)
			}
			if tc.outage == "claim" {
				issuer.FailToken(http.StatusServiceUnavailable, "")
				claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "unavailable-issuer"})
				requireUnavailable("claim during an issuer outage", err)
				if claim.Run != nil {
					t.Fatal("claim released approved rows during an issuer outage")
				}
				issuer.FailToken(0, "")
				apitest.SeedExec(t, w.Db, "the hold passes", `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, started)
			}
			if tc.signsInAgain == "claim" {
				signInAgainDuringTheRefresh()
				if tc.againLapsed {
					_, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "newer-sign-in"})
					requireUnavailable("claim whose newer sign-in is due for a refresh too", err)
					apitest.SeedExec(t, w.Db, "the hold passes", `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, started)
				}
			}
			run, step := apitest.ClaimCommandRows(t, client, started, []int{0})
			wantRow := agentwire.PlanRow{Plan: 1, Row: 0}
			row := run.Rows[0]
			if row.PlanRow != wantRow || row.Tool != change.Tool || !goingplan.SameValue(row.Arguments, change.Arguments) {
				t.Fatalf("claim returned the wrong row for the rename: %+v", row)
			}
			requireMembership("after claim", false)
			if got := issuer.Refreshes(); got != refreshes {
				t.Fatalf("after claim: issuer got %d refreshes, want %d", got, refreshes)
			}
			if tc.endBeforeCall {
				if err := person.Sessions.RevokeSessions(ctx, session.Login); err != nil {
					t.Fatalf("fixture: end the approver's session: %v", err)
				}
			} else {
				lapse("after claim, before the approved call")
				refreshes++
			}
			call := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
				Kind: agentwire.KindRoute, Row: &wantRow, Tool: change.Tool, Arguments: change.Arguments}
			if tc.outage == "call" {
				issuer.FailToken(http.StatusServiceUnavailable, "")
				_, err := client.Call(ctx, call)
				requireUnavailable("approved call during an issuer outage", err)
				issuer.FailToken(0, "")
			}
			if tc.signsInAgain == "call" {
				signInAgainDuringTheRefresh()
				if tc.againLapsed {
					_, err := client.Call(ctx, call)
					requireUnavailable("approved call whose newer sign-in is due for a refresh too", err)
				}
			}
			result, err := client.Call(ctx, call)
			if tc.endBeforeCall {
				var refusal *agentwire.Error
				if !errors.As(err, &refusal) || (refusal.Code != apicode.AgentWriteNotApproved.FrameName() &&
					(refusal.Code != apicode.AgentGrantEnded.FrameName() || refusal.Reason != "SESSION_ENDED")) {
					t.Fatalf("approved call after the approver signed out: HTTP %d %s, err=%v; want sign-in refusal", result.Status, result.Body, err)
				}
				w.Unchanged(t, before)
				return
			}
			if err != nil || result.Status != http.StatusOK || result.Cut {
				t.Fatalf("approved call with renewable membership: HTTP %d %s, err=%v; issuer got %d refreshes, want %d and a successful rename",
					result.Status, result.Body, err, issuer.Refreshes(), refreshes)
			}
			if got := issuer.Refreshes(); got != refreshes {
				t.Fatalf("after the approved call: issuer got %d refreshes, want %d", got, refreshes)
			}
			requireMembership("after the approved call", false)
			var title string
			if err := w.Db.Pool.QueryRow(ctx, `select title from issues where key = $1`, issue).Scan(&title); err != nil || title != revised {
				t.Fatalf("approved call wrote title %q, want %q: %v", title, revised, err)
			}
		})
	}
}

// TestAKeyedPlanReviewWhoseCredentialReadFailsLandsOnceThroughARetry installs the dormant
// fault before startup because background readers can use the store before the request.
func TestAKeyedPlanReviewWhoseCredentialReadFailsLandsOnceThroughARetry(t *testing.T) {
	t.Parallel()
	const runCredential, session = "from going_run_grants", "select generation from user_sessions"
	for _, tc := range []struct {
		name, marker string
		passes       int32
	}{
		{"the_runs_credential_before_the_review", runCredential, 0},
		{"the_runs_credential_after_the_review", runCredential, 1},
		{"the_reviewers_sign_in", session, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fault := &apitest.RestingFault{FailingStatement: apitest.FailingStatement{Marker: tc.marker, Passes: tc.passes}}
			w := testserver.NewCookieCommandWitnessOn(t, testserver.TestServerOptions{Store: storetest.Open(t), Tracer: fault})
			path, plan, client := w.ProposeByToken(t)
			records := func() (reviews, frames int64) {
				t.Helper()
				return apitest.CountRows(t, w.Db, `select count(*) from going_run_steps where run_id = $1::uuid and kind = 'person'`, plan.Run),
					apitest.CountRows(t, w.Db, `select count(*) from going_run_events where run_id = $1::uuid`, plan.Run)
			}
			reviews, frames := records()

			fault.Armed.Store(true)
			broken := w.ApproveUnderKey(t, path, plan, "approve-after-a-failed-read")
			fault.Armed.Store(false)
			if got := fault.Failed.Load(); got != 1 {
				t.Fatalf("the review met %d failed reads, want 1: HTTP %d %s", got, broken.Code, broken.Body)
			}
			if broken.Code != http.StatusInternalServerError {
				t.Errorf("the review whose read failed: HTTP %d %s, want 500", broken.Code, broken.Body)
			}
			if left := w.ReadPlan(t, path); left.State != "waiting" || left.Version != plan.Version {
				t.Fatalf("the failed review left the plan %s at %s, want it waiting at %s", left.State, left.Version, plan.Version)
			}
			again := w.ApproveUnderKey(t, path, plan, "approve-after-a-failed-read")
			if again.Code != http.StatusOK || apitest.Replayed(again) {
				t.Fatalf("the same review sent again under its key: HTTP %d %s (replayed=%t), want 200 run", again.Code, again.Body, apitest.Replayed(again))
			}
			if approved := apitest.DecodeBody[goingplan.Plan](t, again); approved.State != "approved" || len(approved.Rows) != 1 || approved.Rows[0].State != "approved" {
				t.Fatalf("the retry did not approve the row: %s", again.Body)
			}
			if gotReviews, gotFrames := records(); gotReviews != reviews+1 || gotFrames != frames+1 {
				t.Errorf("both tries left %d records of a review and %d frames, want one more than %d and %d", gotReviews, gotFrames, reviews, frames)
			}
			apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
		})
	}
}

func TestAKeyedPlanReviewOfARunWhoseCredentialEndedIsKept(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, end, state string
		status           int
	}{
		{"its_token_is_revoked", `update agent_tokens set revoked_at = now()
			where id = (select token_id from going_run_grants where run_id = $1::uuid)`, "approved", http.StatusOK},
		{"the_run_holds_none", `delete from going_run_grants where run_id = $1::uuid`, "waiting", http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			path, plan, _ := w.ProposeByToken(t)
			apitest.SeedExec(t, w.Db, "end the run's credential", tc.end, plan.Run)
			first := w.ApproveUnderKey(t, path, plan, "approve-with-an-ended-credential")
			apitest.RequireCommandStatus(t, "review a run whose credential ended", first, tc.status)
			if code, _ := testserver.RefusalOf(t, first); tc.status == http.StatusConflict && code != apicode.GoingPlanChanged.Name() {
				t.Fatalf("a review of a run that holds no credential answered %s, want %s", first.Body, apicode.GoingPlanChanged.Name())
			}
			again := w.ApproveUnderKey(t, path, plan, "approve-with-an-ended-credential")
			if again.Code != tc.status || !apitest.Replayed(again) || !bytes.Equal(again.Body.Bytes(), first.Body.Bytes()) {
				t.Fatalf("the review sent again under its key: HTTP %d %s (replayed=%t), want its first answer replayed", again.Code, again.Body, apitest.Replayed(again))
			}
			if left := w.ReadPlan(t, path); left.State != tc.state {
				t.Fatalf("the review left the plan %s, want it %s", left.State, tc.state)
			}
		})
	}
}

func TestAWorkersApprovedCallWhoseSignInReadFailsCanRunAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		passes int32
		writes int
	}{{"before_the_write", 2, 0}, {"in_the_write", 6, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fault := &apitest.RestingFault{FailingStatement: apitest.FailingStatement{Marker: "select generation from user_sessions", Passes: tc.passes}, Once: true}
			w := testserver.NewCookieCommandWitnessOn(t, testserver.TestServerOptions{Store: storetest.Open(t), Tracer: fault})
			path, plan, client := w.ProposeByToken(t)
			apitest.RequireCommandStatus(t, "approve the row", w.ApproveUnderKey(t, path, plan, "approve"), http.StatusOK)
			run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
			row := run.Rows[0]
			call := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
				Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
			before := w.Issues(t)
			answers := w.RecordWrites()
			fault.Armed.Store(true)
			answer, err := client.Call(t.Context(), call)
			fault.Armed.Store(false)
			if got := fault.Failed.Load(); got != 1 {
				t.Fatalf("the call met %d failed reads, want 1: HTTP %d %s, %v", got, answer.Status, answer.Body, err)
			}
			if told := answers(); len(told) != tc.writes {
				t.Fatalf("the call whose read failed reached the write route with %q, want %d writes", told, tc.writes)
			}
			w.Unchanged(t, before)
			var refusal *agentwire.Error
			if !errors.As(err, &refusal) || refusal.Code != apicode.AgentCallFailed.FrameName() {
				t.Errorf("the call whose read failed: HTTP %d %s, %v; want %s", answer.Status, answer.Body, err, apicode.AgentCallFailed.FrameName())
			}
			again, err := client.Call(t.Context(), call)
			if err != nil || again.Status != http.StatusOK {
				t.Errorf("the same call again: HTTP %d %s, %v; want 200", again.Status, again.Body, err)
			}
		})
	}
}

type lapsingStatement struct {
	marker string
	within func(context.Context) bool
	at     int32
	seen   atomic.Int32
	armed  atomic.Bool
	lapse  func()
}

func (l *lapsingStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if l.armed.Load() && strings.Contains(data.SQL, l.marker) && (l.within == nil || l.within(ctx)) && l.seen.Add(1) == l.at {
		l.lapse()
	}
	return ctx
}

func (*lapsingStatement) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAnApprovedCallWhoseApproverLapsesAfterItsRenewWaitsForTheSignIn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		outage bool
	}{{"the_issuer_confirms_at_the_end", false}, {"the_issuer_is_down_after_the_renew", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, issuer := newRenewableCommandWitness(t)
			lapse := &lapsingStatement{marker: "select p.approver_kind", at: 2}
			lapse.lapse = func() {
				if _, err := w.Db.Pool.Exec(context.WithoutCancel(t.Context()), `update people set confirmed_at = now() - interval '2 hours' where email = $1`, apitest.CommandWitnessAlice); err != nil {
					t.Errorf("lapse the approver's membership: %v", err)
				}
				if tc.outage {
					issuer.FailToken(http.StatusServiceUnavailable, "")
				}
			}
			api.ServerDepsForTest(w.Server).Store = storetest.TracedStore(t, w.Db, lapse)
			path, plan, client := w.ProposeByToken(t)
			apitest.RequireCommandStatus(t, "approve the row", w.ApproveUnderKey(t, path, plan, "approve"), http.StatusOK)
			run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
			row := run.Rows[0]
			call := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
				Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
			refreshes := issuer.Refreshes()
			lapse.armed.Store(true)
			answer, err := client.Call(t.Context(), call)
			lapse.armed.Store(false)
			issuer.FailToken(0, "")
			if got := lapse.seen.Load(); got < 2 {
				t.Fatalf("the call read the approval %d times, want the renewal and the check in the write", got)
			}
			var refusal *agentwire.Error
			if !errors.As(err, &refusal) || refusal.Code != apicode.AgentSignInUnavailable.FrameName() {
				t.Fatalf("the call whose approver lapsed after its renewal: HTTP %d %s, %v; want %s", answer.Status, answer.Body, err, apicode.AgentSignInUnavailable.FrameName())
			}
			if got := issuer.Refreshes(); got != refreshes+1 && !tc.outage {
				t.Fatalf("the issuer was asked %d times after the lapse, want once, by the check of the run's grant after the call", got-refreshes)
			}
			apitest.E4IssueTitle(t, w.Alice, plan.Rows[0].Item, "", "Original ferry timetable")
			again, err := client.Call(t.Context(), call)
			if err != nil || again.Status != http.StatusOK {
				t.Fatalf("the same call once the issuer confirms the approver: HTTP %d %s, %v; want 200", again.Status, again.Body, err)
			}
			apitest.E4IssueTitle(t, w.Alice, plan.Rows[0].Item, "", "Approved ferry timetable")
		})
	}
}

func TestALastTryRefusedBeforeItsRouteFailsAnApprovedChangeAndLeavesAnUnknownOneUnknown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		code                apicode.Code
		seeded, state, told string
	}{
		{"call_failed_unknown", apicode.AgentCallFailed, "unknown", "unknown", going.GoingRowUnknownWordsForTest},
		{"sign_in_unavailable_unknown", apicode.AgentSignInUnavailable, "unknown", "unknown", going.GoingRowUnknownWordsForTest},
		{"sign_in_unavailable_approved", apicode.AgentSignInUnavailable, "approved", "failed", going.GoingRowSignInWordsForTest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, issuer := newRenewableCommandWitness(t)
			fault := &apitest.RestingFault{FailingStatement: apitest.FailingStatement{Marker: "select generation from user_sessions"}, Once: true}
			api.ServerDepsForTest(w.Server).Store = storetest.TracedStore(t, w.Db, fault)
			path, plan, client := w.ProposeByToken(t)
			apitest.RequireCommandStatus(t, "approve the row", w.ApproveUnderKey(t, path, plan, "approve"), http.StatusOK)
			run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
			apitest.SeedExec(t, w.Db, "count two earlier tries of the change", `update going_plan_rows set state = $2, tries = 2 where run_id = $1::uuid`, run.ID, tc.seeded)
			before, answers := w.Issues(t), w.RecordWrites()
			if tc.code == apicode.AgentSignInUnavailable {
				apitest.SeedExec(t, w.Db, "lapse the approver's membership", `update people set confirmed_at = now() - interval '2 hours' where email = $1`, apitest.CommandWitnessAlice)
				issuer.FailToken(http.StatusServiceUnavailable, "")
			} else {
				fault.Armed.Store(true)
			}
			row := run.Rows[0]
			_, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
				Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
			fault.Armed.Store(false)
			issuer.FailToken(0, "")
			if told := answers(); len(told) != 0 || tc.code == apicode.AgentCallFailed && fault.Failed.Load() != 1 {
				t.Fatalf("the last try reached its route with %q after %d failed reads, want a refusal before the route", told, fault.Failed.Load())
			}
			w.Unchanged(t, before)
			if got := w.ReadPlan(t, path).Rows[0]; got.State != tc.state || got.Reason != tc.told {
				t.Fatalf("after a last try of a change that read %s, refused with %s before its route, the change is %s %q (%v), want %s %q: a change sent before with no outcome kept may be made",
					tc.seeded, tc.code.FrameName(), got.State, got.Reason, err, tc.state, tc.told)
			}
		})
	}
}

func TestCommandApprovalReadFaultAllowsRetry(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"claim", "call"} {
		t.Run(stage, func(t *testing.T) {
			w, _ := newRenewableCommandWitness(t)
			ctx := t.Context()
			const revised = "Approved ferry timetable"
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry timetable")
			before := w.Issues(t)
			token := apitest.MintPersonalToken(t, w.Alice, "", "command starter", nil)
			input := going.GoingRunInputForTest{Words: "Rename the ferry timetable"}
			created := apitest.AgentRequest(t, w.Handler, http.MethodPost, apitest.CommandBarRuns, input, token.Token)
			apitest.RequireCommandStatus(t, "start token-origin run", created, http.StatusCreated)
			id := apitest.DecodeBody[struct{ ID string }](t, created).ID
			client, proposal := testserver.E4Lease(t, w.Server, id)
			change := apitest.E4Rename(t, issue, revised)
			proposal.Proposal = &agentwire.PlanProposal{Summary: input.Words, Changes: []agentwire.PlanChange{change}}
			answer, err := client.Call(ctx, proposal)
			if err != nil || answer.Status != http.StatusOK || answer.Cut {
				t.Fatalf("propose the rename: HTTP %d %s, %v", answer.Status, answer.Body, err)
			}
			path := apitest.CommandBarRuns + "/" + id
			reviewed := w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true})
			apitest.RequireCommandStatus(t, "approve with the signed browser session", reviewed, http.StatusOK)
			approved := apitest.DecodeBody[goingplan.Plan](t, reviewed)
			if approved.State != "approved" || len(approved.Rows) != 1 || approved.Rows[0].State != "approved" {
				t.Fatalf("review did not approve the rename: %s", reviewed.Body)
			}
			w.Unchanged(t, before)

			requireRun := func(wantState, wantLease string) {
				t.Helper()
				var state, lease, kind, login, tokenID string
				err := w.Db.Pool.QueryRow(ctx, `select r.state, coalesce(r.lease_token::text, ''),
					g.kind, g.login, coalesce(g.token_id::text, '')
					from going_runs r join going_run_grants g on g.run_id = r.id where r.id = $1`, id).
					Scan(&state, &lease, &kind, &login, &tokenID)
				if err != nil {
					t.Fatalf("read run and its grant: %v", err)
				}
				if state != wantState || lease != wantLease || kind != core.GoingGrantSignInForTest || login != apitest.CommandWitnessAlice || tokenID != "" {
					t.Fatalf("run state=%q (want %q), lease matches=%t, grant=%q, owner=%q, token=%q; want the approver's sign-in",
						state, wantState, lease == wantLease, kind, login, tokenID)
				}
			}
			claimRow := func() agentwire.CallRequest {
				t.Helper()
				run, step := apitest.ClaimCommandRows(t, client, id, []int{0})
				wanted := agentwire.PlanRow{Plan: approved.Number, Row: 0}
				row := run.Rows[0]
				if row.PlanRow != wanted || row.Tool != change.Tool || !goingplan.SameValue(row.Arguments, change.Arguments) {
					t.Fatalf("worker got a different row from the approved rename: %+v", row)
				}
				return agentwire.CallRequest{Run: id, LeaseToken: run.LeaseToken, Step: step, Call: 1,
					Kind: agentwire.KindRoute, Row: &wanted, Tool: row.Tool, Arguments: row.Arguments}
			}
			requireRun("queued", "")
			var call agentwire.CallRequest
			if stage == "call" {
				call = claimRow()
				requireRun("working", call.LeaseToken)
			}

			apitest.SeedExec(t, w.Db, "hide the approval generation column",
				`alter table going_plans rename column approver_generation to approver_generation_unreadable`)
			var generation int64
			if err := w.Db.Pool.QueryRow(ctx, `select approver_generation from going_plans where run_id = $1`, id).
				Scan(&generation); !store.ReadSQLState(err).Is(pgerrcode.UndefinedColumn) {
				t.Fatalf("planted approval read did not return a PostgreSQL undefined-column error: %v", err)
			}
			var fault error
			if stage == "claim" {
				claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "approval-read-fault"})
				fault = err
				if claim.Run != nil {
					t.Error("worker received approved rows while the approval could not be read")
				}
			} else {
				_, fault = client.Call(ctx, call)
			}
			apitest.SeedExec(t, w.Db, "restore the approval generation column",
				`alter table going_plans rename column approver_generation_unreadable to approver_generation`)
			var refusal *agentwire.Error
			if !errors.As(fault, &refusal) || refusal.Code != apicode.AgentCallFailed.FrameName() {
				t.Errorf("%s during a PostgreSQL approval read fault: got %v, want %s", stage, fault, apicode.AgentCallFailed.FrameName())
			}
			w.Unchanged(t, before)
			saved := w.ReadPlan(t, path)
			if saved.Number != approved.Number || saved.Version != approved.Version || saved.State != "approved" ||
				len(saved.Rows) != 1 || saved.Rows[0].State != "approved" {
				t.Fatalf("%s fault changed the recorded approval: %+v", stage, saved)
			}
			if stage == "claim" {
				requireRun("queued", "")
				call = claimRow()
			} else {
				requireRun("working", call.LeaseToken)
			}
			result, err := client.Call(ctx, call)
			if err != nil || result.Status != http.StatusOK || result.Cut {
				t.Fatalf("execute the original approved rename after %s retry: HTTP %d %s, %v", stage, result.Status, result.Body, err)
			}
			var title string
			if err := w.Db.Pool.QueryRow(ctx, `select title from issues where key = $1`, issue).Scan(&title); err != nil || title != revised {
				t.Fatalf("retried call wrote title %q, want %q: %v", title, revised, err)
			}
		})
	}
}
