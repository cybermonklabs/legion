package identity

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	memberEmail    = "a.b+c@d.example"
	memberGroup    = "dispatch-members"
	memberRedirect = "https://dispatch.example/auth/callback"
)

func memberClaims(groups ...string) map[string]any {
	return map[string]any{
		"sub":              "person-subject",
		"cognito:username": "ExampleIdP_" + memberEmail,
		"cognito:groups":   groups,
		"email":            "not-the-person@d.example",
		"identities":       []map[string]any{{"providerName": "ExampleIdP"}},
	}
}

type membershipRig struct {
	issuer     *oidctest.Issuer
	people     *testPeopleStore
	sessions   *testSessionStore
	membership *Membership
	now        time.Time
}

// newMembershipRig signs memberEmail in through a fake pool at rig.now, the people store's clock,
// as the sign-in callback does, and returns the membership that renews it.
func newMembershipRig(t *testing.T) *membershipRig {
	t.Helper()
	return newMembershipRigFor(t, GroupRule{Group: memberGroup}, "", memberClaims(memberGroup), "")
}

// memberDomain is the Workspace domain of memberEmail, the domain rule's.
const memberDomain = "d.example"

// googleMemberClaims is a Google ID token's claims for memberEmail, a verified account of
// memberDomain.
func googleMemberClaims() map[string]any {
	return map[string]any{
		"sub":            "google-subject",
		"email":          "A.B+C@d.example",
		"email_verified": true,
		"hd":             memberDomain,
	}
}

// newDomainMembershipRig signs memberEmail in with Google for memberDomain at rig.now, the people
// store's clock, as the sign-in callback does, recording the account's subject, and returns the
// membership that renews it.
func newDomainMembershipRig(t *testing.T) *membershipRig {
	t.Helper()
	return newMembershipRigFor(t, DomainRule{Domain: memberDomain}, memberDomain, googleMemberClaims(), "google-subject")
}

func newMembershipRigFor(t *testing.T, rule SignInRule, hostedDomain string, claims map[string]any, subject string) *membershipRig {
	t.Helper()
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), "dispatch-client", "dispatch-secret", memberRedirect)
	flow := oidc.NewCodeFlow(issuer.URL(), "dispatch-client", "dispatch-secret", hostedDomain, oidc.WithWaitArm(testwait.BoundArm(t)))
	issuer.SignInAs(claims)
	authURL, err := flow.AuthURL(context.Background(), memberRedirect, "state", "nonce")
	if err != nil {
		t.Fatalf("AuthURL: %v", err)
	}
	code, _ := issuer.Authorize(t, authURL)
	session, err := flow.Exchange(context.Background(), memberRedirect, code, "nonce")
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	sessions := &testSessionStore{generations: map[string]int64{memberEmail: 0}}
	rig := &membershipRig{
		issuer:   issuer,
		people:   newTestPeopleStore(sessions),
		sessions: sessions,
		now:      time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC),
	}
	// rig.now is the people store's clock, which stands in for the database's: it dates each
	// confirmation and measures its age. The refresh bound does not use this clock.
	rig.people.now = func() time.Time { return rig.now }
	if err := rule.WriteSignIn(context.Background(), rig.people, memberEmail, subject, session.RefreshToken, session.Claims.Name); err != nil {
		t.Fatalf("record sign-in: %v", err)
	}
	rig.membership = &Membership{
		People:   rig.people,
		Sessions: rig.sessions,
		SignIn:   flow,
		Rule:     rule,
		Clock:    clocktest.TimeoutsAtGiveUp(t, clock.Real()),
	}
	return rig
}

// cookieIdentity is the cookie identity main builds over the rig's stores and membership.
func (rig *membershipRig) cookieIdentity() CookieIdentity {
	return CookieIdentity{SigningKey: testSigningKey, Sessions: rig.sessions, Reader: rig.people, Membership: rig.membership}
}

