package identity

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/oidc"
)

// PrincipalIdentity is an Identity that also names the verified browser principal of a request
// (auth.Principal): the immutable account a verified sign-in named, which a linked GitHub account
// belongs to. HeaderIdentity and NoBrowserIdentity name none.
type PrincipalIdentity interface {
	Identity
	// Principal is the verified principal that r's own browser credential names for email, the
	// person Login admitted for r; found is false for a credential that names none, or names it
	// for another person. It runs none of Login's checks and none of its bookkeeping (a session's
	// generation, a membership's confirmation, a person's record) and writes nothing, so a request
	// signs its person in once, through Login, and reads the principal after it: a keyed write's
	// caller is signed in before its Idempotency-Key is claimed (api's keyedWrites), and its
	// handler reads the principal under the key. email only says whose durable state the
	// credential is held to; the principal is what the credential verifies, never the email.
	Principal(r *http.Request, email string) (principal auth.Principal, found bool, err error)
}

// VerifiedPrincipal is the principal the claims of a verified sign-in token name: its
// issuer, in the spelling a subject is recorded and compared under (oidc.CanonicalIssuer), and its
// subject. ok is false where either is empty, which names no account.
func VerifiedPrincipal(claims oidc.Claims) (auth.Principal, bool) {
	principal := auth.Principal{Issuer: oidc.CanonicalIssuer(claims.Issuer), Subject: claims.Subject}
	return principal, principal.Valid()
}

// Principal answers the principal the request's principal cookie binds
// (auth.PrincipalRunFromRequest) while email's durable binding stands
// (auth.PrincipalStore.BoundPrincipal): the cookie verifies for its own purpose under a key of
// SigningKey and binds the exact session cookie Login verified, and the binding's run and sign-in
// epoch are email's current ones. The principal is read from that durable binding, never from the
// email. A session cookie alone, one beside another browser's principal cookie, one whose binding
// a later sign-in replaced, a principal cookie of another address's binding, and every request of
// a CookieIdentity with no Principals, have none. It reads the session cookie's bytes and nothing
// it says: the session's generation and its person's membership are Login's to hold.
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

var _ PrincipalIdentity = CookieIdentity{}
