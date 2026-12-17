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
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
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

// codeFlowClient is one confidential client the code flow serves: its secret,
// the key the ID tokens issued to it are signed with, the redirect URIs it
// registered, the only addresses an authorization sends the browser back to,
// and whether the device authorization grant is armed for it
// (EnableDeviceFlow), which the clients EnableCodeFlow arms it for do not serve.
type codeFlowClient struct {
	key          *Key
	clientSecret string
	redirectURIs []*url.URL
	deviceGrant  bool
}

// codeFlow is the state of the authorization and token endpoints: the
// confidential clients they serve, keyed by client id, the sign-ins queued for
// the next authorization requests and the one used when none is queued, and
// the codes and refresh tokens issued. Everything that is not a client's own is
// the issuer's, shared by every client it serves: one queue of sign-ins, one
// token failure, one revocation state, and one set of the people whose
// refreshes are held back or failed.
type codeFlow struct {
	clients         map[string]*codeFlowClient
	queued          []map[string]any
	signInByDefault map[string]any
	codes           map[string]codeGrant
	grants          map[string]*refreshGrant
	deviceCodes     map[string]*deviceGrant
	refreshes       int
	token           tokenFailure
	// tokenRequests is each token request's client authentication (TokenRequests).
	tokenRequests []string
	// tokenDelay and tokenClock are how long the token endpoint waits before it answers and
	// the clock it waits on (DelayTokenOn).
	tokenDelay time.Duration
	tokenClock clock.Clock
	// tokenBodyDelay and tokenBodyClock hold back part of a granted answer (SlowTokenBodyOn).
	tokenBodyDelay time.Duration
	tokenBodyClock clock.Clock
	revocation     revocation
	// omitRefresh makes a code exchange answer with no refresh token
	// (OmitRefreshTokens).
	omitRefresh bool
	// spoil changes the claims of every ID token the token endpoint mints,
	// after the issuer has filled them in (SpoilIDTokens).
	spoil func(claims map[string]any)
	// refreshDelays and refreshFailures are how long the refreshes of a person's tokens wait
	// (DelayRefreshOf) and the status they answer instead of a grant (FailRefreshOf), each keyed
	// by the person's address lowercased (personKey).
	refreshDelays   map[string]time.Duration
	refreshFailures map[string]int
}

// tokenFailure is how the token endpoint answers every grant instead of
// granting it, when FailToken, DropToken, CutToken, ResetToken or StallToken
// set it: status with code as the body's OAuth error; with drop, closing the
// connection unanswered; or, with cut, answering status and a body it breaks
// off part of the way through, by closing the connection (cutClose),
// resetting it (cutReset) or sending nothing more (cutStall).
type tokenFailure struct {
	status int
	code   string
	drop   bool
	cut    cutAnswer
}

// cutAnswer is how the token endpoint breaks off a body it promised 200 bytes
// of, after sending 10: none is a whole answer.
type cutAnswer int

const (
	cutNone cutAnswer = iota
	cutClose
	cutReset
	cutStall
)

// revocation is the state of the revocation endpoint: every token the client
// sent it, in order, whatever it answered; the status and OAuth error code it
// answers instead of revoking, when FailRevocation set one; where it redirects
// instead, when RedirectRevocation set it; and how long it waits before
// answering.
type revocation struct {
	requests []string
	status   int
	code     string
	redirect string
	delay    time.Duration
}

// codeGrant is one authorization code: the client it was issued to, the person
// it signs in, the nonce and redirect URI of the authorization request that
// issued it, and the PKCE S256 code_challenge that request carried, empty when
// it carried none.
type codeGrant struct {
	clientID    string
	claims      map[string]any
	nonce       string
	redirectURI string
	challenge   string
}

// refreshGrant is one refresh token: the client it was issued to, the claims
// each refresh's ID token carries, which UpdateGrants changes the way a pool
// changes a user, the email of the sign-in it was issued to, which
// RefuseRefreshOf, DelayRefreshOf and FailRefreshOf name it by, and whether
// RevokeGrants or RefuseRefreshOf has ended it.
type refreshGrant struct {
	clientID string
	claims   map[string]any
	email    string
	revoked  bool
}

