package oidc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/oauthrefusal"
	"github.com/sjawhar/envoy/internal/redact"
)

// TokenTimeout bounds each token request and revocation. It is exported so a caller that bounds
// a grant with a deadline of its own can check that deadline against it, as Dispatch's membership
// test does.
const TokenTimeout = 10 * time.Second

func tokenClient(arm WaitArm) *http.Client {
	if arm != nil {
		return armedTokenClient(arm)
	}
	client := unboundedTokenClient()
	client.Timeout = TokenTimeout
	return client
}

func unboundedTokenClient() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

func armedTokenClient(arm WaitArm) *http.Client {
	client := unboundedTokenClient()
	client.Transport = NewArmedTransport(nil, arm, TokenTimeout)
	return client
}

// NewArmedTransport sends each request through base, http.DefaultTransport when base is nil, on
// the context arm gives it for bound. A test's arm replaces bound; production refresh passes the
// flow clock's WithTimeout, which applies it. arm must not be nil. The arm stays active through
// the response body: a failed round trip releases it, and so does closing the body. The client
// that sends through it keeps no Timeout of its own, which would end a call apart from the arm.
func NewArmedTransport(base http.RoundTripper, arm WaitArm, bound time.Duration) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return armedTransport{base: base, arm: arm, bound: bound}
}

type armedTransport struct {
	base  http.RoundTripper
	arm   WaitArm
	bound time.Duration
}

func (t armedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, release := t.arm(req.Context(), t.bound)
	response, err := t.base.RoundTrip(req.WithContext(ctx))
	if err != nil {
		release()
		return nil, err
	}
	response.Body = &armedBody{ReadCloser: response.Body, release: release}
	return response, nil
}

type armedBody struct {
	io.ReadCloser
	release context.CancelFunc
}

func (b *armedBody) Close() error {
	defer b.release()
	return b.ReadCloser.Close()
}

var signInScopes = []string{gooidc.ScopeOpenID, "email", "profile"}

// ErrNonce is an ID token whose nonce is not the one the sign-in that asked for it bound: the
// token belongs to some other sign-in, so the exchange it answers is refused. It is a sentinel
// of its own, as every Verify failure is (Reason), because a caller that reports why a sign-in
// failed cannot otherwise tell this apart from a token that did not verify at all.
var ErrNonce = errors.New("oidc: the ID token's nonce is not the sign-in's")

// Session is what a code exchange or a refresh yields: the verified ID token's claims and the
// refresh token that renews them. A refresh the issuer answers without a new refresh token keeps
// the one that was used.
type Session struct {
	Claims       Claims
	RefreshToken string
}

// CodeFlow signs a person in with OpenID Connect's authorization code flow as one confidential
// client of one issuer, in one of two modes the caller picks by the methods it calls.
// Refresh-keeping mode (AuthURL, Exchange) keeps the sign-in's refresh token, renews the sign-in
// with it (Refresh) and revokes it at the issuer's revocation endpoint (Revoke): Dispatch's
// sign-in. Online mode (OnlineAuthURL, OnlineExchange) signs a person in once with PKCE and keeps
// no refresh token: the secrets broker's approval sign-in. Every ID token it returns has been
// verified against the issuer's keys, the client as audience, and its expiry.
//
// The issuer's discovery document is read when first needed, not at construction, so Dispatch
// starts and serves agents and signed-in people whose confirmation stands while the issuer is
// down: Run reads it from the start in the background, and each method reads it first when it is
// not read yet (Discover's rules bound how often). Until it has been read, AuthURL, Exchange,
// OnlineAuthURL, OnlineExchange, Refresh and Revoke fail with an error matching
// ErrIssuerUnavailable.
type CodeFlow struct {
	discovery     *discovery[*codeFlowIssuer]
	hostedDomain  string
	http          *http.Client
	refreshClient *http.Client
	revokeClient  *http.Client
	tokenArm      WaitArm
}

type codeFlowIssuer struct {
	verifier      *Verifier
	config        oauth2.Config
	revocationURL string
}

// NewCodeFlow returns the code flow for the client, and reads nothing: the issuer's discovery
// document is read by Discover, by Run, or by the first call that needs it. hostedDomain is the
// Google Workspace domain of a domain-mode flow (Google's issuer), which asks for offline access
// and reads the Workspace claims; empty, the flow is a Cognito sign-in pool's and does neither.
func NewCodeFlow(issuer, clientID, clientSecret, hostedDomain string, opts ...LazyOption) *CodeFlow {
	return NewCodeFlowOn(issuer, clientID, clientSecret, hostedDomain, clock.Real(), opts...)
}

