package main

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
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/redact"
)

const (
	signInHeader = "header"
	signInCookie = "cookie"
)

const (
	signInDomain   = "loadtest.test"
	signInGroup    = "loadtest-people"
	signInProvider = "DevIdP"
	sessionCookie  = "dsession"
	signInsFile    = "signins.json"
	signInRetry    = 30 * time.Second
	signInPause    = 200 * time.Millisecond
)

const probeViewer = "viewer-probe"

func signInLogin(name string) string { return name + "@" + signInDomain }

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

var errNotSignedIn = errors.New("a person never signed in")

type personAuth struct {
	origin  string
	cookies map[string]string
	refused atomic.Pointer[string]
}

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

func (p *personAuth) header(name, method string) (http.Header, error) {
	h := http.Header{}
	if err := p.apply(h, name, method); err != nil {
		return nil, err
	}
	return h, nil
}

func (p *personAuth) refusedName() string {
	if p == nil {
		return ""
	}
	if name := p.refused.Load(); name != nil {
		return *name
	}
	return ""
}

type signInRecord struct {
	Name       string    `json:"name"`
	Login      string    `json:"login"`
	SignedInAt time.Time `json:"signed_in_at"`
}

func runSignInNames(cfg runConfig) []string {
	people := cfg.editors.editors
	if cfg.events > 0 && cfg.human > 0 {
		people = max(people, routePeople)
	}
	var fixed []string
	if cfg.requests > 0 {
		for _, rt := range slices.Concat(cfg.routes.Routes, cfg.baselineRoutes.Routes) {
			switch {
			case rt.Identity != identityPerson:
			case rt.person == "":
				people = max(people, routePeople)
			default:
				fixed = append(fixed, rt.person)
			}
		}
	}
	names := make([]string, 0, people+len(fixed)+cfg.live+1+len(cfg.signInExtra))
	for i := range people {
		names = append(names, routePerson(i))
	}
	for _, name := range fixed {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for i := range cfg.live {
		names = append(names, viewerName(i))
	}
	names = append(names, probeViewer)
	return append(names, cfg.signInExtra...)
}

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
		return fail("GET /auth/start answered %d, want 302 to the issuer's authorization", start.status)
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
		return fail("POST the issuer's /_dev/sign-in-as answered %d, want 204", queued.status)
	}

	authorized, err := signInSend(ctx, &client, http.MethodGet, authorization.String(), nil, nil)
	if err != nil {
		return fail("GET the issuer's /authorize: %v", err)
	}
	if authorized.status != http.StatusFound {
		return fail("the issuer's /authorize answered %d, want 302 to Dispatch's callback", authorized.status)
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
		return fail("GET /auth/callback answered %d, want 302 with a %s cookie", called.status, sessionCookie)
	}

	whoami, err := signInSendUntilServed(ctx, &client, a.base+"/auth/whoami", []*http.Cookie{session})
	if err != nil {
		return fail("GET /auth/whoami: %v", err)
	}
	var who struct {
		Login string `json:"login"`
	}
	if whoami.status != http.StatusOK || json.Unmarshal(whoami.body, &who) != nil {
		return fail("GET /auth/whoami with the session cookie answered %d, want 200 naming %s", whoami.status, login)
	}
	if who.Login != login {
		return fail("GET /auth/whoami with the session cookie names %q: the cookie is another person's", who.Login)
	}
	return (&http.Cookie{Name: session.Name, Value: session.Value}).String(), at, nil
}

type signInAnswer struct {
	status int
	header http.Header
	body   []byte
}

func signInSend(ctx context.Context, client *http.Client, method, target string, body []byte, cookies []*http.Cookie) (signInAnswer, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rdr)
	if err != nil {
		return signInAnswer{}, redact.Class(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, c := range cookies {
		req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	}
	resp, err := client.Do(req)
	if err != nil {
		return signInAnswer{}, redact.Class(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return signInAnswer{status: resp.StatusCode, header: resp.Header, body: b}, redact.Class(err)
}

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

func setCookies(h http.Header) []*http.Cookie {
	var out []*http.Cookie
	for _, c := range (&http.Response{Header: h}).Cookies() {
		if c.Value != "" && c.MaxAge >= 0 {
			out = append(out, c)
		}
	}
	return out
}

func addressOf(location string) string {
	u, err := url.Parse(location)
	if err != nil {
		return "an address that does not parse"
	}
	return fmt.Sprintf("%q", u.Scheme+"://"+u.Host+u.Path)
}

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
