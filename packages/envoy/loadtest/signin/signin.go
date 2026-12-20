// Package signin names a person to the Dispatch a load test drives, in the form that server takes
// one. On the local stack and in the tests that run Dispatch under header identity
// (DISPATCH_IDENTITY=header:X-Dispatch-User), a person is the X-Dispatch-User header's value. On a
// cluster copy, whose Dispatch runs production's Google sign-in against a stand-in issuer (loadgen
// stub-identity), a person signs in as a browser does: through the server's own /auth/start, the
// issuer's authorization endpoint and the server's /auth/callback, and then sends the session
// cookies the callback set on every request, so the server's cookie check and its hourly
// confirmation at the issuer run on each request as in production.
//
// The environment of the process chooses: LOADTEST_SIGN_IN_ISSUER names the stand-in issuer's
// address, which the person's browser leg reaches in place of the host the server's authorization
// URL names, and LOADTEST_SIGN_IN_ROOTS the PEM file of the roots its certificate chains to. With
// neither set, a person is the header. loadgen and browsertype both read it, so every process of a
// run names its people one way.
package signin

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

// The environment that turns sign-in on.
const (
	IssuerEnv = "LOADTEST_SIGN_IN_ISSUER"
	RootsEnv  = "LOADTEST_SIGN_IN_ROOTS"
)

// LoginHint is the authorization request's parameter that names the account to sign in, as
// Google's authorization endpoint takes it; the stand-in signs in that account.
const LoginHint = "login_hint"

// stateCookie is the cookie the server's /auth/start sets to carry the sign-in in flight
// (internal/dispatch/routes, oauthStateCookie), which its /auth/callback reads back.
const stateCookie = "dispatch_oauth_state"

// signInTimeout bounds one person's whole sign-in: the server's /auth/start, the issuer's
// authorization and the server's /auth/callback, whose code exchange waits the issuer's token
// endpoint.
const signInTimeout = 2 * time.Minute

// People names people to Dispatch: in the header, or by the session cookies of a sign-in through
// the stand-in issuer, each person signed in once a process and the cookies kept.
type People struct {
	// issuer is the stand-in's address, nil for the header form.
	issuer *url.URL
	// browser carries the person's legs to the issuer and to the server, following no redirect,
	// as each leg reads its redirect itself.
	browser *http.Client

	mu       sync.Mutex
	sessions map[string]string
	flights  singleflight.Group
}

// FromEnv is the People the process's environment chooses: the header form with neither setting,
// sign-in through the issuer LOADTEST_SIGN_IN_ISSUER names, trusting the roots of the file
// LOADTEST_SIGN_IN_ROOTS names, with both; one without the other is an error naming the missing
// one.
func FromEnv() (*People, error) {
	issuer, roots := strings.TrimSpace(os.Getenv(IssuerEnv)), strings.TrimSpace(os.Getenv(RootsEnv))
	switch {
	case issuer == "" && roots == "":
		return &People{}, nil
	case issuer == "":
		return nil, fmt.Errorf("%s is set and %s is not: sign-in needs the stand-in issuer's address beside its roots", RootsEnv, IssuerEnv)
	case roots == "":
		return nil, fmt.Errorf("%s is set and %s is not: sign-in needs the roots of the stand-in issuer's certificate", IssuerEnv, RootsEnv)
	}
	pem, err := os.ReadFile(roots)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", RootsEnv, err)
	}
	return Through(issuer, pem)
}