// deviceGrant is one device authorization (RFC 8628): the client it was issued
// to, the user code a person types in to approve it, the claims of the sign-in
// that approved it, nil while nobody has, and the moment it stops being
// answered.
type deviceGrant struct {
	clientID string
	userCode string
	claims   map[string]any
	expires  time.Time
}

const (
	// deviceCodeGrantType is RFC 8628's grant type, which x/oauth2 spells in a
	// package its users cannot import.
	deviceCodeGrantType = "urn:ietf:params:oauth:grant-type:device_code"
	// deviceCodeLifetime is how long a device code is answered for, the span
	// the device authorization answer reports as expires_in. ExpireDeviceCodes
	// ends the codes issued so far without a test waiting it out.
	deviceCodeLifetime = 10 * time.Minute
	// devicePollInterval is the interval, in seconds, the device authorization
	// answer asks the device to poll at. Nothing enforces it — a poll that
	// arrives sooner is answered, never slow_down — so a test polls as fast as
	// it likes; it is one second rather than Google's five so that a client
	// that does honour it still finishes a test quickly.
	devicePollInterval = 1
	// userCodeAlphabet is what a user code is drawn from: capitals with no
	// vowel, so no code reads as a word, and none of the letters a person
	// confuses with a digit while typing one in.
	userCodeAlphabet = "BCDFGHJKLMNPQRSTVWXZ"
)

// googleTokenAuthMethods is the token_endpoint_auth_methods_supported of Google's discovery
// document, in its order, as https://accounts.google.com/.well-known/openid-configuration read
// on 2026-11-20: the issuer lists it until AdvertiseTokenAuthMethods says otherwise.
var googleTokenAuthMethods = []string{"client_secret_post", "client_secret_basic"}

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
// (oidc.NewOn) reads no moment of the wall clock. The waits before an answer are not moments and
// stay on the wall clock (DelayDiscovery, DelayKeys, DelayRevocation, DelayRefreshOf), but the
// token endpoint's, which runs on the clock DelayTokenOn names and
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