// login sends the rig's cookie identity a request carrying memberEmail's cookie at generation and
// returns Login's error, failing t unless Login read the session with its membership once
// (testPeopleStore.SessionMembership), never the session alone, and named memberEmail where it
// admitted the request.
func (rig *membershipRig) login(t *testing.T, generation int64) error {
	t.Helper()
	reads, generationReads := rig.people.reads(), rig.sessions.generationReads()
	email, err := rig.cookieIdentity().Login(cookieRequest(t, memberEmail, generation))
	if err == nil && email != memberEmail {
		t.Fatalf("Login named %q, want %s", email, memberEmail)
	}
	if got := rig.people.reads() - reads; got != 1 {
		t.Fatalf("Login read the session with its membership %d times, want once", got)
	}
	if got := rig.sessions.generationReads() - generationReads; got != 0 {
		t.Fatalf("Login read the session generation alone %d times, want never", got)
	}
	return err
}

// Login carries each transition of a lapsed confirmation through from the one read it judged the
// cookie by, and leaves the stores as the transition does. A renewal records the new confirmation
// and moves no generation. A refresh token the issuer refuses (invalid_grant) ends every session,
// so the same cookie is refused at once without the issuer being asked again. An issuer outage
// refuses the request with ErrSignInUnavailable and keeps the generation, the refresh token and the
// lapsed confirmation, and the first Login once the issuer answers renews it. A refreshed token
// naming another Google account ends the sign-in. An old account's renewal that lands after the
// address's next account signed in neither overwrites nor ends the new account's sign-in; the
// failed refresh of that race is TestDomainMembershipWhoseRefreshFailsAfterAnotherAccountSignedInLeavesThatAccount.
func TestCookieIdentityPreservesRefreshTransitions(t *testing.T) {
	t.Run("a renewal", func(t *testing.T) {
		rig := newMembershipRig(t)
		rig.now = rig.now.Add(time.Hour)
		if err := rig.login(t, 0); err != nil {
			t.Fatalf("Login an hour after the sign-in: %v", err)
		}
		renewed, _ := rig.people.get(memberEmail)
		if refreshes, generation := rig.issuer.Refreshes(), rig.sessions.generation(memberEmail); refreshes != 1 || !renewed.ConfirmedAt.Equal(rig.now) || renewed.RefreshToken == "" || generation != 0 {
			t.Fatalf("after the renewal: %d refreshes, person %#v, generation %d; want one refresh, confirmed at %s with a refresh token, at generation 0", refreshes, renewed, generation, rig.now)
		}
		if err := rig.login(t, 0); err != nil || rig.issuer.Refreshes() != 1 {
			t.Fatalf("Login right after the renewal: err=%v refreshes=%d, want nil and still 1", err, rig.issuer.Refreshes())
		}
	})
	t.Run("invalid_grant", func(t *testing.T) {
		rig := newMembershipRig(t)
		rig.issuer.FailToken(http.StatusBadRequest, "invalid_grant")
		rig.now = rig.now.Add(2 * time.Hour)
		if err := rig.login(t, 0); !errors.Is(err, ErrNoIdentity) {
			t.Fatalf("Login when the issuer refuses the refresh token: err = %v, want ErrNoIdentity", err)
		}
		assertSessionEnded(t, rig)
		refreshes := rig.issuer.Refreshes()
		if err := rig.login(t, 0); !errors.Is(err, ErrNoIdentity) || rig.issuer.Refreshes() != refreshes {
			t.Fatalf("the same cookie once its session ended: err=%v after %d more refreshes, want ErrNoIdentity without asking the issuer", err, rig.issuer.Refreshes()-refreshes)
		}
	})
	t.Run("an issuer outage, then the issuer again", func(t *testing.T) {
		rig := newMembershipRig(t)
		signedIn, _ := rig.people.get(memberEmail)
		rig.issuer.FailToken(http.StatusServiceUnavailable, "")
		rig.now = rig.now.Add(2 * time.Hour)
		if err := rig.login(t, 0); !errors.Is(err, ErrSignInUnavailable) || !errors.Is(err, oidc.ErrIssuerUnavailable) || errors.Is(err, ErrNoIdentity) {
			t.Fatalf("Login while the issuer answers 503: err = %v, want ErrSignInUnavailable carrying oidc.ErrIssuerUnavailable and not ErrNoIdentity", err)
		}
		kept, _ := rig.people.get(memberEmail)
		if generation := rig.sessions.generation(memberEmail); generation != 0 || kept.RefreshToken != signedIn.RefreshToken || !kept.ConfirmedAt.Equal(signedIn.ConfirmedAt) {
			t.Fatalf("during the outage: generation %d, person %#v; want generation 0 and the sign-in's %#v unchanged", generation, kept, signedIn)
		}
		rig.issuer.FailToken(0, "")
		if err := rig.login(t, 0); err != nil {
			t.Fatalf("Login once the issuer answers again: %v", err)
		}
		renewed, _ := rig.people.get(memberEmail)
		if generation := rig.sessions.generation(memberEmail); generation != 0 || !renewed.ConfirmedAt.Equal(rig.now) {
			t.Fatalf("once the issuer answered: generation %d, person %#v; want generation 0, confirmed at %s", generation, renewed, rig.now)
		}
	})
	t.Run("a refreshed token naming another Google account", func(t *testing.T) {
		rig := newDomainMembershipRig(t)
		rig.issuer.UpdateGrants(func(claims map[string]any) { claims["sub"] = "another-google-subject" })
		rig.now = rig.now.Add(2 * time.Hour)
		if err := rig.login(t, 0); !errors.Is(err, ErrNoIdentity) {
			t.Fatalf("Login when the refreshed token names another Google account: err = %v, want ErrNoIdentity", err)
		}
		assertSessionEnded(t, rig)
	})
	t.Run("an old account's renewal after another account signed in", func(t *testing.T) {
		rig := newDomainMembershipRig(t)
		rig.now = rig.now.Add(2 * time.Hour)
		flow := rig.membership.SignIn
		var newGeneration int64
		rig.membership.SignIn = refresherFunc(func(ctx context.Context, refreshToken string) (oidc.Session, error) {
			session, refreshErr := flow.Refresh(ctx, refreshToken)
			if err := rig.people.SignInSubject(ctx, memberEmail, "google-subject-B", "refresh-B", ""); err != nil {
				t.Errorf("the new account's sign-in: %v", err)
			}
			generation, err := rig.sessions.EnsureSession(ctx, memberEmail)
			if err != nil {
				t.Errorf("the new account's session: %v", err)
			}
			newGeneration = generation
			return session, refreshErr
		})
		// The old cookie's request passed its generation check before the new sign-in moved the
		// generation, so the renewal it waited for admits it.
		if err := rig.login(t, 0); err != nil {
			t.Fatalf("the old account's request whose renewal landed after the new sign-in: %v, want it admitted", err)
		}
		if rig.issuer.Refreshes() != 1 || newGeneration != 1 {
			t.Fatalf("the race ran %d refreshes and gave the new account generation %d, want one refresh and generation 1", rig.issuer.Refreshes(), newGeneration)
		}
		if err := rig.login(t, newGeneration); err != nil {
			t.Fatalf("the new account's cookie: %v, want it signed in", err)
		}
		if person, _ := rig.people.get(memberEmail); person.Subject != "google-subject-B" || person.RefreshToken != "refresh-B" || !person.ConfirmedAt.Equal(rig.now) {
			t.Fatalf("the row after the old account's renewal: %#v, want google-subject-B with refresh-B, confirmed at %s", person, rig.now)
		}
		if generation := rig.sessions.generation(memberEmail); generation != newGeneration {
			t.Fatalf("session generation after the old account's renewal = %d, want the new sign-in's %d", generation, newGeneration)
		}
		if err := rig.login(t, 0); !errors.Is(err, ErrNoIdentity) || rig.issuer.Refreshes() != 1 {
			t.Fatalf("the old account's cookie after the new sign-in: err=%v refreshes=%d, want ErrNoIdentity without asking the issuer", err, rig.issuer.Refreshes())
		}
	})
}

