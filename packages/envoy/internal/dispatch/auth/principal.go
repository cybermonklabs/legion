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
	SignInPrincipal(ctx context.Context, email, refreshToken, name string, principal Principal) (run string, err error)
	SignInSubjectPrincipal(ctx context.Context, email, subject, refreshToken, name string, principal Principal) (run string, err error)
	BoundPrincipal(ctx context.Context, email, run string) (principal Principal, found bool, err error)
}

const (
	// PrincipalCookieName is the cookie that binds a browser's session cookie to its person's
	// durable principal (IssuePrincipalSession). It grants nothing alone: it names a run, and only
	// beside the exact session cookie it was issued with.
	PrincipalCookieName = "dprincipal"
	principalFormat     = "p1"
	principalPurpose    = "dispatch browser principal v1"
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

func principalPayload(run, session string) string {
	digest := sha256.Sum256([]byte(session))
	return strings.Join([]string{principalFormat, run, base64.RawURLEncoding.EncodeToString(digest[:])}, ".")
}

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
