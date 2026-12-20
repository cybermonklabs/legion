package main

// loadgen stub-identity: Google's sign-in, stood in for on a cluster copy of production.
// Production's Dispatch signs people in with Google (DISPATCH_SIGNIN_ISSUER https://accounts.google.com,
// beside its client and its Workspace domain), and boot refuses a domain under any other issuer,
// so no setting points the copy's sign-in elsewhere. The copy sets production's values as they
// are, and its Dispatch pods resolve accounts.google.com to this stand-in's Service (their
// hostAliases, manifests/dispatch.yaml), whose certificate the run makes and their SSL_CERT_DIR
// trusts. So the server's own code runs against it: the code flow of a sign-in (discovery, the
// authorization endpoint, the code exchange at the token endpoint, the ID token checked against
// the key set), the session cookie each request carries, and the hourly confirmation that
// refreshes the sign-in at the token endpoint.
//
// The stand-in serves the endpoints Dispatch's code flow reads from Google's discovery document,
// each on the issuer's own host: the authorization endpoint signs in the account its login_hint
// names, as a person picks an account at Google's (the load generator's people, signin.People),
// and redirects to the client's redirect_uri with a code; the token endpoint exchanges that code
// once, for the client's own secret, and refreshes a refresh token it issued, each answer an ID
// token signed with the run's own key, naming the account, its Workspace domain (hd), a verified
// email and a subject that is the same for one email at every sign-in, as a Google account's is;
// and the revocation endpoint forgets a refresh token. The signing key and the certificate's key
// are made when the stand-in starts and live in its memory alone; it writes only the
// certificate, which is public.
//
// Each answer of the token endpoint waits a time drawn from a sample of production's sign-ins on
// one named day (-sample): the request lines of Dispatch's /auth/callback that completed a sign-in,
// each with its elapsed_ms, which holds the code exchange at Google's token endpoint beside the
// server's own work, so a sampled time is an upper bound of Google's. Where that record lacks the
// day (-no-record WHY), each answer waits -latency, the fallback, and the stand-in says why.

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/loadtest/signin"
)

// stubIdentityGoogleIssuer is the issuer production's sign-in names (DISPATCH_SIGNIN_ISSUER), the
// one issuer boot takes a Workspace domain under.
const stubIdentityGoogleIssuer = "https://accounts.google.com"

// The paths of Google's endpoints, each served on the issuer's host: the stand-in's discovery
// document names them under the issuer, so one host serves the whole sign-in.
const (
	stubIdentityDiscoveryPath = "/.well-known/openid-configuration"
	stubIdentityAuthorizePath = "/o/oauth2/v2/auth"
	stubIdentityTokenPath     = "/token"
	stubIdentityKeysPath      = "/oauth2/v3/certs"
	stubIdentityRevokePath    = "/revoke"
)

// stubIdentityLatencyDefault is the fallback answer time of the token endpoint, for a stand-in
// given no sample: the stated one second.
const stubIdentityLatencyDefault = time.Second

// stubIdentityCodeLife is how long an authorization code may wait for its exchange, as long as
// the server's sign-in in flight may take (its state cookie's ten minutes).
const stubIdentityCodeLife = 10 * time.Minute

// stubIdentityTokenLife is the life of each ID token and access token, Google's hour.
const stubIdentityTokenLife = time.Hour

// stubIdentityCallbackRoute is the route of the request line a sample's lines are: the server's
// /auth/callback, which a completed sign-in answers with a redirect.
const stubIdentityCallbackRoute = "/auth/callback"

// standInKey is a signing key a stand-in issuer makes for its run: an RSA key it signs with RS256,
// as Google signs its ID tokens, or a P-256 key it signs with ES256. Its id is the RFC 7638
// thumbprint of its public half.
type standInKey struct {
	id      string
	alg     jose.SignatureAlgorithm
	private crypto.Signer
}

// newStandInKey makes a key for alg, RS256 or ES256.
func newStandInKey(alg jose.SignatureAlgorithm) (*standInKey, error) {
	var private crypto.Signer
	var err error
	switch alg {
	case jose.RS256:
		private, err = rsa.GenerateKey(rand.Reader, 2048)
	case jose.ES256:
		private, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	default:
		return nil, fmt.Errorf("a stand-in key signs with RS256 or ES256, not %s", alg)
	}
	if err != nil {
		return nil, fmt.Errorf("make a %s key: %w", alg, err)
	}
	thumbprint, err := (&jose.JSONWebKey{Key: private.Public()}).Thumbprint(crypto.SHA256)
	if err != nil {
		return nil, fmt.Errorf("the key's thumbprint: %w", err)
	}
	return &standInKey{id: base64.RawURLEncoding.EncodeToString(thumbprint), alg: alg, private: private}, nil
}