// Through is the People that signs each person in through the issuer at the address issuer,
// whose certificate chains to a root of rootsPEM.
func Through(issuer string, rootsPEM []byte) (*People, error) {
	at, err := url.Parse(issuer)
	if err != nil || (at.Scheme != "https" && at.Scheme != "http") || at.Host == "" || (at.Path != "" && at.Path != "/") || at.RawQuery != "" {
		return nil, fmt.Errorf("%s %q is no http(s) address with no path or query", IssuerEnv, issuer)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(rootsPEM) {
		return nil, fmt.Errorf("%s holds no PEM certificate", RootsEnv)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return &People{
		issuer: &url.URL{Scheme: at.Scheme, Host: at.Host},
		browser: &http.Client{
			Transport:     transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		sessions: map[string]string{},
	}, nil
}

// SignsIn reports whether people sign in, rather than name themselves in the header.
func (p *People) SignsIn() bool { return p.issuer != nil }

// Set puts into header what a request of the person name to the Dispatch at base carries: the
// X-Dispatch-User header in the header form; else the cookies of the person's sign-in, which the
// first call for that person and server makes, and, with origin, base's origin as the request's
// Origin, as a browser sends one with a write and a websocket's upgrade, which the server holds a
// cookie's unsafe request to.
func (p *People) Set(ctx context.Context, header http.Header, base, name string, origin bool) error {
	if p.issuer == nil {
		header.Set(identity.UserHeader, name)
		return nil
	}
	server, err := url.Parse(base)
	if err != nil || server.Host == "" {
		return fmt.Errorf("sign in %s: Dispatch's address %q does not parse", name, base)
	}
	switch server.Scheme {
	case "ws":
		server.Scheme = "http"
	case "wss":
		server.Scheme = "https"
	}
	cookies, err := p.session(ctx, server.Scheme+"://"+server.Host, name)
	if err != nil {
		return err
	}
	header.Set("Cookie", cookies)
	if origin {
		header.Set("Origin", server.Scheme+"://"+server.Host)
	}
	return nil
}

// session is the Cookie header of name's sign-in at the server at origin, signing in once.
func (p *People) session(ctx context.Context, origin, name string) (string, error) {
	key := origin + "\x00" + name
	p.mu.Lock()
	cookies, ok := p.sessions[key]
	p.mu.Unlock()
	if ok {
		return cookies, nil
	}
	got, err, _ := p.flights.Do(key, func() (any, error) {
		signInCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), signInTimeout)
		defer cancel()
		cookies, err := p.signIn(signInCtx, origin, name)
		if err != nil {
			return "", err
		}
		p.mu.Lock()
		p.sessions[key] = cookies
		p.mu.Unlock()
		return cookies, nil
	})
	if err != nil {
		return "", err
	}
	return got.(string), nil
}

// signIn signs name in at the server at origin as a browser does, and answers the Cookie header of
// the session cookies its callback set. The account is name, or name@<the server's domain> for a
// name with no "@", the domain being the hd the server's authorization URL names.
func (p *People) signIn(ctx context.Context, origin, name string) (string, error) {
	fail := func(step string, err error) (string, error) {
		return "", fmt.Errorf("sign in %s at %s: %s: %w", name, origin, step, err)
	}
	start, err := p.leg(ctx, origin+"/auth/start", "")
	if err != nil {
		return fail("the server's /auth/start", err)
	}
	authorize, err := url.Parse(start.Header.Get("Location"))
	if err != nil {
		return fail("the server's /auth/start", fmt.Errorf("its Location does not parse: %w", err))
	}
	var state string
	for _, c := range start.Cookies() {
		if c.Name == stateCookie {
			state = c.Name + "=" + c.Value
		}
	}
	if state == "" {
		return fail("the server's /auth/start", errors.New("it set no "+stateCookie+" cookie"))
	}
	query := authorize.Query()
	account := name
	if !strings.Contains(account, "@") {
		domain := query.Get("hd")
		if domain == "" {
			return fail("the server's authorization URL", errors.New("it names no Workspace domain (hd), so a name with no @ makes no account of it"))
		}
		account = name + "@" + domain
	}
	query.Set(LoginHint, account)
	at := *p.issuer
	at.Path, at.RawQuery = authorize.Path, query.Encode()
	issued, err := p.leg(ctx, at.String(), "")
	if err != nil {
		return fail("the issuer's authorization", err)
	}
	callback, err := p.leg(ctx, issued.Header.Get("Location"), state)
	if err != nil {
		return fail("the server's /auth/callback", err)
	}
	var cookies []string
	for _, c := range callback.Cookies() {
		if c.Value != "" && c.MaxAge >= 0 && c.Name != stateCookie {
			cookies = append(cookies, c.Name+"="+c.Value)
		}
	}
	if len(cookies) == 0 {
		return fail("the server's /auth/callback", errors.New("it set no session cookie"))
	}
	return strings.Join(cookies, "; "), nil
}

// leg sends a GET of target with cookie, and answers its redirect; any other answer is an error
// carrying its status and the start of its body.
func (p *People) leg(ctx context.Context, target, cookie string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	if cookie != "" {
		request.Header.Set("Cookie", cookie)
	}
	response, err := p.browser.Do(request)
	if err != nil {
		return nil, err
	}
	body, _ := io.ReadAll(io.LimitReader(response.Body, 512))
	_ = response.Body.Close()
	if response.StatusCode != http.StatusFound && response.StatusCode != http.StatusSeeOther {
		return nil, fmt.Errorf("%s answered %s: %s", request.URL.Redacted(), response.Status, strings.TrimSpace(string(body)))
	}
	if response.Header.Get("Location") == "" {
		return nil, fmt.Errorf("%s answered %s with no Location", request.URL.Redacted(), response.Status)
	}
	return response, nil
}
