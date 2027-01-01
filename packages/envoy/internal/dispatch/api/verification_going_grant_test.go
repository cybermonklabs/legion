package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const s1CommandBarRuns = "/api/v2/going-runs"

func s1CommandBarRunID(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	var created struct{ ID string }
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode run %q: %v", response.Body.String(), err)
	}
	return created.ID
}

func TestCommandBarWorkerChecksAStoredIAPGrant(t *testing.T) {
	t.Parallel()
	hold := NewGoogleHold(t)
	const person = "ada@" + HoldDomainOfTheseTests
	hold.SignIn(person, "g-ada")
	ctx := t.Context()
	generation, err := hold.sessions.EnsureSession(ctx, person)
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(person, generation, testSigningKey, false))
	if err != nil {
		t.Fatal(err)
	}
	handler, db, served := newS1TestServer(t, DepsInput{
		Store:             hold.Database,
		Identity:          identity.CookieIdentity{SigningKey: testSigningKey, Sessions: hold.sessions, Membership: hold.Membership},
		IdentityDepsInput: apiaccess.IdentityDepsInput{Standing: hold.Membership},
	})
	if _, err := hold.Membership.Confirm(ctx, person); err != nil {
		t.Fatalf("fixture membership must stand: %v", err)
	}
	create := httptest.NewRequest(http.MethodPost, s1CommandBarRuns, strings.NewReader(`{"words":"What changed?"}`))
	create.Header.Set("Content-Type", "application/json")
	create.AddCookie(cookie)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, create)
	if response.Code != http.StatusCreated {
		t.Fatalf("create a run with a cookie: HTTP %d %s", response.Code, response.Body)
	}
	run := s1CommandBarRunID(t, response)
	client, call := claimCommandBarGrant(t, served, run)
	t.Run("stored sign-in grant refuses a hold", func(t *testing.T) {
		HoldPerson(t, db, person, "")
		defer releasePerson(t, db, person)
		requireHeldCommandBarGrant(t, client, call)
	})
	tag, err := db.Pool.Exec(ctx, `
		update going_run_grants set kind = 'iap', generation = null, expires_at = null
		where run_id = $1 and kind = 'sign_in' and login = $2`, run, person)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("convert one real cookie grant to a stored IAP grant: %v (%v)", tag, err)
	}
	t.Run("admitted within budget", func(t *testing.T) {
		requireCommandBarGrantRead(t, client, call, person)
	})
	t.Run("transaction refuses a lapsed membership without refreshing it", func(t *testing.T) {
		hold.ConfirmedAgo(person, 2*time.Hour)
		before := hold.Google.Refreshes()
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		_, err = going.Of(served.Server).GoingGrantCallerOn(ctx, tx, run, time.Now().Add(time.Hour), true)
		if !errors.Is(err, identity.ErrSignInUnavailable) {
			t.Fatalf("lapsed membership under the grant lock: got %v, want a refusal without refresh", err)
		}
		if got := hold.Google.Refreshes(); got != before {
			t.Fatalf("the grant check under the lock asked the issuer %d times, want none", got-before)
		}
	})
	t.Run("worker refreshes the lapsed membership within budget", func(t *testing.T) {
		before := hold.Google.Refreshes()
		requireCommandBarGrantRead(t, client, call, person)
		if got := hold.Google.Refreshes(); got != before+1 {
			t.Fatalf("the worker asked the issuer %d times, want one refresh", got-before)
		}
	})
	t.Run("refused while held within budget", func(t *testing.T) {
		HoldPerson(t, db, person, "")
		if _, err := hold.Membership.Confirm(ctx, person); err != nil {
			t.Fatalf("the hold must be what stops the run: membership does not stand: %v", err)
		}
		requireHeldCommandBarGrant(t, client, call)
	})
	t.Run("transaction refuses a recorded hold within budget", func(t *testing.T) {
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		_, err = going.Of(served.Server).GoingGrantCallerOn(ctx, tx, run, time.Now().Add(time.Hour), true)
		var ended going.GoingGrantEnded
		if !errors.As(err, &ended) || ended.Reason != "MEMBERSHIP_HELD" {
			t.Fatalf("stored grant under the lock: got %v, want MEMBERSHIP_HELD", err)
		}
	})
	t.Run("expired budget wins over the hold", func(t *testing.T) {
		tag, err := db.Pool.Exec(ctx, `
			update going_runs set budget_used = budget_used || '{"working_ms": 1200000}'::jsonb
			where id = $1 and lease_token = $2 and lease_ends_at > clock_timestamp()`, run, call.LeaseToken)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("exhaust a still-live lease's work budget: %v (%v)", tag, err)
		}
		requireCommandBarGrantRefusal(t, client, call, "SIGN_IN_EXPIRED", "SIGN_IN_EXPIRED: the sign-in this run acts with has expired")
	})
}

