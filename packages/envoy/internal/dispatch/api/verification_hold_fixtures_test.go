package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func RequireHoldDatabase(t *testing.T) {
	t.Helper()
	if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL is unset: the tests of a held person's credentials need a disposable test database server")
	}
}

func HoldPerson(t *testing.T, database *store.Store, email, earlier string) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), `
		update people set held_since = clock_timestamp(), held_earlier_sub = nullif($2, '')
		where email = $1
	`, email, earlier)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold %s: %v (%d rows)", email, err, tag.RowsAffected())
	}
}

func releasePerson(t *testing.T, database *store.Store, email string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update people set held_since = null, held_earlier_sub = null where email = $1`, email); err != nil {
		t.Fatalf("release %s: %v", email, err)
	}
}

const HoldDomainOfTheseTests = "other.example"

type googleHold struct {
	t          *testing.T
	Database   *store.Store `json:"-" dispatch:"private"`
	people     *peoplestore.PgPeopleStore
	sessions   *peoplestore.PgSessionStore
	Google     *oidctest.Issuer `json:"-" dispatch:"private"`
	flow       *oidc.CodeFlow
	rule       identity.DomainRule
	Membership *identity.Membership `json:"-" dispatch:"private"`
}

const googleHoldRedirect = "https://dispatch.example/auth/callback"

func NewGoogleHold(t *testing.T) *googleHold {
	t.Helper()
	RequireHoldDatabase(t)
	database := storetest.Open(t)
	google := oidctest.New(t)
	google.EnableCodeFlow(google.PublishKey(t, "signing-key"), "dispatch-client", "dispatch-secret", googleHoldRedirect)
	flow := oidc.NewCodeFlow(google.URL(), "dispatch-client", "dispatch-secret", HoldDomainOfTheseTests, oidc.WithWaitArm(testwait.BoundArm(t)))
	hold := &googleHold{
		t:        t,
		Database: database,
		people:   peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil),
		sessions: peoplestore.NewPgSessionStore(database.Pool),
		Google:   google,
		flow:     flow,
		rule:     identity.DomainRule{Domain: HoldDomainOfTheseTests},
	}
	hold.Membership = &identity.Membership{People: hold.people, SignIn: flow, Rule: hold.rule}
	return hold
}

func (h *googleHold) SignIn(email, subject string) {
	h.t.Helper()
	ctx := context.Background()
	h.Google.SignInAs(map[string]any{"sub": subject, "email": email, "email_verified": true, "hd": HoldDomainOfTheseTests})
	authURL, err := h.flow.AuthURL(ctx, googleHoldRedirect, "state", "nonce")
	if err != nil {
		h.t.Fatalf("AuthURL: %v", err)
	}
	code, _ := h.Google.Authorize(h.t, authURL)
	session, err := h.flow.Exchange(ctx, googleHoldRedirect, code, "nonce")
	if err != nil {
		h.t.Fatalf("Exchange: %v", err)
	}
	person, err := h.rule.Person(session.Claims)
	if err != nil {
		h.t.Fatalf("the rule refused the sign-in of %s: %v", email, err)
	}
	if err := h.rule.WriteSignIn(ctx, h.people, person, h.rule.Subject(session.Claims), session.RefreshToken, session.Claims.Name, session.Claims.HostedDomain, nil); err != nil {
		h.t.Fatalf("record the sign-in of %s: %v", email, err)
	}
}

func (h *googleHold) ConfirmedAgo(email string, age time.Duration) {
	h.t.Helper()
	if _, err := h.Database.Pool.Exec(context.Background(), `update people set confirmed_at = now() - make_interval(secs => $2) where email = $1`, email, age.Seconds()); err != nil {
		h.t.Fatalf("date the confirmation of %s %s back: %v", email, age, err)
	}
}

func (h *googleHold) RecordsAHold(email string) bool {
	h.t.Helper()
	var held bool
	if err := h.Database.Pool.QueryRow(context.Background(), `select coalesce(held_since > signed_in_at, false) from people where email = $1`, email).Scan(&held); err != nil {
		h.t.Fatalf("read the hold of %s: %v", email, err)
	}
	return held
}

func httpServe(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}
