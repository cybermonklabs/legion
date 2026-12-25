package main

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

const stubIdentityGoogleIssuer = "https://accounts.google.com"

const (
	stubIdentityDiscoveryPath = "/.well-known/openid-configuration"
	stubIdentityAuthorizePath = "/o/oauth2/v2/auth"
	stubIdentityTokenPath     = "/token"
	stubIdentityKeysPath      = "/oauth2/v3/certs"
	stubIdentityRevokePath    = "/revoke"
)

const stubIdentityLatencyDefault = time.Second

const stubIdentityCodeLife = 10 * time.Minute

const stubIdentityTokenLife = time.Hour

const stubIdentityCallbackRoute = "/auth/callback"

type standInKey struct {
	id      string
	alg     jose.SignatureAlgorithm
	private crypto.Signer
}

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

func (k *standInKey) set() jose.JSONWebKeySet {
	return jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: k.private.Public(), KeyID: k.id, Algorithm: string(k.alg), Use: "sig"}}}
}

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

type stubIdentityGrant struct {
	email, nonce, redirectURI string
	expires                   time.Time
}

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
	if !s.wait(r) {
		return
	}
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

func (s *stubIdentity) wait(r *http.Request) bool {
	took := s.latency
	if s.delays != nil {
		took = s.delays.draw(stubIdentityKey)
	}
	return standInWait(r, took)
}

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

func stubIdentitySample(sample stubSample) (*stubDraws[time.Duration], standIn, error) {
	lines, err := stubRequestLines(sample)
	if err != nil {
		return nil, standIn{}, err
	}
	delays := newStubDraws[time.Duration]()
	for i, line := range lines {
		if line.line.Route != stubIdentityCallbackRoute || line.line.Status != http.StatusFound {
			return nil, standIn{}, fmt.Errorf("line %d is %s %s answered %d, not a sign-in the server completed (%s answered %d)",
				i+1, line.line.Method, line.line.Route, line.line.Status, stubIdentityCallbackRoute, http.StatusFound)
		}
		delays.add(stubIdentityKey, line.outside)
	}
	answerTime, err := standInSampled(sample, delays.all)
	return delays, answerTime, err
}

type stubIdentityOptions struct {
	listen, issuer, clientID, clientSecret, domain, certOut string
	hosts                                                   []string
	latency                                                 time.Duration
	delays                                                  *stubDraws[time.Duration]
	answerTime                                              standIn
	describe                                                bool
}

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
	answer := addStandInAnswerFlags(fs, "", "each line Dispatch's request line (JSON object, JSON-encoded JSON string, or legacy textPayload string) of a /auth/callback that answered 302, holding only "+stubRequestLineHelpFields(),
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
	standInServing(lg, "https", ln.Addr(), fmt.Sprintf("%s's sign-in for client %s of %s, key %s; certificate %s for %s; %s",
		opts.issuer, opts.clientID, opts.domain, key.id, opts.certOut, strings.Join(opts.hosts, ", "), opts.answerTime.says()))
	if err := server.ServeTLS(ln, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