// NewCodeFlowOn is NewCodeFlow with TokenTimeout for each refresh request and revocation on c.
// A test that passes a clocktest.Fake must move it to time out a request the issuer holds.
// Code exchanges and discovery keep their wall-clock bounds. opts change when it reads the
// issuer's discovery document again after a failed read (WithDiscoveryRetrySpacing and
// WithDiscoveryRetryFirst); with none it keeps this package's own timings.
// WithWaitArm replaces the discovery, key-read, exchange, refresh and revocation
// bounds with the test's arm, without changing the clock used to judge token expiry.
func NewCodeFlowOn(issuer, clientID, clientSecret, hostedDomain string, c clock.Clock, opts ...LazyOption) *CodeFlow {
	settings := lazyOptionsOf(opts)
	tokenArm := settings.arm.or(c.WithTimeout)
	return &CodeFlow{
		discovery: newDiscovery(issuer, func(ctx context.Context) (*codeFlowIssuer, error) {
			return discoverCodeFlow(ctx, issuer, clientID, clientSecret, settings.arm)
		}, settings),
		hostedDomain:  hostedDomain,
		http:          tokenClient(settings.arm),
		refreshClient: armedTokenClient(tokenArm),
		revokeClient:  unboundedTokenClient(),
		tokenArm:      tokenArm,
	}
}

// SpaceFailuresOn makes the wait between two failed reads of the issuer's discovery document
// (discoveryRetrySpacing), and the rate of the lines that say so, run on c rather than the wall
// clock, for a test that moves c past that wait. Call it before the flow's first use; a flow it
// is never called on keeps the wall clock. The field holds a literal rather than the method value
// c.Now, so a judge's walk of the capability census can name what it runs.
func (f *CodeFlow) SpaceFailuresOn(c clock.Clock) {
	f.discovery.now = func() time.Time { return c.Now() }
}

func discoverCodeFlow(ctx context.Context, issuer, clientID, clientSecret string, arm WaitArm) (*codeFlowIssuer, error) {
	provider, err := gooidc.NewProvider(ctx, issuer)
	if err != nil {
		return nil, fmt.Errorf("oidc: discovering issuer %s: %w", redact.URL(issuer), issuerError(issuer, err))
	}
	endpoint := provider.Endpoint()
	if endpoint.AuthURL == "" || endpoint.TokenURL == "" {
		return nil, fmt.Errorf("oidc: issuer %s names no authorization_endpoint or token_endpoint in its discovery document, so it offers no sign-in", redact.URL(issuer))
	}
	var metadata struct {
		JWKSURI            string         `json:"jwks_uri"`
		RevocationEndpoint endpointString `json:"revocation_endpoint"`
		TokenAuthMethods   authMethods    `json:"token_endpoint_auth_methods_supported"`
	}
	if err := provider.Claims(&metadata); err != nil {
		return nil, fmt.Errorf("oidc: read issuer %s's jwks_uri, revocation_endpoint and token_endpoint_auth_methods_supported: %w", redact.URL(issuer), issuerError(issuer, err))
	}
	keys, err := keysAt(issuer, metadata.JWKSURI, arm)
	if err != nil {
		return nil, err
	}
	endpoint.AuthStyle = tokenAuthStyle(metadata.TokenAuthMethods)
	return &codeFlowIssuer{
		verifier: newWithKeys(issuer, []string{clientID}, keys, nil),
		config: oauth2.Config{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			Endpoint:     endpoint,
			Scopes:       signInScopes,
		},
		revocationURL: string(metadata.RevocationEndpoint),
	}, nil
}

type endpointString string

// UnmarshalJSON reads data as a JSON string, and fails on anything else, a null included.
func (s *endpointString) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return errors.New("revocation_endpoint is null, not a string")
	}
	var endpoint string
	if err := json.Unmarshal(data, &endpoint); err != nil {
		return fmt.Errorf("revocation_endpoint is not a string: %w", err)
	}
	*s = endpointString(endpoint)
	return nil
}

type authMethods []string

// UnmarshalJSON reads data as a JSON array whose every element is a string, and fails on anything
// else, a null or an array holding a null included.
func (m *authMethods) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return errors.New("token_endpoint_auth_methods_supported is null, not an array of strings")
	}
	var elements []*string
	if err := json.Unmarshal(data, &elements); err != nil {
		return fmt.Errorf("token_endpoint_auth_methods_supported is not an array of strings: %w", err)
	}
	methods := make(authMethods, len(elements))
	for n, element := range elements {
		if element == nil {
			return fmt.Errorf("token_endpoint_auth_methods_supported[%d] is null, not a string", n)
		}
		methods[n] = *element
	}
	*m = methods
	return nil
}

