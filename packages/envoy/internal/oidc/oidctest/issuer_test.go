package oidctest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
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
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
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

// TestAnAuthorizationRedirectsOnlyToARegisteredRedirectURI registers one callback: an
// authorization naming it is redirected there with its code and state, and one naming any other
// address, another path or another host or the same address with a query or fragment added, is
// refused 400 and sent nowhere.
func TestAnAuthorizationRedirectsOnlyToARegisteredRedirectURI(t *testing.T) {
	const callback = "https://dispatch.example/auth/callback"
	issuer := New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), "dispatch-client", "dispatch-secret", callback)
	issuer.SignInByDefault(map[string]any{"sub": "alice@d.example", "email": "alice@d.example"})

	status, location, body := authorizeAt(t, issuer, "dispatch-client", callback)
	wantRedirectedTo(t, status, location, body, callback)

	for _, foreign := range []string{
		"https://attacker.example/auth/callback",
		"https://dispatch.example/auth/other",
		"https://dispatch.example.attacker.example/auth/callback",
		"https://dispatch.example:8443/auth/callback",
		"http://dispatch.example/auth/callback",
		callback + "?next=https://attacker.example/",
		callback + "#fragment",
	} {
		status, location, body := authorizeAt(t, issuer, "dispatch-client", foreign)
		wantRefusedMismatch(t, foreign, status, location, body)
	}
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

// TestADeviceCodeExpires covers the one shape of the device grant no caller can reach by waiting:
// a device authorization whose life has run out. ExpireDeviceCodes ends the codes issued so far,
// so the person's approval is refused for a code that has expired, and the device's next poll is
// answered expired_token rather than kept pending for ever.
func TestADeviceCodeExpires(t *testing.T) {
	const clientID, clientSecret = "device-dev", "device-dev-client-secret"
	issuer := New(t)
	issuer.EnableDeviceFlow(issuer.PublishKey(t, "signing-key"), clientID, clientSecret)
	issuer.SignInByDefault(map[string]any{"sub": "alice@d.example", "email": "alice@d.example"})

	response, err := http.PostForm(issuer.URL()+"/device_authorization", url.Values{"client_id": {clientID}})
	if err != nil {
		t.Fatal(err)
	}
	var authorization struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
	}
	err = json.NewDecoder(response.Body).Decode(&authorization)
	response.Body.Close()
	if err != nil || authorization.DeviceCode == "" || authorization.UserCode == "" {
		t.Fatalf("the device authorization answered %+v (%v), want a device code and a user code", authorization, err)
	}

	issuer.ExpireDeviceCodes()

	if err := issuer.ApproveDeviceCode(authorization.UserCode); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Errorf("approving the expired user code: %v, want a refusal saying it has expired", err)
	}
	response, err = http.PostForm(issuer.URL()+"/token", url.Values{
		"grant_type": {deviceCodeGrantType}, "device_code": {authorization.DeviceCode},
		"client_id": {clientID}, "client_secret": {clientSecret},
	})
	if err != nil {
		t.Fatal(err)
	}
	var answer struct {
		Error string `json:"error"`
	}
	err = json.NewDecoder(response.Body).Decode(&answer)
	status := response.StatusCode
	response.Body.Close()
	if err != nil || status != http.StatusBadRequest || answer.Error != "expired_token" {
		t.Fatalf("the poll after the device code expired: status %d, %+v (%v), want 400 expired_token", status, answer, err)
	}
}

const (
	refreshClientID     = "dispatch-client"
	refreshClientSecret = "dispatch-secret"
	refreshCallback     = "https://dispatch.example/auth/callback"
)

// refreshIssuer is an issuer serving the code flow for one client, which signs in whoever the
// test queues.
func refreshIssuer(t *testing.T) *Issuer {
	t.Helper()
	issuer := New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), refreshClientID, refreshClientSecret, refreshCallback)
	return issuer
}

// tokenAnswer is what the token endpoint answered: a grant's ID token and refresh token, or a
// refusal's OAuth error.
type tokenAnswer struct {
	IDToken      string `json:"id_token"`
	RefreshToken string `json:"refresh_token"`
	Error        string `json:"error"`
}

// postToken sends form to the token endpoint as the client, bounded by the test's wait, and
// answers the status and what the body holds; a body that is no JSON object answers no field.
func postToken(t *testing.T, issuer *Issuer, form url.Values) (int, tokenAnswer) {
	t.Helper()
	form.Set("client_id", refreshClientID)
	form.Set("client_secret", refreshClientSecret)
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, issuer.URL()+"/token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST /token (%s): %v", form.Get("grant_type"), err)
	}
	defer response.Body.Close()
	var answer tokenAnswer
	raw, _ := io.ReadAll(response.Body)
	_ = json.Unmarshal(raw, &answer)
	return response.StatusCode, answer
}

// signInAt completes one sign-in of email, as a browser and the client's callback do, and answers
// the refresh token the code exchange issued.
func signInAt(t *testing.T, issuer *Issuer, email string) string {
	t.Helper()
	issuer.SignInAs(map[string]any{"sub": "subject-of-" + email, "email": email})
	status, location, body := authorizeAt(t, issuer, refreshClientID, refreshCallback)
	wantRedirectedTo(t, status, location, body, refreshCallback)
	sent, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	status, answer := postToken(t, issuer, url.Values{
		"grant_type": {"authorization_code"}, "code": {sent.Query().Get("code")}, "redirect_uri": {refreshCallback},
	})
	if status != http.StatusOK || answer.RefreshToken == "" {
		t.Fatalf("%s's code exchange: status %d, %+v, want 200 with a refresh token", email, status, answer)
	}
	return answer.RefreshToken
}

