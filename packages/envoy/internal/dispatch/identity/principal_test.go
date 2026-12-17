package identity

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/oidc/idtoken"
)

// A verified token names its account by the issuer's one canonical spelling and its subject, so
// Google's two spellings of its issuer name one account, and so one run of its binding; a token
// with no subject or no issuer names none.
func TestBrowserPrincipalAVerifiedTokenNamesItsAccountUnderTheCanonicalIssuer(t *testing.T) {
	t.Parallel()
	for _, issuer := range []string{idtoken.GoogleIssuer, "accounts.google.com"} {
		if got, ok := VerifiedPrincipal(idtoken.Claims{Issuer: issuer, Subject: "118000000000000000001"}); !ok ||
			got != (auth.Principal{Issuer: idtoken.GoogleIssuer, Subject: "118000000000000000001"}) {
			t.Errorf("a token of %q names %+v, %t; want Google's canonical issuer and the subject", issuer, got, ok)
		}
	}
	if got, ok := VerifiedPrincipal(idtoken.Claims{Issuer: idtoken.IAPIssuer, Subject: "accounts.google.com:1"}); !ok || got.Issuer != idtoken.IAPIssuer {
		t.Errorf("an IAP assertion names %+v, %t; want IAP's issuer as it is", got, ok)
	}
	for name, claims := range map[string]idtoken.Claims{
		"no subject": {Issuer: idtoken.GoogleIssuer, Email: "a.person@example.com"},
		"no issuer":  {Subject: "118000000000000000001"},
	} {
		if got, ok := VerifiedPrincipal(claims); ok {
			t.Errorf("a token with %s names %+v, want no account", name, got)
		}
	}
}

// An IAP assertion's principal is read for the person Login admits by it and for no other person,
// and reading it records nobody: Login alone records the person, once a request, so a keyed write
// that reads its caller's principal under its Idempotency-Key writes nothing there.
func TestBrowserPrincipalAnIAPAssertionNamesItsPrincipalForItsOwnPersonAndRecordsNobody(t *testing.T) {
	t.Parallel()
	rig := newIAPRig(t)
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set(IAPAssertionHeader, rig.assertion(t, rig.signing, "example.com", nil))
	want := auth.Principal{Issuer: idtoken.IAPIssuer, Subject: "accounts.google.com:118000000000000000001"}
	if got, found, err := rig.identity.Principal(request, "a.person@example.com"); err != nil || !found || got != want {
		t.Fatalf("the principal for the assertion's own person = %+v, %t, %v; want %+v", got, found, err, want)
	}
	if got, found, err := rig.identity.Principal(request, "another.person@example.com"); err != nil || found {
		t.Errorf("the principal for another person = %+v, %t, %v; want none", got, found, err)
	}
	if _, recorded := rig.people.get("a.person@example.com"); recorded {
		t.Errorf("reading the principal recorded its person: %#v", rig.people.people)
	}
}
