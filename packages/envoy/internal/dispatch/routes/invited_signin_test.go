package routes

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The outside addresses the invited sign-in tests sign in as, none on the Workspace domain rigDomain.
const (
	invitedListed     = "guest@outside.example"
	invitedGrouped    = "crew.member@outside.example"
	invitedRegistered = "registered@outside.example"
	invitedStranger   = "stranger@outside.example"
)

// invitedSignInRig is a Dispatch router over a Postgres database signing people in through a fake
// issuer that mints Google's claims, under the Workspace domain rigDomain, with the people store
// production runs (peoplestore.PgPeopleStore), which reads invitations.
type invitedSignInRig struct {
	*signInRig
	database *store.Store
	// membership is the hourly check of the rig's sessions, whose Rule a test may replace.
	membership *identity.Membership
}

// newInvitedSignInRig builds the rig; available is the rule's InvitedSignIn
// (DISPATCH_SIGNIN_INVITED=on), off where the setting is unset. Row security is on, as an operator
// turns it on before the first write that limits a person.
func newInvitedSignInRig(t *testing.T, available bool) *invitedSignInRig {
	t.Helper()
	return newInvitedSignInRigWith(t, available, true)
}

// newInvitedSignInRigWith builds the rig with row security on or off (store.RequireRowSecurity). It
// turns the switch on before the server starts, so no transaction of the server is older than it.
func newInvitedSignInRigWith(t *testing.T, available, rowSecurity bool) *invitedSignInRig {
	t.Helper()
	database := storetest.Open(t)
	if rowSecurity {
		storetest.TurnRowSecurityOn(t, database)
	}
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), rigClientID, "dispatch-secret", "http://dispatch.test/auth/callback")
	flow := oidc.NewCodeFlow(issuer.URL(), rigClientID, "dispatch-secret", rigDomain, oidc.WithWaitArm(testwait.BoundArm(t)))
	people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	rule := identity.DomainRule{Domain: rigDomain, InvitedSignIn: available}
	membership := &identity.Membership{People: people, SignIn: flow, Rule: rule}
	options := AppContextOptions{
		SigningKey: testSigningKey,
		People:     people,
		Sessions:   sessions,
		Identity:   identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Membership: membership},
		SignIn:     flow,
		SignInRule: rule,
		Store:      database,
		Lifetime:   t.Context(),
	}
	ctx, err := BuildAppContext(withDocuments(t, options))
	if err != nil {
		t.Fatalf("build context: %v", err)
	}
	handler, background := New(ctx, api.Register, roles.All)
	cleanupRouterBackground(t, background)
	rig := &invitedSignInRig{signInRig: &signInRig{handler: handler, ctx: ctx, issuer: issuer}, database: database, membership: membership}
	rig.exec(t, "seed the access lists", `
		insert into projects (key, name, default_assignee) values ('SHARED', 'Shared', 'owner@example.com'), ('CREW', 'Crew', 'owner@example.com');
		insert into access_groups (name, owner) values ('crew', 'owner@example.com');
		insert into access_group_members (group_name, person) values ('crew', '`+invitedGrouped+`');
		insert into project_access (project_key, principal_kind, principal, added_by) values
			('SHARED', 'person', '`+invitedListed+`', '{"kind":"user","id":"owner@example.com"}'),
			('CREW', 'group', 'crew', '{"kind":"user","id":"owner@example.com"}');
		insert into people (email, member_kind, registered_at) values ('`+invitedRegistered+`', 'full', now());`)
	return rig
}

