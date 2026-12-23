package oidctest

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// authorizeAt sends the authorization request a browser follows for clientID to redirect to
// redirectURI, and answers the status, the Location the issuer sent the browser to and the body,
// following no redirect.
func authorizeAt(t *testing.T, issuer *Issuer, clientID, redirectURI string) (status int, location, body string) {
	t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Get(issuer.URL() + "/authorize?" + url.Values{
		"client_id": {clientID}, "response_type": {"code"}, "redirect_uri": {redirectURI}, "state": {"state-1"},
	}.Encode())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(response.Body)
	if err = errors.Join(err, response.Body.Close()); err != nil {
		t.Fatalf("read the authorization's answer: %v", err)
	}
	return response.StatusCode, response.Header.Get("Location"), string(raw)
}

// wantRedirectedTo fails the test unless the authorization answered 302 to target with a code and
// the request's state, and nothing else in its query.
func wantRedirectedTo(t *testing.T, status int, location, body, target string) {
	t.Helper()
	sent, err := url.Parse(location)
	if err != nil {
		t.Fatalf("parse Location %q: %v", location, err)
	}
	query := sent.Query()
	sent.RawQuery = ""
	if status != http.StatusFound || sent.String() != target || query.Get("code") == "" || query.Get("state") != "state-1" {
		t.Fatalf("authorization: status %d to %q (%s), want 302 to %s with a code and state state-1", status, location, body, target)
	}
}

// wantRefusedMismatch fails the test unless the authorization was refused 400 as Google refuses a
// redirect URI its client did not register, sending the browser nowhere (RFC 6749 section
// 4.1.2.1).
func wantRefusedMismatch(t *testing.T, redirectURI string, status int, location, body string) {
	t.Helper()
	if status != http.StatusBadRequest || location != "" || !strings.Contains(body, "redirect_uri_mismatch") {
		t.Errorf("authorization to %s: status %d to %q (%s), want 400 redirect_uri_mismatch and no redirect", redirectURI, status, location, strings.TrimSpace(body))
	}
}

// TestAClientWithNoRedirectURIIsRedirectedNowhere arms the code flow for a client that registers
// no redirect URI: its authorization is refused, whatever address it names, and the browser is
// sent nowhere. A client whose callback is unregistered cannot complete a sign-in.
func TestAClientWithNoRedirectURIIsRedirectedNowhere(t *testing.T) {
	issuer := New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), "dispatch-client", "dispatch-secret")
	issuer.SignInByDefault(map[string]any{"sub": "alice@d.example", "email": "alice@d.example"})
	const foreign = "https://attacker.example/collect"
	status, location, body := authorizeAt(t, issuer, "dispatch-client", foreign)
	wantRefusedMismatch(t, foreign, status, location, body)
}

// TestALoopbackRedirectURIMatchesAtAnyPort registers a loopback IP literal callback, as a client
// that binds a port the OS chooses must: RFC 8252 section 7.3 has the issuer take it at whatever
// port the request names, and nothing else about it may differ. The browser goes to the
// registered address at that port.
func TestALoopbackRedirectURIMatchesAtAnyPort(t *testing.T) {
	issuer := New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), "broker-client", "broker-secret",
		"http://127.0.0.1/signin/callback", "http://[::1]/signin/callback")
	issuer.SignInByDefault(map[string]any{"sub": "alice@d.example", "email": "alice@d.example"})

	for _, requested := range []string{
		"http://127.0.0.1/signin/callback",
		"http://127.0.0.1:43123/signin/callback",
		"http://[::1]:43123/signin/callback",
	} {
		status, location, body := authorizeAt(t, issuer, "broker-client", requested)
		wantRedirectedTo(t, status, location, body, requested)
	}
	for _, foreign := range []string{
		"http://127.0.0.1:43123/signin/other",
		"http://localhost:43123/signin/callback",
		"http://127.0.0.2:43123/signin/callback",
		"https://127.0.0.1:43123/signin/callback",
		"http://127.0.0.1:0/signin/callback",
		"http://127.0.0.1:65536/signin/callback",
		"http://127.0.0.1:443x/signin/callback",
		"http://user@127.0.0.1:43123/signin/callback",
		"http://127.0.0.1:43123/signin/callback?next=https://attacker.example/",
		"http://attacker.example:43123/signin/callback",
	} {
		status, location, body := authorizeAt(t, issuer, "broker-client", foreign)
		wantRefusedMismatch(t, foreign, status, location, body)
	}
}