// EnableCodeFlow arms the authorization and token endpoints for one
// confidential client, signing every ID token they issue to it with key (which
// the caller publishes). redirectURIs are the client's registered redirect
// URIs, as a client registers its own at Google: an authorization naming any
// other is refused 400 redirect_uri_mismatch and sends the browser nowhere
// (RFC 6749 section 4.1.2.1), so a client that registers none signs nobody
// in. A registered loopback IP literal URI with no port is taken at any port
// the request names (RFC 8252 section 7.3), for a server that binds a port the
// OS chooses after the issuer starts. EnableCodeFlow panics on a redirect URI
// ParseRedirectURI refuses, as regexp.MustCompile panics on a bad pattern: it
// is the caller's own mistake.
//
// Call it again with another client id to serve that client too: one issuer
// holds a set of clients keyed by client id, each with its own secret, signing
// key and redirect URIs, while the queued sign-ins, the token failure and the
// revocation state stay the issuer's own, shared by all of them. A client id
// already served is replaced, and the codes and refresh tokens already issued
// stand; a code or a refresh token is exchanged only by the client it was
// issued to.
func (i *Issuer) EnableCodeFlow(key *Key, clientID, clientSecret string, redirectURIs ...string) {
	registered := make([]*url.URL, len(redirectURIs))
	for at, raw := range redirectURIs {
		parsed, err := ParseRedirectURI(raw)
		if err != nil {
			panic("oidctest: EnableCodeFlow for " + clientID + ": " + err.Error())
		}
		registered[at] = parsed
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.enableClient(&codeFlowClient{key: key, clientSecret: clientSecret, redirectURIs: registered}, clientID)
}

// EnableDeviceFlow arms the device authorization endpoint and the device code
// grant for one confidential client, the way EnableCodeFlow arms the
// authorization and token endpoints, and on the same terms: the client's own
// signing key and secret, the issuer's own queued sign-ins. A client id
// already served is replaced, so a client serves the device grant or the code
// flow, not both, as a Google client registered for limited-input devices is
// not the one a browser signs in at: it registers no redirect URI. The device
// codes it issues are approved by ApproveDeviceCode.
func (i *Issuer) EnableDeviceFlow(key *Key, clientID, clientSecret string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.enableClient(&codeFlowClient{key: key, clientSecret: clientSecret, deviceGrant: true}, clientID)
}

// enableClient serves client as clientID. The caller holds i.mu.
func (i *Issuer) enableClient(client *codeFlowClient, clientID string) {
	if i.codeFlow == nil {
		i.codeFlow = &codeFlow{
			clients:         map[string]*codeFlowClient{},
			codes:           map[string]codeGrant{},
			grants:          map[string]*refreshGrant{},
			deviceCodes:     map[string]*deviceGrant{},
			refreshDelays:   map[string]time.Duration{},
			refreshFailures: map[string]int{},
		}
	}
	i.codeFlow.clients[clientID] = client
}

// ParseRedirectURI reads raw as a redirect URI a client may register: an
// absolute http or https URL naming a host, with no fragment (RFC 6749 section
// 3.1.2). cmd/dev-oidc-issuer refuses a --code-flow callback with its error.
func ParseRedirectURI(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	switch {
	case err != nil || parsed.Scheme != "http" && parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.Opaque != "":
		return nil, fmt.Errorf("the redirect URI %q is not an absolute http or https URL", raw)
	case parsed.Fragment != "" || strings.Contains(raw, "#"):
		return nil, fmt.Errorf("the redirect URI %q carries a fragment", raw)
	}
	return parsed, nil
}

// redirectTarget is where an authorization naming requested sends the browser:
// the registered redirect URI that requested is, character for character, or,
// for a registered loopback IP literal URI with no port, that URI at the port
// requested names, when nothing else of requested differs from it. ok is false
// for any other address. The target is built from the registered URI, never
// from requested: only the port, read as a number, comes from the request.
func (c *codeFlowClient) redirectTarget(requested string) (target url.URL, ok bool) {
	asked, err := url.Parse(requested)
	if err != nil {
		return url.URL{}, false
	}
	for _, registered := range c.redirectURIs {
		if requested == registered.String() {
			return *registered, true
		}
		if registered.Port() != "" || !loopbackIP(registered.Hostname()) {
			continue
		}
		port, err := strconv.Atoi(asked.Port())
		if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != asked.Port() {
			continue
		}
		withoutPort := *asked
		withoutPort.Host = strings.TrimSuffix(asked.Host, ":"+asked.Port())
		if withoutPort.String() != registered.String() {
			continue
		}
		target = *registered
		target.Host = net.JoinHostPort(registered.Hostname(), strconv.Itoa(port))
		return target, true
	}
	return url.URL{}, false
}

// loopbackIP reports whether host is an IP literal for a loopback address, as
// RFC 8252 section 7.3 names the redirect URIs whose port an issuer must let a
// request choose. A name, localhost included, is not one (section 8.3).
func loopbackIP(host string) bool {
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Zone() == "" && !addr.Is4In6() && addr.IsLoopback()
}

// OmitCodeFlowEndpoints makes the discovery document name no authorization or
// token endpoint, the shape of an issuer that offers no sign-in.
func (i *Issuer) OmitCodeFlowEndpoints() {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.omitCodeFlow = true
}

// OmitRevocationEndpoint makes the discovery document name no revocation
// endpoint, the shape of an issuer that offers no token revocation.
func (i *Issuer) OmitRevocationEndpoint() {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.omitRevocation = true
}

// AdvertiseTokenAuthMethods makes the discovery document list methods as its
// token_endpoint_auth_methods_supported (RFC 8414 section 2), how the token endpoint takes a
// client's credentials, in place of Google's list, which it names until then. With no methods
// the document names no such member, the shape of an issuer that does not say. Whatever it
// lists, the token endpoint takes the client's secret by HTTP Basic or in the form, as Google's
// and Cognito's do, and TokenRequests records which one each request used.
func (i *Issuer) AdvertiseTokenAuthMethods(methods ...string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.tokenAuthMethods = slices.Clone(methods)
}

// FailToken makes the token endpoint answer every grant, a code exchange or a
// refresh, with status instead of granting it, with code as the body's OAuth
// error when code is not empty: 400 invalid_grant is an issuer refusing the
// refresh token, a 5xx, a 408 or a 429 one that cannot answer now. A status of 0
// makes it grant again, and undoes DropToken too.
func (i *Issuer) FailToken(status int, code string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.token = tokenFailure{status: status, code: code}
}

// DropToken makes the token endpoint close every connection a grant arrives
// on without answering: a client sees a transport failure, as it does when
// the issuer's network path breaks mid-request. FailToken(0, "") undoes it.
func (i *Issuer) DropToken() {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.token = tokenFailure{drop: true}
}

// CutToken makes the token endpoint answer every grant with status and a body
// cut off: it promises 200 bytes, sends 10 and closes the connection, as an
// issuer does that fails part of the way through its answer. A client reads the
// status and then fails to read the body. FailToken(0, "") undoes it.
func (i *Issuer) CutToken(status int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.token = tokenFailure{status: status, cut: cutClose}
}

// ResetToken is CutToken with the connection reset (a TCP RST) after the 10
// bytes, where CutToken closes it. FailToken(0, "") undoes it.
func (i *Issuer) ResetToken(status int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.token = tokenFailure{status: status, cut: cutReset}
}

// StallToken is CutToken with nothing more sent after the 10 bytes until the
// client hangs up, so the client's own timeout ends its read of the body.
// FailToken(0, "") undoes it.
func (i *Issuer) StallToken(status int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.token = tokenFailure{status: status, cut: cutStall}
}

// DelayToken makes the token endpoint wait d on the wall clock before it answers each grant.
func (i *Issuer) DelayToken(d time.Duration) {
	i.DelayTokenOn(clock.Real(), d)
}

// DelayTokenOn makes the token endpoint wait d on c before it answers each grant, or until the
// client hangs up. The answer is the grant or refusal the issuer's state gives once the wait ends.
func (i *Issuer) DelayTokenOn(c clock.Clock, d time.Duration) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.tokenClock, i.codeFlow.tokenDelay = c, d
}

