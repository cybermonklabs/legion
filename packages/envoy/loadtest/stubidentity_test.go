package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/loadtest/signin"
)

// The client, its secret and the Workspace domain the tests' stand-ins sign people in for.
const (
	testSignInClient = "dispatch-copy"
	testSignInSecret = "the-run's-client-secret"
	testSignInDomain = "example.com"
	testSignInBack   = "http://dispatch.test/auth/callback"
)

func mustStandInKey(t *testing.T, alg jose.SignatureAlgorithm) *standInKey {
	t.Helper()
	key, err := newStandInKey(alg)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// serveStandIn serves a stand-in issuer at an http address of its own, which is the issuer it
// names, signing its ID tokens with signer and publishing published's key set: the two are one key
// for the stand-in a run starts, and two where a test needs an issuer whose tokens its own key set
// does not verify. It answers the issuer's URL.
func serveStandIn(t *testing.T, signer, published *standInKey) string {
	t.Helper()
	server := httptest.NewUnstartedServer(nil)
	issuer := "http://" + server.Listener.Addr().String()
	stub := newStubIdentity(issuer, testSignInClient, testSignInSecret, testSignInDomain, signer)
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == stubIdentityKeysPath {
			stubIdentityJSON(w, http.StatusOK, published.set())
			return
		}
		stub.ServeHTTP(w, r)
	})
	server.Start()
	t.Cleanup(server.Close)
	return issuer
}

