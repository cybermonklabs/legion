package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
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
	cacheClock *clocktest.Fake
}

func newMembershipRig(t *testing.T) *membershipRig {
	t.Helper()
	return newMembershipRigFor(t, GroupRule{Group: memberGroup}, "", memberClaims(memberGroup), "")
}

const memberDomain = "d.example"

func googleMemberClaims() map[string]any {
	return map[string]any{
		"sub":            "google-subject",
		"email":          "A.B+C@d.example",
		"email_verified": true,
		"hd":             memberDomain,
	}
}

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
	rig.people.now = func() time.Time { return rig.now }
	if err := rule.WriteSignIn(context.Background(), rig.people, memberEmail, subject, session.RefreshToken, session.Claims.Name); err != nil {
		t.Fatalf("record sign-in: %v", err)
	}
	rig.cacheClock = clocktest.New(rig.now)
	rig.membership = &Membership{
		People:   rig.people,
		Sessions: rig.sessions,
		SignIn:   flow,
		Rule:     rule,
		Clock:    clocktest.TimeoutsAtGiveUp(t, clock.Real()),
		Cache:    NewCache(rig.cacheClock),
	}
	return rig
}

func (rig *membershipRig) cookieIdentity() CookieIdentity {
	return CookieIdentity{SigningKey: testSigningKey, Sessions: rig.sessions, Membership: rig.membership, Cache: rig.membership.Cache}
}

func (rig *membershipRig) login(t *testing.T, generation int64) error {
	t.Helper()
	rig.cacheClock.Set(rig.now)
	email, err := rig.cookieIdentity().Login(cookieRequest(t, memberEmail, generation))
	if err == nil && email != memberEmail {
		t.Fatalf("Login named %q, want %s", email, memberEmail)
	}
	return err
}

func TestCookieIdentityPreservesRefreshTransitions(t *testing.T) {
	t.Parallel()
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

func TestDomainMembershipKeepsAMemberOfTheDomain(t *testing.T) {
	rig := newDomainMembershipRig(t)
	rig.now = rig.now.Add(time.Hour)
	if _, err := rig.membership.Confirm(context.Background(), memberEmail); err != nil {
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
			if _, err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
				t.Fatalf("Confirm: err = %v, want ErrNoIdentity", err)
			}
			assertSessionEnded(t, rig)
		})
	}
	t.Run("a refresh Google refuses", func(t *testing.T) {
		rig := newDomainMembershipRig(t)
		rig.issuer.RevokeGrants()
		rig.now = rig.now.Add(2 * time.Hour)
		if _, err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
			t.Fatalf("Confirm: err = %v, want ErrNoIdentity", err)
		}
		assertSessionEnded(t, rig)
	})
}

const slowAnswer = 7600 * time.Millisecond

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
		fake.Advance(2 * slowAnswer)
	})
	rig.now = rig.now.Add(2 * time.Hour)
	before := len(rig.issuer.TokenRequests())
	result := make(chan error, 1)
	go func() {
		_, err := rig.membership.Confirm(t.Context(), memberEmail)
		result <- err
	}()
	fake.AwaitArmedAt(t, "the membership refresh bound", start.Add(refreshTimeout))
	fake.AwaitArmedAt(t, "the token request bound", start.Add(oidc.TokenTimeout))
	fake.AwaitArmedAt(t, "the issuer's answer", start.Add(slowAnswer))
	fake.Advance(slowAnswer)

	requests := testwait.Until(t, "Confirm to return or a second token request to arrive", func() ([]string, bool) {
		got := rig.issuer.TokenRequests()[before:]
		return got, len(result) != 0 || len(got) > 1
	})
	if len(requests) > 1 {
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
	if _, err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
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
	if _, err := rig.membership.Confirm(context.Background(), memberEmail); err != nil {
		t.Fatalf("Confirm within the hour: %v", err)
	}
	if refreshes := rig.issuer.Refreshes(); refreshes != 0 {
		t.Fatalf("refreshes within the hour = %d, want 0", refreshes)
	}
}

func TestMembershipRefreshesOnceTheConfirmationIsAnHourOld(t *testing.T) {
	rig := newMembershipRig(t)
	rig.now = rig.now.Add(time.Hour)
	if _, err := rig.membership.Confirm(context.Background(), memberEmail); err != nil {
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
	if _, err := rig.membership.Confirm(context.Background(), memberEmail); err != nil || rig.issuer.Refreshes() != 1 {
		t.Fatalf("Confirm right after the refresh: err=%v refreshes=%d, want nil and still 1", err, rig.issuer.Refreshes())
	}
}

func TestMembershipEndsTheSessionWhenTheRefreshFails(t *testing.T) {
	rig := newMembershipRig(t)
	rig.issuer.RevokeGrants()
	rig.now = rig.now.Add(2 * time.Hour)
	if _, err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("Confirm with a revoked refresh token: err = %v, want ErrNoIdentity", err)
	}
	assertSessionEnded(t, rig)
}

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
				if _, err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrSignInUnavailable) || !errors.Is(err, oidc.ErrIssuerUnavailable) || errors.Is(err, ErrNoIdentity) {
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
			if _, err := rig.membership.Confirm(context.Background(), memberEmail); err != nil {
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
		if _, err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
			t.Fatalf("Confirm when the issuer refuses the refresh token: err = %v, want ErrNoIdentity", err)
		}
		assertSessionEnded(t, rig)
	})
}

