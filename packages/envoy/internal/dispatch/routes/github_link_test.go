package routes

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/callerheadertest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

type linkPrincipals struct {
	email, run string
	principal  auth.Principal
	err        error
}

func (s linkPrincipals) SignInPrincipal(context.Context, string, string, string, auth.Principal) (string, error) {
	return "", errors.New("the link start records no sign-in")
}

func (s linkPrincipals) SignInSubjectPrincipal(context.Context, string, string, string, string, auth.Principal) (string, error) {
	return "", errors.New("the link start records no sign-in")
}

func (s linkPrincipals) BoundPrincipal(_ context.Context, email, run string) (auth.Principal, bool, error) {
	if s.err != nil {
		return auth.Principal{}, false, s.err
	}
	if email != s.email || run != s.run {
		return auth.Principal{}, false, nil
	}
	return s.principal, true, nil
}

const (
	linkOrigin        = "https://dispatch.example"
	linkEmail         = "alice@example.com"
	linkRun           = "6f9b3b1e-0d43-4a59-9d55-2f1d0f6a7c21"
	linkGeneration    = int64(2)
	linkGitHubOrigin  = "http://127.0.0.1:9"
	linkCallback      = linkOrigin + "/auth/github/callback"
	linkClientID      = "Iv1.link-rows"
	linkClientSecret  = "github-link-not-a-secret"
	linkStartTarget   = linkOrigin + githubLinkStartPath
	linkFlowLifetimes = githubLinkMaxAge
)

var linkPrincipal = auth.Principal{Issuer: "https://issuer.example/pool", Subject: "subject-a"}

func linkRouter(t *testing.T, link GitHubLink) (http.Handler, []*http.Cookie) {
	t.Helper()
	sessions := &memorySessionStore{generations: map[string]int64{linkEmail: linkGeneration}}
	ctx, err := BuildAppContext(withDocuments(t, AppContextOptions{
		SigningKey: testSigningKey,
		People:     newMemoryPeople(),
		Sessions:   sessions,
		Identity: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions,
			Principals: linkPrincipals{email: linkEmail, run: linkRun, principal: linkPrincipal}},
		ServerURL:  linkOrigin,
		GitHubLink: link,
		Lifetime:   t.Context(),
	}))
	if err != nil {
		t.Fatalf("build context: %v", err)
	}
	standInEventLog(ctx, 0)
	handler, background := New(ctx, api.Register, roles.All)
	cleanupRouterBackground(t, background)
	return handler, signedInAt(t, linkGeneration)
}

func startLink(handler http.Handler, method, origin string, cookies []*http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
	return startLinkFor(handler, method, origin, cookies, headers, "")
}