func tokenAuthStyle(methods []string) oauth2.AuthStyle {
	switch {
	case slices.Contains(methods, "client_secret_basic"):
		return oauth2.AuthStyleInHeader
	case slices.Contains(methods, "client_secret_post"):
		return oauth2.AuthStyleInParams
	}
	return oauth2.AuthStyleAutoDetect
}

// Discover reads the issuer's discovery document unless it has been read. Concurrent calls share
// one read, bounded by its own ten seconds, or by WithWaitArm when supplied.
// ctx ends only this caller's wait. For five seconds after a failed read every call
// fails at once with that failure rather than reading again. Its error matches ErrIssuerUnavailable.
func (f *CodeFlow) Discover(ctx context.Context) error {
	_, err := f.discovery.discover(ctx)
	return err
}

// Discovered reports whether the issuer's discovery document has been read.
func (f *CodeFlow) Discovered() bool { return f.discovery.done() }

// Run reads the issuer's discovery document in the background from the process's start until it
// succeeds or ctx ends: at once, then after waits of one second doubling to thirty while reads
// fail, logging a failure at ERROR at most once a minute.
func (f *CodeFlow) Run(ctx context.Context) { f.discovery.run(ctx) }

// AuthURL is where a browser starts the sign-in: the issuer's authorization endpoint asking for a
// code to be sent to redirectURL with state, and an ID token carrying nonce. A domain-mode flow
// also asks Google for offline access with consent, since Google returns a refresh token only for
// access_type=offline and, after the first exchange, only with prompt=consent; and it names the
// domain as hd, a hint for Google's account chooser that the callback does not rely on. It fails
// with ErrIssuerUnavailable while the issuer is not discovered.
func (f *CodeFlow) AuthURL(ctx context.Context, redirectURL, state, nonce string) (string, error) {
	issuer, err := f.discovery.discover(ctx)
	if err != nil {
		return "", err
	}
	options := append(redirectTo(redirectURL), gooidc.Nonce(nonce))
	if f.hostedDomain != "" {
		options = append(options, oauth2.AccessTypeOffline, oauth2.SetAuthURLParam("prompt", "consent"), oauth2.SetAuthURLParam("hd", f.hostedDomain))
	}
	return issuer.config.AuthCodeURL(state, options...), nil
}

// MaxCallbackCode is the longest authorization code, in bytes, a sign-in callback sends a token
// endpoint through Exchange or OnlineExchange. The code is the callback's query, which whoever
// holds the browser writes, so each callback refuses a longer one before it calls either:
// Dispatch's (internal/dispatch/auth, ParseCallback) and the broker's approval page
// (internal/cipher/approval, ServeCallback).
const MaxCallbackCode = 2048

// Exchange trades the code the issuer redirected to redirectURL for the signed-in person's ID
// token and refresh token. The ID token must carry nonce, the value the sign-in that sent the
// browser to AuthURL bound it to; one carrying another, and a caller naming no nonce, fail with
// ErrNonce. An issuer that returns no refresh token is refused, since this mode renews the
// sign-in with one. It fails with ErrIssuerUnavailable while the issuer is not discovered, when
// its token endpoint cannot answer the exchange (exchange), and when the issuer's key set cannot
// be read to check the ID token, an error that carries the key set's wait (RetryAfter).
func (f *CodeFlow) Exchange(ctx context.Context, redirectURL, code, nonce string) (Session, error) {
	session, err := f.exchange(ctx, redirectURL, code, nonce)
	if err != nil {
		return Session{}, err
	}
	if session.RefreshToken == "" {
		return Session{}, errors.New("oidc: the issuer returned no refresh token")
	}
	return session, nil
}

func (f *CodeFlow) exchange(ctx context.Context, redirectURL, code, nonce string, options ...oauth2.AuthCodeOption) (Session, error) {
	issuer, err := f.discovery.discover(ctx)
	if err != nil {
		return Session{}, err
	}
	answered := &oauthrefusal.Recorder{}
	token, err := issuer.config.Exchange(oauthrefusal.Record(f.tokenContext(ctx), answered), code, append(redirectTo(redirectURL), options...)...)
	if err != nil {
		readErr := answered.ReadErr()
		whole := answered.Status != 0 && readErr == nil
		switch {
		case whole && !oauthrefusal.Outage(answered.Status):
			return Session{}, fmt.Errorf("oidc: exchange code: %w", err)
		case !whole && callerGone(ctx, errors.Join(err, readErr)):
			return Session{}, fmt.Errorf("oidc: exchange code: %w: %w", ctx.Err(), err)
		}
		return Session{}, fmt.Errorf("oidc: exchange code: %w: %w", ErrIssuerUnavailable, err)
	}
	session, err := f.session(ctx, issuer, token)
	if err != nil {
		return Session{}, err
	}
	if nonce == "" || session.Claims.Nonce != nonce {
		return Session{}, ErrNonce
	}
	return session, nil
}