// SlowTokenBodyOn flushes the headers and the first part of each granted token response,
// then waits d on c or until the client hangs up before sending the rest.
// Call SlowTokenBodyOn(c, 0) to stop delaying responses.
func (i *Issuer) SlowTokenBodyOn(c clock.Clock, d time.Duration) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.tokenBodyClock, i.codeFlow.tokenBodyDelay = c, d
}

// TokenRequests is how every request the token endpoint has received authenticated its client,
// in order, whatever it answered, each named as token_endpoint_auth_methods_supported names it:
// client_secret_basic for HTTP Basic, client_secret_post for the client's secret in the form,
// and none for neither. A client that asks once by HTTP Basic and again in the form is two
// entries.
func (i *Issuer) TokenRequests() []string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return slices.Clone(i.codeFlow.tokenRequests)
}

// FailRevocation makes the revocation endpoint answer status, with code as the
// body's OAuth error when code is not empty, instead of revoking; a status of 0
// makes it revoke again. Cognito answers 400 invalid_request to a client with
// revocation turned off.
func (i *Issuer) FailRevocation(status int, code string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.revocation.status, i.codeFlow.revocation.code = status, code
}

// DelayRevocation makes the revocation endpoint wait d before answering, or
// until the client hangs up: a pool that accepts the connection and does not
// answer.
func (i *Issuer) DelayRevocation(d time.Duration) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.revocation.delay = d
}

// RedirectRevocation makes the revocation endpoint answer 307 to target
// instead of revoking: a client that follows it re-sends the token there.
func (i *Issuer) RedirectRevocation(target string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.revocation.redirect = target
}