// refresh answers the status and answer of one refresh with token.
func refresh(t *testing.T, issuer *Issuer, token string) (int, tokenAnswer) {
	t.Helper()
	return postToken(t, issuer, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token}})
}

// wantServed fails the test unless the refresh with token is granted a fresh ID token.
func wantServed(t *testing.T, issuer *Issuer, whose, token string) {
	t.Helper()
	if status, answer := refresh(t, issuer, token); status != http.StatusOK || answer.IDToken == "" {
		t.Errorf("%s: status %d, error %q, ID token %t, want 200 with an ID token", whose, status, answer.Error, answer.IDToken != "")
	}
}

// wantRefused fails the test unless the refresh with token is answered status, and, with code,
// that OAuth error.
func wantRefused(t *testing.T, issuer *Issuer, whose, token string, status int, code string) {
	t.Helper()
	if got, answer := refresh(t, issuer, token); got != status || answer.Error != code || answer.IDToken != "" {
		t.Errorf("%s: status %d, error %q, ID token %t, want %d %q and no ID token", whose, got, answer.Error, answer.IDToken != "", status, code)
	}
}

// TestRefuseRefreshOfRefusesThatPersonsEarlierTokensAlone refuses ada's refresh, as Google does
// once her account is suspended: every refresh token issued to her before the call answers
// invalid_grant, bob's is still served, and the token of a sign-in she completes afterwards is
// served, while the earlier one stays refused. The address is matched whatever its case, as
// Google's addresses are.
func TestRefuseRefreshOfRefusesThatPersonsEarlierTokensAlone(t *testing.T) {
	issuer := refreshIssuer(t)
	ada := signInAt(t, issuer, "ada@example.com")
	adaAgain := signInAt(t, issuer, "ada@example.com")
	bob := signInAt(t, issuer, "bob@example.com")

	issuer.RefuseRefreshOf("Ada@Example.com")

	wantRefused(t, issuer, "ada's first refresh token after the refusal", ada, http.StatusBadRequest, "invalid_grant")
	wantRefused(t, issuer, "ada's second refresh token after the refusal", adaAgain, http.StatusBadRequest, "invalid_grant")
	wantServed(t, issuer, "bob's refresh token after ada's refusal", bob)
	adaLater := signInAt(t, issuer, "ada@example.com")
	wantServed(t, issuer, "the refresh token of ada's sign-in after the refusal", adaLater)
	wantRefused(t, issuer, "ada's first refresh token after her later sign-in", ada, http.StatusBadRequest, "invalid_grant")
}

// TestDelayRefreshOfHoldsBackThatPersonsRefreshesAlone holds ada's refreshes back, as a Google
// slow to answer one account: each refresh of a token issued to her waits the span on the wall
// clock and is then granted, while bob's refresh and ada's own sign-in are not held, and a span of
// zero holds hers back no more.
func TestDelayRefreshOfHoldsBackThatPersonsRefreshesAlone(t *testing.T) {
	issuer := refreshIssuer(t)
	ada := signInAt(t, issuer, "ada@example.com")
	bob := signInAt(t, issuer, "bob@example.com")

	const held = 300 * time.Millisecond
	issuer.DelayRefreshOf("ada@example.com", held)
	started := time.Now()
	wantServed(t, issuer, "ada's held refresh", ada)
	if took := time.Since(started); took < held {
		t.Errorf("ada's refresh answered after %s, want at least the %s it is held", took, held)
	}

	// An hour is past the test's own bound, so a refresh held that long would fail the request
	// rather than answer.
	issuer.DelayRefreshOf("ada@example.com", time.Hour)
	wantServed(t, issuer, "bob's refresh while ada's are held an hour", bob)
	adaLater := signInAt(t, issuer, "ada@example.com")
	issuer.DelayRefreshOf("ada@example.com", 0)
	wantServed(t, issuer, "ada's refresh once the hold is lifted", ada)
	wantServed(t, issuer, "the refresh token of ada's sign-in during the hold, once it is lifted", adaLater)
}

// TestFailRefreshOfAnswersThatPersonsRefreshesAlone makes ada's refreshes fail, as a Google that
// cannot answer for one account: each refresh of a token issued to her, before or after the call,
// answers the status with no OAuth error, while bob's refresh and ada's own sign-in are served, and
// a status of zero serves hers again.
func TestFailRefreshOfAnswersThatPersonsRefreshesAlone(t *testing.T) {
	issuer := refreshIssuer(t)
	ada := signInAt(t, issuer, "ada@example.com")
	bob := signInAt(t, issuer, "bob@example.com")

	issuer.FailRefreshOf("ada@example.com", http.StatusServiceUnavailable)

	wantRefused(t, issuer, "ada's refresh while hers fail", ada, http.StatusServiceUnavailable, "")
	wantServed(t, issuer, "bob's refresh while ada's fail", bob)
	adaLater := signInAt(t, issuer, "ada@example.com")
	wantRefused(t, issuer, "the refresh token of ada's sign-in while hers fail", adaLater, http.StatusServiceUnavailable, "")

	issuer.FailRefreshOf("ada@example.com", 0)
	wantServed(t, issuer, "ada's refresh once hers no longer fail", ada)
	wantServed(t, issuer, "the refresh token of ada's later sign-in once hers no longer fail", adaLater)
}