// Under the domain rule the hourly confirmation refreshes with Google and keeps the sessions of a
// verified account of the domain under the subject that signed in.
func TestDomainMembershipKeepsAMemberOfTheDomain(t *testing.T) {
	rig := newDomainMembershipRig(t)
	rig.now = rig.now.Add(time.Hour)
	if err := rig.membership.Confirm(context.Background(), memberEmail); err != nil {
		t.Fatalf("Confirm after an hour: %v", err)
	}
	if refreshes := rig.issuer.Refreshes(); refreshes != 1 {
		t.Fatalf("refreshes after an hour = %d, want 1", refreshes)
	}
	if membership, _ := rig.people.get(memberEmail); !membership.ConfirmedAt.Equal(rig.now) || membership.Subject != "google-subject" {
		t.Fatalf("membership after the refresh = %#v, want confirmed at %s under google-subject", membership, rig.now)
	}
	if generation := rig.sessions.generation(memberEmail); generation != 0 {
		t.Fatalf("a successful refresh moved the session generation to %d", generation)
	}
}

// The domain rule runs again on the refreshed token, and the refreshed account must be the one
// that signed in: an account that left the domain, lost its verified email, changed its email or
// is another account (another subject), or a refresh Google refuses, ends every session.
func TestDomainMembershipEndsTheSessionWhenTheRefreshedAccountNoLongerQualifies(t *testing.T) {
	for name, change := range map[string]func(claims map[string]any){
		"another domain":         func(claims map[string]any) { claims["hd"] = "other.example" },
		"no domain":              func(claims map[string]any) { delete(claims, "hd") },
		"an unverified email":    func(claims map[string]any) { claims["email_verified"] = "false" },
		"another email":          func(claims map[string]any) { claims["email"] = "someone-else@d.example" },
		"another Google account": func(claims map[string]any) { claims["sub"] = "another-google-subject" },
	} {
		t.Run(name, func(t *testing.T) {
			rig := newDomainMembershipRig(t)
			rig.issuer.UpdateGrants(change)
			rig.now = rig.now.Add(2 * time.Hour)
			if err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
				t.Fatalf("Confirm: err = %v, want ErrNoIdentity", err)
			}
			assertSessionEnded(t, rig)
		})
	}
	t.Run("a refresh Google refuses", func(t *testing.T) {
		rig := newDomainMembershipRig(t)
		rig.issuer.RevokeGrants()
		rig.now = rig.now.Add(2 * time.Hour)
		if err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
			t.Fatalf("Confirm: err = %v, want ErrNoIdentity", err)
		}
		assertSessionEnded(t, rig)
	})
}

