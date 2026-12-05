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
	return newMembershipRigFor(t, GroupRule{Group: memberGroup}, newMembershipPeople(), "", memberClaims(memberGroup))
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
	return newMembershipRigFor(t, WorkspaceRule{Domain: memberDomain}, newMembershipPeople(), memberDomain, googleMemberClaims())
}

// newMembershipPeople is a people store over a session store in which memberEmail holds
// generation 0, for a rig to sign memberEmail in to.
func newMembershipPeople() *testPeopleStore {
	return newTestPeopleStore(&testSessionStore{generations: map[string]int64{memberEmail: 0}})
}

// newMembershipRigFor signs the person claims names in to people under rule, at rig.now, as the
// sign-in callback does (SignInRule.Person, .Subject and .WriteSignIn), and returns the membership
// that renews it; the rule must admit them.
func newMembershipRigFor(t *testing.T, rule SignInRule, people *testPeopleStore, hostedDomain string, claims map[string]any) *membershipRig {
	t.Helper()
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), "dispatch-client", "dispatch-secret", memberRedirect)
	flow := oidc.NewCodeFlow(issuer.URL(), "dispatch-client", "dispatch-secret", hostedDomain)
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
	rig := &membershipRig{
		issuer:   issuer,
		people:   people,
		sessions: people.sessions,
		now:      time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC),
	}
	// rig.now is the people store's clock, which stands in for the database's: it dates each
	// confirmation and measures its age. The refresh bound does not use this clock.
	rig.people.now = func() time.Time { return rig.now }
	admission, err := rule.Person(context.Background(), session.Claims)
	if err != nil || admission.Email != memberEmail {
		t.Fatalf("the rule admits %+v, %v; want %s", admission, err, memberEmail)
	}
	if err := rule.WriteSignIn(context.Background(), rig.people, admission, rule.Subject(session.Claims), session.RefreshToken); err != nil {
		t.Fatalf("record sign-in: %v", err)
	}
	rig.membership = &Membership{
		People:   rig.people,
		Sessions: rig.sessions,
		SignIn:   flow,
		Rule:     rule,
	}
	return rig
}

// invitingWorkspace is the Workspace of the invited rigs' domain rule, which memberEmail is no
// address of.
const invitingWorkspace = "example.com"

// outsideMemberClaims is a Google ID token's claims for memberEmail as a personal Google account
// (no hd) whose email Google verified.
func outsideMemberClaims() map[string]any {
	return map[string]any{
		"sub":            "outside-subject",
		"email":          "A.B+C@d.example",
		"email_verified": true,
	}
}

// newInvitedMembershipRig signs memberEmail in with Google, at rig.now, as a person outside
// invitingWorkspace whom an invitation admits: the domain rule over invitations, a stub in which an
// invitation stands and whose sign-in records the sign-in as an invited one, as access.Invitations
// does. It returns the rig and the invitations, which a test changes to withdraw the invitation or
// fail its read.
func newInvitedMembershipRig(t *testing.T) (*membershipRig, *stubInvitations) {
	t.Helper()
	people := newMembershipPeople()
	invitations := &stubInvitations{people: people, invited: true}
	rule, err := NewDomainRule(invitingWorkspace, nil, invitations)
	if err != nil {
		t.Fatalf("NewDomainRule: %v", err)
	}
	rig := newMembershipRigFor(t, rule, people, invitingWorkspace, outsideMemberClaims())
	if signedIn, _ := rig.people.get(memberEmail); !signedIn.InvitedSignIn || signedIn.Subject != "outside-subject" {
		t.Fatalf("the invited sign-in recorded %#v, want an invited sign-in of outside-subject", signedIn)
	}
	return rig, invitations
}

