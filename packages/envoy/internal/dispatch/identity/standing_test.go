package identity

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	adaEmail   = "ada@example.com"
	adaSubject = "g-ada"
	bobEmail   = "bob@example.com"
	holdDomain = "example.com"
)

func googleClaims(email, subject string) map[string]any {
	return map[string]any{"sub": subject, "email": email, "email_verified": true, "hd": holdDomain}
}

func spelled(email string) string {
	return "  " + strings.ToUpper(email) + " "
}

func requireDispatchDatabase(t *testing.T) {
	t.Helper()
	if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL is unset: the tests of a person's hold need a disposable test database server")
	}
}

type countingRefresher struct {
	flow  *oidc.CodeFlow
	calls atomic.Int32
	began func()
}

func (c *countingRefresher) Refresh(ctx context.Context, refreshToken string) (oidc.Session, error) {
	c.calls.Add(1)
	if c.began != nil {
		c.began()
	}
	return c.flow.Refresh(ctx, refreshToken)
}

type holdRig struct {
	t          *testing.T
	database   *store.Store
	people     *peoplestore.PgPeopleStore
	sessions   *peoplestore.PgSessionStore
	issuer     *oidctest.Issuer
	flow       *oidc.CodeFlow
	refresher  *countingRefresher
	rule       SignInRule
	membership *Membership
}

func newHoldRig(t *testing.T, rule SignInRule) *holdRig {
	t.Helper()
	requireDispatchDatabase(t)
	database := storetest.Open(t)
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), "dispatch-client", "dispatch-secret", memberRedirect)
	hostedDomain := ""
	if rule.Holds() {
		hostedDomain = holdDomain
	}
	flow := oidc.NewCodeFlow(issuer.URL(), "dispatch-client", "dispatch-secret", hostedDomain, oidc.WithWaitArm(testwait.BoundArm(t)))
	r := &holdRig{
		t:         t,
		database:  database,
		people:    peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil),
		sessions:  peoplestore.NewPgSessionStore(database.Pool),
		issuer:    issuer,
		flow:      flow,
		refresher: &countingRefresher{flow: flow},
		rule:      rule,
	}
	r.newProcess()
	return r
}

func (r *holdRig) newProcess() {
	r.membership = &Membership{People: r.people, Sessions: r.sessions, SignIn: r.refresher, Rule: r.rule}
}

func (r *holdRig) signIn(claims map[string]any) string {
	r.t.Helper()
	ctx := context.Background()
	r.issuer.SignInAs(claims)
	authURL, err := r.flow.AuthURL(ctx, memberRedirect, "state", "nonce")
	if err != nil {
		r.t.Fatalf("AuthURL: %v", err)
	}
	code, _ := r.issuer.Authorize(r.t, authURL)
	session, err := r.flow.Exchange(ctx, memberRedirect, code, "nonce")
	if err != nil {
		r.t.Fatalf("Exchange: %v", err)
	}
	email, err := r.rule.Person(session.Claims)
	if err != nil {
		r.t.Fatalf("the rule refused the sign-in: %v", err)
	}
	if err := r.rule.WriteSignIn(ctx, r.people, email, r.rule.Subject(session.Claims), session.RefreshToken, session.Claims.Name, session.Claims.HostedDomain, nil); err != nil {
		r.t.Fatalf("record the sign-in of %s: %v", email, err)
	}
	if _, err := r.sessions.EnsureSession(ctx, email); err != nil {
		r.t.Fatalf("the session of %s: %v", email, err)
	}
	return email
}

func (r *holdRig) signInWithNoAccount() string {
	r.t.Helper()
	ctx := context.Background()
	r.issuer.SignInAs(googleClaims(adaEmail, adaSubject))
	authURL, err := r.flow.AuthURL(ctx, memberRedirect, "state", "nonce")
	if err != nil {
		r.t.Fatalf("AuthURL: %v", err)
	}
	code, _ := r.issuer.Authorize(r.t, authURL)
	session, err := r.flow.Exchange(ctx, memberRedirect, code, "nonce")
	if err != nil {
		r.t.Fatalf("Exchange: %v", err)
	}
	if err := r.people.SignIn(ctx, adaEmail, session.RefreshToken, ""); err != nil {
		r.t.Fatalf("record a sign-in with no Google account: %v", err)
	}
	if _, err := r.sessions.EnsureSession(ctx, adaEmail); err != nil {
		r.t.Fatal(err)
	}
	return adaEmail
}

func (r *holdRig) confirmedAgo(email string, age time.Duration) {
	r.t.Helper()
	if _, err := r.database.Pool.Exec(context.Background(), `update people set confirmed_at = now() - make_interval(secs => $2) where email = $1`, email, age.Seconds()); err != nil {
		r.t.Fatalf("date the confirmation of %s %s back: %v", email, age, err)
	}
}

