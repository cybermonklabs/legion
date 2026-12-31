package oidctest

import (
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

	"github.com/sjawhar/envoy/clock"
)

type TB interface {
	Helper()
	Fatalf(format string, args ...any)
	Cleanup(func())
}

type Key struct {
	kid  string
	priv *rsa.PrivateKey
}

func (k *Key) KeyID() string { return k.kid }

func NewKey(t TB, kid string) *Key {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key %s: %v", kid, err)
	}
	return &Key{kid: kid, priv: priv}
}

type Issuer struct {
	server *httptest.Server
	mux    *http.ServeMux
	clock  clock.Clock

	mu                sync.Mutex
	issuerClaim       string
	discoveryStatus   int
	discoveryHold     <-chan struct{}
	discoveryRequests int
	served            []jose.JSONWebKey
	jwksRequests      int
	keysStatus        int
	keysDelay         time.Duration
	keysHold          <-chan struct{}
	omitCodeFlow      bool
	omitRevocation    bool
	tokenAuthMethods  []string
	tokenQuery        string
	codeFlow          *codeFlow
}

type codeFlowClient struct {
	key          *Key
	clientSecret string
	redirectURIs []*url.URL
	deviceGrant  bool
}

type codeFlow struct {
	clients         map[string]*codeFlowClient
	queued          []map[string]any
	signInByDefault map[string]any
	codes           map[string]codeGrant
	grants          map[string]*refreshGrant
	deviceCodes     map[string]*deviceGrant
	refreshes       int
	token           tokenFailure
	tokenRequests   []string
	tokenDelay      time.Duration
	tokenClock      clock.Clock
	tokenBodyDelay  time.Duration
	tokenBodyClock  clock.Clock
	revocation      revocation
	omitRefresh     bool
	spoil           func(claims map[string]any)
	refreshDelays   map[string]time.Duration
	refreshFailures map[string]int
}

type tokenFailure struct {
	status  int
	code    string
	answer  map[string]string
	drop    bool
	cut     cutAnswer
	stalled chan struct{}
}

type cutAnswer int

const (
	cutNone cutAnswer = iota
	cutClose
	cutReset
	cutStall
)

type revocation struct {
	requests []string
	status   int
	code     string
	redirect string
	delay    time.Duration
}

type codeGrant struct {
	clientID    string
	claims      map[string]any
	nonce       string
	redirectURI string
	challenge   string
}

type refreshGrant struct {
	clientID string
	claims   map[string]any
	email    string
	revoked  bool
}

type deviceGrant struct {
	clientID string
	userCode string
	claims   map[string]any
	expires  time.Time
}

const (
	deviceCodeGrantType = "urn:ietf:params:oauth:grant-type:device_code"
	deviceCodeLifetime  = 10 * time.Minute
	devicePollInterval  = 1
	userCodeAlphabet    = "BCDFGHJKLMNPQRSTVWXZ"
)

var googleTokenAuthMethods = []string{"client_secret_post", "client_secret_basic"}

func New(t TB) *Issuer {
	t.Helper()
	return NewOn(t, clock.Real())
}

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
	issuer.server = httptest.NewUnstartedServer(mux)
	issuer.issuerClaim = "http://" + issuer.server.Listener.Addr().String()
	issuer.tokenAuthMethods = slices.Clone(googleTokenAuthMethods)
	issuer.server.Start()
	t.Cleanup(issuer.server.Close)
	return issuer
}

func (i *Issuer) URL() string { return i.server.URL }

func (i *Issuer) Handle(pattern string, handler http.Handler) {
	i.mux.Handle(pattern, handler)
}

func (i *Issuer) PublishKey(t TB, kid string) *Key {
	t.Helper()
	key := NewKey(t, kid)
	i.Publish(key)
	return key
}

func (i *Issuer) Publish(key *Key) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.served = append(i.served, jose.JSONWebKey{
		Key:       key.priv.Public(),
		KeyID:     key.kid,
		Algorithm: string(jose.RS256),
		Use:       "sig",
	})
}

func (i *Issuer) Withdraw(kid string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.served = slices.DeleteFunc(i.served, func(key jose.JSONWebKey) bool { return key.KeyID == kid })
}

func (i *Issuer) AdvertiseIssuer(issuer string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.issuerClaim = issuer
}

func (i *Issuer) FailDiscovery(status int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.discoveryStatus = status
}

func (i *Issuer) DiscoveryRequests() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.discoveryRequests
}

func (i *Issuer) DelayKeys(d time.Duration) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.keysDelay = d
}

func (i *Issuer) HoldDiscovery(t TB) (release func()) {
	t.Helper()
	hold, release := newHold(t)
	i.mu.Lock()
	defer i.mu.Unlock()
	i.discoveryHold = hold
	return release
}

func (i *Issuer) HoldKeys(t TB) (release func()) {
	t.Helper()
	hold, release := newHold(t)
	i.mu.Lock()
	defer i.mu.Unlock()
	i.keysHold = hold
	return release
}

func newHold(t TB) (<-chan struct{}, func()) {
	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(release)
	return hold, release
}

func (i *Issuer) FailKeys(status int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.keysStatus = status
}

func (i *Issuer) JWKSFetches() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.jwksRequests
}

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

func (i *Issuer) EnableDeviceFlow(key *Key, clientID, clientSecret string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.enableClient(&codeFlowClient{key: key, clientSecret: clientSecret, deviceGrant: true}, clientID)
}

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

func loopbackIP(host string) bool {
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Zone() == "" && !addr.Is4In6() && addr.IsLoopback()
}

func (i *Issuer) OmitCodeFlowEndpoints() {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.omitCodeFlow = true
}