// The hourly check judges a sign-in by the rule the row records admitted it, never by the hd the
// refreshed token carries. A sign-in the Workspace's hd admitted is checked as on main: it is kept
// while the refresh carries the hd, and ended once it carries none, though an invitation stands,
// and the check reads no invitation either way. A sign-in an invitation admitted is kept while an
// invitation stands, whatever hd the refresh carries (none, the Workspace's, another's) and
// whether or not the email is still verified, with the confirmation the invitations' check wrote;
// once none stands it is ended, whatever hd the refresh carries, by the invitations' check alone:
// the session generation rises by one, not two.
func TestMembershipChecksASignInByTheRuleThatAdmittedIt(t *testing.T) {
	t.Run("a_workspace_sign_in", func(t *testing.T) {
		newRig := func(t *testing.T) (*membershipRig, *stubInvitations) {
			people := newMembershipPeople()
			invitations := &stubInvitations{people: people, invited: true}
			rule, err := NewDomainRule(memberDomain, nil, invitations)
			if err != nil {
				t.Fatalf("NewDomainRule: %v", err)
			}
			rig := newMembershipRigFor(t, rule, people, memberDomain, googleMemberClaims())
			if signedIn, _ := rig.people.get(memberEmail); signedIn.InvitedSignIn {
				t.Fatalf("the Workspace sign-in recorded %#v, want no invitation", signedIn)
			}
			return rig, invitations
		}
		t.Run("keeps_hd", func(t *testing.T) {
			rig, invitations := newRig(t)
			rig.now = rig.now.Add(2 * time.Hour)
			if err := rig.membership.Confirm(context.Background(), memberEmail); err != nil {
				t.Fatalf("Confirm: %v", err)
			}
			if membership, _ := rig.people.get(memberEmail); !membership.ConfirmedAt.Equal(rig.now) {
				t.Fatalf("membership after the refresh = %#v, want confirmed at %s", membership, rig.now)
			}
			if reads := invitations.readCount(); reads != 0 {
				t.Errorf("the check of a Workspace sign-in read the invitations %d times, want none", reads)
			}
		})
		t.Run("loses_hd_though_invited", func(t *testing.T) {
			rig, invitations := newRig(t)
			rig.issuer.UpdateGrants(func(claims map[string]any) { delete(claims, "hd") })
			rig.now = rig.now.Add(2 * time.Hour)
			if err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
				t.Fatalf("Confirm: err = %v, want ErrNoIdentity", err)
			}
			assertSessionEnded(t, rig)
			if reads := invitations.readCount(); reads != 0 {
				t.Errorf("the check of a Workspace sign-in read the invitations %d times, want none", reads)
			}
		})
	})

	refreshes := map[string]func(claims map[string]any){
		"no_hd":                 func(map[string]any) {},
		"the_workspaces_hd":     func(claims map[string]any) { claims["hd"] = invitingWorkspace },
		"another_workspaces_hd": func(claims map[string]any) { claims["hd"] = "partner.example" },
		"an_unverified_email":   func(claims map[string]any) { claims["email_verified"] = false },
		"the_workspaces_hd_and_an_unverified_email": func(claims map[string]any) { claims["hd"], claims["email_verified"] = invitingWorkspace, false },
	}
	for name, change := range refreshes {
		t.Run("an_invited_sign_in_kept/"+name, func(t *testing.T) {
			rig, invitations := newInvitedMembershipRig(t)
			signedIn, _ := rig.people.get(memberEmail)
			reads := invitations.readCount()
			rig.issuer.UpdateGrants(change)
			rig.now = rig.now.Add(2 * time.Hour)
			if err := rig.membership.Confirm(context.Background(), memberEmail); err != nil {
				t.Fatalf("Confirm with an invitation standing: %v", err)
			}
			membership, _ := rig.people.get(memberEmail)
			if !membership.ConfirmedAt.Equal(rig.now) || membership.RefreshToken != signedIn.RefreshToken {
				t.Fatalf("membership after the check = %#v, want confirmed at %s with the refresh token Google answered", membership, rig.now)
			}
			if generation := rig.sessions.generation(memberEmail); generation != 0 {
				t.Fatalf("a kept sign-in moved the session generation to %d", generation)
			}
			if got := invitations.readCount() - reads; got != 1 {
				t.Errorf("the check read the invitations %d times, want once", got)
			}
		})
	}
	for _, name := range []string{"no_hd", "the_workspaces_hd", "another_workspaces_hd"} {
		change := refreshes[name]
		t.Run("an_invited_sign_in_with_no_invitation/"+name, func(t *testing.T) {
			rig, invitations := newInvitedMembershipRig(t)
			invitations.answer(false, nil)
			rig.issuer.UpdateGrants(change)
			rig.now = rig.now.Add(2 * time.Hour)
			if err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
				t.Fatalf("Confirm with no invitation: err = %v, want ErrNoIdentity", err)
			}
			assertSessionEnded(t, rig)
		})
	}
}