// noRedirects is a client that reads a redirect rather than follows it, as signin.People does, on a
// transport of its own, whose idle connections no other test's httptest.Server.Close closes.
var noRedirects = &http.Client{
	Transport:     http.DefaultTransport.(*http.Transport).Clone(),
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// authorizeAt sends the authorization the server's code flow asks for (authURL) to the stand-in
// as the person email, and answers the code its redirect carries, checking the redirect returns
// state to redirect.
func authorizeAt(t *testing.T, authURL, email, state string) string {
	t.Helper()
	at, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	q := at.Query()
	q.Set(signin.LoginHint, email)
	at.RawQuery = q.Encode()
	response, err := noRedirects.Get(at.String())
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusFound {
		t.Fatalf("the stand-in answered the authorization %s, not a redirect", response.Status)
	}
	back, err := url.Parse(response.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if got := back.Scheme + "://" + back.Host + back.Path; got != testSignInBack || back.Query().Get("state") != state {
		t.Fatalf("the stand-in redirected to %s, not to %s with the state %s", back, testSignInBack, state)
	}
	return back.Query().Get("code")
}

// signInThrough signs email in with the server's own code flow, as its /auth/start and
// /auth/callback do (internal/dispatch/routes: AuthURL, then Exchange of the code the issuer
// redirected back with), and answers the session.
func signInThrough(t *testing.T, flow *oidc.CodeFlow, email string) (oidc.Session, error) {
	t.Helper()
	ctx := t.Context()
	authURL, err := flow.AuthURL(ctx, testSignInBack, "a-state", "a-nonce")
	if err != nil {
		t.Fatalf("the server's code flow did not start a sign-in at the stand-in: %v", err)
	}
	if hd := mustQuery(t, authURL).Get("hd"); hd != testSignInDomain {
		t.Fatalf("the server's authorization names hd %q, not its domain %s", hd, testSignInDomain)
	}
	code := authorizeAt(t, authURL, email, "a-state")
	return flow.Exchange(ctx, testSignInBack, code, "a-nonce")
}

func mustQuery(t *testing.T, raw string) url.Values {
	t.Helper()
	at, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return at.Query()
}

// TestTheServersSignInSignsAPersonInAtTheStandIn: the server's own code flow in domain mode
// (oidc.CodeFlow with the Workspace domain, as cmd/dispatch's signInFlow builds it) discovers the
// stand-in, starts a sign-in there, exchanges the code its authorization endpoint redirects back
// with for an ID token it verifies against the stand-in's key set, and the domain rule Dispatch
// signs people in by (identity.DomainRule) names the person the login hint named. A second sign-in
// of the person carries the same subject, so it ends none of their sessions; the hourly
// confirmation's refresh names the person again; and a refresh token the server revoked is refused
// as Google refuses one, which ends the person's sessions (identity.Membership).
//
//nolint:paralleltest // it sends on http.DefaultTransport (oidc.CodeFlow's discovery, exchange, refresh and revocation), whose idle connections another test's httptest.Server.Close closes.
func TestTheServersSignInSignsAPersonInAtTheStandIn(t *testing.T) {
	key := mustStandInKey(t, jose.RS256)
	flow := oidc.NewCodeFlow(serveStandIn(t, key, key), testSignInClient, testSignInSecret, testSignInDomain)
	rule := identity.DomainRule{Domain: testSignInDomain}
	const email = "person-3@example.com"

	session, err := signInThrough(t, flow, email)
	if err != nil {
		t.Fatalf("the server's code exchange at the stand-in failed: %v", err)
	}
	if person, err := rule.Person(session.Claims); err != nil || person != email {
		t.Fatalf("the domain rule names %q (%v) for the stand-in's sign-in of %s", person, err, email)
	}
	again, err := signInThrough(t, flow, email)
	if err != nil {
		t.Fatal(err)
	}
	if first, second := rule.Subject(session.Claims), rule.Subject(again.Claims); first == "" || first != second {
		t.Errorf("two sign-ins of %s carry the subjects %q and %q: a second would end the first's sessions", email, first, second)
	}

	refreshed, err := flow.Refresh(t.Context(), session.RefreshToken)
	if err != nil {
		t.Fatalf("the server's refresh at the stand-in failed: %v", err)
	}
	if person, err := rule.Person(refreshed.Claims); err != nil || person != email {
		t.Errorf("the refresh names %q (%v), not %s", person, err, email)
	}
	if err := flow.Revoke(t.Context(), session.RefreshToken); err != nil {
		t.Fatalf("the server's revocation at the stand-in failed: %v", err)
	}
	if _, err := flow.Refresh(t.Context(), session.RefreshToken); !errors.Is(err, oidc.ErrGrantRefused) {
		t.Errorf("a refresh of a revoked token answered %v, want the issuer's refusal (oidc.ErrGrantRefused)", err)
	}
}

// TestTheServersSignInRefusesAnIDTokenTheStandInsKeysDoNotVerify: the negative control of the
// sign-in. An issuer at the stand-in's address whose token endpoint signs with a key its key set
// does not publish (a token of another issuer's key) signs nobody in: the server's code flow
// refuses the ID token on its signature, as it refuses one of any issuer it was not pointed at.
//
//nolint:paralleltest // it sends on http.DefaultTransport (oidc.CodeFlow's discovery, exchange and key read), whose idle connections another test's httptest.Server.Close closes.
func TestTheServersSignInRefusesAnIDTokenTheStandInsKeysDoNotVerify(t *testing.T) {
	published, other := mustStandInKey(t, jose.RS256), mustStandInKey(t, jose.RS256)
	flow := oidc.NewCodeFlow(serveStandIn(t, other, published), testSignInClient, testSignInSecret, testSignInDomain)
	session, err := signInThrough(t, flow, "person-3@example.com")
	if !errors.Is(err, oidc.ErrSignature) {
		t.Fatalf("the server's code flow took an ID token signed by a key the issuer does not publish: %+v, %v", session.Claims, err)
	}
}

// TestTheStandInRefusesWhatGoogleRefuses: an authorization of another client, or naming no
// account, sends the browser nowhere; a code is exchanged once, by the client's own secret and for
// the redirect_uri it was issued to.
func TestTheStandInRefusesWhatGoogleRefuses(t *testing.T) {
	t.Parallel()
	key := mustStandInKey(t, jose.RS256)
	issuer := serveStandIn(t, key, key)
	authorize := func(values url.Values) *http.Response {
		t.Helper()
		response, err := noRedirects.Get(issuer + stubIdentityAuthorizePath + "?" + values.Encode())
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		return response
	}
	good := url.Values{"client_id": {testSignInClient}, "response_type": {"code"}, "scope": {"openid email"},
		"redirect_uri": {testSignInBack}, "state": {"s"}, "nonce": {"n"}, signin.LoginHint: {"a@example.com"}}
	for _, bad := range []struct{ key, value string }{{"client_id", "another"}, {signin.LoginHint, ""}, {"scope", "email"}, {"redirect_uri", "/relative"}} {
		values := url.Values{}
		for k, v := range good {
			values[k] = v
		}
		values.Set(bad.key, bad.value)
		if response := authorize(values); response.StatusCode != http.StatusBadRequest || response.Header.Get("Location") != "" {
			t.Errorf("an authorization with %s=%q answered %s to %q, want 400 and no redirect", bad.key, bad.value, response.Status, response.Header.Get("Location"))
		}
	}
	code := mustQuery(t, authorize(good).Header.Get("Location")).Get("code")
	exchange := func(secret, redirect string) int {
		t.Helper()
		response, err := noRedirects.PostForm(issuer+stubIdentityTokenPath, url.Values{"grant_type": {"authorization_code"}, "code": {code},
			"redirect_uri": {redirect}, "client_id": {testSignInClient}, "client_secret": {secret}})
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		return response.StatusCode
	}
	if status := exchange("another secret", testSignInBack); status != http.StatusUnauthorized {
		t.Errorf("an exchange with another secret answered %d, want 401", status)
	}
	if status := exchange(testSignInSecret, "http://elsewhere.test/auth/callback"); status != http.StatusBadRequest {
		t.Errorf("an exchange for another redirect_uri answered %d, want 400", status)
	}
	code = mustQuery(t, authorize(good).Header.Get("Location")).Get("code")
	if status := exchange(testSignInSecret, testSignInBack); status != http.StatusOK {
		t.Fatalf("the exchange of a fresh code answered %d", status)
	}
	if status := exchange(testSignInSecret, testSignInBack); status != http.StatusBadRequest {
		t.Errorf("a second exchange of one code answered %d, want 400", status)
	}
}

// recordedPeople is the people store IAP identity records each admitted person in; Login calls
// Record alone.
type recordedPeople struct {
	auth.PeopleStore
	recorded []string
}

func (p *recordedPeople) Record(_ context.Context, email string) error {
	p.recorded = append(p.recorded, email)
	return nil
}

// iapAssertion is the assertion Identity-Aware Proxy signs for a request of email, as the copy
// would sign one with the stand-in's ES256 key: IAP's issuer, the backend's audience, a Google
// account's subject and the account's domain.
func iapAssertion(t *testing.T, key *standInKey, audience, email string) string {
	t.Helper()
	now := time.Now()
	token, err := key.sign(map[string]any{"iss": oidc.IAPIssuer, "aud": audience, "sub": "accounts.google.com:" + stubIdentitySubject(email),
		"email": email, "hd": testSignInDomain, "iat": now.Unix(), "exp": now.Add(10 * time.Minute).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// TestTheServersIAPCheckVerifiesAnAssertionOfTheStandInsKey: IAP is a stated difference of the
// copy (production runs no IAP door, and one Dispatch takes one identity mode), and this is what a
// copy run under it would verify by. The server's own IAP identity (identity.IAPIdentity over
// oidc.IAPVerifier, as cmd/dispatch's requestIdentityFor builds it), given the key set of a
// stand-in's ES256 key where IAP's fixed address would be, admits the person of an assertion that
// key signed, and refuses one another key signed, the negative control.
//
//nolint:paralleltest // it sends on http.DefaultTransport (oidc.Keys' read of the key set), whose idle connections another test's httptest.Server.Close closes.
func TestTheServersIAPCheckVerifiesAnAssertionOfTheStandInsKey(t *testing.T) {
	const audience = "/projects/123/global/backendServices/456"
	key, other := mustStandInKey(t, jose.ES256), mustStandInKey(t, jose.ES256)
	keys := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { stubIdentityJSON(w, http.StatusOK, key.set()) }))
	t.Cleanup(keys.Close)
	people := &recordedPeople{}
	iap := identity.IAPIdentity{Verifier: oidc.NewIAPVerifier(audience, oidc.NewKeysAt(keys.URL)), Rule: identity.DomainRule{Domain: testSignInDomain}, People: people}
	login := func(assertion string) (string, error) {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/whoami", nil)
		request.Header.Set(identity.IAPAssertionHeader, assertion)
		return iap.Login(request)
	}
	const email = "person-3@example.com"
	if person, err := login(iapAssertion(t, key, audience, email)); err != nil || person != email {
		t.Fatalf("the server's IAP check named %q (%v) for the stand-in key's assertion of %s", person, err, email)
	}
	if len(people.recorded) != 1 || people.recorded[0] != email {
		t.Errorf("the server's IAP check recorded %v, want %s", people.recorded, email)
	}
	if person, err := login(iapAssertion(t, other, audience, email)); !errors.Is(err, identity.ErrNoIdentity) {
		t.Errorf("the server's IAP check took an assertion of a key the set does not hold: %q, %v", person, err)
	}
}

// TestTheServersServiceTokenCheckVerifiesAProjectedTokenOfTheStandInsKey: the clusters' projected
// tokens are a stated difference of the copy (production's stack renders no
// DISPATCH_OIDC_ISSUER), and this is what a copy that set them would verify by. The server's own
// verifier of DISPATCH_OIDC_ISSUER's tokens (oidc.VerifierSet, as cmd/dispatch's
// serviceTokenVerifier builds it), pointed at an issuer that publishes a stand-in's key, takes a
// projected token that key signed for the audience, naming its service account, and refuses one
// another key signed for the same issuer, the negative control.
//
//nolint:paralleltest // it sends on http.DefaultTransport (oidc.VerifierSet's discovery and key read), whose idle connections another test's httptest.Server.Close closes.
func TestTheServersServiceTokenCheckVerifiesAProjectedTokenOfTheStandInsKey(t *testing.T) {
	const audience, account = "dispatch", "system:serviceaccount:loadtest:replay"
	key, other := mustStandInKey(t, jose.RS256), mustStandInKey(t, jose.RS256)
	server := httptest.NewUnstartedServer(nil)
	issuer := "http://" + server.Listener.Addr().String()
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case stubIdentityDiscoveryPath:
			stubIdentityJSON(w, http.StatusOK, map[string]any{"issuer": issuer, "jwks_uri": issuer + "/keys",
				"response_types_supported": []string{"id_token"}, "subject_types_supported": []string{"public"}, "id_token_signing_alg_values_supported": []string{"RS256"}})
		case "/keys":
			stubIdentityJSON(w, http.StatusOK, key.set())
		default:
			http.NotFound(w, r)
		}
	})
	server.Start()
	t.Cleanup(server.Close)
	verifiers := oidc.NewVerifierSet([]oidc.NamedIssuer{{URL: issuer}}, audience)
	projected := func(k *standInKey) string {
		now := time.Now()
		token, err := k.sign(map[string]any{"iss": issuer, "aud": audience, "sub": account, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()})
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	if _, claims, err := verifiers.Verify(t.Context(), projected(key)); err != nil || claims.Subject != account {
		t.Fatalf("the server's service-token check answered %q (%v) for the stand-in key's token of %s", claims.Subject, err, account)
	}
	if _, claims, err := verifiers.Verify(t.Context(), projected(other)); err == nil {
		t.Errorf("the server's service-token check took a token of a key the issuer does not publish: %q", claims.Subject)
	}
}

// TestStubIdentityAnswersAtTheSamplesTimesOrTheStatedFallback: with no sample the stand-in states
// its one-second fallback; a sample of Dispatch's completed sign-ins of the named day gives each
// answer's time outside Dispatch's database and roster waits; a line that is not a completed
// sign-in, or of another day, is refused by name, and so is a fallback beside a sample, and a run
// that names no client.
func TestStubIdentityAnswersAtTheSamplesTimesOrTheStatedFallback(t *testing.T) {
	t.Parallel()
	opts, err := stubIdentityArgs([]string{"-describe"})
	if err != nil {
		t.Fatal(err)
	}
	if opts.answerTime.AnswerTime != "fallback" || opts.answerTime.Latency != "1s" {
		t.Errorf("with no sample the stand-in states %+v, want the 1s fallback", opts.answerTime)
	}
	dir := t.TempDir()
	write := func(name string, lines ...string) string {
		t.Helper()
		encoded, err := json.Marshal(map[string]any{"day": "2026-12-01", "source": "Cloud Logging, Dispatch's container", "lines": lines})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, encoded, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	callback := func(at string, status, ms, dbMS, dbWaitMS int) string {
		return "time=" + at + ` msg="dispatch: request" method=GET route=/auth/callback status=` + strconv.Itoa(status) +
			" elapsed_ms=" + strconv.Itoa(ms) + " db_ms=" + strconv.Itoa(dbMS) + " db_wait_ms=" + strconv.Itoa(dbWaitMS) + " roster_wait_ms=0"
	}
	sample := write("sample.json", callback("2026-12-01T10:00:00Z", 302, 300, 100, 0), callback("2026-12-01T11:00:00Z", 302, 900, 0, 300))
	opts, err = stubIdentityArgs([]string{"-sample", sample, "-describe"})
	if err != nil {
		t.Fatal(err)
	}
	if a := opts.answerTime; a.AnswerTime != "sample" || a.Answers != 2 || a.P50Seconds != 0.2 || a.P95Seconds != 0.6 {
		t.Errorf("the sample's answer time is %+v, want 2 answers, p50 0.2s and p95 0.6s: each sign-in's time less its database work", a)
	}
	for _, bad := range []struct{ name, line, says string }{
		{"refused.json", callback("2026-12-01T10:00:00Z", 502, 300, 0, 0), "not a sign-in the server completed"},
		{"day.json", callback("2026-12-02T10:00:00Z", 302, 300, 0, 0), "not on the sample's day"},
		{"other.json", `time=2026-12-01T10:00:00Z msg="dispatch: model aid run"`, "no request line"},
	} {
		if _, err := stubIdentityArgs([]string{"-sample", write(bad.name, bad.line), "-describe"}); err == nil || !strings.Contains(err.Error(), bad.says) {
			t.Errorf("the sample line %q was taken, or refused otherwise than %q: %v", bad.line, bad.says, err)
		}
	}
	if _, err := stubIdentityArgs([]string{"-sample", sample, "-latency", "2s", "-describe"}); err == nil {
		t.Error("a fallback beside a sample was taken")
	}
	if _, err := stubIdentityArgs([]string{"-domain", testSignInDomain}); err == nil || !strings.Contains(err.Error(), "-client-id") {
		t.Errorf("a stand-in naming no client was taken: %v", err)
	}
}

// TestStubIdentityCountsATokenCallItsCallerLeftAsAbandoned: a token call whose caller leaves during
// its answer's wait gets no token, and the stand-in counts it abandoned, not answered.
func TestStubIdentityCountsATokenCallItsCallerLeftAsAbandoned(t *testing.T) {
	t.Parallel()
	stub := newStubIdentity("https://accounts.example", "client", "secret", testSignInDomain, mustStandInKey(t, jose.RS256))
	stub.latency = time.Minute
	stub.refresh["r1"] = "a@" + testSignInDomain
	server := httptest.NewServer(countStandIn(stub, log.New(io.Discard, "", 0), func(*http.Request) string { return stubIdentityKey }, stubIdentityKey))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"r1"}, "client_id": {"client"}, "client_secret": {"secret"}}
	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+stubIdentityTokenPath, strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if response, err := server.Client().Do(request); err == nil {
		_ = response.Body.Close()
		t.Fatalf("the token call was answered %d before its caller left", response.StatusCode)
	}
	want := standInServed{Alive: true, Abandoned: 1}
	for deadline := time.Now().Add(5 * time.Second); standInServedAt(t, server)[stubIdentityKey] != want; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the stand-in served %+v, want the token call abandoned", standInServedAt(t, server)[stubIdentityKey])
		}
	}
}
