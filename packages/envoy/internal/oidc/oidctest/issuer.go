// Package oidctest is a local OIDC issuer for tests of the code that verifies
// OIDC tokens: an httptest server answering discovery and JWKS for keys the
// test controls, the minting side a Kubernetes pod's projected service-account
// token would come from, and, once EnableCodeFlow arms it, the authorization,
// token and revocation endpoints a person's sign-in goes through
// (authorization code with optional PKCE S256, refresh token, RFC 7009
// revocation), and, once EnableDeviceFlow arms it, the device authorization
// endpoint and the device code grant a device with no browser signs in
// through (RFC 8628). It is an ordinary
// package rather than a _test.go file so the packages that need it —
// internal/oidc, internal/dispatch/api, internal/dispatch/routes,
// internal/dispatch/store, cmd/dispatch and cmd/listener — can all import it;
// Go cannot share test-only code across packages. cmd/dev-oidc-issuer serves it
// outside any test, as the local development stand-in for a cluster's issuer.
package oidctest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/internal/clock"
)

// TB is the part of *testing.T this package uses. Taking the interface keeps
// the testing package out of a non-test build.
type TB interface {
	Helper()
	Fatalf(format string, args ...any)
	Cleanup(func())
}

// Key is one signing key of the issuer: an RSA key it signs with RS256 (NewKey), or a P-256 key it
// signs with ES256 (NewES256Key). A key exists as soon as it is generated; it is only verifiable
// once Publish puts it in the served set.
type Key struct {
	kid  string
	alg  jose.SignatureAlgorithm
	priv crypto.Signer
}

// KeyID is the key's `kid`, which a test needs to mint a foreign key under the
// same id — the one shape where the key set resolves and only the signature fails.
func (k *Key) KeyID() string { return k.kid }

// NewKey generates an RS256 signing key the issuer does not serve until Publish.
func NewKey(t TB, kid string) *Key {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key %s: %v", kid, err)
	}
	return &Key{kid: kid, alg: jose.RS256, priv: priv}
}

// NewES256Key generates a P-256 signing key the issuer signs with ES256, as Identity-Aware Proxy
// signs its assertions, and does not serve until Publish.
func NewES256Key(t TB, kid string) *Key {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key %s: %v", kid, err)
	}
	return &Key{kid: kid, alg: jose.ES256, priv: priv}
}

// Issuer serves a discovery document and a key set, both under the test's control.
type Issuer struct {
	server *httptest.Server
	mux    *http.ServeMux
	// clock is what the issuer reads each of its moments from (NewOn): the wall clock (New), or a
	// test's fake. It is set before the server serves and never changes.
	clock clock.Clock

	mu                sync.Mutex
	issuerClaim       string
	discoveryStatus   int
	discoveryDelay    time.Duration
	discoveryHold     <-chan struct{}
	discoveryRequests int
	served            []jose.JSONWebKey
	jwksRequests      int
	keysStatus        int
	keysDelay         time.Duration
	keysHold          <-chan struct{}
	omitCodeFlow      bool
	omitRevocation    bool
	// tokenAuthMethods is the discovery document's token_endpoint_auth_methods_supported, no such
	// member when empty (AdvertiseTokenAuthMethods). Each issuer holds its own copy.
	tokenAuthMethods []string
	codeFlow         *codeFlow
}

// New starts an issuer on a random loopback port, serving no keys yet, whose moments are the wall
// clock's. The server is closed at cleanup.
func New(t TB) *Issuer {
	t.Helper()
	return NewOn(t, clock.Real())
}

// NewOn is New with every moment the issuer reads taken from c: when a device grant is issued, when
// it is approved and when the token endpoint is polled for it, the iat and exp of each ID token the
// token endpoint issues, the moment ExpireDeviceCodes ends the grants at, and the iat and exp of
// Claims. A test that hands it a clocktest.Fake and verifies the tokens on that fake
// (oidc.NewOn) reads no moment of the wall clock. The waits before
// an answer are not moments and stay on the wall clock (DelayDiscovery, DelayKeys,
// DelayRevocation), but the token endpoint's, which runs on the clock DelayTokenOn names and
// DelayToken makes the wall clock: a test whose issuer runs on a fake and holds the token endpoint
// back passes that fake to DelayTokenOn.
func NewOn(t TB, c clock.Clock) *Issuer {
	t.Helper()
	issuer := &Issuer{mux: http.NewServeMux(), clock: c}
	mux := issuer.mux
	mux.HandleFunc("/.well-known/openid-configuration", issuer.handleDiscovery)
	mux.HandleFunc("/keys", issuer.handleKeys)
	mux.HandleFunc("GET /authorize", issuer.handleAuthorize)
	mux.HandleFunc("POST /device_authorization", issuer.handleDeviceAuthorization)
	mux.HandleFunc("POST /token", issuer.handleToken)
	mux.HandleFunc("POST /revoke", issuer.handleRevoke)
	// The handlers read issuer.server, issuerClaim and tokenAuthMethods on the server's goroutines,
	// and a request from a process the test starts orders nothing in this one. So each is set
	// before the server serves: built unstarted, the claim taken from its listener, then started
	// (Start sets the server's URL to that address before it serves).
	issuer.server = httptest.NewUnstartedServer(mux)
	issuer.issuerClaim = "http://" + issuer.server.Listener.Addr().String()
	issuer.tokenAuthMethods = slices.Clone(googleTokenAuthMethods)
	issuer.server.Start()
	t.Cleanup(issuer.server.Close)
	return issuer
}

