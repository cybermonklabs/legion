package routes

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

// linkPrincipals is a durable principal store that binds principal to email at run alone, as the
// people store's binding would after one verified sign-in.
type linkPrincipals struct {
	email, run string
	principal  auth.Principal
}

func (s linkPrincipals) SignInPrincipal(context.Context, string, string, auth.Principal) (string, error) {
	return "", errors.New("the link start records no sign-in")
}

func (s linkPrincipals) SignInSubjectPrincipal(context.Context, string, string, string, auth.Principal) (string, error) {
	return "", errors.New("the link start records no sign-in")
}

func (s linkPrincipals) BoundPrincipal(_ context.Context, email, run string) (auth.Principal, bool, error) {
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

// linkRouter is the router of a cookie-identity server at linkOrigin whose people store binds
// linkPrincipal to linkEmail at linkRun, with alice's sessions at linkGeneration, and link, its
// GitHub link settings; and the cookies a verified sign-in left alice's browser.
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
	handler, background := New(ctx)
	cleanupRouterBackground(t, background)
	var cookies []*http.Cookie
	session, principal := auth.IssuePrincipalSession(linkEmail, linkGeneration, linkRun, testSigningKey, true)
	for _, header := range []string{session, principal} {
		cookie, err := http.ParseSetCookie(header)
		if err != nil {
			t.Fatal(err)
		}
		cookies = append(cookies, cookie)
	}
	return handler, cookies
}

// startLink answers method at the link start from handler for a browser holding cookies, from
// origin, with headers.
func startLink(handler http.Handler, method, origin string, cookies []*http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, linkStartTarget, nil)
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

// flowCookieOf is the link flow cookie response set, nil for none.
func flowCookieOf(response *httptest.ResponseRecorder) *http.Cookie {
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == githubLinkCookie {
			return cookie
		}
	}
	return nil
}

var linkSettings = GitHubLink{ClientID: linkClientID, ClientSecret: linkClientSecret, WebOrigin: linkGitHubOrigin, CallbackURL: linkCallback}

// A verified browser principal's same-origin link start goes to GitHub's authorization with the
// App's client id, the one callback, a state and the S256 challenge of the verifier its flow
// cookie holds. The state is signed for its own purpose and names the initiating origin, a digest
// of the principal and the source session generation, a nonce and the ten-minute expiry, and no
// person. The flow cookie is signed for a purpose of its own and binds the same nonce, the
// verifier, the person, their principal, the session generation and the origin, for the same ten
// minutes, HttpOnly and SameSite=Strict below /auth/github. Neither value opens as the other or as
// a sign-in state, and a second start draws a fresh nonce and verifier.
func TestBrowserPrincipalTheLinkStartBindsItsStateAndFlowToTheInitiatingPrincipal(t *testing.T) {
	t.Parallel()
	handler, cookies := linkRouter(t, linkSettings)
	before := time.Now()
	start := startLink(handler, http.MethodPost, linkOrigin, cookies, nil)
	after := time.Now()
	if start.Code != http.StatusSeeOther {
		t.Fatalf("the link start: %d %s, want 303 to GitHub's authorization", start.Code, start.Body.String())
	}
	location, err := url.Parse(start.Header().Get("Location"))
	if err != nil || location.Scheme+"://"+location.Host != linkGitHubOrigin || location.Path != "/login/oauth/authorize" {
		t.Fatalf("the link start sent the browser to %q, want %s/login/oauth/authorize", start.Header().Get("Location"), linkGitHubOrigin)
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
	generation := linkGeneration
	if state.Nonce != flow.Nonce || state.Origin != linkOrigin || state.Exp != flow.Exp || state.Binding != githubLinkBinding(linkPrincipal, &generation) {
		t.Errorf("the state is %+v, want the flow's nonce and expiry, %s, and the digest of %+v at generation %d", state, linkOrigin, linkPrincipal, linkGeneration)
	}
	if state.Binding == githubLinkBinding(linkPrincipal, nil) || state.Binding == githubLinkBinding(auth.Principal{Issuer: linkPrincipal.Issuer, Subject: "subject-b"}, &generation) {
		t.Error("the state's digest does not tell the session generation or the subject apart")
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

// A link start begins nothing for a request that is no verified browser principal's, and sets no
// flow cookie: another site's page is refused 403 ORIGIN_REFUSED by the origin guard; a machine
// credential beside the browser's own cookies is refused 403 BROWSER_SIGN_IN_REQUIRED; a session
// cookie with no principal cookie, on a server that runs no sign-in to send it to, is refused 403
// BROWSER_SIGN_IN_REQUIRED; a request with no credential is 401 NO_IDENTITY; a GET is no start;
// and a server whose link has no callback answers 503 GITHUB_LINK_UNCONFIGURED.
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
		// A GET is answered as a path no route serves, or a method its route does not serve.
		if tc.status == 0 && (response.Code != http.StatusNotFound && response.Code != http.StatusMethodNotAllowed) ||
			tc.status != 0 && (response.Code != tc.status || tc.code != "" && errorCodeOf(t, response) != tc.code) {
			t.Errorf("%s: %d %s, want %d %s", name, response.Code, response.Body.String(), tc.status, tc.code)
		}
		if flowCookieOf(response) != nil || response.Header().Get("Location") != "" {
			t.Errorf("%s started a link: flow cookie %v, Location %q", name, flowCookieOf(response), response.Header().Get("Location"))
		}
	}

	unconfigured, cookies := linkRouter(t, GitHubLink{ClientID: linkClientID, ClientSecret: linkClientSecret, WebOrigin: linkGitHubOrigin})
	response := startLink(unconfigured, http.MethodPost, linkOrigin, cookies, nil)
	if response.Code != http.StatusServiceUnavailable || errorCodeOf(t, response) != codeGitHubLinkUnconfigured || flowCookieOf(response) != nil {
		t.Errorf("a start on a server with no link callback: %d %s, want 503 %s and no flow cookie", response.Code, response.Body.String(), codeGitHubLinkUnconfigured)
	}
}

// A browser partition identifies the verified account, not its reusable email address.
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
		handler, background := New(ctx)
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

// Without the App's OAuth client secret, a configured client id and callback cannot complete a
// link, so the start refuses before sending the browser to GitHub or setting a flow cookie.
func TestBrowserPrincipalTheLinkStartNeedsTheClientSecret(t *testing.T) {
	t.Parallel()
	link := linkSettings
	link.ClientSecret = ""
	handler, cookies := linkRouter(t, link)
	response := startLink(handler, http.MethodPost, linkOrigin, cookies, nil)
	if response.Code != http.StatusServiceUnavailable || errorCodeOf(t, response) != codeGitHubLinkUnconfigured {
		t.Errorf("a start without the client secret: %d %s, want 503 %s", response.Code, response.Body.String(), codeGitHubLinkUnconfigured)
	}
	if response.Header().Get("Location") != "" || flowCookieOf(response) != nil {
		t.Errorf("a start without the client secret started a link: Location %q, flow cookie %v", response.Header().Get("Location"), flowCookieOf(response))
	}
}