func (r *invitedSignInRig) exec(t *testing.T, what, query string, args ...any) {
	t.Helper()
	if _, err := r.database.Pool.Exec(t.Context(), query, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// invitedPerson is what the people row of email holds; found is false where there is no row.
type invitedPerson struct {
	kind, subject string
	invited       bool
	refreshToken  bool
}

func (r *invitedSignInRig) person(t *testing.T, email string) (invitedPerson, bool) {
	t.Helper()
	var person invitedPerson
	err := r.database.Pool.QueryRow(t.Context(), `select member_kind, coalesce(sub, ''), invited_sign_in, refresh_token is not null
		from people where email = $1`, email).Scan(&person.kind, &person.subject, &person.invited, &person.refreshToken)
	if errors.Is(err, pgx.ErrNoRows) {
		return invitedPerson{}, false
	}
	if err != nil {
		t.Fatalf("read %s: %v", email, err)
	}
	return person, true
}

// outsideClaims is a Google ID token's claims for a verified account outside any Workspace: no hd.
func outsideClaims(subject, email string) map[string]any {
	return map[string]any{"sub": subject, "email": email, "email_verified": true}
}

// signedIn requires response to be a sign-in that landed on the page it asked for with a session
// whose whoami names email, and answers the session's cookie.
func (r *invitedSignInRig) signedIn(t *testing.T, response *httptest.ResponseRecorder, email string) *http.Cookie {
	t.Helper()
	cookie := sessionCookie(response)
	if response.Code != http.StatusFound || response.Header().Get("Location") != "/issues/CORE-1" || cookie == nil {
		t.Fatalf("callback: status %d Location %q cookie %v body=%s, want 302 to /issues/CORE-1 with a session",
			response.Code, response.Header().Get("Location"), cookie, response.Body.String())
	}
	if whoami := r.whoami(cookie); whoami.Code != http.StatusOK || !strings.Contains(whoami.Body.String(), `"login":"`+email+`"`) {
		t.Fatalf("whoami: status %d body %s, want %s", whoami.Code, whoami.Body.String(), email)
	}
	return cookie
}

// refused requires response to be the 403 refusal page saying page, with no session.
func refused(t *testing.T, response *httptest.ResponseRecorder, page string) {
	t.Helper()
	if response.Code != http.StatusForbidden || !strings.HasPrefix(response.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("callback: status %d Content-Type %q body=%s, want 403 text/html", response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}
	if body := response.Body.String(); !strings.Contains(body, page) {
		t.Errorf("the refusal page does not say %q: %s", page, body)
	}
	if sessionCookie(response) != nil {
		t.Error("a refused sign-in received a session cookie")
	}
}

// An email outside the Workspace that a project's access list names signs in with a Google account
// of its own, directly or through a group the list names; the sign-in records the account and the
// invitation that admitted it.
func TestSignInAdmitsAnEmailOnAProjectAccessListOutsideTheWorkspace(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, email string }{
		{"a person the list names", invitedListed},
		{"a member of a group the list names", invitedGrouped},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newInvitedSignInRig(t, true)
			claims := outsideClaims("outside-subject", strings.ToUpper(row.email))
			rig.signedIn(t, rig.signIn(t, claims), row.email)
			if person, found := rig.person(t, row.email); !found || person.subject != "outside-subject" || !person.invited || !person.refreshToken {
				t.Errorf("the sign-in recorded %+v (found %t), want the account outside-subject, the invitation and a refresh token", person, found)
			}
		})
	}
}

// An email outside the Workspace that an admin registered signs in with a Google account of its own,
// though no access list names it.
func TestSignInAdmitsARegisteredEmailOutsideTheWorkspace(t *testing.T) {
	t.Parallel()
	rig := newInvitedSignInRig(t, true)
	rig.signedIn(t, rig.signIn(t, outsideClaims("registered-subject", invitedRegistered)), invitedRegistered)
	if person, found := rig.person(t, invitedRegistered); !found || person.subject != "registered-subject" || !person.invited {
		t.Errorf("the sign-in recorded %+v (found %t), want the account registered-subject and the invitation", person, found)
	}
}

// An email outside the Workspace that nothing invites is refused, and makes no member; owning a
// project is no invitation.
func TestSignInRefusesAnUninvitedEmailOutsideTheWorkspace(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, email string }{
		{"an email nothing names", invitedStranger},
		{"an owner no list names", "owner@outside.example"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newInvitedSignInRig(t, true)
			rig.exec(t, "give a project to the outside owner", `update projects set owner = 'owner@outside.example' where key = 'SHARED'`)
			refused(t, rig.signIn(t, outsideClaims("stranger-subject", row.email)), row.email+" is not invited to Dispatch")
			if person, found := rig.person(t, row.email); found {
				t.Errorf("a refused sign-in made the member %+v", person)
			}
		})
	}
}

// A Google account of the Workspace signs in as on main: the rule's hd admits it, and no invitation
// is read or recorded.
func TestSignInStillAdmitsTheWorkspace(t *testing.T) {
	t.Parallel()
	rig := newInvitedSignInRig(t, true)
	rig.signedIn(t, rig.signIn(t, googleClaims("workspace-subject")), rigGoogleEmail)
	if person, found := rig.person(t, rigGoogleEmail); !found || person.kind != "full" || person.subject != "workspace-subject" || person.invited {
		t.Errorf("the Workspace sign-in recorded %+v (found %t), want a full member under workspace-subject that no invitation admitted", person, found)
	}
}

