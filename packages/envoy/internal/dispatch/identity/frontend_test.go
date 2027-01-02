package identity

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const testPersonEmail = "tester@d.example"

func testPersonClaims() map[string]any {
	claims := memberClaims(memberGroup)
	claims["sub"] = "test-person-subject"
	claims["cognito:username"] = "ExampleIdP_" + testPersonEmail
	return claims
}

type frontendRig struct {
	sessions  *testSessionStore
	people    *testPeopleStore
	primary   *frontendSide
	secondary *frontendSide
	now       time.Time
}

type frontendSide struct {
	issuer   *oidctest.Issuer
	flow     *oidc.CodeFlow
	rule     SignInRule
	frontend auth.SignInFrontend
	identity CookieIdentity
}

// newFrontendRig is one database of two sign-in frontends: the primary, which signs people in with
// Google for a Workspace domain, and a secondary one, which signs test persons in through an issuer
// of its own. Both fake issuers issue fake refresh tokens, and count each refresh and revocation
// they are sent.
func newFrontendRig(t *testing.T) *frontendRig {
	t.Helper()
	sessions := &testSessionStore{generations: map[string]int64{}}
	rig := &frontendRig{sessions: sessions, people: newTestPeopleStore(sessions), now: time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)}
	rig.people.now = func() time.Time { return rig.now }
	rig.primary = rig.side(t, DomainRule{Domain: memberDomain}, memberDomain, false)
	rig.secondary = rig.side(t, GroupRule{Group: memberGroup}, "", true)
	return rig
}

func (rig *frontendRig) side(t *testing.T, rule SignInRule, hostedDomain string, secondary bool) *frontendSide {
	t.Helper()
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), "dispatch-client", "dispatch-secret", memberRedirect)
	flow := oidc.NewCodeFlow(issuer.URL(), "dispatch-client", "dispatch-secret", hostedDomain, oidc.WithWaitArm(testwait.BoundArm(t)))
	var frontend auth.SignInFrontend
	if secondary {
		frontend = auth.SecondaryFrontend(oidc.CanonicalIssuer(issuer.URL()))
	}
	membership := &Membership{People: rig.people, SignIn: flow, Rule: rule, Frontend: frontend, Clock: clocktest.TimeoutsAtGiveUp(t, clock.Real())}
	return &frontendSide{issuer: issuer, flow: flow, rule: rule, frontend: frontend,
		identity: CookieIdentity{SigningKey: testSigningKey, Frontend: frontend, Sessions: rig.sessions, Membership: membership}}
}

// signIn signs a person in at the side as its callback does: a code flow at its issuer, the
// sign-in its rule writes, the session generation, and the session cookie the side issues.
func (rig *frontendRig) signIn(t *testing.T, side *frontendSide, claims map[string]any) (string, *http.Request) {
	t.Helper()
	ctx := context.Background()
	side.issuer.SignInAs(claims)
	authURL, err := side.flow.AuthURL(ctx, memberRedirect, "state", "nonce")
	if err != nil {
		t.Fatalf("AuthURL: %v", err)
	}
	code, _ := side.issuer.Authorize(t, authURL)
	session, err := side.flow.Exchange(ctx, memberRedirect, code, "nonce")
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	email, err := side.rule.Person(session.Claims)
	if err != nil {
		t.Fatalf("Person: %v", err)
	}
	rig.people.writeAs(side.frontend.Issuer())
	if err := side.rule.WriteSignIn(ctx, rig.people, email, side.rule.Subject(session.Claims), session.RefreshToken, session.Claims.Name); err != nil {
		t.Fatalf("record the sign-in: %v", err)
	}
	generation, err := rig.sessions.EnsureSession(ctx, email)
	if err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}
	return email, requestWithSessionCookie(t, side.frontend.IssueSessionCookie(email, generation, testSigningKey, true))
}

func requestWithSessionCookie(t *testing.T, setCookie string) *http.Request {
	t.Helper()
	cookie, err := http.ParseSetCookie(setCookie)
	if err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.AddCookie(cookie)
	return request
}

func (s *testPeopleStore) writeAs(issuer string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.issuer = issuer
}

// assertNoIssuerCall fails the test if either frontend's issuer was sent a refresh token to
// refresh or to revoke.
func (rig *frontendRig) assertNoIssuerCall(t *testing.T) {
	t.Helper()
	for name, side := range map[string]*frontendSide{"primary": rig.primary, "secondary": rig.secondary} {
		if refreshes, revocations := side.issuer.Refreshes(), side.issuer.RevocationRequests(); refreshes != 0 || len(revocations) != 0 {
			t.Errorf("the %s frontend's issuer was sent %d refreshes and %d revocations, want none", name, refreshes, len(revocations))
		}
	}
}

