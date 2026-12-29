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
	SignInPrincipal(ctx context.Context, email, refreshToken, name, hostedDomain string, principal Principal) (run string, err error)
	SignInSubjectPrincipal(ctx context.Context, email, subject, refreshToken, name, hostedDomain string, outlives SignInOutlivingAsk, principal Principal) (run string, held bool, err error)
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
