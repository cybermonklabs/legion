package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
)

type Principal struct {
	Issuer  string
	Subject string
}

func (p Principal) Valid() bool {
	return p.Issuer != "" && p.Subject != ""
}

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
	PrincipalCookieName = "dprincipal"
	principalFormat     = "p1"
	principalPurpose    = "dispatch browser principal v1"
)

func IssuePrincipalSession(email string, generation int64, run string, keys SigningKeys, secure bool) (session, principal string) {
	value := sessionCookieValue(email, generation, keys)
	payload := principalPayload(run, value)
	return sessionCookieHeader(value, secure), cookieHeader(PrincipalCookieName, principalFormat+"."+run+"."+keys.SignFor(principalPurpose, payload), SessionMaxAgeSeconds, secure)
}

func ClearPrincipalCookie(secure bool) string {
	return cookieHeader(PrincipalCookieName, "", 0, secure)
}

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