// set is the key set that publishes the key's public half.
func (k *standInKey) set() jose.JSONWebKeySet {
	return jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: k.private.Public(), KeyID: k.id, Algorithm: string(k.alg), Use: "sig"}}}
}

// sign is claims as a compact JWT signed with the key, naming it by its id.
func (k *standInKey) sign(claims map[string]any) (string, error) {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: k.alg, Key: jose.JSONWebKey{Key: k.private, KeyID: k.id}},
		(&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signed, err := signer.Sign(payload)
	if err != nil {
		return "", err
	}
	return signed.CompactSerialize()
}

// stubIdentityGrant is an authorization code's sign-in: the account, the nonce the ID token must
// carry, the redirect_uri the exchange must name, and when the code lapses.
type stubIdentityGrant struct {
	email, nonce, redirectURI string
	expires                   time.Time
}

// stubIdentity serves the sign-in for one client of one Workspace domain, under issuer.
type stubIdentity struct {
	issuer, clientID, clientSecret, domain string
	key                                    *standInKey
	latency                                time.Duration
	delays                                 *stubDraws[time.Duration]

	mu      sync.Mutex
	codes   map[string]stubIdentityGrant
	refresh map[string]string
}

func newStubIdentity(issuer, clientID, clientSecret, domain string, key *standInKey) *stubIdentity {
	return &stubIdentity{issuer: strings.TrimRight(issuer, "/"), clientID: clientID, clientSecret: clientSecret, domain: domain, key: key,
		codes: map[string]stubIdentityGrant{}, refresh: map[string]string{}}
}

func (s *stubIdentity) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == stubIdentityDiscoveryPath:
		s.discovery(w)
	case r.Method == http.MethodGet && r.URL.Path == stubIdentityKeysPath:
		stubIdentityJSON(w, http.StatusOK, s.key.set())
	case r.Method == http.MethodGet && r.URL.Path == stubIdentityAuthorizePath:
		s.authorize(w, r)
	case r.Method == http.MethodPost && r.URL.Path == stubIdentityTokenPath:
		s.token(w, r)
	case r.Method == http.MethodPost && r.URL.Path == stubIdentityRevokePath:
		s.revoke(w, r)
	default:
		http.NotFound(w, r)
	}
}

// discovery is the issuer's discovery document, in the shape of Google's, each endpoint under the
// issuer.
func (s *stubIdentity) discovery(w http.ResponseWriter) {
	stubIdentityJSON(w, http.StatusOK, map[string]any{
		"issuer":                                s.issuer,
		"authorization_endpoint":                s.issuer + stubIdentityAuthorizePath,
		"token_endpoint":                        s.issuer + stubIdentityTokenPath,
		"jwks_uri":                              s.issuer + stubIdentityKeysPath,
		"revocation_endpoint":                   s.issuer + stubIdentityRevokePath,
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{string(s.key.alg)},
		"scopes_supported":                      []string{"openid", "email", "profile"},
		"token_endpoint_auth_methods_supported": []string{"client_secret_post", "client_secret_basic"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"claims_supported":                      []string{"aud", "email", "email_verified", "exp", "hd", "iat", "iss", "nonce", "sub"},
	})
}

// authorize signs in the account login_hint names for this client, and redirects to the client's
// redirect_uri with a code and the request's state. A request of another client, of no code, with
// no openid scope, no absolute redirect_uri or no account is refused 400, sending the browser
// nowhere, as Google refuses one.
func (s *stubIdentity) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	redirect, err := url.Parse(q.Get("redirect_uri"))
	switch {
	case q.Get("client_id") != s.clientID:
		http.Error(w, "invalid_client: the authorization names another client", http.StatusBadRequest)
		return
	case q.Get("response_type") != "code":
		http.Error(w, "unsupported_response_type: the stand-in issues codes", http.StatusBadRequest)
		return
	case !slices.Contains(strings.Fields(q.Get("scope")), "openid"):
		http.Error(w, "invalid_scope: an OpenID Connect sign-in asks for openid", http.StatusBadRequest)
		return
	case err != nil || !redirect.IsAbs() || redirect.Fragment != "":
		http.Error(w, "redirect_uri_mismatch: no absolute redirect_uri", http.StatusBadRequest)
		return
	case !strings.Contains(q.Get(signin.LoginHint), "@"):
		http.Error(w, "invalid_request: name the account to sign in as "+signin.LoginHint, http.StatusBadRequest)
		return
	}
	code := rand.Text()
	s.mu.Lock()
	s.codes[code] = stubIdentityGrant{email: strings.ToLower(q.Get(signin.LoginHint)), nonce: q.Get("nonce"), redirectURI: redirect.String(),
		expires: time.Now().Add(stubIdentityCodeLife)}
	s.mu.Unlock()
	answer := redirect.Query()
	answer.Set("code", code)
	answer.Set("state", q.Get("state"))
	redirect.RawQuery = answer.Encode()
	http.Redirect(w, r, redirect.String(), http.StatusFound)
}