func startLinkFor(handler http.Handler, method, origin string, cookies []*http.Cookie, headers map[string]string, person string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, linkStartTarget, strings.NewReader(url.Values{"principal_key": {person}}.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func flowCookieOf(response *httptest.ResponseRecorder) *http.Cookie {
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == githubLinkCookie {
			return cookie
		}
	}
	return nil
}

var (
	onwardRefresh = regexp.MustCompile(`<meta http-equiv="refresh" content="0; url=([^"]+)">`)
	onwardLink    = regexp.MustCompile(`<a href="([^"]+)">`)
)

func onwardAddress(t *testing.T, start *httptest.ResponseRecorder, host string) *url.URL {
	t.Helper()
	requirePageHeaders(t, "the link start's page", host, start, framedByNoSite)
	return onwardDestination(t, start)
}

func onwardDestination(t *testing.T, start *httptest.ResponseRecorder) *url.URL {
	t.Helper()
	refresh, link := onwardRefresh.FindStringSubmatch(start.Body.String()), onwardLink.FindStringSubmatch(start.Body.String())
	if start.Code != http.StatusOK || start.Header().Get("Referrer-Policy") != "no-referrer" || start.Header().Get("Cache-Control") != "no-store" ||
		refresh == nil || link == nil || refresh[1] != link[1] {
		t.Fatalf("the link start: %d %v %s, want 200 with a page that goes on to the address it links, not stored, sending no referrer", start.Code, start.Header(), start.Body.String())
	}
	address, err := url.Parse(html.UnescapeString(link[1]))
	if err != nil {
		t.Fatalf("the link start sends the browser to %q: %v", link[1], err)
	}
	return address
}

var linkSettings = GitHubLink{ClientID: linkClientID, ClientSecret: linkClientSecret, WebOrigin: linkGitHubOrigin, CallbackURL: linkCallback}

func TestBrowserPrincipalTheLinkStartBindsItsStateAndFlowToTheInitiatingPrincipal(t *testing.T) {
	t.Parallel()
	handler, cookies := linkRouter(t, linkSettings)
	before := time.Now()
	start := startLink(handler, http.MethodPost, linkOrigin, cookies, nil)
	after := time.Now()
	location := onwardAddress(t, start, "dispatch.example")
	if location.Scheme+"://"+location.Host != linkGitHubOrigin || location.Path != "/login/oauth/authorize" {
		t.Fatalf("the link start sent the browser to %q, want %s/login/oauth/authorize", location, linkGitHubOrigin)
	}
	query := location.Query()
	if query.Get("client_id") != linkClientID || query.Get("redirect_uri") != linkCallback || query.Get("code_challenge_method") != "S256" {
		t.Errorf("the authorization names %v, want client_id %s, redirect_uri %s and S256", query, linkClientID, linkCallback)
	}
	if got := start.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("the link start's Cache-Control is %q, want no-store", got)
	}

	cookie := flowCookieOf(start)
	if cookie == nil {
		t.Fatal("the link start set no flow cookie")
	}
	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != githubLinkCookiePath || cookie.MaxAge != linkFlowLifetimes {
		t.Errorf("the flow cookie is %+v, want HttpOnly, Secure, SameSite=Strict below %s for %d seconds", cookie, githubLinkCookiePath, linkFlowLifetimes)
	}
	var flow githubLinkFlow
	if !openValue(testSigningKey, githubLinkFlowFormat, githubLinkFlowPurpose, cookie.Value, &flow) {
		t.Fatalf("the flow cookie %q does not open as a link flow", cookie.Value)
	}
	if flow.Email != linkEmail || flow.Issuer != linkPrincipal.Issuer || flow.Subject != linkPrincipal.Subject ||
		flow.Generation == nil || *flow.Generation != linkGeneration || flow.Origin != linkOrigin || flow.Nonce == "" || flow.Verifier == "" {
		t.Errorf("the flow binds %+v, want %s, %+v, generation %d and %s", flow, linkEmail, linkPrincipal, linkGeneration, linkOrigin)
	}
	if drawn, err := base64.RawURLEncoding.DecodeString(flow.Nonce); err != nil || len(drawn) != 24 {
		t.Errorf("the flow's nonce decodes to %d bytes (%v), want 24 bytes of base64url", len(drawn), err)
	}
	lifetime := int64(linkFlowLifetimes)
	if flow.Exp < before.Unix()+lifetime || flow.Exp > after.Unix()+lifetime {
		t.Errorf("the flow lapses at %d, want ten minutes after the start, between %d and %d", flow.Exp, before.Unix()+lifetime, after.Unix()+lifetime)
	}
	if got := query.Get("code_challenge"); got != oauth2.S256ChallengeFromVerifier(flow.Verifier) {
		t.Errorf("the authorization's challenge %q is no S256 challenge of the flow's verifier", got)
	}

	signed := query.Get("state")
	var state githubLinkState
	if !openValue(testSigningKey, githubLinkStateFormat, githubLinkStatePurpose, signed, &state) {
		t.Fatalf("the state %q does not open as a link state", signed)
	}
	if state.Nonce != flow.Nonce || state.Origin != linkOrigin || state.Exp != flow.Exp {
		t.Errorf("the state is %+v, want the flow's nonce and expiry and %s", state, linkOrigin)
	}
	var fields map[string]any
	if !openValue(testSigningKey, githubLinkStateFormat, githubLinkStatePurpose, signed, &fields) || len(fields) != 3 ||
		fields["nonce"] == nil || fields["origin"] == nil || fields["exp"] == nil {
		t.Errorf("the state carries %v, want its nonce, its origin and its expiry alone", fields)
	}
	if openValue(testSigningKey, githubLinkFlowFormat, githubLinkFlowPurpose, signed, &githubLinkFlow{}) ||
		openValue(testSigningKey, githubLinkStateFormat, githubLinkStatePurpose, cookie.Value, &githubLinkState{}) {
		t.Error("the state opens as a flow, or the flow as a state")
	}
	if _, ok := verifyOAuthState(testSigningKey, signed, time.Now()); ok {
		t.Error("the link's state verifies as a sign-in state")
	}
	if _, ok := verifyOAuthState(testSigningKey, cookie.Value, time.Now()); ok {
		t.Error("the link's flow cookie verifies as a sign-in state")
	}

	again := startLink(handler, http.MethodPost, linkOrigin, cookies, nil)
	var second githubLinkFlow
	if next := flowCookieOf(again); next == nil || !openValue(testSigningKey, githubLinkFlowFormat, githubLinkFlowPurpose, next.Value, &second) ||
		second.Nonce == flow.Nonce || second.Verifier == flow.Verifier {
		t.Errorf("a second start: %d, flow %+v, want a fresh nonce and verifier", again.Code, second)
	}
}