// A read of the invitations that fails decides nothing: the check of an invited sign-in answers
// its error, which is neither ErrNoIdentity nor a refusal, so the request is not served as the
// person, and leaves the session generation, the refresh token and the lapsed confirmation as they
// were, at every request until the read answers again; the first request after that is served,
// on the confirmation the check then writes.
func TestMembershipKeepsTheSessionWhenTheInvitationsCannotBeRead(t *testing.T) {
	rig, invitations := newInvitedMembershipRig(t)
	signedIn, _ := rig.people.get(memberEmail)
	invitations.answer(true, errors.New("the database does not answer"))
	rig.now = rig.now.Add(2 * time.Hour)
	for range 2 {
		if err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrInvitationsUnreadable) || errors.Is(err, ErrNoIdentity) || errors.Is(err, ErrRefused) {
			t.Fatalf("Confirm while the invitations cannot be read: err = %v, want ErrInvitationsUnreadable, not ErrNoIdentity", err)
		}
	}
	login := CookieIdentity{SigningKey: testSigningKey, Sessions: rig.sessions, Membership: rig.membership}
	if email, err := login.Login(cookieRequest(t, memberEmail, 0)); !errors.Is(err, ErrInvitationsUnreadable) || email != "" {
		t.Fatalf("Login while the invitations cannot be read = %q, %v; want no person and ErrInvitationsUnreadable", email, err)
	}
	if generation := rig.sessions.generation(memberEmail); generation != 0 {
		t.Fatalf("session generation after the failed reads = %d, want 0", generation)
	}
	if kept, _ := rig.people.get(memberEmail); kept != signedIn {
		t.Fatalf("membership after the failed reads = %#v, want the sign-in's %#v unchanged", kept, signedIn)
	}

	invitations.answer(true, nil)
	if email, err := login.Login(cookieRequest(t, memberEmail, 0)); err != nil || email != memberEmail {
		t.Fatalf("Login once the read answers again = %q, %v; want %s", email, err, memberEmail)
	}
	if membership, _ := rig.people.get(memberEmail); !membership.ConfirmedAt.Equal(rig.now) {
		t.Fatalf("membership once the read answered = %#v, want confirmed at %s", membership, rig.now)
	}
	if generation := rig.sessions.generation(memberEmail); generation != 0 {
		t.Fatalf("session generation once the read answered = %d, want 0", generation)
	}
}

// The check of an invited sign-in needs Google's refresh to name the same Google account, as a
// Workspace sign-in's does (TestDomainMembershipEndsTheSessionWhenTheRefreshedAccountNoLongerQualifies):
// with an invitation standing, a refresh naming another account (another sub) or another email ends
// every session, before any invitation is read.
func TestInvitedMembershipEndsTheSessionWhenTheRefreshedAccountChanges(t *testing.T) {
	for name, change := range map[string]func(claims map[string]any){
		"another_google_account": func(claims map[string]any) { claims["sub"] = "another-outside-subject" },
		"another_email":          func(claims map[string]any) { claims["email"] = "someone-else@d.example" },
	} {
		t.Run(name, func(t *testing.T) {
			rig, invitations := newInvitedMembershipRig(t)
			reads := invitations.readCount()
			rig.issuer.UpdateGrants(change)
			rig.now = rig.now.Add(2 * time.Hour)
			if err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
				t.Fatalf("Confirm: err = %v, want ErrNoIdentity", err)
			}
			assertSessionEnded(t, rig)
			if got := invitations.readCount() - reads; got != 0 {
				t.Errorf("the check read the invitations %d times, want none: the account is checked first", got)
			}
		})
	}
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
			login := CookieIdentity{SigningKey: testSigningKey, Sessions: rig.sessions, Membership: rig.membership}
			if _, err := login.Login(cookieRequest(t, memberEmail, 0)); !errors.Is(err, ErrSignInUnavailable) {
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
// refresh tokens is never handed the same one twice.
func TestMembershipRefreshesOnceForConcurrentRequests(t *testing.T) {
	rig := newMembershipRig(t)
	rig.now = rig.now.Add(2 * time.Hour)
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for range 16 {
		wg.Go(func() { errs <- rig.membership.Confirm(context.Background(), memberEmail) })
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

// The old account's refresh is in flight when the address's new account signs in and is given its
// cookie, and then the refresh fails: the failure belongs to the old account, so it ends nothing of
// the new one's. The new account's cookie still signs in, and its row keeps its refresh token.
func TestDomainMembershipWhoseRefreshFailsAfterAnotherAccountSignedInLeavesThatAccount(t *testing.T) {
	rig := newDomainMembershipRig(t)
	rig.now = rig.now.Add(2 * time.Hour)
	var newGeneration int64
	rig.membership.SignIn = refresherFunc(func(ctx context.Context, _ string) (oidc.Session, error) {
		if err := rig.people.SignInSubject(ctx, memberEmail, "google-subject-B", "refresh-B"); err != nil {
			t.Errorf("the new account's sign-in: %v", err)
		}
		generation, err := rig.sessions.EnsureSession(ctx, memberEmail)
		if err != nil {
			t.Errorf("the new account's session: %v", err)
		}
		newGeneration = generation
		return oidc.Session{}, fmt.Errorf(`oidc: refresh: %w: oauth2: "invalid_grant"`, oidc.ErrGrantRefused)
	})
	if err := rig.membership.Confirm(context.Background(), memberEmail); !errors.Is(err, ErrNoIdentity) {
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