type holdRow struct {
	RefreshToken *string
	ConfirmedAt  *time.Time
	HeldSince    *time.Time
	SignedOutAt  *time.Time
	SignedInAt   time.Time
}

func (h holdRow) held() bool {
	return h.HeldSince != nil && h.HeldSince.After(h.SignedInAt)
}

func (r *holdRig) row(email string) holdRow {
	r.t.Helper()
	var row holdRow
	if err := r.database.Pool.QueryRow(context.Background(), `
		select refresh_token, confirmed_at, held_since, signed_out_at, signed_in_at from people where email = $1
	`, email).Scan(&row.RefreshToken, &row.ConfirmedAt, &row.HeldSince, &row.SignedOutAt, &row.SignedInAt); err != nil {
		r.t.Fatalf("read the people row of %s: %v", email, err)
	}
	return row
}

func (r *holdRig) databaseNow() time.Time {
	r.t.Helper()
	var now time.Time
	if err := r.database.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&now); err != nil {
		r.t.Fatal(err)
	}
	return now
}

func (r *holdRig) generation(email string) int64 {
	r.t.Helper()
	generation, _, err := r.sessions.CurrentSessionGeneration(context.Background(), email)
	if err != nil {
		r.t.Fatal(err)
	}
	return generation
}

func (r *holdRig) standing(email string) Standing {
	r.t.Helper()
	answer, err := r.membership.Standing(context.Background(), spelled(email))
	if err != nil {
		r.t.Fatalf("Standing of %q: %v", spelled(email), err)
	}
	return answer
}

func TestHoldTriggerRefusals(t *testing.T) {
	t.Parallel()
	domain := DomainRule{Domain: holdDomain}
	group := GroupRule{Group: memberGroup}
	signInAda := func(r *holdRig) string { return r.signIn(googleClaims(adaEmail, adaSubject)) }
	signInPoolMember := func(r *holdRig) string { return r.signIn(memberClaims(memberGroup)) }
	claimsChange := func(change func(claims map[string]any)) func(*holdRig, string) {
		return func(r *holdRig, _ string) { r.issuer.UpdateGrants(change) }
	}
	for _, tc := range []struct {
		name   string
		rule   SignInRule
		signIn func(r *holdRig) string
		refuse func(r *holdRig, email string)
		held   bool
		asked  bool
	}{
		{name: "Google refuses the refresh (invalid_grant)", rule: domain, signIn: signInAda,
			refuse: func(r *holdRig, email string) { r.issuer.RefuseRefreshOf(email) }, held: true, asked: true},
		{name: "the refreshed ID token names another Google account", rule: domain, signIn: signInAda,
			refuse: claimsChange(func(c map[string]any) { c["sub"] = "g-someone-else" }), held: true, asked: true},
		{name: "the refreshed ID token names another address", rule: domain, signIn: signInAda,
			refuse: claimsChange(func(c map[string]any) { c["email"] = "someone-else@example.com" }), held: true, asked: true},
		{name: "the refreshed ID token has no subject", rule: domain, signIn: signInAda,
			refuse: claimsChange(func(c map[string]any) { delete(c, "sub") }), held: true, asked: true},
		{name: "the refreshed ID token has no email", rule: domain, signIn: signInAda,
			refuse: claimsChange(func(c map[string]any) { delete(c, "email") }), held: true, asked: true},
		{name: "the refreshed ID token's email is not verified by Google", rule: domain, signIn: signInAda,
			refuse: claimsChange(func(c map[string]any) { c["email_verified"] = false }), held: true, asked: true},
		{name: "a full member's refreshed ID token is outside the Workspace domain", rule: domain, signIn: signInAda,
			refuse: claimsChange(func(c map[string]any) { c["hd"] = "elsewhere.example" }), held: true, asked: true},
		{name: "a row with no recorded Google account", rule: domain,
			signIn: func(r *holdRig) string { return r.signInWithNoAccount() }},
		{name: "the sign-in pool's invalid_grant", rule: group, signIn: signInPoolMember,
			refuse: func(r *holdRig, _ string) { r.issuer.RevokeGrants() }, asked: true},
		{name: "the sign-in pool's refusal of a person outside its group", rule: group, signIn: signInPoolMember,
			refuse: claimsChange(func(c map[string]any) { c["cognito:groups"] = []string{"other-group"} }), asked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r := newHoldRig(t, tc.rule)
			email := tc.signIn(r)
			if tc.refuse != nil {
				tc.refuse(r, email)
			}
			r.confirmedAgo(email, 2*time.Hour)
			generation := r.generation(email)
			ended := ErrEndedForgot
			if tc.held {
				ended = ErrEndedHeld
			}
			if _, err := r.membership.Confirm(ctx, email); !errors.Is(err, ended) || !errors.Is(err, ErrNoIdentity) {
				t.Fatalf("%s: the hourly confirmation answered %v, want %v, which is ErrNoIdentity", tc.name, err, ended)
			}
			if asked := r.refresher.calls.Load() == 1; asked != tc.asked {
				t.Errorf("%s: the refresh asked Google %d times, want asked %t", tc.name, r.refresher.calls.Load(), tc.asked)
			}
			row := r.row(email)
			if row.held() != tc.held {
				t.Errorf("%s: held_since %v after signed_in_at %s, want a recorded hold %t", tc.name, row.HeldSince, row.SignedInAt, tc.held)
			}
			if row.RefreshToken != nil || row.ConfirmedAt != nil {
				t.Errorf("%s: the row keeps a refresh token (%t) or a confirmation (%v), want both forgotten", tc.name, row.RefreshToken != nil, row.ConfirmedAt)
			}
			if got := r.generation(email); got != generation+1 {
				t.Errorf("%s: the session generation is %d after the end, want %d (every session ended)", tc.name, got, generation+1)
			}
			standing := r.standing(email)
			wantRule := RuleNone
			if tc.held {
				wantRule = RuleRecorded
			}
			if standing.Held != tc.held || standing.Rule != wantRule || standing.AsOf.IsZero() {
				t.Errorf("%s: Standing = %+v, want held %t by rule %d, as of the row's read", tc.name, standing, tc.held, wantRule)
			}
		})
	}
}

