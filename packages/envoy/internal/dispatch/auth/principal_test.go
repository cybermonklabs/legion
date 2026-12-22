package auth

import (
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A principal cookie binds its run to the exact session cookie it was issued beside, under a key
// derived for its purpose alone. Beside that session cookie it names its run. It names nothing
// beside another session cookie of the same person, alone, under a run written into its value,
// with a MAC made for another purpose or under the signing key itself as a session cookie's is,
// or under a key the set does not hold. It is HttpOnly, SameSite=Strict and lives as long as the
// session cookie, and its clear removes it.
func TestBrowserPrincipalCookieNamesItsRunOnlyBesideItsSessionUnderItsPurpose(t *testing.T) {
	t.Parallel()
	keys := SingleSigningKey("principal-rows-key")
	const email, run = "alice@example.com", "6f9b3b1e-0d43-4a59-9d55-2f1d0f6a7c21"
	sessionHeader, principalHeader := IssuePrincipalSession(email, 3, run, keys, true)
	session, err := http.ParseSetCookie(sessionHeader)
	if err != nil {
		t.Fatal(err)
	}
	principal, err := http.ParseSetCookie(principalHeader)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := VerifySession(session.Value, keys); !ok || got.Login != email || got.Generation != 3 {
		t.Fatalf("the session cookie beside the principal cookie verifies as %+v, %t; want %s at generation 3", got, ok, email)
	}
	if principal.Name != PrincipalCookieName || !principal.HttpOnly || !principal.Secure || principal.SameSite != http.SameSiteStrictMode ||
		principal.Path != "/" || principal.MaxAge != session.MaxAge {
		t.Errorf("the principal cookie is %+v, want %s HttpOnly, Secure, SameSite=Strict at / for the session cookie's %d seconds", principal, PrincipalCookieName, session.MaxAge)
	}
	runOf := func(cookies ...*http.Cookie) (string, bool) {
		request := httptest.NewRequest(http.MethodGet, "https://dispatch.example/api/v1/me/github-account", nil)
		for _, cookie := range cookies {
			request.AddCookie(cookie)
		}
		return PrincipalRunFromRequest(request, keys)
	}
	if got, ok := runOf(session, principal); !ok || got != run {
		t.Fatalf("beside its own session cookie the principal cookie names %q, %t; want %s", got, ok, run)
	}

	payload := principalPayload(run, session.Value)
	otherSession, err := http.ParseSetCookie(IssueSessionCookie(email, 4, keys, true))
	if err != nil {
		t.Fatal(err)
	}
	withValue := func(value string) *http.Cookie { return &http.Cookie{Name: PrincipalCookieName, Value: value} }
	for name, cookies := range map[string][]*http.Cookie{
		"the principal cookie alone":                       {principal},
		"the session cookie alone":                         {session},
		"beside another session cookie of the same person": {otherSession, principal},
		"another run under the same MAC":                   {session, withValue(principalFormat + ".0d0c5a3e-1a1b-4c2d-8e3f-405162738495." + keys.SignFor(principalPurpose, payload))},
		"a MAC made for the sign-in state's purpose":       {session, withValue(principalFormat + "." + run + "." + keys.SignFor("dispatch oauth state v1", payload))},
		"a MAC made under the signing key itself":          {session, withValue(principalFormat + "." + run + "." + hex.EncodeToString(mac(payload, "principal-rows-key")))},
		"a MAC made under a key the set does not hold":     {session, withValue(principalFormat + "." + run + "." + SingleSigningKey("another-key").SignFor(principalPurpose, payload))},
		"another format":                                   {session, withValue("p2." + run + "." + keys.SignFor(principalPurpose, payload))},
	} {
		if got, ok := runOf(cookies...); ok {
			t.Errorf("%s names run %q, want none", name, got)
		}
	}

	cleared, err := http.ParseSetCookie(ClearPrincipalCookie(true))
	if err != nil {
		t.Fatal(err)
	}
	if cleared.Name != PrincipalCookieName || cleared.Value != "" || cleared.MaxAge >= 0 || cleared.Path != "/" {
		t.Errorf("the principal cookie's clear is %+v, want %s emptied at / at once", cleared, PrincipalCookieName)
	}
}