func (i *Issuer) OmitRevocationEndpoint() {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.omitRevocation = true
}

func (i *Issuer) AdvertiseTokenAuthMethods(methods ...string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.tokenAuthMethods = slices.Clone(methods)
}

func (i *Issuer) FailToken(status int, code string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.token = tokenFailure{status: status, code: code}
}

// QueryTokenEndpoint makes discovery name a token endpoint that ends in query, "?" included.
func (i *Issuer) QueryTokenEndpoint(query string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.tokenQuery = query
}

func (i *Issuer) RefuseToken(status int, answer map[string]string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.token = tokenFailure{status: status, answer: answer}
}

func (i *Issuer) DropToken() {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.token = tokenFailure{drop: true}
}

func (i *Issuer) CutToken(status int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.token = tokenFailure{status: status, cut: cutClose}
}

func (i *Issuer) ResetToken(status int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.token = tokenFailure{status: status, cut: cutReset}
}

func (i *Issuer) StallToken(status int) <-chan struct{} {
	i.mu.Lock()
	defer i.mu.Unlock()
	stalled := make(chan struct{}, 1)
	i.codeFlow.token = tokenFailure{status: status, cut: cutStall, stalled: stalled}
	return stalled
}

func (i *Issuer) DelayToken(d time.Duration) {
	i.DelayTokenOn(clock.Real(), d)
}

func (i *Issuer) DelayTokenOn(c clock.Clock, d time.Duration) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.tokenClock, i.codeFlow.tokenDelay = c, d
}

func (i *Issuer) SlowTokenBodyOn(c clock.Clock, d time.Duration) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.tokenBodyClock, i.codeFlow.tokenBodyDelay = c, d
}

func (i *Issuer) TokenRequests() []string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return slices.Clone(i.codeFlow.tokenRequests)
}

func (i *Issuer) FailRevocation(status int, code string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.revocation.status, i.codeFlow.revocation.code = status, code
}

func (i *Issuer) DelayRevocation(d time.Duration) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.revocation.delay = d
}

func (i *Issuer) RedirectRevocation(target string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.revocation.redirect = target
}

func (i *Issuer) RevocationRequests() []string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]string(nil), i.codeFlow.revocation.requests...)
}

func (i *Issuer) OmitRefreshTokens() {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.omitRefresh = true
}

func (i *Issuer) SpoilIDTokens(change func(claims map[string]any)) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.spoil = change
}

func (i *Issuer) SignInAs(claims map[string]any) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.queued = append(i.codeFlow.queued, maps.Clone(claims))
}

func (i *Issuer) SignInByDefault(claims map[string]any) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.codeFlow.signInByDefault = maps.Clone(claims)
}

func (i *Issuer) UpdateGrants(change func(claims map[string]any)) {
	i.mu.Lock()
	defer i.mu.Unlock()
	for _, grant := range i.codeFlow.grants {
		change(grant.claims)
	}
}

func (i *Issuer) RevokeGrants() {
	i.mu.Lock()
	defer i.mu.Unlock()
	for _, grant := range i.codeFlow.grants {
		grant.revoked = true
	}
}

func (i *Issuer) RefuseRefreshOf(email string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	for _, grant := range i.codeFlow.grants {
		if email != "" && personKey(grant.email) == personKey(email) {
			grant.revoked = true
		}
	}
}

func (i *Issuer) DelayRefreshOf(email string, d time.Duration) {
	i.mu.Lock()
	defer i.mu.Unlock()
	setForPerson(i.codeFlow.refreshDelays, email, d)
}

func (i *Issuer) FailRefreshOf(email string, status int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	setForPerson(i.codeFlow.refreshFailures, email, status)
}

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

func (i *Issuer) ExpireDeviceCodes() {
	i.mu.Lock()
	defer i.mu.Unlock()
	past := i.clock.Now().Add(-time.Second)
	for _, grant := range i.codeFlow.deviceCodes {
		grant.expires = past
	}
}

func (i *Issuer) Authorize(t TB, authURL string) (code, state string) {
	t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Get(authURL)
	if err != nil {
		t.Fatalf("GET %s: %v", authURL, err)
	}
	status, redirect := response.StatusCode, response.Header.Get("Location")
	if err := response.Body.Close(); err != nil {
		t.Fatalf("GET %s: close the answer: %v", authURL, err)
	}
	if status != http.StatusFound {
		t.Fatalf("GET %s: status %d, want 302", authURL, status)
	}
	location, err := url.Parse(redirect)
	if err != nil {
		t.Fatalf("parse authorization redirect %q: %v", redirect, err)
	}
	return location.Query().Get("code"), location.Query().Get("state")
}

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
		jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: key.priv, KeyID: key.kid}},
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
	status, issuer, omitCodeFlow, omitRevocation := i.discoveryStatus, i.issuerClaim, i.omitCodeFlow, i.omitRevocation
	tokenAuthMethods, tokenQuery, hold := i.tokenAuthMethods, i.tokenQuery, i.discoveryHold
	i.mu.Unlock()
	if !held(r, hold) {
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
		document["token_endpoint"] = i.server.URL + "/token" + tokenQuery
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
	values := target.Query()
	values.Set("code", code)
	values.Set("state", query.Get("state"))
	target.RawQuery, target.ForceQuery = "", false
	http.Redirect(w, r, target.String()+"?"+values.Encode(), http.StatusFound)
}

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
	tokenRefusal(w, status, map[string]string{"error": code})
}

func tokenRefusal(w http.ResponseWriter, status int, answer map[string]string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(answer)
}

func wait(r *http.Request, c clock.Clock, delay time.Duration) bool {
	return delay <= 0 || c.Sleep(r.Context(), delay) == nil
}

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
