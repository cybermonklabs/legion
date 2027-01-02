//go:build testhooks

package sight_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

func boundedStore(t *testing.T, bounds connwait.Bounds) *store.Store {
	t.Helper()
	return storetest.WithConnectionWaits(t, storetest.Open(t), bounds)
}

type answered struct {
	response *httptest.ResponseRecorder
	took     time.Duration
}

func answering(serve func() *httptest.ResponseRecorder) <-chan answered {
	answers := make(chan answered, 1)
	began := time.Now()
	go func() {
		response := serve()
		answers <- answered{response, time.Since(began)}
	}()
	return answers
}

func TestARequestThatGetsNoConnectionIsToldToTryAgainWhateverItsCredential(t *testing.T) {
	t.Parallel()
	type rig struct {
		pool    *store.Pool
		request func() *httptest.ResponseRecorder
	}
	rows := map[string]func(t *testing.T, database *store.Store) rig{
		"a token of the secrets broker": func(t *testing.T, database *store.Store) rig {
			broker := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: database})
			agent := broker.AgentOf(t, "alice", "CORE")
			return rig{database.Pool, func() *httptest.ResponseRecorder { return agent(http.MethodGet, "/api/v1/whoami", nil) }}
		},
		"the shared token with a session new to the server": func(t *testing.T, database *store.Store) rig {
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
			issue := apitest.CreateInteractionIssue(t, handler, "CORE", "Held", "The spec.")
			return rig{database.Pool, func() *httptest.ResponseRecorder {
				return apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{
					"body": "a comment of a new session", "actor": map[string]string{"kind": "session", "id": "00000000-0000-4000-8000-000000007287"},
				})
			}}
		},
	}
	for _, row := range cacheRows() {
		rows[row.name] = func(t *testing.T, database *store.Store) rig {
			process, present := row.build(t, false, database)
			return rig{process.served.Pool, func() *httptest.ResponseRecorder { return process.serve(present()) }}
		}
	}
	for name, build := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := build(t, boundedStore(t, connwait.DefaultBounds))
			release := storetest.HoldConnections(t, rig.pool, 0)
			answer := testwait.Receive(t, "the answer while the pool is held", answering(rig.request))
			t.Logf("answered in %s", answer.took)
			apitest.RequireTryAgain(t, "the request while the pool is held", answer.response.Result(), apicode.Overloaded)
			release()
			if response := rig.request(); response.Code/100 != 2 {
				t.Errorf("the request sent again once the pool is free: status=%d body=%s, want it done", response.Code, response.Body.String())
			}
		})
	}
}

func TestEachRequestOfASharedIdentityReadIsRefusedByItsOwnWait(t *testing.T) {
	t.Parallel()
	database := boundedStore(t, connwait.DefaultBounds)
	process := newRevocationProcess(t, database)
	cookie := process.signIn(t, "google-subject-a")
	process.cache.ForgetLogin(revokedPerson)
	storetest.HoldConnections(t, process.served.Pool, 0)
	request := func() *httptest.ResponseRecorder { return process.serve(withCookie(cookie)) }
	first := answering(request)
	time.Sleep(connwait.DefaultBounds.First / 2)
	second := answering(request)
	for name, answers := range map[string]<-chan answered{"the first request": first, "the second request": second} {
		answer := testwait.Receive(t, name+"'s answer", answers)
		apitest.RequireTryAgain(t, name, answer.response.Result(), apicode.Overloaded)
		if answer.took < connwait.DefaultBounds.First {
			t.Errorf("%s was refused after %s, before its own wait of %s was over", name, answer.took, connwait.DefaultBounds.First)
		}
	}
}

func lapseConfirmation(t *testing.T, process *revocationProcess) {
	t.Helper()
	if _, err := process.raw.Pool.Exec(t.Context(), `update people set confirmed_at = now() - interval '2 hours' where email = $1`, revokedPerson); err != nil {
		t.Fatalf("date the confirmation two hours back: %v", err)
	}
	process.cache.ForgetLogin(revokedPerson)
}