func TestCommandBarWorkerRefusesAHeldPersonalTokenGrant(t *testing.T) {
	t.Parallel()
	hold := NewGoogleHold(t)
	const person = "ada@" + HoldDomainOfTheseTests
	hold.SignIn(person, "g-ada")
	handler, db, served := newS1TestServer(t, DepsInput{
		Store:             hold.Database,
		IdentityDepsInput: apiaccess.IdentityDepsInput{Standing: hold.Membership},
	})
	token := PersonalTokenOwnedBy(t, db, person, model.ScopePerson)
	create := httptest.NewRequest(http.MethodPost, s1CommandBarRuns, strings.NewReader(`{"words":"What changed?"}`))
	create.Header.Set("Content-Type", "application/json")
	create.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, create)
	if response.Code != http.StatusCreated {
		t.Fatalf("create a run with a personal token: HTTP %d %s", response.Code, response.Body)
	}
	run := s1CommandBarRunID(t, response)
	client, call := claimCommandBarGrant(t, served, run)
	requireCommandBarGrantRead(t, client, call, person)
	t.Run("grace crosses after authorization", func(t *testing.T) {
		ctx := t.Context()
		hold.Google.FailToken(http.StatusServiceUnavailable, "")
		defer hold.Google.FailToken(0, "")
		defer hold.ConfirmedAgo(person, 0)
		hold.ConfirmedAgo(person, 24*time.Hour-time.Minute)
		requireCommandBarGrantRead(t, client, call, person)
		refreshes := hold.Google.Refreshes()
		locked := func() (core.ResolvedCaller, error) {
			t.Helper()
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			return going.Of(served.Server).GoingGrantCallerOn(ctx, tx, run, time.Now().Add(time.Hour), true)
		}
		if caller, err := locked(); err != nil || caller.Actor.ID != person {
			t.Fatalf("locked recheck before grace expires: actor %q, %v; want %s", caller.Actor.ID, err, person)
		}
		hold.ConfirmedAgo(person, 24*time.Hour+time.Second)
		if hold.RecordsAHold(person) {
			t.Fatal("the fixture must cross the grace boundary without recording a hold")
		}
		_, err := locked()
		var ended going.GoingGrantEnded
		if !errors.As(err, &ended) || ended.Reason != "MEMBERSHIP_HELD" {
			t.Errorf("locked recheck after grace expires: got %v, want MEMBERSHIP_HELD", err)
		}
		if got := hold.Google.Refreshes(); got != refreshes {
			t.Errorf("locked rechecks asked the issuer %d times, want none", got-refreshes)
		}
	})
	t.Run("refused while held", func(t *testing.T) {
		HoldPerson(t, db, person, "")
		requireHeldCommandBarGrant(t, client, call)
	})
	t.Run("revocation wins over the hold", func(t *testing.T) {
		tag, err := db.Pool.Exec(t.Context(), `
			update agent_tokens set revoked_at = clock_timestamp()
			where id = (select token_id from going_run_grants where run_id = $1 and kind = 'token')`, run)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("revoke the personal token in the run's grant: %v (%v)", tag, err)
		}
		requireCommandBarGrantRefusal(t, client, call, "TOKEN_REVOKED", "TOKEN_REVOKED: the agent token this run acts with was revoked")
	})
}

func claimCommandBarGrant(t *testing.T, served *server, run string) (agentwire.Client, agentwire.CallRequest) {
	t.Helper()
	listener, err := served.background().ListenAgent("")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "stored-grant-test"})
	if err != nil || claim.Run == nil || claim.Run.ID != run {
		t.Fatalf("claim run %s: %+v, %v", run, claim.Run, err)
	}
	return client, agentwire.CallRequest{Run: run, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindRoute, Tool: "dispatch_whoami"}
}

func requireCommandBarGrantRead(t *testing.T, client agentwire.Client, call agentwire.CallRequest, person string) {
	t.Helper()
	answer, err := client.Call(t.Context(), call)
	if err != nil || answer.Status != http.StatusOK || !strings.Contains(string(answer.Body), person) {
		t.Fatalf("otherwise-valid grant: HTTP %d %s, %v; want a successful read as %s", answer.Status, answer.Body, err, person)
	}
}

func requireHeldCommandBarGrant(t *testing.T, client agentwire.Client, call agentwire.CallRequest) {
	t.Helper()
	requireCommandBarGrantRefusal(t, client, call, "MEMBERSHIP_HELD", "MEMBERSHIP_HELD: the person this run acts for is held by Dispatch")
}

func requireCommandBarGrantRefusal(t *testing.T, client agentwire.Client, call agentwire.CallRequest, reason, message string) {
	t.Helper()
	answer, err := client.Call(t.Context(), call)
	var refusal *agentwire.Error
	if !errors.As(err, &refusal) || refusal.Code != "GRANT_ENDED" || refusal.Reason != reason ||
		refusal.Message != message || answer.Status != 0 || len(answer.Body) != 0 {
		t.Fatalf("worker call: HTTP %d %s, %v; want no payload and GRANT_ENDED/%s: %s", answer.Status, answer.Body, err, reason, message)
	}
}