func TestDomainRuleEndThatKeepsTheTokenAnswersErrEndedKept(t *testing.T) {
	t.Parallel()
	r := newHoldRig(t, DomainRule{Domain: holdDomain})
	ada := r.signIn(googleClaims(adaEmail, adaSubject))
	read, _, err := r.people.Membership(context.Background(), ada)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.rule.End(context.Background(), r.people, r.sessions, ada, read.Subject, read.TokenRead, auth.EndKeep, "no invitation stands"); !errors.Is(err, ErrEndedKept) || !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("an end that keeps ada's refresh token answered %v, want ErrEndedKept, which is ErrNoIdentity", err)
	}
	if row := r.row(ada); row.RefreshToken == nil || row.SignedOutAt == nil || row.held() {
		t.Errorf("ada's row after an end that keeps her token = %+v, want the token kept, signed out and no hold", row)
	}
}

func TestHoldTriggerHoldsNobodyElse(t *testing.T) {
	t.Parallel()
	domain := DomainRule{Domain: holdDomain}
	t.Run("bob, whom Google confirms while it refuses ada", func(t *testing.T) {
		t.Parallel()
		r := newHoldRig(t, domain)
		ada := r.signIn(googleClaims(adaEmail, adaSubject))
		bob := r.signIn(googleClaims(bobEmail, "g-bob"))
		r.issuer.RefuseRefreshOf(ada)
		r.confirmedAgo(ada, 2*time.Hour)
		r.confirmedAgo(bob, 2*time.Hour)
		before := r.databaseNow()
		if standing := r.standing(ada); !standing.Held || standing.Rule != RuleRecorded {
			t.Errorf("ada, whom Google refuses: Standing = %+v, want held by the recorded hold", standing)
		}
		if standing := r.standing(bob); standing.Held || standing.Rule != RuleNone {
			t.Errorf("bob, whom Google confirms: Standing = %+v, want not held", standing)
		}
		if row := r.row(bob); row.HeldSince != nil || row.RefreshToken == nil || row.ConfirmedAt == nil || row.ConfirmedAt.Before(before) {
			t.Errorf("bob's row after Google confirmed him = %+v, want no hold and a confirmation after %s", row, before)
		}
	})
	t.Run("a refreshed ID token that spells ada's address in capitals", func(t *testing.T) {
		t.Parallel()
		r := newHoldRig(t, domain)
		ada := r.signIn(googleClaims(adaEmail, adaSubject))
		r.issuer.UpdateGrants(func(c map[string]any) { c["email"] = "Ada@Example.COM" })
		r.confirmedAgo(ada, 2*time.Hour)
		before := r.databaseNow()
		if standing := r.standing(ada); standing.Held {
			t.Errorf("Standing after a refresh naming Ada@Example.COM = %+v, want not held", standing)
		}
		if row := r.row(ada); row.HeldSince != nil || row.ConfirmedAt == nil || row.ConfirmedAt.Before(before) {
			t.Errorf("ada's row after the refresh = %+v, want no hold and a confirmation after %s", row, before)
		}
	})
	t.Run("Google refuses a refresh that read ada's token before she signed in again", func(t *testing.T) {
		t.Parallel()
		r := newHoldRig(t, domain)
		ada := r.signIn(googleClaims(adaEmail, adaSubject))
		r.issuer.RefuseRefreshOf(ada)
		asking, answer := make(chan struct{}), make(chan struct{})
		r.refresher.began = func() {
			close(asking)
			<-answer
		}
		r.confirmedAgo(ada, 2*time.Hour)
		ended := make(chan error, 1)
		go func() {
			_, err := r.membership.Confirm(context.Background(), ada)
			ended <- err
		}()
		testwait.Receive(t, "the refresh to read ada's token and ask Google", asking)
		r.signIn(googleClaims(adaEmail, adaSubject))
		signedIn := r.row(ada)
		close(answer)
		if err := testwait.Receive(t, "the refused refresh to end", ended); !errors.Is(err, ErrEndedNothing) || !errors.Is(err, ErrNoIdentity) {
			t.Fatalf("the refused refresh answered %v, want ErrEndedNothing, which is ErrNoIdentity", err)
		}
		if row := r.row(ada); row.held() || row.RefreshToken == nil || *row.RefreshToken != *signedIn.RefreshToken {
			t.Errorf("ada's row after Google refused the token her new sign-in replaced = %+v, want no hold and the new sign-in's token", row)
		}
		if standing := r.standing(ada); standing.Held {
			t.Errorf("Standing after the refusal = %+v, want not held", standing)
		}
	})
	t.Run("a sign-out that keeps the refresh token", func(t *testing.T) {
		t.Parallel()
		r := newHoldRig(t, domain)
		ada := r.signIn(googleClaims(adaEmail, adaSubject))
		if wrote, err := r.people.KeepAfterSignOut(context.Background(), ada, r.row(ada).SignedInAt); err != nil || !wrote {
			t.Fatalf("sign ada out, keeping her token: %t, %v", wrote, err)
		}
		if row := r.row(ada); row.HeldSince != nil || row.SignedOutAt == nil {
			t.Fatalf("ada's row after the sign-out = %+v, want signed out and no hold", row)
		}
		if standing := r.standing(ada); standing.Held {
			t.Errorf("Standing after the sign-out = %+v, want not held", standing)
		}
		r.confirmedAgo(ada, 2*time.Hour)
		if standing := r.standing(ada); standing.Held {
			t.Errorf("Standing of the signed-out ada once Google confirms her = %+v, want not held", standing)
		}
		if row := r.row(ada); row.HeldSince != nil {
			t.Errorf("ada's row after the confirmation = %+v, want no hold", row)
		}
	})
	t.Run("a sign-out that forgets the refresh token", func(t *testing.T) {
		t.Parallel()
		r := newHoldRig(t, domain)
		ada := r.signIn(googleClaims(adaEmail, adaSubject))
		if wrote, err := r.people.ForgetAfterSignOut(context.Background(), ada, r.row(ada).SignedInAt); err != nil || !wrote {
			t.Fatalf("sign ada out, forgetting her token: %t, %v", wrote, err)
		}
		if standing := r.standing(ada); standing.Held {
			t.Errorf("Standing after the sign-out = %+v, want not held", standing)
		}
		if row := r.row(ada); row.HeldSince != nil || row.RefreshToken != nil {
			t.Errorf("ada's row after the sign-out = %+v, want no hold and no token", row)
		}
		if calls := r.refresher.calls.Load(); calls != 0 {
			t.Errorf("refreshes = %d, want none: no token is stored", calls)
		}
	})
	t.Run("the boot's retirement of a refresh token stored in plain text", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		r := newHoldRig(t, domain)
		ada := r.signIn(googleClaims(adaEmail, adaSubject))
		if _, err := r.database.Pool.Exec(ctx, `update people set refresh_token = 'a-plain-refresh-token' where email = $1`, ada); err != nil {
			t.Fatal(err)
		}
		r.confirmedAgo(ada, 25*time.Hour)
		if standing := r.standing(ada); !standing.Held || standing.Rule != RuleUnopenable {
			t.Fatalf("Standing of a plain-text token 25 hours after the confirmation = %+v, want held by the unopenable rule", standing)
		}
		boot := peoplestore.NewPgPeopleStore(r.database.Pool, testSigningKey, revokesEveryToken{})
		if retired, failed, err := boot.RetirePlainRefreshTokens(ctx, r.membership.Cache.ForgetLogin); retired != 1 || failed != 0 || err != nil {
			t.Fatalf("the boot's retirement = %d retired, %d failed, %v; want ada's one token retired", retired, failed, err)
		}
		if row := r.row(ada); row.HeldSince != nil || row.RefreshToken != nil {
			t.Errorf("ada's row after the retirement = %+v, want no hold and no token", row)
		}
		if standing := r.standing(ada); standing.Held {
			t.Errorf("Standing after the retirement = %+v, want not held", standing)
		}
	})
	t.Run("a row with no recorded Google account, 25 hours after its confirmation", func(t *testing.T) {
		t.Parallel()
		r := newHoldRig(t, domain)
		ada := r.signInWithNoAccount()
		r.confirmedAgo(ada, 25*time.Hour)
		if standing := r.standing(ada); standing.Held {
			t.Errorf("Standing = %+v, want not held", standing)
		}
		if row := r.row(ada); row.HeldSince != nil || row.RefreshToken != nil {
			t.Errorf("ada's row = %+v, want no hold, and the token forgotten", row)
		}
		if calls := r.refresher.calls.Load(); calls != 0 {
			t.Errorf("refreshes = %d, want none: the row records no account to check", calls)
		}
	})
	for _, tc := range []struct {
		name   string
		endErr error
	}{
		{"a row with no recorded Google account whose forget is waiting", nil},
		{"a row with no recorded Google account whose forget fails", errors.New("the database is down")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHoldRig(t, domain)
			ada := r.signInWithNoAccount()
			people := failingPeople{PgPeopleStore: r.people, endErr: tc.endErr}
			entered, release := make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			defer resume()
			if tc.endErr == nil {
				people.beforeEnd = func(ctx context.Context) error {
					close(entered)
					select {
					case <-release:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}
			}
			r.membership.People = people
			r.confirmedAgo(ada, 25*time.Hour)
			if standing := r.standing(ada); standing.Held {
				t.Errorf("the first call at 25 hours: Standing = %+v, want not held", standing)
			}
			if tc.endErr == nil {
				testwait.Receive(t, "the refresh to reach the forget write", entered)
			}
			if standing := r.standing(ada); standing.Held {
				t.Errorf("the second call while the forget waits or has failed: Standing = %+v, want not held", standing)
			}
			if row := r.row(ada); row.HeldSince != nil {
				t.Errorf("ada's row = %+v, want no hold", row)
			}
			if calls := r.refresher.calls.Load(); calls != 0 {
				t.Errorf("refreshes = %d, want none: the row records no account to check", calls)
			}
			resume()
			testwait.Until(t, "the refresh that forgets ada's token to end", func() (bool, bool) {
				_, running := r.membership.started.Load(ada)
				return running, !running
			})
		})
	}
}

