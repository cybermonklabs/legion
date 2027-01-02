package auth

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const (
	primaryIssuer   = "https://accounts.google.com"
	secondaryIssuer = "https://keycloak.example/realms/test-persons"
)

func TestASecondaryFrontendBindsItsSessionCookieToItsIssuer(t *testing.T) {
	t.Parallel()
	cookie := sessionCookie(t, SecondaryFrontend(secondaryIssuer).IssueSessionCookie("tester@d.example", 3, testKeys, true))
	session, ok := VerifySession(cookie.Value, testKeys)
	if !ok || session.Login != "tester@d.example" || session.Generation != 3 || session.Issuer != secondaryIssuer {
		t.Fatalf("VerifySession of the secondary frontend's cookie = %+v, %t; want tester@d.example at generation 3 bound to %s", session, ok, secondaryIssuer)
	}
	if parts := strings.Split(cookie.Value, "."); parts[0] == sessionFormat {
		t.Errorf("the secondary frontend's cookie %q has format %q, the format every earlier build reads without an issuer", cookie.Value, parts[0])
	}
}

func TestThePrimaryFrontendIssuesTheUnboundCookie(t *testing.T) {
	t.Parallel()
	var primary SignInFrontend
	cookie := sessionCookie(t, primary.IssueSessionCookie("sami@d.example", 4, testKeys, true))
	if parts := strings.Split(cookie.Value, "."); len(parts) != 5 || parts[0] != sessionFormat {
		t.Errorf("the primary frontend's cookie %q, want the 5 parts of format %s", cookie.Value, sessionFormat)
	}
	if session, ok := VerifySession(cookie.Value, testKeys); !ok || session.Issuer != "" || session.Login != "sami@d.example" {
		t.Errorf("VerifySession of the primary frontend's cookie = %+v, %t; want sami@d.example bound to no issuer", session, ok)
	}
}

// Changing the issuer a cookie names, or naming one in a cookie of the unbound format, breaks its
// signature: only the server that signed the cookie chose its issuer.
func TestASessionCookiesIssuerIsSigned(t *testing.T) {
	t.Parallel()
	value := sessionCookie(t, SecondaryFrontend(secondaryIssuer).IssueSessionCookie("tester@d.example", 0, testKeys, true)).Value
	parts := strings.Split(value, ".")
	if len(parts) != 6 {
		t.Fatalf("the bound cookie %q has %d parts, want 6", value, len(parts))
	}
	moved := append([]string(nil), parts...)
	moved[4] = base64.RawURLEncoding.EncodeToString([]byte(primaryIssuer))
	if session, ok := VerifySession(strings.Join(moved, "."), testKeys); ok {
		t.Errorf("a bound cookie moved to %s verified as %+v", primaryIssuer, session)
	}
	dropped := append(append([]string{sessionFormat}, parts[1:4]...), parts[5])
	if session, ok := VerifySession(strings.Join(dropped, "."), testKeys); ok {
		t.Errorf("a bound cookie with its issuer dropped verified as %+v", session)
	}
	expiry := time.Now().Add(time.Hour).UnixMilli()
	payload := fmt.Sprintf("%s.%s.0.%d.%s", parts[0], parts[1], expiry, base64.RawURLEncoding.EncodeToString(nil))
	if session, ok := VerifySession(payload+"."+sign256(payload, "signing-key"), testKeys); ok {
		t.Errorf("a bound cookie naming an empty issuer verified as %+v", session)
	}
}

func TestAFrontendOwnsOnlyTheSignInsItBinds(t *testing.T) {
	t.Parallel()
	var primary SignInFrontend
	secondary := SecondaryFrontend(secondaryIssuer)
	for _, row := range []struct {
		name     string
		frontend SignInFrontend
		issuer   string
		owns     bool
	}{
		{"the primary, an unbound sign-in", primary, "", true},
		{"the primary, the secondary's sign-in", primary, secondaryIssuer, false},
		{"the primary, a sign-in bound to its own issuer", primary, primaryIssuer, false},
		{"the secondary, its own sign-in", secondary, secondaryIssuer, true},
		{"the secondary, an unbound sign-in", secondary, "", false},
		{"the secondary, the primary's issuer", secondary, primaryIssuer, false},
		{"the secondary, a sign-in of another secondary", secondary, secondaryIssuer + "/other", false},
	} {
		if got := row.frontend.Owns(row.issuer); got != row.owns {
			t.Errorf("%s: Owns(%q) = %t, want %t", row.name, row.issuer, got, row.owns)
		}
	}
}

// The principal cookie of a sign-in binds the exact bytes of the session cookie the same frontend
// issued with it, so a secondary frontend's principal sign-in carries its issuer too.
func TestASecondaryFrontendsPrincipalSessionIsBound(t *testing.T) {
	t.Parallel()
	session, principal := SecondaryFrontend(secondaryIssuer).IssuePrincipalSession("tester@d.example", 2, "run-1", testKeys, true)
	sessionValue := sessionCookie(t, session)
	verified, ok := VerifySession(sessionValue.Value, testKeys)
	if !ok || verified.Issuer != secondaryIssuer {
		t.Fatalf("VerifySession of the principal sign-in's session cookie = %+v, %t; want it bound to %s", verified, ok, secondaryIssuer)
	}
	principalValue, err := http.ParseSetCookie(principal)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.AddCookie(sessionValue)
	request.AddCookie(principalValue)
	if run, ok := PrincipalRunFromRequest(request, testKeys); !ok || run != "run-1" {
		t.Errorf("PrincipalRunFromRequest = %q, %t; want run-1", run, ok)
	}
}