// RevocationRequests is every token the client has sent the revocation
// endpoint, in order, whatever it answered.
func (i *Issuer) RevocationRequests() []string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]string(nil), i.codeFlow.revocation.requests...)
}

// OmitRefreshTokens makes every code exchange from now on answer with no
// refresh token, as Google does for a sign-in that did not ask for offline
// access.
func (i *Issuer) OmitRefreshTokens() {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.omitRefresh = true
}

// SpoilIDTokens makes change rewrite the claims of every ID token the token
// endpoint mints from now on, after the issuer has set iss, aud, iat, exp and
// the nonce, so a test can spoil one of them in a token the code flow
// otherwise issues as usual. A nil change mints them unspoiled again.
func (i *Issuer) SpoilIDTokens(change func(claims map[string]any)) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.spoil = change
}

// SignInAs queues the claims the next authorization request signs in with: the
// person who completes the sign-in at the identity provider. The issuer adds
// iss, aud, iat, exp and the request's nonce when it mints the ID token.
func (i *Issuer) SignInAs(claims map[string]any) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.queued = append(i.codeFlow.queued, maps.Clone(claims))
}

// SignInByDefault sets the claims an authorization request signs in with when
// SignInAs has queued none, so every sign-in completes as that person until a
// queued one takes a turn. Without it, such a request is refused.
func (i *Issuer) SignInByDefault(claims map[string]any) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.signInByDefault = maps.Clone(claims)
}

// UpdateGrants changes the claims every refresh token issued so far answers
// with, as a pool does when a user's groups change.
func (i *Issuer) UpdateGrants(change func(claims map[string]any)) {
	i.mu.Lock()
	defer i.mu.Unlock()
	for _, grant := range i.codeFlow.grants {
		change(grant.claims)
	}
}

// RevokeGrants ends every refresh token issued so far: the next refresh with any
// of them answers invalid_grant, as a pool does for a disabled or deleted user.
func (i *Issuer) RevokeGrants() {
	i.mu.Lock()
	defer i.mu.Unlock()
	for _, grant := range i.codeFlow.grants {
		grant.revoked = true
	}
}

// RefuseRefreshOf ends every refresh token issued so far to a sign-in whose email is email,
// whatever its case: the next refresh with any of them answers invalid_grant, as Google does once
// the account is suspended or deleted. The refresh token of a sign-in that address completes
// afterwards is served, and so is every other person's. An empty email refuses nothing.
func (i *Issuer) RefuseRefreshOf(email string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	for _, grant := range i.codeFlow.grants {
		if email != "" && personKey(grant.email) == personKey(email) {
			grant.revoked = true
		}
	}
}

// DelayRefreshOf makes each refresh with a token issued to a sign-in whose email is email, whatever
// its case, before or after the call, wait d on the wall clock after any wait DelayToken set, or
// until the client hangs up, and then answer as the issuer's state gives: a Google slow to answer
// for one account. Every other grant, that person's own sign-in included, waits no longer. A d of
// zero holds that person's refreshes back no more, and an empty email holds back nobody's.
func (i *Issuer) DelayRefreshOf(email string, d time.Duration) {
	i.mu.Lock()
	defer i.mu.Unlock()
	setForPerson(i.codeFlow.refreshDelays, email, d)
}

// FailRefreshOf makes each refresh with a token issued to a sign-in whose email is email, whatever
// its case, before or after the call, answer status with no OAuth error instead of a grant: a 5xx,
// a 408 or a 429 is a Google that cannot answer for that account now. Every other grant, that
// person's own sign-in included, is answered as before. A status of zero serves that person's
// refreshes again, and an empty email fails nobody's.
func (i *Issuer) FailRefreshOf(email string, status int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	setForPerson(i.codeFlow.refreshFailures, email, status)
}

// setForPerson sets email's entry of byPerson to value, or removes it for the zero value. An empty
// email names nobody, so it sets nothing.
func setForPerson[V comparable](byPerson map[string]V, email string, value V) {
	if email == "" {
		return
	}
	var zero V
	if value == zero {
		delete(byPerson, personKey(email))
		return
	}
	byPerson[personKey(email)] = value
}