// A lapsed membership the issuer cannot confirm, here because it answered 502, is refused
// ErrSignInUnavailable with one WARN line that names the failure in redact.Class's fixed words,
// never the error's own text, and that carries no address of the person.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestALapsedMembershipTheIssuerCannotConfirmLogsItsCauseAndNoEmail(t *testing.T) {
	rig := newMembershipRig(t)
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	rig.issuer.FailToken(http.StatusBadGateway, "")
	rig.now = rig.now.Add(2 * time.Hour)
	if _, err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrSignInUnavailable) {
		t.Fatalf("Confirm while the issuer answers 502: err = %v, want ErrSignInUnavailable", err)
	}
	var warnings []string
	for _, line := range strings.Split(logged.String(), "\n") {
		if strings.Contains(line, " level=WARN ") {
			warnings = append(warnings, line)
		}
	}
	if len(warnings) != 1 {
		t.Fatalf("Confirm wrote %d WARN lines, want one naming the cause:\n%s", len(warnings), logged.String())
	}
	for _, want := range []string{`msg="dispatch: the sign-in issuer could not confirm a lapsed membership`, `error="the server answered HTTP 502"`} {
		if !strings.Contains(warnings[0], want) {
			t.Errorf("its WARN line does not hold %s: %s", want, warnings[0])
		}
	}
	if strings.Contains(logged.String(), memberEmail) {
		t.Errorf("a line carries the person's address %s:\n%s", memberEmail, logged.String())
	}
}

func TestMembershipEndsTheSessionWhenThePersonLeavesTheGroup(t *testing.T) {
	rig := newMembershipRig(t)
	rig.issuer.UpdateGrants(func(claims map[string]any) { claims["cognito:groups"] = []string{"other-group"} })
	rig.now = rig.now.Add(2 * time.Hour)
	if _, err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("Confirm after leaving the group: err = %v, want ErrNoIdentity", err)
	}
	assertSessionEnded(t, rig)
}

func TestMembershipEndsTheSessionWhenTheRefreshNamesSomeoneElse(t *testing.T) {
	rig := newMembershipRig(t)
	rig.issuer.UpdateGrants(func(claims map[string]any) { claims["cognito:username"] = "ExampleIdP_other@d.example" })
	rig.now = rig.now.Add(2 * time.Hour)
	if _, err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("Confirm with a refresh naming someone else: err = %v, want ErrNoIdentity", err)
	}
	assertSessionEnded(t, rig)
}

func TestMembershipWithoutARefreshTokenIsNoIdentity(t *testing.T) {
	rig := newMembershipRig(t)
	if err := rig.people.Record(context.Background(), "migrated@d.example"); err != nil {
		t.Fatalf("record: %v", err)
	}
	for _, email := range []string{"migrated@d.example", "never-seen@d.example"} {
		if _, err := rig.membership.Confirm(context.Background(), email); !errors.Is(err, ErrNoIdentity) {
			t.Errorf("Confirm %s: err = %v, want ErrNoIdentity", email, err)
		}
	}
	if refreshes := rig.issuer.Refreshes(); refreshes != 0 {
		t.Fatalf("refreshes with no refresh token = %d, want 0", refreshes)
	}
}

func TestMembershipRefreshOutlivesTheRequestThatStartedIt(t *testing.T) {
	rig := newMembershipRig(t)
	rig.now = rig.now.Add(2 * time.Hour)
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := rig.membership.Confirm(ended, memberEmail); err != nil {
		t.Fatalf("Confirm on an ended request: %v", err)
	}
	if generation := rig.sessions.generation(memberEmail); generation != 0 {
		t.Fatalf("an ended request ended the session (generation %d)", generation)
	}
}

func TestMembershipRefreshesOnceForConcurrentRequests(t *testing.T) {
	rig := newMembershipRig(t)
	rig.now = rig.now.Add(2 * time.Hour)
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for range 16 {
		wg.Go(func() {
			_, err := rig.membership.Confirm(context.Background(), memberEmail)
			errs <- err
		})
	}
	testwait.Returns(t, "all concurrent Confirm calls to return", wg.Wait)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Confirm: %v", err)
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
	if _, err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("Confirm after the membership ended: err = %v, want ErrNoIdentity", err)
	}
	if rig.issuer.Refreshes() != refreshes {
		t.Fatal("an ended membership asked the issuer again")
	}
}

type refresherFunc func(ctx context.Context, refreshToken string) (oidc.Session, error)

func (f refresherFunc) Refresh(ctx context.Context, refreshToken string) (oidc.Session, error) {
	return f(ctx, refreshToken)
}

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
	if _, err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("the old account's failed confirmation: err = %v, want ErrNoIdentity", err)
	}
	login := rig.cookieIdentity()
	if email, err := login.Login(cookieRequest(t, memberEmail, newGeneration)); err != nil || email != memberEmail {
		t.Fatalf("the new account's cookie: login %q, %v; want %s still signed in", email, err, memberEmail)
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