// assertSignInStands fails the test if the sign-in of email no longer holds what it held when the
// test took want, or its session generation moved.
func (rig *frontendRig) assertSignInStands(t *testing.T, email string, want testPerson, generation int64) {
	t.Helper()
	if got, _ := rig.people.get(email); got != want {
		t.Errorf("the sign-in of %s is now %+v, want it untouched: %+v", email, got, want)
	}
	if got := rig.sessions.generation(email); got != generation {
		t.Errorf("the session generation of %s moved to %d, want %d: the refusal ended the other frontend's sign-in", email, got, generation)
	}
}

func TestAPrimaryCookieIsRefusedAtTheSecondaryFrontendBeforeAnyIssuerCall(t *testing.T) {
	rig := newFrontendRig(t)
	email, primaryCookie := rig.signIn(t, rig.primary, googleMemberClaims())
	stored, _ := rig.people.get(email)
	rig.now = rig.now.Add(2 * time.Hour)
	if _, err := rig.secondary.identity.Login(primaryCookie); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("the secondary frontend's Login of the primary's cookie = %v, want ErrNoIdentity", err)
	}
	if calls := rig.sessions.currentGenerationCalls; calls != 0 {
		t.Errorf("the secondary frontend read the session generation %d time(s) for the primary's cookie, want the refusal first", calls)
	}
	rig.assertNoIssuerCall(t)
	rig.assertSignInStands(t, email, stored, 0)
}

func TestASecondaryCookieIsRefusedAtThePrimaryFrontendBeforeAnyIssuerCall(t *testing.T) {
	rig := newFrontendRig(t)
	email, secondaryCookie := rig.signIn(t, rig.secondary, testPersonClaims())
	stored, _ := rig.people.get(email)
	rig.now = rig.now.Add(2 * time.Hour)
	if _, err := rig.primary.identity.Login(secondaryCookie); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("the primary frontend's Login of the secondary's cookie = %v, want ErrNoIdentity", err)
	}
	if calls := rig.sessions.currentGenerationCalls; calls != 0 {
		t.Errorf("the primary frontend read the session generation %d time(s) for the secondary's cookie, want the refusal first", calls)
	}
	rig.assertNoIssuerCall(t)
	rig.assertSignInStands(t, email, stored, 0)
}

// A person who signed in at both frontends holds one sign-in, the last one's. A cookie of the
// frontend that did not record it passes the cookie check there, and its membership check refuses
// the recorded sign-in before it sends the recorded refresh token anywhere.
func TestNeitherFrontendRefreshesOrEndsASignInTheOtherRecorded(t *testing.T) {
	for name, order := range map[string]func(*frontendRig) (recorder, other *frontendSide, recorderClaims, otherClaims map[string]any){
		"the primary recorded it": func(rig *frontendRig) (*frontendSide, *frontendSide, map[string]any, map[string]any) {
			return rig.primary, rig.secondary, googleMemberClaims(), memberClaims(memberGroup)
		},
		"the secondary recorded it": func(rig *frontendRig) (*frontendSide, *frontendSide, map[string]any, map[string]any) {
			return rig.secondary, rig.primary, memberClaims(memberGroup), googleMemberClaims()
		},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newFrontendRig(t)
			recorder, other, recorderClaims, otherClaims := order(rig)
			_, otherCookie := rig.signIn(t, other, otherClaims)
			email, _ := rig.signIn(t, recorder, recorderClaims)
			other.issuer.RevokeGrants()
			recorder.issuer.RevokeGrants()
			stored, _ := rig.people.get(email)
			generation := rig.sessions.generation(email)
			read := func(ctx context.Context, email string) (auth.PersonMembership, bool, error) {
				return rig.people.Membership(ctx, email)
			}
			if err := other.identity.Membership.ConfirmCurrent(context.Background(), email, read); !errors.Is(err, ErrNoIdentity) {
				t.Errorf("ConfirmCurrent of the other frontend's fresh sign-in = %v, want ErrNoIdentity", err)
			}
			if _, err := other.identity.Membership.Confirm(context.Background(), email); !errors.Is(err, ErrNoIdentity) {
				t.Errorf("Confirm of the other frontend's fresh sign-in = %v, want ErrNoIdentity", err)
			}
			rig.now = rig.now.Add(2 * time.Hour)
			if _, err := other.identity.Login(otherCookie); !errors.Is(err, ErrNoIdentity) {
				t.Errorf("Login of the other frontend's lapsed sign-in = %v, want ErrNoIdentity", err)
			}
			rig.assertNoIssuerCall(t)
			rig.assertSignInStands(t, email, stored, generation)
		})
	}
}