// personKey is the key of a person's address in the per-person refresh state: the address
// lowercased, since Google's addresses name one account whatever their case.
func personKey(email string) string {
	return strings.ToLower(email)
}

// Refreshes counts the refresh-token grants the token endpoint has answered,
// successful or not.
func (i *Issuer) Refreshes() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.codeFlow.refreshes
}

// ApproveDeviceCode approves the device authorization whose user code a person
// has typed in, signing it in as the next person SignInAs queued or, with none
// queued, the one SignInByDefault set, the way an authorization request signs
// one in. The user code is read as the person types it, whatever its case and
// surrounding space. A user code no device authorization is waiting on, one
// approved already and one whose device code has expired are each refused, as
// is an approval with nobody to sign in. It takes no TB because a command
// calls it: cmd/dev-oidc-issuer's control route that approves a user code.
func (i *Issuer) ApproveDeviceCode(userCode string) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	typed := strings.ToUpper(strings.TrimSpace(userCode))
	if i.codeFlow == nil {
		return fmt.Errorf("no device authorization is waiting on the user code %q", typed)
	}
	flow := i.codeFlow
	for _, grant := range flow.deviceCodes {
		if grant.userCode != typed {
			continue
		}
		switch {
		case grant.claims != nil:
			return fmt.Errorf("the user code %q was approved already", typed)
		case !i.clock.Now().Before(grant.expires):
			return fmt.Errorf("the user code %q has expired", typed)
		case len(flow.queued) > 0:
			grant.claims, flow.queued = flow.queued[0], flow.queued[1:]
		case flow.signInByDefault != nil:
			grant.claims = maps.Clone(flow.signInByDefault)
		default:
			return errors.New("no sign-in queued (SignInAs) and no default (SignInByDefault)")
		}
		return nil
	}
	return fmt.Errorf("no device authorization is waiting on the user code %q", typed)
}

// ExpireDeviceCodes ends every device authorization issued so far: the next
// poll with any of their device codes answers expired_token, as one does once
// the person took longer than deviceCodeLifetime to approve it.
func (i *Issuer) ExpireDeviceCodes() {
	i.mu.Lock()
	defer i.mu.Unlock()
	past := i.clock.Now().Add(-time.Second)
	for _, grant := range i.codeFlow.deviceCodes {
		grant.expires = past
	}
}