// URL is the issuer's base URL, which is also the `iss` it advertises and mints
// until AdvertiseIssuer says otherwise.
func (i *Issuer) URL() string { return i.server.URL }

// Handle serves handler for pattern (an http.ServeMux pattern) alongside the
// issuer's own endpoints, so a caller can add a route of its own at the
// issuer's URL: cmd/dev-oidc-issuer's control route that queues the next
// sign-in.
func (i *Issuer) Handle(pattern string, handler http.Handler) {
	i.mux.Handle(pattern, handler)
}

// PublishKey generates a key and serves it — the common case, for a test that
// only needs one working signing key.
func (i *Issuer) PublishKey(t TB, kid string) *Key {
	t.Helper()
	key := NewKey(t, kid)
	i.Publish(key)
	return key
}

// Publish adds a key to the served set.
func (i *Issuer) Publish(key *Key) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.served = append(i.served, jose.JSONWebKey{
		Key:       key.priv.Public(),
		KeyID:     key.kid,
		Algorithm: string(key.alg),
		Use:       "sig",
	})
}

// Withdraw removes the key kid from the served set, as an issuer does once that key has leaked.
func (i *Issuer) Withdraw(kid string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.served = slices.DeleteFunc(i.served, func(key jose.JSONWebKey) bool { return key.KeyID == kid })
}

// AdvertiseIssuer makes the discovery document name a different issuer than the
// URL it is served from.
func (i *Issuer) AdvertiseIssuer(issuer string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.issuerClaim = issuer
}

// FailDiscovery makes the discovery document answer with an HTTP status; a
// status of 0 makes it answer the document again.
func (i *Issuer) FailDiscovery(status int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.discoveryStatus = status
}

// DelayDiscovery makes the discovery document wait d before answering, or
// until the client hangs up, so a test can hold one discovery read in flight
// while others arrive.
func (i *Issuer) DelayDiscovery(d time.Duration) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.discoveryDelay = d
}

// DiscoveryRequests counts the discovery document's reads, whatever it
// answered, so a test can prove when discovery happened and how often.
func (i *Issuer) DiscoveryRequests() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.discoveryRequests
}

// DelayKeys makes the key-set endpoint wait before answering. A test about a
// caller that goes away mid-verification needs this: go-oidc selects between
// the caller's ctx.Done() and its own inflight fetch, and against a local
// issuer that answers in microseconds both cases are ready at once, so Go
// picks between them at random. Over a network the fetch is the slow one,
// which is the case the test means to describe.
func (i *Issuer) DelayKeys(d time.Duration) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.keysDelay = d
}

// HoldDiscovery makes the discovery document, from now on, wait until the test
// calls release or the client hangs up: an issuer slow to answer whose answer
// comes at the moment the test chooses, on a fake clock of its own, rather
// than once a span of the machine's clock has passed (DelayDiscovery). release
// lets every held answer go and every later one answer at once; the test's
// end calls it too, so no held answer outlives the test, and a second call
// does nothing. Each held read is counted as it arrives (DiscoveryRequests).
func (i *Issuer) HoldDiscovery(t TB) (release func()) {
	t.Helper()
	hold, release := newHold(t)
	i.mu.Lock()
	defer i.mu.Unlock()
	i.discoveryHold = hold
	return release
}

// HoldKeys is HoldDiscovery for the key-set endpoint: every read from now on
// waits until the test calls release or the client hangs up, and is counted
// as it arrives (JWKSFetches), so a test sees a read under way and lets it
// land when it chooses.
func (i *Issuer) HoldKeys(t TB) (release func()) {
	t.Helper()
	hold, release := newHold(t)
	i.mu.Lock()
	defer i.mu.Unlock()
	i.keysHold = hold
	return release
}