// Only hd admits an address of the Workspace: a personal Google account on a Workspace address, or
// on a subdomain of the Workspace domain, is refused though an access list names it, and changes
// nothing.
func TestSignInRefusesAPersonalAccountOnTheWorkspaceDomain(t *testing.T) {
	t.Parallel()
	for _, email := range []string{"listed@" + rigDomain, "listed@sub." + rigDomain} {
		t.Run(email, func(t *testing.T) {
			t.Parallel()
			rig := newInvitedSignInRig(t, true)
			rig.exec(t, "list the Workspace address", `insert into project_access (project_key, principal_kind, principal, added_by)
				values ('SHARED', 'person', $1, '{"kind":"user","id":"owner@example.com"}')`, email)
			refused(t, rig.signIn(t, outsideClaims("personal-subject", email)), email+" is not in the domain that may use Dispatch")
			if person, found := rig.person(t, email); found {
				t.Errorf("a refused sign-in made the member %+v", person)
			}
		})
	}
}

// An invited person starts as the member kind their invitation settles: a new person whom a list
// names is a restricted member, and a person an admin registered keeps the kind registered.
func TestAnInvitedPersonStartsAsTheSettledMemberKind(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, email, kind string }{
		{"a new person a list names", invitedListed, "restricted"},
		{"a person an admin registered as full", invitedRegistered, "full"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newInvitedSignInRig(t, true)
			rig.signedIn(t, rig.signIn(t, outsideClaims("settled-subject", row.email)), row.email)
			if person, _ := rig.person(t, row.email); person.kind != row.kind {
				t.Errorf("the invited person is a %q member, want %q", person.kind, row.kind)
			}
		})
	}
}

// A new person's invited sign-in writes a restricted member, the one write of it that limits a
// person, so it is refused while row security is off (store.RequireRowSecurity): the callback
// answers 500 SIGNIN_RECORD_FAILED with no session, and writes no row. An invited sign-in that keeps
// the kind, a full member an admin registered, reads no switch. Once row security is on, the new
// person signs in as a restricted member.
func TestAnInvitedSignInLimitsNobodyWhileRowSecurityIsOff(t *testing.T) {
	t.Parallel()
	rig := newInvitedSignInRigWith(t, true, false)
	response := rig.signIn(t, outsideClaims("outside-subject", invitedListed))
	requireCodedRefusal(t, "a new person's invited sign-in while row security is off", response, http.StatusInternalServerError,
		apicode.SigninRecordFailed.ServerName())
	if sessionCookie(response) != nil {
		t.Error("the refused sign-in received a session cookie")
	}
	if person, found := rig.person(t, invitedListed); found {
		t.Errorf("the refused sign-in wrote the member %+v, want no row", person)
	}
	rig.signedIn(t, rig.signIn(t, outsideClaims("registered-subject", invitedRegistered)), invitedRegistered)
	if person, _ := rig.person(t, invitedRegistered); person.kind != "full" {
		t.Errorf("the registered person is a %q member after a sign-in while row security is off, want full", person.kind)
	}

	storetest.TurnRowSecurityOn(t, rig.database)
	// A transaction of the server that began before the switch is older than it, and the gate
	// refuses until it ends; the refused sign-in writes nothing, so the test signs in again.
	testwait.Until(t, "the transactions from before the switch to end, to sign in "+invitedListed, func() (string, bool) {
		response = rig.signIn(t, outsideClaims("outside-subject", invitedListed))
		return fmt.Sprintf("status %d body %s", response.Code, response.Body.String()), response.Code == http.StatusFound
	})
	rig.signedIn(t, response, invitedListed)
	if person, found := rig.person(t, invitedListed); !found || person.kind != "restricted" || !person.invited {
		t.Errorf("the sign-in once row security is on recorded %+v (found %t), want a restricted member the invitation admitted", person, found)
	}
}

