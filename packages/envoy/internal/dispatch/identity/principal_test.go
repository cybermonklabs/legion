package identity

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/oidc"
)

func TestBrowserPrincipalAVerifiedTokenNamesItsAccountUnderTheCanonicalIssuer(t *testing.T) {
	t.Parallel()
	for _, issuer := range []string{oidc.GoogleIssuer, "accounts.google.com"} {
		if got, ok := VerifiedPrincipal(oidc.Claims{Issuer: issuer, Subject: "118000000000000000001"}); !ok ||
			got != (auth.Principal{Issuer: oidc.GoogleIssuer, Subject: "118000000000000000001"}) {
			t.Errorf("a token of %q names %+v, %t; want Google's canonical issuer and the subject", issuer, got, ok)
		}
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
