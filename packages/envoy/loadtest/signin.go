package main

// Cookie sign-in (README.md, "The stack" and "The polls run"): under stack.json's signin "cookie"
// the stack's Dispatch takes no identity header (DISPATCH_IDENTITY=cookie), so each command that
// sends as a person first signs that person in at the stack's dev-oidc-issuer, one at a time and
// before its window, and then sends the person's session cookie in place of the header.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// The ways stack.json's signin says the stack's Dispatch names a person (stack.sh launch_dispatch,
// LOADTEST_SIGNIN): the trusted identity header, or a session cookie its own sign-in issued.
const (
	signInHeader = "header"
	signInCookie = "cookie"
)

const (
	// signInDomain is the domain of the address each header name signs in as: a cookie login is
	// an address (identity.GroupRule reads it from the pool username), and a header name is none.
	signInDomain = "loadtest.test"
	// signInGroup is the sign-in pool group each signed-in person is a member of, the one the
	// stack's cookie Dispatch admits (stack.sh's DISPATCH_SIGNIN_GROUP).
	signInGroup = "loadtest-people"
	// signInProvider is the federated provider dev-oidc-issuer names each person's pool username
	// after (cmd/dev-oidc-issuer devProvider).
	signInProvider = "DevIdP"
	// sessionCookie is the cookie Dispatch keeps a signed-in person's session in.
	sessionCookie = "dsession"
	// signInsFile is a step's record of every sign-in made for it (signInRecord).
	signInsFile = "signins.json"
	// signInRetry is how long a sign-in asks again a step Dispatch answers 503: /auth/start until
	// Dispatch has discovered its issuer, which it does in the background from its boot, and
	// /auth/whoami until an event id is proven final. signInPause is the wait between two asks.
	signInRetry = 30 * time.Second
	signInPause = 200 * time.Millisecond
)

// personCount is how many people the route mix's person reads and a step's person writes are
// spread over: person-0 to person-6.
const personCount = 7

// personName is the name person i of a step is sent as.
func personName(i int) string { return "person-" + strconv.Itoa(i) }

// probeViewer is the name probeDashboard dials the dashboard stream as, once, before the window.
const probeViewer = "viewer-probe"

// signInLogin is the address a header name signs in as.
func signInLogin(name string) string { return name + "@" + signInDomain }

// signInClaims are the ID token claims dev-oidc-issuer's person(login, signInGroup) builds
// (cmd/dev-oidc-issuer/main.go): the subject and email the address, lowercased, email_verified,
// hd the address's domain, the pool username of a user federated from signInProvider, and the
// pool group the stack's Dispatch admits.
func signInClaims(login string) map[string]any {
	login = strings.ToLower(login)
	_, domain, _ := strings.Cut(login, "@")
	return map[string]any{
		"sub": login, "email": login, "email_verified": true, "hd": domain,
		"cognito:username": signInProvider + "_" + login,
		"identities":       []map[string]any{{"providerName": signInProvider}},
		"cognito:groups":   []string{signInGroup},
	}
}

// readSignInMode is stack.json's signin: signInCookie or signInHeader, header for a file without
// the key. A foreign run takes nothing from stack.json, so it sends the header.
func readSignInMode(stackPath string, foreign bool) (string, error) {
	if foreign {
		return signInHeader, nil
	}
	b, err := os.ReadFile(stackPath)
	if err != nil {
		return "", fmt.Errorf("read stack: %w", err)
	}
	var st struct {
		SignIn *string `json:"signin"`
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return "", fmt.Errorf("stack file %s: %w", stackPath, err)
	}
	switch {
	case st.SignIn == nil:
		return signInHeader, nil
	case *st.SignIn == signInHeader || *st.SignIn == signInCookie:
		return *st.SignIn, nil
	}
	return "", fmt.Errorf("stack file %s: signin is %q, want %s or %s", stackPath, *st.SignIn, signInHeader, signInCookie)
}

// errNotSignedIn is the refusal of a request, socket or stream for a person never signed in
// under cookie sign-in: it is sent in no one's name, and never in the identity header.
var errNotSignedIn = errors.New("a person never signed in")