// The hourly check reads the invitation again: a person still invited keeps their session, and once
// the last invitation goes the next check ends every session of the address.
func TestAWithdrawnInvitationEndsTheSessionAtTheRecheck(t *testing.T) {
	t.Parallel()
	rig := newInvitedSignInRig(t, true)
	cookie := rig.signedIn(t, rig.signIn(t, outsideClaims("outside-subject", invitedListed)), invitedListed)
	lapse := func() {
		t.Helper()
		rig.exec(t, "age the confirmation past the hour", `update people set confirmed_at = now() - interval '61 minutes' where email = $1`, invitedListed)
	}
	lapse()
	if whoami := rig.whoami(cookie); whoami.Code != http.StatusOK || rig.issuer.Refreshes() != 1 {
		t.Fatalf("the check of a person still invited: status %d, %d refreshes; want 200 and one refresh", whoami.Code, rig.issuer.Refreshes())
	}
	rig.exec(t, "take the email off the access list", `delete from project_access where principal_kind = 'person' and principal = $1`, invitedListed)
	lapse()
	if whoami := rig.whoami(cookie); whoami.Code != http.StatusUnauthorized {
		t.Fatalf("the check after the last invitation went: status %d body %s, want 401", whoami.Code, whoami.Body.String())
	}
	if person, found := rig.person(t, invitedListed); !found || person.refreshToken {
		t.Errorf("the ended sign-in reads %+v (found %t), want the person kept with no refresh token", person, found)
	}
	if whoami := rig.whoami(cookie); whoami.Code != http.StatusUnauthorized {
		t.Errorf("the ended session answers %d again, want 401", whoami.Code)
	}
}

// Each refusal of an invited sign-in answers the 403 page with its reason, and logs that reason:
// an email Google did not verify, one nothing invites, and a full member no admin registered, whom
// the invitation would make a restricted member. None changes the person.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through captureRouterLogs).
func TestSignInRefusalsKeepTheirReasons(t *testing.T) {
	for _, row := range []struct {
		name, email string
		setup       string
		unverified  bool
		page        string
		reason      string
		kind        string
	}{
		{name: "an email Google did not verify", email: invitedListed, unverified: true,
			page: invitedListed + ": email not verified", reason: "reason=email-not-verified"},
		{name: "an email nothing invites", email: invitedStranger,
			page: invitedStranger + " is not invited to Dispatch", reason: "reason=not-invited"},
		{name: "a full member no admin registered", email: invitedListed,
			setup: `insert into people (email, member_kind) values ('` + invitedListed + `', 'full')`,
			page:  invitedListed + " is a full member of Dispatch", reason: "reason=full-member", kind: "full"},
	} {
		t.Run(row.name, func(t *testing.T) {
			logs := captureRouterLogs(t)
			rig := newInvitedSignInRig(t, true)
			if row.setup != "" {
				rig.exec(t, "set up "+row.name, row.setup)
			}
			claims := outsideClaims("outside-subject", row.email)
			if row.unverified {
				claims["email_verified"] = false
			}
			refused(t, rig.signIn(t, claims), row.page)
			if logged := logs.String(); !strings.Contains(logged, "sign-in refused") || !strings.Contains(logged, row.reason) {
				t.Errorf("the refusal's log line does not carry %s: %q", row.reason, logged)
			}
			person, found := rig.person(t, row.email)
			if row.kind == "" && found {
				t.Errorf("a refused sign-in made the member %+v", person)
			}
			if row.kind != "" && (!found || person.kind != row.kind || person.subject != "" || person.refreshToken) {
				t.Errorf("a refused sign-in changed the member to %+v (found %t), want a %s member with no sign-in", person, found, row.kind)
			}
		})
	}
}