// newHold is a channel an endpoint's answer waits on and release, which closes it once, also
// when the test ends.
func newHold(t TB) (<-chan struct{}, func()) {
	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(release)
	return hold, release
}

// FailKeys makes the key-set endpoint answer with an HTTP status instead of
// the set; a status of 0 makes it answer the set again. It is an issuer whose
// JWKS cannot be read while its discovery document still reads, the outage a
// verifier reports as the issuer being unavailable rather than as a bad
// signature.
func (i *Issuer) FailKeys(status int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.keysStatus = status
}

// JWKSFetches counts key-set reads, so a test can prove a refresh happened.
func (i *Issuer) JWKSFetches() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.jwksRequests
}

// Claims is a valid projected service-account token's claim set, for a test to
// spoil one claim at a time.
func (i *Issuer) Claims(subject, audience string) map[string]any {
	now := i.clock.Now()
	return map[string]any{
		"iss": i.URL(),
		"sub": subject,
		"aud": []string{audience},
		"iat": now.Add(-time.Minute).Unix(),
		"exp": now.Add(time.Hour).Unix(),
	}
}

// Mint signs claims with key, producing the compact token a pod would present.
func (i *Issuer) Mint(t TB, key *Key, claims map[string]any) string {
	t.Helper()
	raw, err := sign(key, claims)
	if err != nil {
		t.Fatalf("mint token: %v", err)
	}
	return raw
}

func sign(key *Key, claims map[string]any) (string, error) {
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("marshal claims: %w", err)
	}
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: key.alg, Key: jose.JSONWebKey{Key: key.priv, KeyID: key.kid}},
		(&jose.SignerOptions{}).WithType("JWT"),
	)
	if err != nil {
		return "", fmt.Errorf("new signer: %w", err)
	}
	signed, err := signer.Sign(payload)
	if err != nil {
		return "", fmt.Errorf("sign claims: %w", err)
	}
	return signed.CompactSerialize()
}

func (i *Issuer) handleDiscovery(w http.ResponseWriter, r *http.Request) {
	i.mu.Lock()
	i.discoveryRequests++
	status, issuer, omitCodeFlow, omitRevocation, delay := i.discoveryStatus, i.issuerClaim, i.omitCodeFlow, i.omitRevocation, i.discoveryDelay
	tokenAuthMethods, hold := i.tokenAuthMethods, i.discoveryHold
	i.mu.Unlock()
	if !wait(r, clock.Real(), delay) || !held(r, hold) {
		return
	}
	if status != 0 {
		http.Error(w, "discovery unavailable", status)
		return
	}
	document := map[string]any{
		"issuer":                                issuer,
		"jwks_uri":                              i.server.URL + "/keys",
		"id_token_signing_alg_values_supported": []string{string(jose.RS256)},
	}
	if !omitCodeFlow {
		document["authorization_endpoint"] = i.server.URL + "/authorize"
		document["token_endpoint"] = i.server.URL + "/token"
		document["device_authorization_endpoint"] = i.server.URL + "/device_authorization"
		document["grant_types_supported"] = []string{"authorization_code", "refresh_token", deviceCodeGrantType}
		if len(tokenAuthMethods) > 0 {
			document["token_endpoint_auth_methods_supported"] = tokenAuthMethods
		}
	}
	if !omitRevocation {
		document["revocation_endpoint"] = i.server.URL + "/revoke"
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(document)
}

// wait holds an answer back for delay on c, or until the client hangs up, and reports whether the
// delay passed without cancellation. With no delay, it does not read c.
func wait(r *http.Request, c clock.Clock, delay time.Duration) bool {
	return delay <= 0 || c.Sleep(r.Context(), delay) == nil
}

// held holds an answer back until hold closes, or until the client hangs up, and reports whether
// the client is still there to answer. A nil hold holds nothing.
func held(r *http.Request, hold <-chan struct{}) bool {
	if hold == nil {
		return true
	}
	select {
	case <-hold:
		return true
	case <-r.Context().Done():
		return false
	}
}

func (i *Issuer) handleKeys(w http.ResponseWriter, r *http.Request) {
	i.mu.Lock()
	i.jwksRequests++
	set := jose.JSONWebKeySet{Keys: append([]jose.JSONWebKey(nil), i.served...)}
	delay, status, hold := i.keysDelay, i.keysStatus, i.keysHold
	i.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	if !held(r, hold) {
		return
	}
	if status != 0 {
		http.Error(w, "key set unavailable", status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(set)
}
