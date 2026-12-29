package identity

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

func TestBrowserPrincipalAVerifiedTokenNamesItsAccountUnderTheCanonicalIssuer(t *testing.T) {
	t.Parallel()
	for _, issuer := range []string{oidc.GoogleIssuer, "accounts.google.com"} {
		if got, ok := VerifiedPrincipal(oidc.Claims{Issuer: issuer, Subject: "118000000000000000001"}); !ok ||
			got != (auth.Principal{Issuer: oidc.GoogleIssuer, Subject: "118000000000000000001"}) {
			t.Errorf("a token of %q names %+v, %t; want Google's canonical issuer and the subject", issuer, got, ok)
		}
	}
	if got, ok := VerifiedPrincipal(oidc.Claims{Issuer: oidc.IAPIssuer, Subject: "accounts.google.com:1"}); !ok || got.Issuer != oidc.IAPIssuer {
		t.Errorf("an IAP assertion names %+v, %t; want IAP's issuer as it is", got, ok)
	}
	for name, claims := range map[string]oidc.Claims{
		"no subject": {Issuer: oidc.GoogleIssuer, Email: "a.person@example.com"},
		"no issuer":  {Subject: "118000000000000000001"},
	} {
		if got, ok := VerifiedPrincipal(claims); ok {
			t.Errorf("a token with %s names %+v, want no account", name, got)
		}
	}
}

func TestBrowserPrincipalAnIAPAssertionNamesItsPrincipalForItsOwnPersonAndRecordsNobody(t *testing.T) {
	t.Parallel()
	rig := newIAPRig(t)
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set(IAPAssertionHeader, rig.assertion(t, rig.signing, "example.com", nil))
	want := auth.Principal{Issuer: oidc.IAPIssuer, Subject: "accounts.google.com:118000000000000000001"}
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