// Only somebody new becomes a restricted member: the invited sign-in of a full member whom no admin
// registered, a list naming them, is refused with the full-member page and writes nothing, not
// their row, not a session; once an admin registers them the same sign-in admits them as full.
func TestAnInvitedSignInNeverLimitsAFullMember(t *testing.T) {
	t.Parallel()
	rig := newInvitedSignInRig(t, true)
	rig.exec(t, "an earlier write left the listed email a full member", `insert into people (email, member_kind, sub, last_request_at)
		values ($1, 'full', 'earlier-subject', now() - interval '1 day')`, invitedListed)
	row := func() string {
		t.Helper()
		var text string
		if err := rig.database.Pool.QueryRow(t.Context(), `select p::text || ' ' || p.xmin::text from people p where email = $1`, invitedListed).Scan(&text); err != nil {
			t.Fatalf("read the full member's row: %v", err)
		}
		return text
	}
	sessions := func() int {
		t.Helper()
		var count int
		if err := rig.database.Pool.QueryRow(t.Context(), `select (select count(*) from user_sessions where login = $1) + (select count(*) from browser_principals where email = $1)`, invitedListed).Scan(&count); err != nil {
			t.Fatalf("count the full member's sessions: %v", err)
		}
		return count
	}
	before, held := row(), sessions()
	refused(t, rig.signIn(t, outsideClaims("outside-subject", invitedListed)), invitedListed+" is a full member of Dispatch")
	if after := row(); after != before {
		t.Errorf("the refused sign-in wrote the full member's row: %s, want %s as before", after, before)
	}
	if after := sessions(); after != held {
		t.Errorf("the refused sign-in left %d session rows, want %d as before", after, held)
	}
	rig.exec(t, "an admin registers the email", `update people set registered_at = now() where email = $1`, invitedListed)
	rig.signedIn(t, rig.signIn(t, outsideClaims("earlier-subject", invitedListed)), invitedListed)
	if person, _ := rig.person(t, invitedListed); person.kind != "full" || !person.invited {
		t.Errorf("the registered full member's invited sign-in recorded %+v, want a full member the invitation admitted", person)
	}
}

// With invited sign-in off (DISPATCH_SIGNIN_INVITED unset), sign-in admits exactly what main
// admits: an email outside the Workspace is refused as not in the domain whatever a list or a
// registration names, and the refusal reads no invitation and changes no person; the Workspace
// still signs in.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through captureRouterLogs).
func TestSignInWithInvitationsOffAdmitsWhatMainAdmits(t *testing.T) {
	logs := captureRouterLogs(t)
	rig := newInvitedSignInRig(t, false)
	before, _ := rig.person(t, invitedRegistered)
	for _, email := range []string{invitedListed, invitedGrouped, invitedRegistered, invitedStranger} {
		refused(t, rig.signIn(t, outsideClaims("outside-subject", email)), email+" is not in the domain that may use Dispatch")
	}
	logged := logs.String()
	if !strings.Contains(logged, "reason=not-in-domain") || strings.Contains(logged, "reason=not-invited") {
		t.Errorf("the refusals' log lines carry %q, want reason=not-in-domain and no invitation's reason", logged)
	}
	for _, email := range []string{invitedListed, invitedGrouped, invitedStranger} {
		if person, found := rig.person(t, email); found {
			t.Errorf("a refused sign-in made the member %s: %+v", email, person)
		}
	}
	if after, _ := rig.person(t, invitedRegistered); after != before {
		t.Errorf("a refused sign-in changed the registered person from %+v to %+v", before, after)
	}
	rig.signedIn(t, rig.signIn(t, googleClaims("workspace-subject")), rigGoogleEmail)
}

// A sign-in an invitation admitted while invited sign-in was on ends at the first hourly check once
// the setting is off, though the invitation still stands; while it was on, the same check kept it.
func TestAnInvitedSessionEndsAtTheRecheckOnceInvitationsAreOff(t *testing.T) {
	t.Parallel()
	rig := newInvitedSignInRig(t, true)
	cookie := rig.signedIn(t, rig.signIn(t, outsideClaims("outside-subject", invitedListed)), invitedListed)
	lapse := func() {
		t.Helper()
		rig.exec(t, "age the confirmation past the hour", `update people set confirmed_at = now() - interval '61 minutes' where email = $1`, invitedListed)
	}
	lapse()
	if whoami := rig.whoami(cookie); whoami.Code != http.StatusOK || rig.issuer.Refreshes() != 1 {
		t.Fatalf("the check with invited sign-in on: status %d, %d refreshes; want 200 and one refresh", whoami.Code, rig.issuer.Refreshes())
	}
	rig.membership.Rule = identity.DomainRule{Domain: rigDomain}
	lapse()
	if whoami := rig.whoami(cookie); whoami.Code != http.StatusUnauthorized {
		t.Fatalf("the check once invited sign-in is off: status %d body %s, want 401", whoami.Code, whoami.Body.String())
	}
	if person, found := rig.person(t, invitedListed); !found || person.refreshToken {
		t.Errorf("the ended sign-in reads %+v (found %t), want the person kept with no refresh token", person, found)
	}
}