type revokesEveryToken struct{}

func (revokesEveryToken) Revoke(context.Context, string) error { return nil }

type failingPeople struct {
	*peoplestore.PgPeopleStore
	beforeEnd          func(context.Context) error
	endErr, confirmErr error
}

func (p failingPeople) EndSubject(ctx context.Context, email, subject, tokenRead string, mode auth.EndMode) (bool, error) {
	if p.beforeEnd != nil {
		if err := p.beforeEnd(ctx); err != nil {
			return false, err
		}
	}
	if p.endErr != nil {
		return false, p.endErr
	}
	return p.PgPeopleStore.EndSubject(ctx, email, subject, tokenRead, mode)
}

func (p failingPeople) ConfirmSubject(ctx context.Context, email, subject, tokenRead, refreshToken, hostedDomain string) (bool, error) {
	if p.confirmErr != nil {
		return false, p.confirmErr
	}
	return p.PgPeopleStore.ConfirmSubject(ctx, email, subject, tokenRead, refreshToken, hostedDomain)
}

func TestStandingFailsWhileAFailedRefreshIsYoungerThanTwentyFourHours(t *testing.T) {
	t.Parallel()
	r := newHoldRig(t, DomainRule{Domain: holdDomain})
	ada := r.signIn(googleClaims(adaEmail, adaSubject))
	failure := errors.New("the database refused the confirmation's write")
	r.membership.People = failingPeople{PgPeopleStore: r.people, confirmErr: failure}
	r.confirmedAgo(ada, 2*time.Hour)
	if standing, err := r.membership.Standing(context.Background(), ada); !errors.Is(err, failure) {
		t.Fatalf("Standing at 2 hours when the confirmation's write fails = %+v, %v; want the write's failure", standing, err)
	}
	r.confirmedAgo(ada, 25*time.Hour)
	if standing := r.standing(ada); !standing.Held || standing.Rule != RuleGrace {
		t.Fatalf("Standing at 25 hours when the confirmation's write fails = %+v, want held by the 24-hour rule", standing)
	}
	if calls := r.refresher.calls.Load(); calls != 2 {
		t.Fatalf("refreshes = %d, want 2: a failed write starts no pause", calls)
	}
}