// Authorize follows authURL the way a browser does through the identity
// provider's sign-in, and returns the code and state the issuer redirects back
// with. The person signed in is the one SignInAs queued, or, when none is
// queued, the one SignInByDefault set.
func (i *Issuer) Authorize(t TB, authURL string) (code, state string) {
	t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Get(authURL)
	if err != nil {
		t.Fatalf("GET %s: %v", authURL, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusFound {
		t.Fatalf("GET %s: status %d, want 302", authURL, response.StatusCode)
	}
	location, err := url.Parse(response.Header.Get("Location"))
	if err != nil {
		t.Fatalf("parse authorization redirect %q: %v", response.Header.Get("Location"), err)
	}
	return location.Query().Get("code"), location.Query().Get("state")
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

// handleAuthorize issues a code for the next queued sign-in, or else the person
// SignInByDefault set, and redirects to the client's registered redirect URI
// the request names (codeFlowClient.redirectTarget) with it and the request's
// state. A redirect_uri the client did not register is refused 400
// redirect_uri_mismatch, as Google refuses one, before any code is issued or
// queued sign-in spent, and the browser is sent nowhere. It records the client
// the code is for, the request's redirect_uri, which the exchange must repeat,
// its nonce, for the ID token, and its PKCE code_challenge, which only the S256
// method may carry: a challenge by any other method, plain included, is a bad
// request, so a client that sends one never gets a code to exchange.
func (i *Issuer) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	i.mu.Lock()
	defer i.mu.Unlock()
	flow := i.codeFlow
	if flow == nil {
		http.Error(w, "code flow not enabled", http.StatusNotFound)
		return
	}
	clientID := query.Get("client_id")
	client := flow.clients[clientID]
	if client == nil || query.Get("response_type") != "code" || query.Get("redirect_uri") == "" {
		http.Error(w, "bad authorization request", http.StatusBadRequest)
		return
	}
	target, registered := client.redirectTarget(query.Get("redirect_uri"))
	switch {
	case !registered:
		http.Error(w, "redirect_uri_mismatch: the redirect_uri is not one the client registered", http.StatusBadRequest)
		return
	case query.Has("code_challenge") && (query.Get("code_challenge") == "" || query.Get("code_challenge_method") != "S256"):
		http.Error(w, "bad authorization request: code_challenge must be S256", http.StatusBadRequest)
		return
	case len(flow.queued) == 0 && flow.signInByDefault == nil:
		http.Error(w, "no sign-in queued (SignInAs) and no default (SignInByDefault)", http.StatusBadRequest)
		return
	}
	var claims map[string]any
	switch {
	case len(flow.queued) > 0:
		claims = flow.queued[0]
		flow.queued = flow.queued[1:]
	default:
		claims = maps.Clone(flow.signInByDefault)
	}
	code := randomValue()
	flow.codes[code] = codeGrant{clientID: clientID, claims: claims, nonce: query.Get("nonce"), redirectURI: query.Get("redirect_uri"), challenge: query.Get("code_challenge")}
	// The registered URI's own query is kept, and the code and state follow the "?" that ends
	// the URI's path, so nothing the request sent reaches the scheme, host or path.
	values := target.Query()
	values.Set("code", code)
	values.Set("state", query.Get("state"))
	target.RawQuery, target.ForceQuery = "", false
	http.Redirect(w, r, target.String()+"?"+values.Encode(), http.StatusFound)
}

// handleDeviceAuthorization answers a device authorization request (RFC 8628
// section 3.1) as Google's does: the client names itself and the scope it
// wants, and the answer is the device code it polls the token endpoint with,
// the user code a person types in, where they type it, and how long the codes
// live. The request carries no secret, as the device holds none it can keep;
// a client the issuer does not serve the device grant for is invalid_client,
// and so is one it serves only the code flow for.
func (i *Issuer) handleDeviceAuthorization(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		tokenError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	flow := i.codeFlow
	if flow == nil {
		http.Error(w, "code flow not enabled", http.StatusNotFound)
		return
	}
	client, served := flow.clients[r.PostForm.Get("client_id")]
	if !served || !client.deviceGrant {
		tokenError(w, http.StatusUnauthorized, "invalid_client")
		return
	}
	deviceCode, userCode := randomValue(), randomUserCode()
	flow.deviceCodes[deviceCode] = &deviceGrant{
		clientID: r.PostForm.Get("client_id"),
		userCode: userCode,
		expires:  i.clock.Now().Add(deviceCodeLifetime),
	}
	verification := i.server.URL + "/device"
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"device_code":               deviceCode,
		"user_code":                 userCode,
		"verification_uri":          verification,
		"verification_uri_complete": verification + "?user_code=" + url.QueryEscape(userCode),
		"expires_in":                int(deviceCodeLifetime.Seconds()),
		"interval":                  devicePollInterval,
	})
}

func tokenError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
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

func randomValue() string {
	buf := make([]byte, 18)
	if _, err := rand.Read(buf); err != nil {
		panic(errors.New("oidctest: crypto/rand failed: " + err.Error()))
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}

// randomUserCode is the code a person types in to approve a device
// authorization: short enough to read off one screen and type into another,
// in the two groups of four Google's is written in.
func randomUserCode() string {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		panic(errors.New("oidctest: crypto/rand failed: " + err.Error()))
	}
	code := make([]byte, 0, len(buf)+1)
	for at, b := range buf {
		if at == len(buf)/2 {
			code = append(code, '-')
		}
		code = append(code, userCodeAlphabet[int(b)%len(userCodeAlphabet)])
	}
	return string(code)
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