// A sign-in recorded before frontends recorded their issuer is unbound, as is its cookie: the
// primary frontend, the one frontend every deployment had before, issued both, and keeps using
// them, refreshing at its own issuer. The secondary frontend refuses both and calls no issuer.
func TestALegacySignInWorksOnThePrimaryFrontendOnly(t *testing.T) {
	rig := newFrontendRig(t)
	rig.primary.issuer.SignInAs(googleMemberClaims())
	authURL, err := rig.primary.flow.AuthURL(context.Background(), memberRedirect, "state", "nonce")
	if err != nil {
		t.Fatal(err)
	}
	code, _ := rig.primary.issuer.Authorize(t, authURL)
	session, err := rig.primary.flow.Exchange(context.Background(), memberRedirect, code, "nonce")
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.people.SignInSubject(context.Background(), memberEmail, "google-subject", session.RefreshToken, ""); err != nil {
		t.Fatal(err)
	}
	generation, _ := rig.sessions.EnsureSession(context.Background(), memberEmail)
	legacyCookie := requestWithSessionCookie(t, auth.IssueSessionCookie(memberEmail, generation, testSigningKey, true))
	stored, _ := rig.people.get(memberEmail)
	if stored.Issuer != "" {
		t.Fatalf("the legacy sign-in recorded issuer %q, want none", stored.Issuer)
	}
	rig.now = rig.now.Add(2 * time.Hour)

	if _, err := rig.secondary.identity.Login(legacyCookie); !errors.Is(err, ErrNoIdentity) {
		t.Errorf("the secondary frontend's Login of a legacy cookie = %v, want ErrNoIdentity", err)
	}
	if _, err := rig.secondary.identity.Membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
		t.Errorf("the secondary frontend's Confirm of a legacy sign-in = %v, want ErrNoIdentity", err)
	}
	rig.assertNoIssuerCall(t)
	rig.assertSignInStands(t, memberEmail, stored, generation)

	if login, err := rig.primary.identity.Login(legacyCookie); err != nil || login != memberEmail {
		t.Fatalf("the primary frontend's Login of a legacy cookie = %q, %v; want %s", login, err, memberEmail)
	}
	if refreshes := rig.primary.issuer.Refreshes(); refreshes != 1 {
		t.Errorf("the primary's issuer was sent %d refreshes for the lapsed legacy sign-in, want 1", refreshes)
	}
	if refreshes := rig.secondary.issuer.Refreshes(); refreshes != 0 {
		t.Errorf("the secondary's issuer was sent %d refreshes, want none", refreshes)
	}
}

// Each frontend refuses the other's cookie without ending anything: afterwards each cookie still
// works at the frontend that issued it, and refreshes only at that frontend's issuer.
func TestARefusalDoesNotEndTheOtherFrontendsSignIn(t *testing.T) {
	rig := newFrontendRig(t)
	member, primaryCookie := rig.signIn(t, rig.primary, googleMemberClaims())
	tester, secondaryCookie := rig.signIn(t, rig.secondary, testPersonClaims())
	rig.now = rig.now.Add(2 * time.Hour)
	if _, err := rig.secondary.identity.Login(primaryCookie); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("the secondary frontend's Login of the primary's cookie = %v, want ErrNoIdentity", err)
	}
	if _, err := rig.primary.identity.Login(secondaryCookie); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("the primary frontend's Login of the secondary's cookie = %v, want ErrNoIdentity", err)
	}
	rig.assertNoIssuerCall(t)
	if login, err := rig.primary.identity.Login(primaryCookie); err != nil || login != member {
		t.Errorf("the primary frontend's Login of its own cookie after the refusal = %q, %v; want %s", login, err, member)
	}
	if login, err := rig.secondary.identity.Login(secondaryCookie); err != nil || login != tester {
		t.Errorf("the secondary frontend's Login of its own cookie after the refusal = %q, %v; want %s", login, err, tester)
	}
	if primary, secondary := rig.primary.issuer.Refreshes(), rig.secondary.issuer.Refreshes(); primary != 1 || secondary != 1 {
		t.Errorf("refreshes at the primary's and secondary's issuers = %d, %d; want each lapsed sign-in refreshed once at its own issuer", primary, secondary)
	}
	for _, email := range []string{member, tester} {
		if got := rig.sessions.generation(email); got != 0 {
			t.Errorf("the session generation of %s moved to %d, want 0", email, got)
		}
	}
}

// The primary frontend, the only one of a deployment without a secondary, issues the session
// cookie every earlier release issued and reads, and names its person as before.
func TestThePrimaryFrontendKeepsItsCookieAndItsPerson(t *testing.T) {
	rig := newFrontendRig(t)
	email, cookie := rig.signIn(t, rig.primary, googleMemberClaims())
	value, err := cookie.Cookie("dsession")
	if err != nil {
		t.Fatal(err)
	}
	if parts := strings.Split(value.Value, "."); len(parts) != 5 || parts[0] != "2" {
		t.Errorf("the primary frontend's cookie %q has %d parts, format %q; want the 5 parts of format 2", value.Value, len(parts), parts[0])
	}
	if session, ok := auth.VerifySession(value.Value, testSigningKey); !ok || session.Issuer != "" || session.Login != email {
		t.Errorf("VerifySession of the primary frontend's cookie = %+v, %t; want %s bound to no issuer", session, ok, email)
	}
	if login, err := (CookieIdentity{SigningKey: testSigningKey, Sessions: rig.sessions, Membership: rig.primary.identity.Membership}).Login(cookie); err != nil || login != email {
		t.Errorf("a cookie identity with no frontend named = %q, %v; want %s", login, err, email)
	}
}