func TestStandingAfterGoogleCannotBeReached(t *testing.T) {
	t.Parallel()
	r := newHoldRig(t, DomainRule{Domain: holdDomain})
	ada := r.signIn(googleClaims(adaEmail, adaSubject))
	r.issuer.FailRefreshOf(ada, http.StatusServiceUnavailable)
	r.confirmedAgo(ada, 2*time.Hour)
	before := r.row(ada)
	generation := r.generation(ada)
	if standing := r.standing(ada); standing.Held || standing.Rule != RuleNone {
		t.Fatalf("Standing at 2 hours with Google answering 503 = %+v, want not held", standing)
	}
	if calls := r.refresher.calls.Load(); calls != 1 {
		t.Fatalf("refreshes at 2 hours = %d, want 1", calls)
	}
	r.confirmedAgo(ada, 25*time.Hour)
	if standing := r.standing(ada); !standing.Held || standing.Rule != RuleGrace {
		t.Fatalf("Standing at 25 hours with Google answering 503, within the pause = %+v, want held by the 24-hour rule", standing)
	}
	if calls := r.refresher.calls.Load(); calls != 1 {
		t.Fatalf("refreshes within the pause = %d, want still 1", calls)
	}
	first := r.membership
	r.newProcess()
	if standing := r.standing(ada); !standing.Held || standing.Rule != RuleGrace {
		t.Fatalf("Standing at 25 hours with Google answering 503, after another process's refresh = %+v, want held by the 24-hour rule", standing)
	}
	if calls := r.refresher.calls.Load(); calls != 2 {
		t.Fatalf("refreshes after another process's call = %d, want 2", calls)
	}
	r.membership = first
	r.membership.paused.Store(ada, time.Now().Add(-standingPause-time.Second))
	if standing := r.standing(ada); !standing.Held || standing.Rule != RuleGrace {
		t.Fatalf("Standing at 25 hours once the pause has passed = %+v, want held by the 24-hour rule", standing)
	}
	if calls := r.refresher.calls.Load(); calls != 3 {
		t.Fatalf("refreshes once the pause has passed = %d, want 3", calls)
	}
	after := r.row(ada)
	if after.HeldSince != nil || after.SignedOutAt != nil || after.RefreshToken == nil || *after.RefreshToken != *before.RefreshToken ||
		r.generation(ada) != generation {
		t.Fatalf("ada's row after Google answered 503 = %+v, generation %d; want nothing written (before %+v, generation %d)", after, r.generation(ada), before, generation)
	}
}

