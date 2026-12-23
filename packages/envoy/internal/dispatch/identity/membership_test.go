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

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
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

// Under the domain rule the hourly confirmation refreshes with Google and keeps the sessions of a
// verified account of the domain under the subject that signed in.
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

// Membership is renewed at least hourly: once the last confirmation is an hour old, the next
// request refreshes with the stored refresh token and records the new confirmation.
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
			login := CookieIdentity{SigningKey: testSigningKey, Sessions: rig.sessions, Membership: rig.membership}
			if _, err := login.Login(cookieRequest(t, memberEmail, 0)); !errors.Is(err, ErrSignInUnavailable) {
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
// never the error's own text, and that carries no address of the person: the request's
// access-log line already names its caller.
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

// A refreshed ID token naming another person is not this person's membership, whatever its groups.
func TestMembershipEndsTheSessionWhenTheRefreshNamesSomeoneElse(t *testing.T) {
	rig := newMembershipRig(t)
	rig.issuer.UpdateGrants(func(claims map[string]any) { claims["cognito:username"] = "ExampleIdP_other@d.example" })
	rig.now = rig.now.Add(2 * time.Hour)
	if _, err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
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
		if _, err := rig.membership.Confirm(context.Background(), email); !errors.Is(err, ErrNoIdentity) {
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
	if _, err := rig.membership.Confirm(ended, memberEmail); err != nil {
		t.Fatalf("Confirm on an ended request: %v", err)
	}
	if generation := rig.sessions.generation(memberEmail); generation != 0 {
		t.Fatalf("an ended request ended the session (generation %d)", generation)
	}
}

// A page load sends many requests at once; one refresh answers them all, so a pool that rotates
// refresh tokens is never handed the same one twice.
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

// refresherFunc is a Refresher a test writes inline.
type refresherFunc func(ctx context.Context, refreshToken string) (oidc.Session, error)

func (f refresherFunc) Refresh(ctx context.Context, refreshToken string) (oidc.Session, error) {
	return f(ctx, refreshToken)
}

// The old account's refresh is in flight when the address's new account signs in and is given its
// cookie, and then the refresh fails: the failure belongs to the old account, so it ends nothing of
// the new one's. The new account's cookie still signs in, and its row keeps its refresh token.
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
	login := CookieIdentity{SigningKey: testSigningKey, Sessions: rig.sessions, Membership: rig.membership}
	if email, err := login.Login(cookieRequest(t, memberEmail, newGeneration)); err != nil || email != memberEmail {
		t.Fatalf("the new account's cookie: login %q, %v; want %s still signed in", email, err, memberEmail)
	}
	if membership, _ := rig.people.get(memberEmail); membership.Subject != "google-subject-B" || membership.RefreshToken != "refresh-B" {
		t.Fatalf("the row after the old account's failure: %#v, want google-subject-B with refresh-B", membership)
	}
}