// token answers the token endpoint's two grants for the client authenticated by its secret, by
// HTTP Basic or in the form: an authorization code, once, for the redirect_uri it was issued to,
// and a refresh token the stand-in issued. Each answer waits the stand-in's answer time.
func (s *stubIdentity) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		stubIdentityOAuthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	id, secret, basic := r.BasicAuth()
	if basic {
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
	} else {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if id != s.clientID || subtle.ConstantTimeCompare([]byte(secret), []byte(s.clientSecret)) != 1 {
		stubIdentityOAuthError(w, http.StatusUnauthorized, "invalid_client")
		return
	}
	var email, nonce string
	issueRefresh := false
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		s.mu.Lock()
		grant, ok := s.codes[r.PostForm.Get("code")]
		delete(s.codes, r.PostForm.Get("code"))
		s.mu.Unlock()
		if !ok || time.Now().After(grant.expires) || grant.redirectURI != r.PostForm.Get("redirect_uri") {
			stubIdentityOAuthError(w, http.StatusBadRequest, "invalid_grant")
			return
		}
		email, nonce, issueRefresh = grant.email, grant.nonce, true
	case "refresh_token":
		s.mu.Lock()
		held, ok := s.refresh[r.PostForm.Get("refresh_token")]
		s.mu.Unlock()
		if !ok {
			stubIdentityOAuthError(w, http.StatusBadRequest, "invalid_grant")
			return
		}
		email = held
	default:
		stubIdentityOAuthError(w, http.StatusBadRequest, "unsupported_grant_type")
		return
	}
	s.wait(r)
	now := time.Now()
	claims := map[string]any{
		"iss": s.issuer, "aud": s.clientID, "azp": s.clientID, "sub": stubIdentitySubject(email),
		"email": email, "email_verified": true, "hd": s.domain,
		"iat": now.Unix(), "exp": now.Add(stubIdentityTokenLife).Unix(),
	}
	if nonce != "" {
		claims["nonce"] = nonce
	}
	idToken, err := s.key.sign(claims)
	if err != nil {
		stubIdentityOAuthError(w, http.StatusInternalServerError, "server_error")
		return
	}
	answer := map[string]any{"access_token": rand.Text(), "expires_in": int(stubIdentityTokenLife.Seconds()) - 1, "token_type": "Bearer",
		"scope": "openid email profile", "id_token": idToken}
	if issueRefresh {
		refreshToken := rand.Text()
		s.mu.Lock()
		s.refresh[refreshToken] = email
		s.mu.Unlock()
		answer["refresh_token"] = refreshToken
	}
	w.Header().Set("Cache-Control", "no-store")
	stubIdentityJSON(w, http.StatusOK, answer)
}

// revoke forgets a refresh token the stand-in issued (RFC 7009), and refuses one it holds none of
// as Google does.
func (s *stubIdentity) revoke(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		stubIdentityOAuthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	token := r.PostForm.Get("token")
	s.mu.Lock()
	_, ok := s.refresh[token]
	delete(s.refresh, token)
	s.mu.Unlock()
	if !ok {
		stubIdentityOAuthError(w, http.StatusBadRequest, "invalid_token")
		return
	}
	w.WriteHeader(http.StatusOK)
}