// personAuth is how a cookie step's person requests, live sockets, document sockets and SSE
// streams name their person: the session cookie each signed-in name's sign-in kept, which loadgen
// sends by hand, since Dispatch sets it Secure and the stack serves plain http, and, on an unsafe
// method, the server's own Origin, which Dispatch requires beside a session cookie
// (routes.enforceCookieOrigin). A nil *personAuth is header sign-in: the name goes in the trusted
// identity header.
type personAuth struct {
	// origin is the server's URL, the Origin an unsafe request carries.
	origin string
	// cookies are each signed-in name's Cookie header value.
	cookies map[string]string
	// refused is the first name a request, socket or stream was refused for (errNotSignedIn).
	refused atomic.Pointer[string]
}

// apply names person name on h for a request of method: under header sign-in in the identity
// header; under cookie sign-in by the name's session cookie, with the server's Origin on an
// unsafe method, or, for a name with no cookie, not at all, refusing it with errNotSignedIn.
func (p *personAuth) apply(h http.Header, name, method string) error {
	if p == nil {
		h.Set("X-Dispatch-User", name)
		return nil
	}
	cookie, ok := p.cookies[name]
	if !ok {
		p.refused.CompareAndSwap(nil, &name)
		return fmt.Errorf("%w: %s (a cookie step sends only as the names it signed in before its window, and never sends the identity header)", errNotSignedIn, name)
	}
	h.Set("Cookie", cookie)
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		h.Set("Origin", p.origin)
	}
	return nil
}

// header is a new header naming person name for a request of method (apply).
func (p *personAuth) header(name, method string) (http.Header, error) {
	h := http.Header{}
	if err := p.apply(h, name, method); err != nil {
		return nil, err
	}
	return h, nil
}

// refusedName is the first name a request, socket or stream was refused for, "" for none.
func (p *personAuth) refusedName() string {
	if p == nil {
		return ""
	}
	if name := p.refused.Load(); name != nil {
		return *name
	}
	return ""
}

// signInRecord is one entry of signins.json: the header name, the address it signed in as and
// when Dispatch issued its session.
type signInRecord struct {
	Name       string    `json:"name"`
	Login      string    `json:"login"`
	SignedInAt time.Time `json:"signed_in_at"`
}

// runSignInNames are the person names loadgen run can send as under cfg, in the order it signs
// them in: person-0 to person-6 when its route mix reads as a person or its writes are partly a
// person's (runRequests, writer.do), and the editors' person-0 to person-<editors-1>; each
// dashboard stream's viewer (viewerName), which also makes its reconnect's refetch; the probe's
// viewer; then cfg.signInExtra.
func runSignInNames(cfg runConfig) []string {
	reads := cfg.requests > 0 && slices.ContainsFunc(slices.Concat(cfg.routes.Routes, cfg.baselineRoutes.Routes), func(r route) bool { return r.Person })
	people := cfg.editors.editors
	if reads || (cfg.events > 0 && cfg.human > 0) {
		people = max(people, personCount)
	}
	names := make([]string, 0, people+cfg.live+1+len(cfg.signInExtra))
	for i := range people {
		names = append(names, personName(i))
	}
	for i := range cfg.live {
		names = append(names, viewerName(i))
	}
	names = append(names, probeViewer)
	return append(names, cfg.signInExtra...)
}

// signInRun signs in, one at a time, every name loadgen run can send as under cfg
// (runSignInNames) and records each sign-in in cfg.out's signins.json, before the window.
func signInRun(ctx context.Context, cfg runConfig, a *api, lg *log.Logger) (*personAuth, error) {
	people, recs, err := signInPeople(ctx, a, runSignInNames(cfg))
	if err != nil {
		return nil, err
	}
	if err := recordSignIns(cfg.out, recs); err != nil {
		return nil, err
	}
	lg.Printf("sign-in: %d people signed in by cookie, one at a time, each as <name>@%s (%s)", len(recs), signInDomain, filepath.Join(cfg.out, signInsFile))
	return people, nil
}

