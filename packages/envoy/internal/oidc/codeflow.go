package oidc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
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

// tokenClient sends the code exchanges and CheckClient's discovery read and token request.
// A redirect is answered as it stands: following a 307 or 308 would re-send the form, and with it
// a code or the client's secret, to wherever the redirect points. Its Timeout, TokenTimeout on the
// wall clock, bounds each of those calls. An armed client has no Timeout of its own:
// the arm bounds each request, including the response body.
func tokenClient(arm WaitArm) *http.Client {
	if arm != nil {
		return armedTokenClient(arm)
	}
	client := unboundedTokenClient()
	client.Timeout = TokenTimeout
	return client
}

// unboundedTokenClient returns a client with no timeout of its own. All token clients share its
// redirect policy. Revoke uses it directly and sets its own request bound.
func unboundedTokenClient() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

// armedTokenClient bounds each request through arm, including an authentication
// retry and the read of the response body. Without a test arm, refresh uses the
// flow's clock.WithTimeout here.
func armedTokenClient(arm WaitArm) *http.Client {
	client := unboundedTokenClient()
	client.Transport = tokenTimeoutTransport{base: http.DefaultTransport, arm: arm}
	return client
}

type tokenTimeoutTransport struct {
	base http.RoundTripper
	arm  WaitArm
}

func (t tokenTimeoutTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := t.arm(req.Context(), TokenTimeout)
	response, err := t.base.RoundTrip(req.WithContext(ctx))
	if err != nil {
		cancel()
		return nil, err
	}
	// Keep the timeout active while oauth2 reads the response body.
	response.Body = &tokenResponseBody{ReadCloser: redact.StreamAnswer(response, math.MaxInt64), cancel: cancel}
	return response, nil
}

type tokenResponseBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *tokenResponseBody) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}

// signInScopes are the scopes a sign-in asks for: an ID token (openid) naming the person.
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
	discovery *discovery[*codeFlowIssuer]
	// hostedDomain is the Google Workspace domain a domain-mode flow signs people in for; empty in
	// group mode, a Cognito sign-in pool's.
	hostedDomain string
	// http bounds exchanges by TokenTimeout on the wall clock, or by the test's arm.
	http *http.Client
	// refreshClient bounds each request through tokenArm until its body closes.
	refreshClient *http.Client
	// revokeClient has no timeout of its own. Revoke bounds the request through tokenArm.
	revokeClient *http.Client
	// tokenArm is TokenTimeout on the flow's clock, or a test's arm in its place.
	tokenArm WaitArm
}

// codeFlowIssuer is what a code flow reads from its issuer's discovery document: the verifier of
// the ID tokens it issues to the client, which reads the issuer's keys at the jwks_uri the
// document names, the client's endpoints there with the way the client authenticates at its token
// endpoint, and the revocation_endpoint the document names, empty when it names none.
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
// is never called on keeps the wall clock.
func (f *CodeFlow) SpaceFailuresOn(c clock.Clock) { f.discovery.now = c.Now }