func callerGone(ctx context.Context, err error) bool {
	cause := ctx.Err()
	return cause != nil && errors.Is(err, cause)
}

// OnlineSignIn is one sign-in in online mode, the values the caller generated for it and keeps
// until the callback: the same value goes to OnlineAuthURL and then to OnlineExchange.
type OnlineSignIn struct {
	State         string
	Nonce         string
	Verifier      string
	LoginHint     string
	SelectAccount bool
}

// OnlineAuthURL is where a browser starts an online-mode sign-in: the issuer's authorization
// endpoint asking for a code to be sent to redirectURL with signIn's state, an ID token carrying
// its nonce, and PKCE with its verifier's S256 challenge. It asks for no offline access and no
// consent, since an online sign-in keeps no refresh token: the person is signed in once, and signs
// in again when the caller's own session ends. It names the hosted domain as hd, as AuthURL does,
// when the flow has one. It fails with ErrIssuerUnavailable while the issuer is not discovered.
func (f *CodeFlow) OnlineAuthURL(ctx context.Context, redirectURL string, signIn OnlineSignIn) (string, error) {
	issuer, err := f.discovery.discover(ctx)
	if err != nil {
		return "", err
	}
	options := append(redirectTo(redirectURL), gooidc.Nonce(signIn.Nonce), oauth2.S256ChallengeOption(signIn.Verifier))
	if f.hostedDomain != "" {
		options = append(options, oauth2.SetAuthURLParam("hd", f.hostedDomain))
	}
	if signIn.LoginHint != "" {
		options = append(options, oauth2.SetAuthURLParam("login_hint", signIn.LoginHint))
	}
	if signIn.SelectAccount {
		options = append(options, oauth2.SetAuthURLParam("prompt", "select_account"))
	}
	return issuer.config.AuthCodeURL(signIn.State, options...), nil
}

func redirectTo(redirectURL string) []oauth2.AuthCodeOption {
	if redirectURL == "" {
		return nil
	}
	return []oauth2.AuthCodeOption{oauth2.SetAuthURLParam("redirect_uri", redirectURL)}
}

// OnlineExchange trades the code the issuer redirected to redirectURL, with signIn's PKCE
// verifier, for the signed-in person's verified ID token claims (the Workspace claims too, when
// the flow has a hosted domain). The ID token must carry signIn's nonce, and fails with ErrNonce
// when it carries another. A refresh token the issuer returns anyway is dropped, never returned:
// an online sign-in keeps none. It fails with ErrIssuerUnavailable while the issuer is not
// discovered, when its token endpoint cannot answer the exchange (exchange), and when the issuer's
// key set cannot be read to check the ID token, an error that carries the key set's wait
// (RetryAfter).
func (f *CodeFlow) OnlineExchange(ctx context.Context, redirectURL, code string, signIn OnlineSignIn) (Claims, error) {
	if signIn.Nonce == "" || signIn.Verifier == "" {
		return Claims{}, errors.New("oidc: an online sign-in needs its nonce and PKCE verifier")
	}
	session, err := f.exchange(ctx, redirectURL, code, signIn.Nonce, oauth2.VerifierOption(signIn.Verifier))
	if err != nil {
		return Claims{}, err
	}
	return session.Claims, nil
}

// Refresh renews a sign-in with its refresh token, returning the person's claims as the issuer
// holds them now. TokenTimeout on the code flow's clock (NewCodeFlowOn), or the
// test's arm in its place (WithWaitArm), bounds each token request and its body.
// Its error matches ErrGrantRefused when the endpoint answered 400 or 401 with
// the OAuth error invalid_grant (oauthrefusal.EndsGrant): the refresh
// token has expired, been revoked, or is not this client's, so the sign-in is over. Every other
// failure matches ErrIssuerUnavailable and says nothing about the sign-in: the issuer not
// discovered, no answer or a timeout, an outage (oauthrefusal.Outage: a 5xx, a 408 or a 429), any
// other status or OAuth error (invalid_client among them: the client's own configuration, not the
// person), or an answer without an ID token that verifies.
func (f *CodeFlow) Refresh(ctx context.Context, refreshToken string) (Session, error) {
	issuer, err := f.discovery.discover(ctx)
	if err != nil {
		return Session{}, err
	}
	requestCtx := context.WithValue(ctx, oauth2.HTTPClient, f.refreshClient)
	token, err := issuer.config.TokenSource(requestCtx, &oauth2.Token{RefreshToken: refreshToken}).Token()
	if err != nil {
		if oauthrefusal.EndsGrant(err) {
			return Session{}, fmt.Errorf("oidc: refresh: %w: %w", ErrGrantRefused, err)
		}
		return Session{}, fmt.Errorf("oidc: refresh: %w: %w", ErrIssuerUnavailable, err)
	}
	session, err := f.session(ctx, issuer, token)
	if err != nil {
		return Session{}, fmt.Errorf("oidc: refresh: %w: %w", ErrIssuerUnavailable, err)
	}
	return session, nil
}