// wait holds a token endpoint's answer for its answer time, or until its caller hangs up.
func (s *stubIdentity) wait(r *http.Request) {
	took := s.latency
	if s.delays != nil {
		took = s.delays.draw(stubIdentityKey)
	}
	if took <= 0 {
		return
	}
	timer := time.NewTimer(took)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-r.Context().Done():
	}
}

// stubIdentitySubject is the Google account's subject of email: the same at every sign-in of it,
// as a Google account's is, so a later sign-in of one person ends none of their sessions; digits,
// as Google's are.
func stubIdentitySubject(email string) string {
	sum := sha256.Sum256([]byte(email))
	return new(big.Int).SetBytes(sum[:10]).String()
}

func stubIdentityJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func stubIdentityOAuthError(w http.ResponseWriter, status int, code string) {
	stubIdentityJSON(w, status, map[string]string{"error": code})
}

// stubIdentityKey is the sign-in's key in stand-ins.json.
const stubIdentityKey = "identity"

// stubIdentitySample reads the sign-ins' times from sample: every line must be Dispatch's request
// line of a /auth/callback that redirected, of the sample's day, its elapsed_ms the time.
func stubIdentitySample(sample stubSample) (*stubDraws[time.Duration], standIn, error) {
	delays := newStubDraws[time.Duration]()
	for i, raw := range sample.Lines {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, standIn{}, fmt.Errorf("line %d is no text line of Dispatch's log: %w", i+1, err)
		}
		line, ok := parseRequestLine(time.Time{}, text)
		if !ok {
			return nil, standIn{}, fmt.Errorf("line %d is no request line of Dispatch's (msg=%q with its method, route, status and time)", i+1, "dispatch: request")
		}
		if line.Route != stubIdentityCallbackRoute || line.Status != http.StatusFound {
			return nil, standIn{}, fmt.Errorf("line %d is %s %s answered %d, not a sign-in the server completed (%s answered %d)",
				i+1, line.Method, line.Route, line.Status, stubIdentityCallbackRoute, http.StatusFound)
		}
		if err := sample.onDay(i, line.At); err != nil {
			return nil, standIn{}, err
		}
		if line.ElapsedMS < 0 {
			return nil, standIn{}, fmt.Errorf("line %d: elapsed_ms %d is no time a sign-in took", i+1, line.ElapsedMS)
		}
		delays.add(stubIdentityKey, time.Duration(line.ElapsedMS)*time.Millisecond)
	}
	answerTime, err := standInSampled(sample, delays.all)
	return delays, answerTime, err
}

// stubIdentityOptions is what `loadgen stub-identity` was given.
type stubIdentityOptions struct {
	listen, issuer, clientID, clientSecret, domain, certOut string
	hosts                                                   []string
	latency                                                 time.Duration
	delays                                                  *stubDraws[time.Duration]
	answerTime                                              standIn
	describe                                                bool
}