// slowAnswer is how long the slow token endpoint below waits on the fake clock before each answer.
// One answer fits both the membership and token request bounds. Two answers do not fit the
// membership bound.
const slowAnswer = 7600 * time.Millisecond

// A refresh Google refuses from a slow token endpoint still ends the sign-in after a restart.
// The fresh code flow must use the authentication style in discovery on its first request. A
// guessing client asks by HTTP Basic, then retries in the form after the refusal. The test moves
// one clock for the issuer and both bounds: one answer fits, but a retry runs out of time.
func TestDomainMembershipEndsTheSignInASlowTokenEndpointRefusesAfterARestart(t *testing.T) {
	if slowAnswer >= oidc.TokenTimeout || slowAnswer >= refreshTimeout || 2*slowAnswer <= refreshTimeout {
		t.Fatalf("slowAnswer is %s, refreshTimeout %s and oidc.TokenTimeout %s: this row needs one answer under both bounds and two answers over refreshTimeout", slowAnswer, refreshTimeout, oidc.TokenTimeout)
	}
	rig := newDomainMembershipRig(t)
	start := rig.now
	fake := clocktest.New(start)
	rig.membership.SignIn = oidc.NewCodeFlowOn(rig.issuer.URL(), "dispatch-client", "dispatch-secret", memberDomain, fake)
	rig.membership.Clock = fake
	rig.issuer.RevokeGrants()
	rig.issuer.DelayTokenOn(fake, slowAnswer)
	t.Cleanup(func() {
		// Release any held request before the issuer closes, even if an arm never appeared.
		fake.Advance(2 * slowAnswer)
	})
	rig.now = rig.now.Add(2 * time.Hour)
	before := len(rig.issuer.TokenRequests())
	result := make(chan error, 1)
	go func() { result <- rig.membership.Confirm(t.Context(), memberEmail) }()
	fake.AwaitArmedAt(t, "the membership refresh bound", start.Add(refreshTimeout))
	fake.AwaitArmedAt(t, "the token request bound", start.Add(oidc.TokenTimeout))
	fake.AwaitArmedAt(t, "the issuer's answer", start.Add(slowAnswer))
	fake.Advance(slowAnswer)

	requests := testwait.Until(t, "Confirm to return or a second token request to arrive", func() ([]string, bool) {
		got := rig.issuer.TokenRequests()[before:]
		return got, len(result) != 0 || len(got) > 1
	})
	if len(requests) > 1 {
		// Reach the refresh bound without releasing the second answer. The retry must time out.
		fake.Advance(refreshTimeout - slowAnswer)
	}
	if err := testwait.Receive(t, "Confirm's result", result); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("Confirm: err = %v (token requests %q), want ErrNoIdentity", err, rig.issuer.TokenRequests()[before:])
	}
	if got := rig.issuer.TokenRequests()[before:]; !slices.Equal(got, []string{"client_secret_basic"}) {
		t.Fatalf("the refused refresh's token requests = %q, want one, by HTTP Basic", got)
	}
	assertSessionEnded(t, rig)
}