// signInPeople signs in each name, one at a time, in order (signIn), and returns the cookies
// that name them and the record of each sign-in.
func signInPeople(ctx context.Context, a *api, names []string) (*personAuth, []signInRecord, error) {
	people := &personAuth{origin: a.base, cookies: make(map[string]string, len(names))}
	recs := make([]signInRecord, 0, len(names))
	for _, name := range names {
		cookie, at, err := signIn(ctx, a, name)
		if err != nil {
			return nil, nil, err
		}
		people.cookies[name] = cookie
		recs = append(recs, signInRecord{Name: name, Login: signInLogin(name), SignedInAt: at.UTC()})
	}
	return people, recs, nil
}

// signIn signs name in at a's Dispatch as signInLogin(name), as a browser signs in at the
// stack's dev-oidc-issuer, and returns the Cookie header value of the session it kept and when
// Dispatch issued it. GET /auth/start sends it to the issuer's authorization, whose path, less
// its /authorize, is the issuer; the person's claims (signInClaims) are queued at the issuer's
// POST /_dev/sign-in-as, which the authorization then signs in; the authorization sends it to
// GET /auth/callback, which sets the session cookie. No redirect is followed and no cookie jar
// is used: Dispatch sets its cookies Secure and the stack serves plain http, so the start's
// cookies go to the callback by hand and dsession is kept from the callback's Set-Cookie by
// hand. GET /auth/whoami with the cookie must then name the address, or the sign-in fails.
func signIn(ctx context.Context, a *api, name string) (string, time.Time, error) {
	login := signInLogin(name)
	fail := func(format string, args ...any) (string, time.Time, error) {
		return "", time.Time{}, fmt.Errorf("sign in %s as %s: %s", name, login, fmt.Sprintf(format, args...))
	}
	server, err := url.Parse(a.base)
	if err != nil {
		return fail("the Dispatch URL: %v", err)
	}
	client := *a.client
	client.Jar = nil
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	start, err := signInSendUntilServed(ctx, &client, a.base+"/auth/start", nil)
	if err != nil {
		return fail("GET /auth/start: %v", err)
	}
	if start.status != http.StatusFound {
		return fail("GET /auth/start answered %d %s, want 302 to the issuer's authorization", start.status, trunc(start.body))
	}
	authorization, err := url.Parse(start.header.Get("Location"))
	if err != nil || !authorization.IsAbs() || !strings.HasSuffix(authorization.Path, "/authorize") {
		return fail("GET /auth/start sent the sign-in to %s, which is no issuer's /authorize", addressOf(start.header.Get("Location")))
	}
	issuer := url.URL{Scheme: authorization.Scheme, Host: authorization.Host, Path: strings.TrimSuffix(authorization.Path, "/authorize")}
	stateCookies := setCookies(start.header)
	if len(stateCookies) == 0 {
		return fail("GET /auth/start set no cookie, so the callback could not tell the sign-in is this one")
	}

	claims, err := json.Marshal(signInClaims(login))
	if err != nil {
		return fail("the claims: %v", err)
	}
	queued, err := signInSend(ctx, &client, http.MethodPost, issuer.String()+"/_dev/sign-in-as", claims, nil)
	if err != nil {
		return fail("POST the issuer's /_dev/sign-in-as: %v", err)
	}
	if queued.status != http.StatusNoContent {
		return fail("POST the issuer's /_dev/sign-in-as answered %d %s, want 204", queued.status, trunc(queued.body))
	}

	authorized, err := signInSend(ctx, &client, http.MethodGet, authorization.String(), nil, nil)
	if err != nil {
		return fail("GET the issuer's /authorize: %v", err)
	}
	if authorized.status != http.StatusFound {
		return fail("the issuer's /authorize answered %d %s, want 302 to Dispatch's callback", authorized.status, trunc(authorized.body))
	}
	callback, err := url.Parse(authorized.header.Get("Location"))
	if err != nil || callback.Scheme != server.Scheme || callback.Host != server.Host || callback.Path != "/auth/callback" {
		return fail("the issuer sent the sign-in to %s, not to %s/auth/callback", addressOf(authorized.header.Get("Location")), a.base)
	}
	called, err := signInSend(ctx, &client, http.MethodGet, callback.String(), nil, stateCookies)
	if err != nil {
		return fail("GET /auth/callback: %v", err)
	}
	at := time.Now()
	var session *http.Cookie
	for _, c := range setCookies(called.header) {
		if c.Name == sessionCookie {
			session = c
		}
	}
	if called.status != http.StatusFound || session == nil {
		return fail("GET /auth/callback answered %d %s, want 302 with a %s cookie", called.status, trunc(called.body), sessionCookie)
	}

	whoami, err := signInSendUntilServed(ctx, &client, a.base+"/auth/whoami", []*http.Cookie{session})
	if err != nil {
		return fail("GET /auth/whoami: %v", err)
	}
	var who struct {
		Login string `json:"login"`
	}
	if whoami.status != http.StatusOK || json.Unmarshal(whoami.body, &who) != nil {
		return fail("GET /auth/whoami with the session cookie answered %d %s, want 200 naming %s", whoami.status, trunc(whoami.body), login)
	}
	if who.Login != login {
		return fail("GET /auth/whoami with the session cookie names %q: the cookie is another person's", who.Login)
	}
	return (&http.Cookie{Name: session.Name, Value: session.Value}).String(), at, nil
}