func TestBrowserPrincipalTheLinkStartStartsNothingWithoutAVerifiedBrowserPrincipal(t *testing.T) {
	t.Parallel()
	handler, cookies := linkRouter(t, linkSettings)
	sessionAlone := []*http.Cookie{cookies[0]}
	for name, tc := range map[string]struct {
		method, origin string
		cookies        []*http.Cookie
		headers        map[string]string
		status         int
		code           string
	}{
		"another site's page":          {http.MethodPost, "https://elsewhere.example", cookies, nil, http.StatusForbidden, "ORIGIN_REFUSED"},
		"a bearer beside the cookies":  {http.MethodPost, linkOrigin, cookies, map[string]string{"Authorization": "Bearer agent-token"}, http.StatusForbidden, "BROWSER_SIGN_IN_REQUIRED"},
		"a session with no principal":  {http.MethodPost, linkOrigin, sessionAlone, nil, http.StatusForbidden, "BROWSER_SIGN_IN_REQUIRED"},
		"no credential":                {http.MethodPost, linkOrigin, nil, nil, http.StatusUnauthorized, "NO_IDENTITY"},
		"a GET of the start's address": {http.MethodGet, "", cookies, nil, 0, ""},
	} {
		response := startLink(handler, tc.method, tc.origin, tc.cookies, tc.headers)
		if tc.status == 0 && (response.Code != http.StatusNotFound && response.Code != http.StatusMethodNotAllowed) ||
			tc.status != 0 && (response.Code != tc.status || tc.code != "" && errorCodeOf(t, response) != tc.code) {
			t.Errorf("%s: %d %s, want %d %s", name, response.Code, response.Body.String(), tc.status, tc.code)
		}
		if flowCookieOf(response) != nil || onwardLink.MatchString(response.Body.String()) {
			t.Errorf("%s started a link: flow cookie %v, %s", name, flowCookieOf(response), response.Body.String())
		}
	}

	unconfigured, cookies := linkRouter(t, GitHubLink{ClientID: linkClientID, ClientSecret: linkClientSecret, WebOrigin: linkGitHubOrigin})
	response := startLink(unconfigured, http.MethodPost, linkOrigin, cookies, nil)
	if response.Code != http.StatusServiceUnavailable || errorCodeOf(t, response) != apicode.GitHubLinkUnconfigured.ServerName() || flowCookieOf(response) != nil {
		t.Errorf("a start on a server with no link callback: %d %s, want 503 %s and no flow cookie", response.Code, response.Body.String(), apicode.GitHubLinkUnconfigured.ServerName())
	}
}

func TestBrowserPrincipalTheLinkStartStartsNothingForAPageOfAnotherPerson(t *testing.T) {
	t.Parallel()
	handler, cookies := linkRouter(t, linkSettings)
	request := httptest.NewRequest(http.MethodGet, linkOrigin+"/auth/whoami", nil)
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, request)
	var signedIn whoamiAnswer
	if err := json.Unmarshal(answer.Body.Bytes(), &signedIn); err != nil || signedIn.PrincipalKey == "" {
		t.Fatalf("whoami answers %d %s (%v), want the signed-in person's principal key", answer.Code, answer.Body.String(), err)
	}

	own := startLinkFor(handler, http.MethodPost, linkOrigin, cookies, nil, signedIn.PrincipalKey)
	if location := onwardAddress(t, own, "dispatch.example"); location.Path != "/login/oauth/authorize" || flowCookieOf(own) == nil {
		t.Errorf("a start from the signed-in person's page goes on to %s with flow cookie %v, want GitHub and a flow", location, flowCookieOf(own))
	}

	other := startLinkFor(handler, http.MethodPost, linkOrigin, cookies, nil, signedIn.PrincipalKey+"x")
	if other.Code != http.StatusSeeOther || other.Header().Get("Location") != githubLinkSettingsPage || other.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("a start from another person's page: %d %v, want 303 to %s, not stored", other.Code, other.Header(), githubLinkSettingsPage)
	}
	if flowCookieOf(other) != nil || onwardLink.MatchString(other.Body.String()) && strings.Contains(other.Body.String(), linkGitHubOrigin) {
		t.Errorf("a start from another person's page started a link: flow cookie %v, %s", flowCookieOf(other), other.Body.String())
	}
}