// A row whose refresh token no domain sign-in recorded holds no subject to compare: the domain rule
// ends its sessions at the confirmation without asking Google, rather than refreshing with a token
// whose account it cannot check.
func TestDomainMembershipEndsTheSessionOfARowWithNoSubject(t *testing.T) {
	rig := newDomainMembershipRig(t)
	membership, _ := rig.people.get(memberEmail)
	if err := rig.people.End(context.Background(), memberEmail); err != nil {
		t.Fatal(err)
	}
	rig.people.mu.Lock()
	rig.people.people[memberEmail] = testPerson{RefreshToken: membership.RefreshToken, ConfirmedAt: membership.ConfirmedAt}
	rig.people.mu.Unlock()
	rig.now = rig.now.Add(2 * time.Hour)
	refreshes := rig.issuer.Refreshes()
	if err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("Confirm of a row with no subject: err = %v, want ErrNoIdentity", err)
	}
	if got := rig.issuer.Refreshes(); got != refreshes {
		t.Fatalf("Confirm of a row with no subject refreshed at the issuer (%d refreshes, want %d)", got, refreshes)
	}
	assertSessionEnded(t, rig)
}

func TestMembershipConfirmedWithinTheHourAsksTheIssuerNothing(t *testing.T) {
	rig := newMembershipRig(t)
	rig.now = rig.now.Add(59 * time.Minute)
	if err := rig.membership.Confirm(context.Background(), memberEmail); err != nil {
		t.Fatalf("Confirm within the hour: %v", err)
	}
	if refreshes := rig.issuer.Refreshes(); refreshes != 0 {
		t.Fatalf("refreshes within the hour = %d, want 0", refreshes)
	}
}