// Revoke revokes refreshToken at the revocation endpoint the issuer's discovery document names
// (RFC 7009), as the client with HTTP Basic, as Cognito's /oauth2/revoke requires of a client with
// a secret; the issuer ends every token it issued from it. An issuer answers 200 for a token it
// has revoked already or does not know, so that is success too. Any other answer, a redirect
// included, is an error naming the HTTP status and the OAuth error code the body names, if any;
// the error never carries the token. The request and the read of its answer are bounded by
// TokenTimeout on the code flow's clock (NewCodeFlowOn), or a test's arm (WithWaitArm).
func (f *CodeFlow) Revoke(ctx context.Context, refreshToken string) error {
	issuer, err := f.discovery.discover(ctx)
	if err != nil {
		return err
	}
	if issuer.revocationURL == "" {
		return errors.New("oidc: revoke: the issuer names no revocation_endpoint in its discovery document")
	}
	ctx, cancel := f.tokenArm(ctx, TokenTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, issuer.revocationURL, strings.NewReader(url.Values{"token": {refreshToken}}.Encode()))
	if err != nil {
		return fmt.Errorf("oidc: revoke: %w", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.SetBasicAuth(url.QueryEscape(issuer.config.ClientID), url.QueryEscape(issuer.config.ClientSecret))
	response, err := f.revokeClient.Do(request)
	if err != nil {
		return fmt.Errorf("oidc: revoke: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		return nil
	}
	var body struct {
		Error string `json:"error"`
	}
	if json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&body) != nil || body.Error == "" {
		return fmt.Errorf("oidc: revoke: the issuer answered HTTP %d", response.StatusCode)
	}
	return fmt.Errorf("oidc: revoke: the issuer answered HTTP %d %s", response.StatusCode, body.Error)
}

func (f *CodeFlow) session(ctx context.Context, issuer *codeFlowIssuer, token *oauth2.Token) (Session, error) {
	raw, ok := token.Extra("id_token").(string)
	if !ok || raw == "" {
		return Session{}, errors.New("oidc: the issuer's token response carries no id_token")
	}
	verified, claims, err := issuer.verifier.verify(ctx, raw)
	if err != nil {
		return Session{}, fmt.Errorf("oidc: ID token rejected (%s): %w", Reason(err), err)
	}
	var profile struct {
		Name json.RawMessage `json:"name"`
	}
	if err := verified.Claims(&profile); err != nil {
		return Session{}, fmt.Errorf("oidc: ID token rejected (malformed): %w", err)
	}
	claims.Name = jsonString(profile.Name)
	if f.hostedDomain != "" {
		if err := readWorkspaceClaims(verified, &claims); err != nil {
			return Session{}, fmt.Errorf("oidc: ID token rejected (malformed): %w", err)
		}
	}
	return Session{Claims: claims, RefreshToken: token.RefreshToken}, nil
}

type workspaceClaims struct {
	Email         json.RawMessage `json:"email"`
	EmailVerified json.RawMessage `json:"email_verified"`
	HostedDomain  json.RawMessage `json:"hd"`
}

func readWorkspaceClaims(token *gooidc.IDToken, claims *Claims) error {
	var workspace workspaceClaims
	if err := token.Claims(&workspace); err != nil {
		return fmt.Errorf("payload is not a claim set: %w", err)
	}
	claims.Email = jsonString(workspace.Email)
	claims.HostedDomain = jsonString(workspace.HostedDomain)
	claims.EmailVerified = string(workspace.EmailVerified) == "true" || jsonString(workspace.EmailVerified) == "true"
	return nil
}

func jsonString(value json.RawMessage) string {
	var text string
	if json.Unmarshal(value, &text) != nil {
		return ""
	}
	return text
}

func (f *CodeFlow) tokenContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, f.http)
}