func TestStandingAnswersTheRuleAfterTwoSecondsPastTwentyFourHours(t *testing.T) {
	t.Parallel()
	t.Run("a refresh Google confirms after 4 seconds, at 25 hours", func(t *testing.T) {
		t.Parallel()
		r := newHoldRig(t, DomainRule{Domain: holdDomain})
		ada := r.signIn(googleClaims(adaEmail, adaSubject))
		began := make(chan time.Time, 1)
		r.refresher.began = func() { began <- time.Now() }
		r.issuer.DelayRefreshOf(ada, 4*time.Second)
		r.confirmedAgo(ada, 25*time.Hour)
		before := r.databaseNow()
		called := time.Now()
		standing := r.standing(ada)
		if took := time.Since(called); !standing.Held || standing.Rule != RuleGrace || took >= 3*time.Second {
			t.Fatalf("Standing at 25 hours while Google takes 4 seconds = %+v after %s, want held by the 24-hour rule within 3 seconds, not after the 4-second wait", standing, took)
		}
		started := testwait.Receive(t, "the refresh to begin", began)
		testwait.Until(t, "the refresh to be in flight for three seconds", func() (time.Duration, bool) {
			elapsed := time.Since(started)
			return elapsed, elapsed >= 3*time.Second
		})
		second := time.Now()
		standing = r.standing(ada)
		if took := time.Since(second); !standing.Held || standing.Rule != RuleGrace || took >= 500*time.Millisecond {
			t.Fatalf("a call 3 seconds into the refresh = %+v after %s, want held by the 24-hour rule at once", standing, took)
		}
		testwait.Until(t, "the refresh to confirm ada", func() (holdRow, bool) {
			row := r.row(ada)
			return row, row.ConfirmedAt != nil && row.ConfirmedAt.After(before)
		})
		if standing := r.standing(ada); standing.Held {
			t.Fatalf("Standing once the refresh confirmed ada = %+v, want not held", standing)
		}
		if calls := r.refresher.calls.Load(); calls != 1 {
			t.Fatalf("refreshes = %d, want the one", calls)
		}
	})
	t.Run("a refresh Google refuses after 4 seconds, at 2 hours", func(t *testing.T) {
		t.Parallel()
		r := newHoldRig(t, DomainRule{Domain: holdDomain})
		ada := r.signIn(googleClaims(adaEmail, adaSubject))
		r.issuer.RefuseRefreshOf(ada)
		r.issuer.DelayRefreshOf(ada, 4*time.Second)
		r.confirmedAgo(ada, 2*time.Hour)
		called := time.Now()
		standing := r.standing(ada)
		if took := time.Since(called); standing.Held || took >= 3*time.Second {
			t.Fatalf("Standing at 2 hours while Google takes 4 seconds = %+v after %s, want not held by the 24-hour rule within 3 seconds", standing, took)
		}
		testwait.Until(t, "the refresh to record ada's hold", func() (holdRow, bool) {
			row := r.row(ada)
			return row, row.held()
		})
		if standing := r.standing(ada); !standing.Held || standing.Rule != RuleRecorded {
			t.Fatalf("Standing once the refresh recorded the hold = %+v, want held by the recorded hold", standing)
		}
	})
}

