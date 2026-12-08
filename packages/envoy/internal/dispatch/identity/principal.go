package identity

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/oidc"
)

// PrincipalIdentity is an Identity that also names the verified browser principal of a request
// (auth.Principal): the immutable account a verified sign-in or a verified Identity-Aware Proxy
// assertion named, which a linked GitHub account belongs to. CookieIdentity and IAPIdentity are
// the two; HeaderIdentity and NoBrowserIdentity name none, so a header's person and every
// request on a server nobody signs in to have no principal.
type PrincipalIdentity interface {
	Identity
	// Principal answers what Login answers, its errors included, and, for a person Login admits,
	// the request's verified principal; found is false for a person whose request carries none.
	Principal(r *http.Request) (email string, principal auth.Principal, found bool, err error)
}

// VerifiedPrincipal is the principal the claims of a verified token or assertion name: its
// issuer, in the spelling a subject is recorded and compared under (oidc.CanonicalIssuer), and its
// subject. ok is false where either is empty, which names no account.
func VerifiedPrincipal(claims oidc.Claims) (auth.Principal, bool) {
	principal := auth.Principal{Issuer: oidc.CanonicalIssuer(claims.Issuer), Subject: claims.Subject}
	return principal, principal.Valid()
}

// Principal answers Login's person and the principal the request's principal cookie binds
// (auth.PrincipalRunFromRequest) while its durable binding stands (auth.PrincipalStore.BoundPrincipal):
// the cookie verifies for its own purpose under a key of SigningKey and binds the exact session
// cookie Login verified, and the binding's run and sign-in epoch are the address's current ones.
// The principal is read from that durable binding, never from the email. A session cookie alone,
// one beside another browser's principal cookie, one whose binding a later sign-in replaced, and
// every request of a CookieIdentity with no Principals, have none, and keep whatever Login admits.
func (i CookieIdentity) Principal(r *http.Request) (string, auth.Principal, bool, error) {
	email, err := i.Login(r)
	if err != nil {
		return "", auth.Principal{}, false, err
	}
	if i.Principals == nil {
		return email, auth.Principal{}, false, nil
	}
	run, ok := auth.PrincipalRunFromRequest(r, i.SigningKey)
	if !ok {
		return email, auth.Principal{}, false, nil
	}
	principal, found, err := i.Principals.BoundPrincipal(r.Context(), email, run)
	if err != nil {
		return "", auth.Principal{}, false, err
	}
	return email, principal, found, nil
}

// Principal answers Login's person and the principal of the request's assertion: the one
// VerifiedPrincipal reads from the claims the verification answered, after Rule admitted their
// person, so only a current assertion IAP's key set verifies for this deployment's audience names
// one. An assertion whose subject is empty names none. Every refusal is Login's, the expired
// assertion's ErrCredentialExpired included, so a signed-out request has no principal.
func (i IAPIdentity) Principal(r *http.Request) (string, auth.Principal, bool, error) {
	email, claims, err := i.login(r)
	if err != nil {
		return "", auth.Principal{}, false, err
	}
	principal, ok := VerifiedPrincipal(claims)
	return email, principal, ok, nil
}

var (
	_ PrincipalIdentity = CookieIdentity{}
	_ PrincipalIdentity = IAPIdentity{}
)
