package identity

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

type PrincipalIdentity interface {
	Identity
	Principal(r *http.Request, email string) (principal auth.Principal, found bool, err error)
}

func VerifiedPrincipal(claims oidc.Claims) (auth.Principal, bool) {
	principal := auth.Principal{Issuer: oidc.CanonicalIssuer(claims.Issuer), Subject: claims.Subject}
	return principal, principal.Valid()
}

func (i CookieIdentity) Principal(r *http.Request, email string) (auth.Principal, bool, error) {
	if i.Principals == nil {
		return auth.Principal{}, false, nil
	}
	run, ok := auth.PrincipalRunFromRequest(r, i.SigningKey)
	if !ok {
		return auth.Principal{}, false, nil
	}
	principal, found, err := i.Principals.BoundPrincipal(r.Context(), email, run)
	if err != nil {
		return auth.Principal{}, false, err
	}
	return principal, found, nil
}

func (i IAPIdentity) Principal(r *http.Request, email string) (auth.Principal, bool, error) {
	person, claims, err := i.verify(r)
	if err != nil {
		return auth.Principal{}, false, err
	}
	if person != email {
		return auth.Principal{}, false, nil
	}
	principal, ok := VerifiedPrincipal(claims)
	return principal, ok, nil
}

var (
	_ PrincipalIdentity = CookieIdentity{}
	_ PrincipalIdentity = IAPIdentity{}
)