func TestWhoamiPrincipalKeyBelongsToVerifiedPrincipal(t *testing.T) {
	t.Parallel()
	read := func(principal auth.Principal, verified bool) string {
		t.Helper()
		sessions := &memorySessionStore{generations: map[string]int64{linkEmail: linkGeneration}}
		ctx, err := BuildAppContext(withDocuments(t, AppContextOptions{
			SigningKey: testSigningKey,
			People:     newMemoryPeople(),
			Sessions:   sessions,
			Identity: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions,
				Principals: linkPrincipals{email: linkEmail, run: linkRun, principal: principal}},
			ServerURL: linkOrigin,
			Lifetime:  t.Context(),
		}))
		if err != nil {
			t.Fatal(err)
		}
		standInEventLog(ctx, 0)
		handler, background := New(ctx, api.Register, roles.All)
		cleanupRouterBackground(t, background)
		request := httptest.NewRequest(http.MethodGet, linkOrigin+"/auth/whoami", nil)
		session, binding := auth.IssuePrincipalSession(linkEmail, linkGeneration, linkRun, testSigningKey, true)
		headers := []string{session}
		if verified {
			headers = append(headers, binding)
		}
		for _, header := range headers {
			cookie, err := http.ParseSetCookie(header)
			if err != nil {
				t.Fatal(err)
			}
			request.AddCookie(cookie)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("whoami answered %d: %s", response.Code, response.Body.String())
		}
		var answer whoamiAnswer
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		if answer.Login != linkEmail {
			t.Fatalf("whoami changed the sign-in: %+v", answer)
		}
		return answer.PrincipalKey
	}
	first := read(linkPrincipal, true)
	if first == "" || read(linkPrincipal, true) != first {
		t.Fatal("the same principal did not keep its opaque key across requests")
	}
	if read(auth.Principal{Issuer: linkPrincipal.Issuer, Subject: "reassigned-subject"}, true) == first {
		t.Fatal("the same email's new subject inherited the principal key")
	}
	if read(auth.Principal{Issuer: "https://another-issuer.example", Subject: linkPrincipal.Subject}, true) == first {
		t.Fatal("another issuer inherited the principal key")
	}
	if read(linkPrincipal, false) != "" {
		t.Fatal("a session without a verified principal received a principal key")
	}
}

func TestBrowserPrincipalTheLinkStartNeedsTheClientSecret(t *testing.T) {
	t.Parallel()
	link := linkSettings
	link.ClientSecret = ""
	handler, cookies := linkRouter(t, link)
	response := startLink(handler, http.MethodPost, linkOrigin, cookies, nil)
	if response.Code != http.StatusServiceUnavailable || errorCodeOf(t, response) != apicode.GitHubLinkUnconfigured.ServerName() {
		t.Errorf("a start without the client secret: %d %s, want 503 %s", response.Code, response.Body.String(), apicode.GitHubLinkUnconfigured.ServerName())
	}
	if onwardLink.MatchString(response.Body.String()) || flowCookieOf(response) != nil {
		t.Errorf("a start without the client secret started a link: %s, flow cookie %v", response.Body.String(), flowCookieOf(response))
	}
}

func TestGitHubLinkPrincipalFailureKeepsTheSignedInCaller(t *testing.T) {
	t.Parallel()
	rig := newLinkCompletionRigOn(t, &linkGitHub{}, nil, errors.New("the principal store is unavailable"))
	for _, path := range []string{githubLinkStartPath, githubLinkCompletePath} {
		t.Run(path, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, linkOrigin+path, nil)
			request.Header.Set("Origin", linkOrigin)
			for _, cookie := range rig.cookies {
				request.AddCookie(cookie)
			}
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, request)
			if response.Code != http.StatusInternalServerError || errorCodeOf(t, response) != "IDENTITY_ERROR" {
				t.Fatalf("the principal lookup failure answered %d %s, want 500 IDENTITY_ERROR", response.Code, response.Body.String())
			}
			want := map[string]any{
				"kind": "user", "person": linkEmail, "scopes": []any{"person", "approve", "p0", "settings", "issue-create"},
				"sign_in_required": false,
			}
			if problem := callerheadertest.Difference(response.Header().Values(callerheadertest.Header), want); problem != "" {
				t.Error(problem)
			}
		})
	}
}