// Membership is renewed at least hourly: once the last confirmation is an hour old, the next
// request refreshes with the stored refresh token and records the new confirmation.
func TestMembershipRefreshesOnceTheConfirmationIsAnHourOld(t *testing.T) {
	rig := newMembershipRig(t)
	rig.now = rig.now.Add(time.Hour)
	if err := rig.membership.Confirm(context.Background(), memberEmail); err != nil {
		t.Fatalf("Confirm after an hour: %v", err)
	}
	if refreshes := rig.issuer.Refreshes(); refreshes != 1 {
		t.Fatalf("refreshes after an hour = %d, want 1", refreshes)
	}
	membership, _ := rig.people.get(memberEmail)
	if !membership.ConfirmedAt.Equal(rig.now) || membership.RefreshToken == "" {
		t.Fatalf("membership after the refresh = %#v, want confirmed at %s with its refresh token", membership, rig.now)
	}
	if generation := rig.sessions.generation(memberEmail); generation != 0 {
		t.Fatalf("a successful refresh moved the session generation to %d", generation)
	}
	if err := rig.membership.Confirm(context.Background(), memberEmail); err != nil || rig.issuer.Refreshes() != 1 {
		t.Fatalf("Confirm right after the refresh: err=%v refreshes=%d, want nil and still 1", err, rig.issuer.Refreshes())
	}
}

func TestMembershipEndsTheSessionWhenTheRefreshFails(t *testing.T) {
	rig := newMembershipRig(t)
	rig.issuer.RevokeGrants()
	rig.now = rig.now.Add(2 * time.Hour)
	if err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("Confirm with a revoked refresh token: err = %v, want ErrNoIdentity", err)
	}
	assertSessionEnded(t, rig)
}

// A refresh the issuer cannot answer now (an outage, a 5xx, a 429, the client refused, a broken
// connection) ends nothing: Confirm refuses the request with ErrSignInUnavailable, the issuer's
// oidc.ErrIssuerUnavailable kept in its chain, which every caller answers 503, and leaves the
// session generation, the refresh token and the lapsed confirmation as they were, so the first
// request after the issuer answers again refreshes and is served. Only the issuer's invalid_grant
// ends the sign-in.
func TestMembershipKeepsTheSignInWhenTheIssuerCannotAnswerTheRefresh(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(issuer *oidctest.Issuer)
	}{
		{"503", func(issuer *oidctest.Issuer) { issuer.FailToken(http.StatusServiceUnavailable, "") }},
		{"500", func(issuer *oidctest.Issuer) { issuer.FailToken(http.StatusInternalServerError, "") }},
		{"429", func(issuer *oidctest.Issuer) { issuer.FailToken(http.StatusTooManyRequests, "") }},
		{"401 invalid_client", func(issuer *oidctest.Issuer) { issuer.FailToken(http.StatusUnauthorized, "invalid_client") }},
		{"a broken connection", func(issuer *oidctest.Issuer) { issuer.DropToken() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newMembershipRig(t)
			signedIn, _ := rig.people.get(memberEmail)
			tc.fail(rig.issuer)
			rig.now = rig.now.Add(2 * time.Hour)
			for range 2 {
				if err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrSignInUnavailable) || !errors.Is(err, oidc.ErrIssuerUnavailable) || errors.Is(err, ErrNoIdentity) {
					t.Fatalf("Confirm while the issuer answers %s: err = %v, want ErrSignInUnavailable carrying oidc.ErrIssuerUnavailable and not ErrNoIdentity", tc.name, err)
				}
			}
			if generation := rig.sessions.generation(memberEmail); generation != 0 {
				t.Fatalf("session generation after the failed refresh = %d, want 0 (no cookie revoked)", generation)
			}
			if kept, _ := rig.people.get(memberEmail); kept.RefreshToken != signedIn.RefreshToken || !kept.ConfirmedAt.Equal(signedIn.ConfirmedAt) {
				t.Fatalf("membership after the failed refresh = %#v, want the sign-in's %#v unchanged", kept, signedIn)
			}
			if _, err := rig.cookieIdentity().Login(cookieRequest(t, memberEmail, 0)); !errors.Is(err, ErrSignInUnavailable) {
				t.Fatalf("Login while the issuer answers %s: err = %v, want ErrSignInUnavailable", tc.name, err)
			}

			rig.issuer.FailToken(0, "")
			if err := rig.membership.Confirm(context.Background(), memberEmail); err != nil {
				t.Fatalf("Confirm once the issuer answers again: %v", err)
			}
			if membership, _ := rig.people.get(memberEmail); !membership.ConfirmedAt.Equal(rig.now) {
				t.Fatalf("membership after the issuer answered = %#v, want confirmed at %s", membership, rig.now)
			}
			if generation := rig.sessions.generation(memberEmail); generation != 0 {
				t.Fatalf("session generation after the issuer answered = %d, want 0", generation)
			}
		})
	}
	t.Run("400 invalid_grant", func(t *testing.T) {
		rig := newMembershipRig(t)
		rig.issuer.FailToken(http.StatusBadRequest, "invalid_grant")
		rig.now = rig.now.Add(2 * time.Hour)
		if err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
			t.Fatalf("Confirm when the issuer refuses the refresh token: err = %v, want ErrNoIdentity", err)
		}
		assertSessionEnded(t, rig)
	})
}