func TestStandingOfAnUnopenableTokenIsTheGraceRule(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		spoil func(r *holdRig, email string)
	}{
		{"a token stored in plain text", func(r *holdRig, email string) {
			r.setToken(email, "a-plain-refresh-token")
		}},
		{"a token sealed under a key no longer in the key set", func(r *holdRig, email string) {
			retired := peoplestore.NewPgPeopleStore(r.database.Pool, auth.SingleSigningKey("a-retired-key"), nil)
			if _, err := retired.SignInSubject(context.Background(), email, adaSubject, "refresh-under-the-retired-key", "", holdDomain, nil); err != nil {
				r.t.Fatal(err)
			}
		}},
		{"a token sealed for another person", func(r *holdRig, email string) {
			bob := r.signIn(googleClaims(bobEmail, "g-bob"))
			r.setToken(email, *r.row(bob).RefreshToken)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHoldRig(t, DomainRule{Domain: holdDomain})
			ada := r.signIn(googleClaims(adaEmail, adaSubject))
			tc.spoil(r, ada)
			r.confirmedAgo(ada, 2*time.Hour)
			if standing := r.standing(ada); standing.Held || standing.Rule != RuleNone {
				t.Fatalf("Standing at 2 hours = %+v, want not held", standing)
			}
			r.confirmedAgo(ada, 25*time.Hour)
			if standing := r.standing(ada); !standing.Held || standing.Rule != RuleUnopenable {
				t.Fatalf("Standing at 25 hours = %+v, want held by the unopenable rule", standing)
			}
			if calls := r.refresher.calls.Load(); calls != 0 {
				t.Fatalf("refreshes = %d, want none: the token does not open", calls)
			}
			if row := r.row(ada); row.HeldSince != nil {
				t.Fatalf("ada's row = %+v, want no hold recorded", row)
			}
			r.signIn(googleClaims(adaEmail, adaSubject))
			if standing := r.standing(ada); standing.Held {
				t.Fatalf("Standing after ada signs in again = %+v, want not held", standing)
			}
		})
	}
	t.Run("a row that records no Google account", func(t *testing.T) {
		t.Parallel()
		r := newHoldRig(t, DomainRule{Domain: holdDomain})
		ada := r.signInWithNoAccount()
		r.setToken(ada, "a-plain-refresh-token")
		r.confirmedAgo(ada, 25*time.Hour)
		if standing := r.standing(ada); standing.Held {
			t.Fatalf("Standing at 25 hours = %+v, want not held", standing)
		}
		if calls := r.refresher.calls.Load(); calls != 0 {
			t.Fatalf("refreshes = %d, want none", calls)
		}
	})
}

func (r *holdRig) setToken(email, value string) {
	r.t.Helper()
	if _, err := r.database.Pool.Exec(context.Background(), `update people set refresh_token = $2 where email = $1`, email, value); err != nil {
		r.t.Fatalf("store a refresh token for %s: %v", email, err)
	}
}