// signInAnswer is one answer of a sign-in's step: its status, header and body.
type signInAnswer struct {
	status int
	header http.Header
	body   []byte
}

// signInSend sends one request of a sign-in with cookies in its Cookie header and body, as JSON,
// when not nil, and reads the whole answer.
func signInSend(ctx context.Context, client *http.Client, method, target string, body []byte, cookies []*http.Cookie) (signInAnswer, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rdr)
	if err != nil {
		return signInAnswer{}, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, c := range cookies {
		req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	}
	resp, err := client.Do(req)
	if err != nil {
		return signInAnswer{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return signInAnswer{status: resp.StatusCode, header: resp.Header, body: b}, err
}

// signInSendUntilServed is a GET of target that it asks again, every signInPause, for as long as
// Dispatch answers 503 and signInRetry has not passed.
func signInSendUntilServed(ctx context.Context, client *http.Client, target string, cookies []*http.Cookie) (signInAnswer, error) {
	deadline := time.Now().Add(signInRetry)
	for {
		ans, err := signInSend(ctx, client, http.MethodGet, target, nil, cookies)
		if err != nil || ans.status != http.StatusServiceUnavailable || time.Now().After(deadline) {
			return ans, err
		}
		if !sleepUntil(ctx, time.Now().Add(signInPause)) {
			return ans, ctx.Err()
		}
	}
}

// setCookies are the cookies an answer's Set-Cookie headers set, leaving out each one they
// clear (an empty value or a negative Max-Age).
func setCookies(h http.Header) []*http.Cookie {
	var out []*http.Cookie
	for _, c := range (&http.Response{Header: h}).Cookies() {
		if c.Value != "" && c.MaxAge >= 0 {
			out = append(out, c)
		}
	}
	return out
}

// addressOf is a redirect's target without its query, which carries a sign-in's state, nonce or
// code, for a refusal to name.
func addressOf(location string) string {
	u, err := url.Parse(location)
	if err != nil {
		return "an address that does not parse"
	}
	return fmt.Sprintf("%q", u.Scheme+"://"+u.Host+u.Path)
}

// recordSignIns adds recs to the sign-ins dir's signins.json records, which is none for a file
// that does not exist: a cookie step's before-window check (polls-maps-check) and its loadgen run
// each record their own, so the file lists every sign-in made for the step.
func recordSignIns(dir string, recs []signInRecord) error {
	path := filepath.Join(dir, signInsFile)
	var all []signInRecord
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := decodeStrictJSON(b, &all); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	out, err := json.MarshalIndent(append(all, recs...), "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(out, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