// stubIdentityArgs is what `loadgen stub-identity` was given, its sample and its client's secret
// read, before the port is taken. It is a function of its own so a test reads what a command line
// resolves to.
func stubIdentityArgs(args []string) (stubIdentityOptions, error) {
	fs := newCommandFlagSet("stub-identity", "", "")
	listen := fs.String("listen", "127.0.0.1:8445", "address to serve https on")
	issuer := fs.String("issuer", stubIdentityGoogleIssuer, "the issuer the stand-in is, which its discovery document, its endpoints and its ID tokens name: Google's, the one Dispatch's DISPATCH_SIGNIN_ISSUER names, whose host the Dispatch pods resolve to the stand-in")
	clientID := fs.String("client-id", "", "Dispatch's client, the one DISPATCH_SIGNIN_CLIENT_ID names (required, but with -describe)")
	secretFile := fs.String("client-secret-file", "", "file holding that client's secret, the one DISPATCH_SIGNIN_CLIENT_SECRET holds (required, but with -describe)")
	domain := fs.String("domain", "", "the Workspace domain of every account it signs in, its ID tokens' hd: the one DISPATCH_SIGNIN_DOMAIN names (required, but with -describe)")
	certOut := fs.String("cert-out", "", "where the certificate is written as PEM, the root Dispatch's SSL_CERT_DIR and the load generator's LOADTEST_SIGN_IN_ROOTS trust (default $LOADTEST_ROOT/stub-identity.pem)")
	var hosts standInHosts
	fs.Var(&hosts, "host", "a name or IP the certificate covers beside the issuer's host, such as the stand-in's Service; repeatable")
	answer := addStandInAnswerFlags(fs, "", "each line the textPayload of Dispatch's request line of a /auth/callback that answered 302",
		stubIdentityLatencyDefault, "the default is the stated one second")
	describe := fs.Bool("describe", false, "print the answer time the stand-in applies, as stand-ins.json names it, and exit")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen stub-identity -client-id <id> -client-secret-file <path> -domain <domain> [-issuer <url>] [-listen <addr>] [-cert-out <pem>] [-host <name or ip>]... [-sample <file> | [-no-record <why>] [-latency <duration>]] [-describe]")
		_, _ = fmt.Fprintln(fs.Output(), "Serves over https, with a key and a certificate it makes as it starts and keeps in memory, Google's")
		_, _ = fmt.Fprintln(fs.Output(), "sign-in for Dispatch's client: the discovery document, the authorization endpoint, which signs in the")
		_, _ = fmt.Fprintln(fs.Output(), "account its login_hint names, the token endpoint's code exchange and refresh, each answer after a time")
		_, _ = fmt.Fprintln(fs.Output(), "drawn from -sample or after -latency with none, the key set and the revocation endpoint. Resolve the")
		_, _ = fmt.Fprintln(fs.Output(), "issuer's host to it where Dispatch runs, and trust -cert-out there.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return stubIdentityOptions{}, err
	}
	var secret string
	if err := readCredentials(credentialFile{"-client-secret", "-client-secret-file", *secretFile, &secret}); err != nil {
		return stubIdentityOptions{}, err
	}
	at, err := url.Parse(*issuer)
	switch {
	case fs.NArg() > 0:
		return stubIdentityOptions{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case err != nil || at.Scheme != "https" || at.Host == "" || at.Port() != "" || strings.Trim(at.Path, "/") != "" || at.RawQuery != "":
		return stubIdentityOptions{}, fmt.Errorf("-issuer %q is no https issuer of a host alone, the shape Google's has", *issuer)
	case *listen == "":
		return stubIdentityOptions{}, errors.New("-listen is required")
	case !*describe && (*clientID == "" || secret == "" || *domain == ""):
		return stubIdentityOptions{}, errors.New("-client-id, -client-secret-file and -domain are required: the client, its secret and the Workspace domain Dispatch's DISPATCH_SIGNIN_* settings name")
	}
	if *certOut == "" {
		*certOut = filepath.Join(loadtestRoot(), "stub-identity.pem")
	}
	opts := stubIdentityOptions{listen: *listen, issuer: strings.TrimRight(*issuer, "/"), clientID: *clientID, clientSecret: secret, domain: *domain,
		certOut: *certOut, hosts: append([]string{at.Hostname()}, hosts...), latency: *answer.latency, describe: *describe}
	opts.answerTime, err = answer.resolve(fs, "no sample of production's sign-ins was given (-sample), so each answer of the token endpoint waits the stated -latency",
		func(sample stubSample) (standIn, error) {
			var in standIn
			var err error
			opts.delays, in, err = stubIdentitySample(sample)
			return in, err
		})
	if err != nil {
		return stubIdentityOptions{}, err
	}
	return opts, nil
}

func runStubIdentity(args []string) error {
	opts, err := stubIdentityArgs(args)
	if err != nil {
		return err
	}
	if opts.describe {
		return json.NewEncoder(os.Stdout).Encode(opts.answerTime)
	}
	lg := newLogger("stub-identity")
	key, err := newStandInKey(jose.RS256)
	if err != nil {
		return err
	}
	ln, config, _, err := listenStandInTLS(opts.listen, opts.hosts, opts.certOut)
	if err != nil {
		return err
	}
	stub := newStubIdentity(opts.issuer, opts.clientID, opts.clientSecret, opts.domain, key)
	stub.latency, stub.delays = opts.latency, opts.delays
	server := &http.Server{Handler: countStandIn(stub, lg, func(*http.Request) string { return stubIdentityKey }, stubIdentityKey),
		ReadHeaderTimeout: 10 * time.Second, TLSConfig: config}
	lg.Printf("serving %s's sign-in on https://%s for client %s of %s, key %s; certificate %s for %s; %s",
		opts.issuer, ln.Addr(), opts.clientID, opts.domain, key.id, opts.certOut, strings.Join(opts.hosts, ", "), opts.answerTime.says())
	if err := server.ServeTLS(ln, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