func TestStandingAsOfIsTheReadItRestsOn(t *testing.T) {
	t.Parallel()
	r := newHoldRig(t, DomainRule{Domain: holdDomain})
	ada := r.signIn(googleClaims(adaEmail, adaSubject))

	before := r.databaseNow()
	fresh := r.standing(ada)
	if after := r.databaseNow(); fresh.Held || fresh.AsOf.Before(before) || fresh.AsOf.After(after) {
		t.Fatalf("the answer of a fresh confirmation = %+v, want not held as of a read between %s and %s", fresh, before, after)
	}

	refreshAsked := make(chan time.Time, 1)
	stampRefresh := func() {
		var asked time.Time
		if err := r.database.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&asked); err != nil {
			t.Errorf("read the database's clock as the refresh began: %v", err)
		}
		refreshAsked <- asked
	}
	r.refresher.began = stampRefresh
	r.issuer.FailRefreshOf(ada, http.StatusServiceUnavailable)
	r.confirmedAgo(ada, 2*time.Hour)
	notHeld := r.standing(ada)
	asked := testwait.Receive(t, "the first refresh's database time", refreshAsked)
	if notHeld.Held || notHeld.AsOf.IsZero() || !notHeld.AsOf.Before(asked) {
		t.Fatalf("the answer by the 24-hour rule = %+v, want not held as of the first read, before the refresh began at %s", notHeld, asked)
	}
	testwait.Until(t, "the first process's refresh to finish", func() (bool, bool) {
		_, running := r.membership.started.Load(ada)
		return running, !running
	})

	r.newProcess()
	r.issuer.FailRefreshOf(ada, 0)
	r.issuer.RefuseRefreshOf(ada)
	held := r.standing(ada)
	asked = testwait.Receive(t, "the second refresh's database time", refreshAsked)
	if !held.Held || !held.AsOf.After(asked) || !held.AsOf.After(notHeld.AsOf) {
		t.Fatalf("the answer after the refused refresh = %+v, want held as of the read after the refresh began at %s, later than %s", held, asked, notHeld.AsOf)
	}

	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	fixed := &Membership{People: peoplestore.NewPgPeopleStore(fixedDatabaseClock(t, r.database, at), testSigningKey, nil), Sessions: r.sessions, SignIn: r.refresher, Rule: r.rule}
	for _, tc := range []struct {
		email string
		held  bool
	}{{"nobody@example.com", false}, {ada, true}} {
		answer, err := fixed.Standing(context.Background(), tc.email)
		if err != nil || answer.Held != tc.held || !answer.AsOf.Equal(at) {
			t.Errorf("Standing of %s on a database whose now() is %s = %+v, %v; want held %t as of that instant", tc.email, at, answer, err, tc.held)
		}
	}
}

func TestARefreshThatPanicsIsARefreshThatFailed(t *testing.T) {
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	r := newHoldRig(t, DomainRule{Domain: holdDomain})
	ada := r.signIn(googleClaims(adaEmail, adaSubject))
	r.refresher.began = func() {
		if r.refresher.calls.Load() == 1 {
			panic("the issuer's client broke")
		}
	}
	r.confirmedAgo(ada, 25*time.Hour)
	before := r.row(ada)
	generation := r.generation(ada)
	if _, err := r.membership.Confirm(context.Background(), ada); !errors.Is(err, ErrSignInUnavailable) || errors.Is(err, ErrNoIdentity) {
		t.Fatalf("Confirm when the refresh panics: err = %v, want ErrSignInUnavailable and not ErrNoIdentity", err)
	}
	if line, found := logtest.LineWhere(logtest.JSONLines(t, logged.String()), func(line map[string]any) bool {
		return line["level"] == "ERROR" && line["email"] == ada
	}); !found {
		t.Errorf("no ERROR line names %s after the refresh panicked:\n%s", ada, logged.String())
	} else if panicked, _ := line["panic"].(string); !strings.Contains(panicked, "the issuer's client broke") {
		t.Errorf("the ERROR line does not carry the panic: %v", line)
	}
	if after := r.row(ada); after.HeldSince != nil || after.RefreshToken == nil || *after.RefreshToken != *before.RefreshToken ||
		!after.ConfirmedAt.Equal(*before.ConfirmedAt) || r.generation(ada) != generation {
		t.Fatalf("ada's row after the panic = %+v, generation %d; want nothing written (before %+v, generation %d)", after, r.generation(ada), before, generation)
	}
	if standing := r.standing(ada); !standing.Held || standing.Rule != RuleGrace {
		t.Fatalf("Standing at 25 hours within the pause the panic started = %+v, want held by the 24-hour rule", standing)
	}
	if calls := r.refresher.calls.Load(); calls != 1 {
		t.Fatalf("refreshes within the pause = %d, want the one that panicked", calls)
	}
	r.newProcess()
	if standing := r.standing(ada); standing.Held {
		t.Fatalf("Standing after another process's refresh = %+v, want not held", standing)
	}
	if after := r.row(ada); after.HeldSince != nil || after.ConfirmedAt == nil || !after.ConfirmedAt.After(*before.ConfirmedAt) {
		t.Fatalf("ada's row after the next refresh = %+v, want confirmed after %s and no hold", after, before.ConfirmedAt)
	}
}
