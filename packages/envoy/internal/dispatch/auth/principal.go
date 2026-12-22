package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
)

// Principal is the immutable account a verified browser sign-in named: the identity provider
// that verified it, Issuer, in its canonical spelling (oidc.CanonicalIssuer), and the account's
// subject there, Subject, the `sub` of the verified token. It is what a linked GitHub account
// belongs to. An email names no Principal: a provider can give an address to another account, and
// that account's sign-in names another subject. Only a verified sign-in's token and a verified
// Identity-Aware Proxy assertion make one; a header, a bearer token's owner and a request's own
// field never do.
type Principal struct {
	Issuer  string
	Subject string
}

// Valid reports whether p names an account: an issuer and a subject, neither empty.
func (p Principal) Valid() bool {
	return p.Issuer != "" && p.Subject != ""
}

// PrincipalStore is the durable browser principals of the people a PeopleStore records, apart from
// their email membership: peoplestore.PgPeopleStore implements both. Each address holds at most one
// binding, a principal and its run; each browser a verified sign-in signed in holds the run in its
// principal cookie (IssuePrincipalSession), beside its session cookie.
type PrincipalStore interface {
	// SignInPrincipal records a verified sign-in through a Cognito sign-in pool, its verified
	// name and the ID token's hostedDomain, as PeopleStore.SignIn does, and in the same
	// transaction binds principal to email's browsers, answering the binding's run. The run is the
	// one email's binding already holds when that binding names principal and no sign-in has
	// written email's row since it was bound; it is a new one otherwise, so no principal cookie of
	// an earlier binding binds again. A pool's sign-in compares no account, so it asks nothing and
	// holds nobody.
	SignInPrincipal(ctx context.Context, email, refreshToken, name, hostedDomain string, principal Principal) (run string, err error)
	// SignInSubjectPrincipal records a verified sign-in for a Workspace domain, its verified name
	// and the ID token's hostedDomain, as PeopleStore.SignInSubject does, asking outlives and
	// answering held as it does, and binds principal as SignInPrincipal binds it.
	SignInSubjectPrincipal(ctx context.Context, email, subject, refreshToken, name, hostedDomain string, outlives SignInOutlivingAsk, principal Principal) (run string, held bool, err error)
	// BoundPrincipal is the principal email's binding at run names while it stands: found is false
	// for a run that is not the binding's, for an address whose row a sign-in has written since the
	// binding (a sign-in of a build that binds no principal among them), and for an address with no
	// binding.
	BoundPrincipal(ctx context.Context, email, run string) (principal Principal, found bool, err error)
}

const (
	// PrincipalCookieName is the cookie that binds a browser's session cookie to its person's
	// durable principal (IssuePrincipalSession). It grants nothing alone: it names a run, and only
	// beside the exact session cookie it was issued with.
	PrincipalCookieName = "dprincipal"
	// principalFormat leads every principal cookie value, so a later shape can be told from this
	// one.
	principalFormat = "p1"
	// principalPurpose is the purpose the principal cookie is signed for (SigningKeys.SignFor): a
	// key derived for it alone, so no other signed value of Dispatch's (a session cookie, a sign-in
	// state, a link flow) verifies as one, and the reverse.
	principalPurpose = "dispatch browser principal v1"
)

// IssuePrincipalSession returns the Set-Cookie header values of a verified sign-in: the session
// cookie IssueSessionCookie issues for email at generation, and the principal cookie that binds the
// session cookie's exact value to run, the binding a PrincipalStore sign-in answered. The principal
// cookie lives as long as the session cookie, HttpOnly and SameSite=Strict as it is, Secure when
// secure is true. keys must not be empty.
func IssuePrincipalSession(email string, generation int64, run string, keys SigningKeys, secure bool) (session, principal string) {
	value := sessionCookieValue(email, generation, keys)
	payload := principalPayload(run, value)
	return sessionCookieHeader(value, secure), cookieHeader(PrincipalCookieName, principalFormat+"."+run+"."+keys.SignFor(principalPurpose, payload), SessionMaxAgeSeconds, secure)
}

// ClearPrincipalCookie returns a Set-Cookie header value that removes the principal cookie at
// once, Secure when secure is true.
func ClearPrincipalCookie(secure bool) string {
	return cookieHeader(PrincipalCookieName, "", 0, secure)
}

// PrincipalRunFromRequest returns the run r's principal cookie names, when that cookie verifies
// under any key of keys for its purpose and binds the exact value of r's own session cookie. It
// reads the session cookie's bytes and nothing it says: the caller verifies the session itself
// (VerifySession and its generation), and reads the run's principal from durable state
// (PrincipalStore.BoundPrincipal). A cookie of another purpose, a changed value, and one issued
// beside another session cookie, of the same person or of another, verify as none.
func PrincipalRunFromRequest(r *http.Request, keys SigningKeys) (string, bool) {
	session, err := r.Cookie(sessionCookieName)
	if err != nil || session.Value == "" {
		return "", false
	}
	cookie, err := r.Cookie(PrincipalCookieName)
	if err != nil {
		return "", false
	}
	parts := strings.Split(cookie.Value, ".")
	if len(parts) != 3 || parts[0] != principalFormat || parts[1] == "" {
		return "", false
	}
	if !keys.VerifyFor(principalPurpose, principalPayload(parts[1], session.Value), parts[2]) {
		return "", false
	}
	return parts[1], true
}

// principalPayload is what a principal cookie's MAC covers: its format, its run, and the SHA-256 of
// the session cookie value it binds, so the cookie binds that value byte for byte without carrying
// it.
func principalPayload(run, session string) string {
	digest := sha256.Sum256([]byte(session))
	return strings.Join([]string{principalFormat, run, base64.RawURLEncoding.EncodeToString(digest[:])}, ".")
}

// cookieHeader is the Set-Cookie header value of name=value for the whole site, HttpOnly and
// SameSite=Strict, for maxAge seconds (0 removes it at once), Secure when secure is true: the
// attributes of every cookie a sign-in sets.
func cookieHeader(name, value string, maxAge int, secure bool) string {
	attrs := []string{
		fmt.Sprintf("%s=%s", name, value),
		"HttpOnly",
		"Path=/",
		"SameSite=Strict",
		fmt.Sprintf("Max-Age=%d", maxAge),
	}
	if secure {
		attrs = append(attrs, "Secure")
	}
	return strings.Join(attrs, "; ")
}