// discoverCodeFlow reads issuer's discovery document. An issuer whose document names no
// authorization_endpoint or token_endpoint offers no sign-in, and fails discovery, as does one
// that names no jwks_uri, since no ID token it issues could be checked. One that names no
// revocation_endpoint is accepted, and Revoke fails against it. One whose revocation_endpoint is
// not a string, a null included (endpointString), or whose token_endpoint_auth_methods_supported
// is not an array of strings (authMethods), fails discovery. The ID tokens are checked against
// the key set at jwks_uri through a Keys of the flow's own, as every other verifier of this
// package checks its tokens, so a key set that cannot be read is ErrIssuerUnavailable carrying the
// key set's wait (RetryAfter), never a signature failure. The config every grant starts from, the
// code exchanges', Refresh's and CheckClient's, authenticates as tokenAuthStyle says. Its errors
// name the issuer through redact.URL and a failure as issuerError prints it.
// arm replaces the key-read bound when a test supplied WithWaitArm.
func discoverCodeFlow(ctx context.Context, issuer, clientID, clientSecret string, arm WaitArm) (*codeFlowIssuer, error) {
	s := redact.Scope[*gooidc.Provider](ctx)
	provider, err := redact.OAuth2(s.Read(gooidc.NewProvider(s.Context(), issuer)))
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
	claims := redact.Scope[struct{}](ctx)
	if _, err := redact.OAuth2(claims.Read(struct{}{}, provider.Claims(&metadata))); err != nil {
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

// endpointString is a discovery document's revocation_endpoint, read only as RFC 8414 section 2
// writes it, a JSON string. Decoding into a string alone is not that check: encoding/json reads a
// null into a string as the empty one, which would read as a document naming no revocation
// endpoint. A document with no such member leaves it empty.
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

// authMethods is a discovery document's token_endpoint_auth_methods_supported, read only as RFC
// 8414 section 2 writes it, a JSON array of strings. Decoding into a []string alone is not that
// check: encoding/json reads a null as no array and a null element as the empty string. A
// document with no such member leaves it nil.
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

// tokenAuthStyle is how the client sends its secret to the token endpoint, from the issuer's
// token_endpoint_auth_methods_supported (RFC 8414 section 2): HTTP Basic when the list names
// client_secret_basic, whatever else it names (Basic is RFC 8414's default, and RFC 6749 section
// 2.3.1 has every issuer support it); else the form when it names client_secret_post. Either
// makes every grant one request.
//
// The list says what the issuer supports, not what it lets each client use. An issuer whose list
// names client_secret_basic, and that registers each client for one token_endpoint_auth_method
// (RFC 7591 section 2) and holds it to that method, refuses a client registered for
// client_secret_post alone at every grant, with invalid_client and no second request in the form:
// its exchanges fail, its refreshes read as the issuer unavailable, and CheckClient reports the
// client rejected. Under a list naming client_secret_post and not client_secret_basic, that client
// authenticates in one request in the form, and under no list AutoDetect asks again in the form.
// Cognito documents that its token endpoint takes either style from an app client with a secret.
// Google's list names both, which says only what its endpoint supports; a probe on 2026-11-21 of
// the Google Cloud SDK's installed-app client found both accepted, and that every Google client,
// a web client among them, takes both is an inference no probe has checked.
//
// With no list, or a list naming neither, the style stays x/oauth2's AuthStyleAutoDetect: the
// issuer behind such a document may take the form alone. AutoDetect asks by HTTP Basic and, on
// any failure, a refusal included, again in the form, and keeps the style of
// the first grant that succeeds. Until one has succeeded, a refused grant takes two requests.
// Each has its own TokenTimeout, but a deadline on the caller's context still bounds both.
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

// exchange is the steps both exchanges share: discover the issuer, trade code for its tokens
// there with options (the online exchange's PKCE verifier, and none for the other), verify the
// ID token, and refuse one whose nonce is not the sign-in's with ErrNonce. An empty nonce is
// refused as well, since it binds the token to no sign-in. The token endpoint's answer decides by
// its status alone (oauthrefusal.Outage), once it arrived whole: a 5xx, a 408 or a 429, whatever
// error its body names, an answer whose body was cut off before it read whole (the connection
// closed or reset, or the token request's own timeout ended the read), and no answer at all are an
// issuer that could not answer, and match ErrIssuerUnavailable, as Refresh reads them, as the
// client check reads a cut-off answer and as the broker's minters do (a body read that failed is
// upstream there). Every other answer is the endpoint answering and fails the exchange
// as that answer, never as the issuer unavailable: a refusal, a 4xx with or without an OAuth error
// (whose code, when it names one, is the caller's reason), and a 2xx or 3xx that names an error or
// holds no token. An exchange that got no whole answer because its own ctx ended (the browser left
// the callback) fails with ctx's error, since the issuer was not shown unable to answer: the
// failure's cause is that ctx's end, errors.Is the error ctx.Err names. A cause read from the
// error alone would not do, since the token request's own timeout fails with an error that also
// matches context.DeadlineExceeded (net/http's timeoutError) while the caller is still there.
func (f *CodeFlow) exchange(ctx context.Context, redirectURL, code, nonce string, options ...oauth2.AuthCodeOption) (Session, error) {
	issuer, err := f.discovery.discover(ctx)
	if err != nil {
		return Session{}, err
	}
	answered := &oauthrefusal.Recorder{}
	token, err := redact.OAuth2(issuer.config.Exchange(oauthrefusal.Record(f.tokenContext(ctx), answered), code, append(redirectTo(redirectURL), options...)...))
	if err != nil {
		// The recorder reads the status of the answer an error came from, an answer x/oauth2
		// reports in no *oauth2.RetrieveError among them (a 2xx with no token), and whether its
		// body read whole, which x/oauth2's error for a cut-off body does not wrap.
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

// callerGone reports whether err, a request's failure with no whole answer, came of ctx ending:
// ctx has ended, and err matches the error that names how.
func callerGone(ctx context.Context, err error) bool {
	cause := ctx.Err()
	return cause != nil && errors.Is(err, cause)
}

// OnlineSignIn is one sign-in in online mode, the values the caller generated for it and keeps
// until the callback: the same value goes to OnlineAuthURL and then to OnlineExchange.
type OnlineSignIn struct {
	// State is the value the issuer hands back to the callback, which the caller compares.
	State string
	// Nonce is the value the ID token must carry, binding it to this sign-in.
	Nonce string
	// Verifier is the PKCE code verifier (RFC 7636, oauth2.GenerateVerifier): the authorization
	// request carries its S256 challenge and the exchange the verifier, so a code is worth nothing
	// to whoever intercepts it without the verifier.
	Verifier string
	// LoginHint, when set, names the account the issuer's chooser should offer.
	LoginHint string
	// SelectAccount asks the issuer to show its account chooser (prompt=select_account), for a
	// person switching to another account.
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

// redirectTo is the options that name redirectURL as a request's redirect_uri, and none for an
// empty one, as x/oauth2 leaves out an empty RedirectURL. Each grant passes its redirect this way
// and uses the config discovery built in place, never a copy with its RedirectURL set: the config
// holds x/oauth2's cache of the style it found (a sync/atomic.Value), and a copy taken while a
// Refresh first uses it races with that use.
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
	requestCtx := context.WithValue(ctx, oauth2.HTTPClient, redact.RefusalClient(f.refreshClient))
	token, err := redact.OAuth2(issuer.config.TokenSource(requestCtx, &oauth2.Token{RefreshToken: refreshToken}).Token())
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
// included, is an error naming the HTTP status and the OAuth error code the body names, if any, as
// it prints itself (redact.RemoteText), since the code is the issuer's word, held with every
// credential the request carried redacted (redact.Carried), since whatever answers for the
// endpoint can echo the token or the client's secret back in it; the error never carries the
// token. The request and the read of its answer are bounded by TokenTimeout on the code flow's
// clock (NewCodeFlowOn), or a test's arm (WithWaitArm).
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
	// The token endpoint's encoding (oauth2's AuthStyleInHeader): RFC 6749 section 2.3.1.
	request.SetBasicAuth(url.QueryEscape(issuer.config.ClientID), url.QueryEscape(issuer.config.ClientSecret))
	response, err := f.revokeClient.Do(request)
	if err != nil {
		// net/http's error can quote the answering party's words (a Location that does not parse,
		// read before the client's redirect policy), so it is named by its class alone
		// (redact.Class).
		return fmt.Errorf("oidc: revoke: %w", redact.Class(err))
	}
	defer response.Body.Close()
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		return nil
	}
	var body struct {
		Error redact.RemoteText `json:"error"`
	}
	// A body that is not an OAuth error (a proxy's page) names no code; the status still stands.
	// The code is read through redact.ReadAnswer, so it holds the request's record: an answer in
	// the issuer's place can echo the refresh token or the client's secret there.
	answer, err := redact.ReadAnswer(response, 4096)
	if (err != nil && !errors.Is(err, redact.ErrAnswerTooLarge)) || answer.Decode(&body) != nil || body.Error.IsEmpty() {
		return fmt.Errorf("oidc: revoke: the issuer answered HTTP %d", response.StatusCode)
	}
	return fmt.Errorf("oidc: revoke: the issuer answered HTTP %d %s", response.StatusCode, body.Error)
}

// session verifies the ID token of a token-endpoint answer and returns its claims with the refresh
// token. A domain-mode flow also reads the Workspace claims (Claims.Email, EmailVerified,
// HostedDomain) from the verified token's payload, never from the token's text; Verify, which
// every other token kind goes through, never reads them.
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
	s := redact.Scope[struct{}](ctx)
	if _, err := redact.OAuth2(s.Read(struct{}{}, verified.Claims(&profile))); err != nil {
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

// workspaceClaims are the claims of a Google ID token a domain-mode session reads, each kept as the
// JSON it was written in, so a value of a shape Google does not document reads as absent or false
// rather than failing the sign-in.
type workspaceClaims struct {
	Email         json.RawMessage `json:"email"`
	EmailVerified json.RawMessage `json:"email_verified"`
	HostedDomain  json.RawMessage `json:"hd"`
}

// readWorkspaceClaims reads token's email, email_verified and hd into claims: email and hd when
// each is a JSON string, and email_verified as true only for the JSON true or the string "true",
// Google documenting both. It reads the payload the verified signature covers (token.Claims),
// which is the only place a claim a person or a caller is admitted on may come from.
func readWorkspaceClaims(token *gooidc.IDToken, claims *Claims) error {
	var workspace workspaceClaims
	s := redact.Scope[struct{}](context.Background())
	if _, err := redact.OAuth2(s.Read(struct{}{}, token.Claims(&workspace))); err != nil {
		return fmt.Errorf("payload is not a claim set: %w", err)
	}
	claims.Email = jsonString(workspace.Email)
	claims.HostedDomain = jsonString(workspace.HostedDomain)
	claims.EmailVerified = string(workspace.EmailVerified) == "true" || jsonString(workspace.EmailVerified) == "true"
	return nil
}

// jsonString is value when it is a JSON string, and empty for any other value or none.
func jsonString(value json.RawMessage) string {
	var text string
	if json.Unmarshal(value, &text) != nil {
		return ""
	}
	return text
}

// tokenContext hands oauth2 the exchange client. Unarmed calls use TokenTimeout
// on the wall clock; armed calls use the arm through response-body consumption.
// The default HTTP client has no timeout.
func (f *CodeFlow) tokenContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, redact.RefusalClient(f.http))
}