func TestMembershipEndsTheSessionWhenThePersonLeavesTheGroup(t *testing.T) {
	rig := newMembershipRig(t)
	rig.issuer.UpdateGrants(func(claims map[string]any) { claims["cognito:groups"] = []string{"other-group"} })
	rig.now = rig.now.Add(2 * time.Hour)
	if err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("Confirm after leaving the group: err = %v, want ErrNoIdentity", err)
	}
	assertSessionEnded(t, rig)
}

// A refreshed ID token naming another person is not this person's membership, whatever its groups.
func TestMembershipEndsTheSessionWhenTheRefreshNamesSomeoneElse(t *testing.T) {
	rig := newMembershipRig(t)
	rig.issuer.UpdateGrants(func(claims map[string]any) { claims["cognito:username"] = "ExampleIdP_other@d.example" })
	rig.now = rig.now.Add(2 * time.Hour)
	if err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("Confirm with a refresh naming someone else: err = %v, want ErrNoIdentity", err)
	}
	assertSessionEnded(t, rig)
}

// A person Dispatch knows but holds no refresh token for (recorded by the people migration, or
// whose session already ended) has no membership to confirm.
func TestMembershipWithoutARefreshTokenIsNoIdentity(t *testing.T) {
	rig := newMembershipRig(t)
	if err := rig.people.Record(context.Background(), "migrated@d.example"); err != nil {
		t.Fatalf("record: %v", err)
	}
	for _, email := range []string{"migrated@d.example", "never-seen@d.example"} {
		if err := rig.membership.Confirm(context.Background(), email); !errors.Is(err, ErrNoIdentity) {
			t.Errorf("Confirm %s: err = %v, want ErrNoIdentity", email, err)
		}
	}
	if refreshes := rig.issuer.Refreshes(); refreshes != 0 {
		t.Fatalf("refreshes with no refresh token = %d, want 0", refreshes)
	}
}

// The refresh belongs to the person, not to the request that noticed it was due: a browser that
// hangs up mid-refresh neither cancels it nor ends the session.
func TestMembershipRefreshOutlivesTheRequestThatStartedIt(t *testing.T) {
	rig := newMembershipRig(t)
	rig.now = rig.now.Add(2 * time.Hour)
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if err := rig.membership.Confirm(ended, memberEmail); err != nil {
		t.Fatalf("Confirm on an ended request: %v", err)
	}
	if generation := rig.sessions.generation(memberEmail); generation != 0 {
		t.Fatalf("an ended request ended the session (generation %d)", generation)
	}
}