func TestAnIssuerThatAnswersSlowlyRefusesNoRequest(t *testing.T) {
	t.Parallel()
	bounds := connwait.Bounds{First: 500 * time.Millisecond, Later: time.Second}
	process := newRevocationProcess(t, boundedStore(t, bounds))
	cookie := process.signIn(t, "google-subject-a")
	lapseConfirmation(t, process)
	process.issuer.DelayToken(2 * bounds.Later)
	if response := process.serve(withCookie(cookie)); response.Code != http.StatusOK {
		t.Errorf("a request whose person's issuer took %s: status=%d body=%s, want 200", 2*bounds.Later, response.Code, response.Body.String())
	}
}

type heldRenewal struct {
	identity.Refresher
	answered, proceed chan struct{}
}

func (r heldRenewal) Refresh(ctx context.Context, refreshToken string) (oidc.Session, error) {
	session, err := r.Refresher.Refresh(ctx, refreshToken)
	r.answered <- struct{}{}
	<-r.proceed
	return session, err
}

func TestARenewedLoginIsStoredHoweverLongItWaitsForAConnection(t *testing.T) {
	t.Parallel()
	bounds := connwait.Bounds{First: 200 * time.Millisecond, Later: 400 * time.Millisecond}
	process := newRevocationProcess(t, boundedStore(t, bounds))
	process.issuer.RotateRefreshTokens()
	cookie := process.signIn(t, "google-subject-a")
	lapseConfirmation(t, process)
	renewal := heldRenewal{process.membership.SignIn, make(chan struct{}, 2), make(chan struct{})}
	limits := clocktest.New(time.Now())
	process.membership.SignIn, process.membership.Clock = renewal, limits
	answers := answering(func() *httptest.ResponseRecorder { return process.serve(withCookie(cookie)) })
	testwait.Receive(t, "the issuer to have renewed the login", renewal.answered)
	release := storetest.HoldConnections(t, process.served.Pool, 0)
	limits.Advance(time.Hour)
	close(renewal.proceed)
	time.Sleep(3 * bounds.Later)
	release()
	if answer := testwait.Receive(t, "the answer of the request that renewed the login", answers); answer.response.Code != http.StatusOK {
		t.Errorf("the request that renewed the login: status=%d body=%s, want 200", answer.response.Code, answer.response.Body.String())
	}
	lapseConfirmation(t, process)
	if response := process.serve(withCookie(cookie)); response.Code != http.StatusOK {
		t.Errorf("the person's next request, which renews with the token that was stored: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
}

func TestALoginThatTheIssuerRefusedIsEndedHoweverLongItWaitsForAConnection(t *testing.T) {
	t.Parallel()
	bounds := connwait.Bounds{First: 200 * time.Millisecond, Later: 400 * time.Millisecond}
	process := newRevocationProcess(t, boundedStore(t, bounds))
	cookie := process.signIn(t, "google-subject-a")
	lapseConfirmation(t, process)
	renewal := heldRenewal{apitest.EndedIssuer{}, make(chan struct{}, 1), make(chan struct{})}
	process.membership.SignIn = renewal
	answers := answering(func() *httptest.ResponseRecorder { return process.serve(withCookie(cookie)) })
	testwait.Receive(t, "the issuer to have refused the login", renewal.answered)
	release := storetest.HoldConnections(t, process.served.Pool, 0)
	close(renewal.proceed)
	time.Sleep(3 * bounds.Later)
	release()
	if answer := testwait.Receive(t, "the answer of the request whose login ended", answers); answer.response.Code != http.StatusUnauthorized {
		t.Errorf("the request whose login the issuer refused: status=%d body=%s, want 401", answer.response.Code, answer.response.Body.String())
	}
	if membership, _, err := process.people.Membership(t.Context(), revokedPerson); err != nil || membership.RefreshToken != "" {
		t.Errorf("the login keeps a refresh token (%t) after the issuer refused it (%v), want none", membership.RefreshToken != "", err)
	}
}