// A page load sends many requests at once; one refresh answers them all, so a pool that rotates
// refresh tokens is never handed the same one twice. Login's requests, which confirm the membership
// they read with the session, share the refresh with Confirm's, which read it themselves.
func TestMembershipRefreshesOnceForConcurrentRequests(t *testing.T) {
	rig := newMembershipRig(t)
	rig.now = rig.now.Add(2 * time.Hour)
	login := rig.cookieIdentity()
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for request := range 16 {
		if request%2 == 0 {
			wg.Go(func() { errs <- rig.membership.Confirm(context.Background(), memberEmail) })
			continue
		}
		cookie := cookieRequest(t, memberEmail, 0)
		wg.Go(func() {
			_, err := login.Login(cookie)
			errs <- err
		})
	}
	testwait.Returns(t, "all concurrent Confirm and Login calls to return", wg.Wait)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Confirm or Login: %v", err)
		}
	}
	if refreshes := rig.issuer.Refreshes(); refreshes != 1 {
		t.Fatalf("refreshes for 16 concurrent requests = %d, want 1", refreshes)
	}
}

func assertSessionEnded(t *testing.T, rig *membershipRig) {
	t.Helper()
	if generation := rig.sessions.generation(memberEmail); generation != 1 {
		t.Fatalf("session generation after the membership ended = %d, want 1 (every cookie revoked)", generation)
	}
	membership, found := rig.people.get(memberEmail)
	if !found || membership.RefreshToken != "" || !membership.ConfirmedAt.IsZero() {
		t.Fatalf("person after the membership ended = %#v (found %t), want kept with no refresh token or confirmation", membership, found)
	}
	refreshes := rig.issuer.Refreshes()
	if err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("Confirm after the membership ended: err = %v, want ErrNoIdentity", err)
	}
	if rig.issuer.Refreshes() != refreshes {
		t.Fatal("an ended membership asked the issuer again")
	}
}

// refresherFunc is a Refresher a test writes inline.
type refresherFunc func(ctx context.Context, refreshToken string) (oidc.Session, error)

func (f refresherFunc) Refresh(ctx context.Context, refreshToken string) (oidc.Session, error) {
	return f(ctx, refreshToken)
}

// The old account's refresh, started by a request carrying the old account's cookie, is in flight
// when the address's new account signs in and is given its cookie, and then the refresh fails: the
// failure belongs to the old account, so it ends nothing of the new one's. The new account's cookie
// still signs in, its row keeps its refresh token, and the generation stays where the new sign-in
// moved it, which refuses the old cookie.
func TestDomainMembershipWhoseRefreshFailsAfterAnotherAccountSignedInLeavesThatAccount(t *testing.T) {
	rig := newDomainMembershipRig(t)
	rig.now = rig.now.Add(2 * time.Hour)
	var newGeneration int64
	rig.membership.SignIn = refresherFunc(func(ctx context.Context, _ string) (oidc.Session, error) {
		if err := rig.people.SignInSubject(ctx, memberEmail, "google-subject-B", "refresh-B", ""); err != nil {
			t.Errorf("the new account's sign-in: %v", err)
		}
		generation, err := rig.sessions.EnsureSession(ctx, memberEmail)
		if err != nil {
			t.Errorf("the new account's session: %v", err)
		}
		newGeneration = generation
		return oidc.Session{}, fmt.Errorf(`oidc: refresh: %w: oauth2: "invalid_grant"`, oidc.ErrGrantRefused)
	})
	if err := rig.login(t, 0); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("the old account's request whose refresh failed: err = %v, want ErrNoIdentity", err)
	}
	if err := rig.login(t, newGeneration); err != nil {
		t.Fatalf("the new account's cookie: %v, want %s still signed in", err, memberEmail)
	}
	if membership, _ := rig.people.get(memberEmail); membership.Subject != "google-subject-B" || membership.RefreshToken != "refresh-B" {
		t.Fatalf("the row after the old account's failure: %#v, want google-subject-B with refresh-B", membership)
	}
	if generation := rig.sessions.generation(memberEmail); generation != 1 || newGeneration != 1 {
		t.Fatalf("session generation after the old account's failure = %d (the new sign-in's %d), want 1: the new sign-in's move alone", generation, newGeneration)
	}
	if err := rig.login(t, 0); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("the old account's cookie after the new sign-in: err = %v, want ErrNoIdentity", err)
	}
}
