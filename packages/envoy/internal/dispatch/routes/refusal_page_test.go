package routes

import (
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
)

const browserAccept = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"

//nolint:paralleltest // captureAccessLog replaces the default logger and accesslog output.
func TestARefusedSignInIsAPageForABrowserAndJSONForAProgram(t *testing.T) {
	const next = "/issues/CORE-1?view=a%26b"
	retry := "/auth/start?next=" + url.QueryEscape(next)
	unconfigured, _ := newTestRouter(t)
	rig := newSignInRig(t, "")
	rig.issuer.SignInAs(personClaims(rigGroup))
	authURL, pending := rig.start(t, "http://dispatch.test"+retry)
	state := authURL.Query().Get("state")
	link, linkCookies := linkRouter(t, linkSettings)

	get := func(address string, cookies ...*http.Cookie) *http.Request {
		request := httptest.NewRequest(http.MethodGet, address, nil)
		for _, cookie := range cookies {
			request.AddCookie(cookie)
		}
		return request
	}
	for _, row := range []struct {
		name, route, host string
		handler           http.Handler
		request           func() *http.Request
		status            int
		code, says, again string
	}{
		{"a start on a server with no sign-in", "/auth/start", "dispatch.test", unconfigured,
			func() *http.Request { return get("http://dispatch.test" + retry) },
			http.StatusServiceUnavailable, "SIGNIN_UNCONFIGURED", "is not set up on this server", retry},
		{"a sign-in the issuer refused", "/auth/callback", "dispatch.test", rig.handler,
			func() *http.Request { return get("http://dispatch.test/auth/callback?error=access_denied", pending) },
			http.StatusBadRequest, "AUTH_PARAMS_INVALID", "was cancelled or refused", retry},
		{"a sign-in of another browser", "/auth/callback", "dispatch.test", rig.handler,
			func() *http.Request { return get("http://dispatch.test/auth/callback?code=c&state=" + state) },
			http.StatusBadRequest, "AUTH_STATE_INVALID", "is not the newest one that this browser started", "/auth/start?next=%2F"},
		{"a sign-in that a newer one of this browser replaced", "/auth/callback", "dispatch.test", rig.handler,
			func() *http.Request { return get("http://dispatch.test/auth/callback?code=c&state=older", pending) },
			http.StatusBadRequest, "AUTH_STATE_INVALID", "was used already", retry},
		{"a sign-in whose code the issuer does not know", "/auth/callback", "dispatch.test", rig.handler,
			func() *http.Request { return callbackWith("unissued", state, pending) },
			http.StatusBadGateway, "SIGNIN_FAILED", "could not use the answer", retry},
		{"a link that GitHub refused", githubLinkCallbackPath, "dispatch.example", link,
			func() *http.Request { return get(linkCallback + "?error=access_denied&state=s") },
			http.StatusBadRequest, "GITHUB_LINK_PARAMS_INVALID", "was cancelled or refused at GitHub", githubLinkSettingsPage},
		{"a link whose state is not one of ours", githubLinkCallbackPath, "dispatch.example", link,
			func() *http.Request { return get(linkCallback + "?code=c&state=s") },
			http.StatusBadRequest, "GITHUB_LINK_STATE_INVALID", "This link is too old", githubLinkSettingsPage},
		{"a link started after the session ended", githubLinkStartPath, "dispatch.example", link,
			func() *http.Request { return linkStartRequest(linkOrigin, nil) },
			http.StatusUnauthorized, "NO_IDENTITY", "You are not signed in", githubLinkSettingsPage},
		{"a link started with no verified principal", githubLinkStartPath, "dispatch.example", link,
			func() *http.Request { return linkStartRequest(linkOrigin, linkCookies[:1]) },
			http.StatusForbidden, "BROWSER_SIGN_IN_REQUIRED", "signed in in this browser", githubLinkSettingsPage},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, accept := range []string{browserAccept, "*/*", "application/json, text/html;q=0", ""} {
				logged := captureAccessLog(t)
				request := row.request()
				if accept != "" {
					request.Header.Set("Accept", accept)
				}
				response := httptest.NewRecorder()
				row.handler.ServeHTTP(response, request)
				if response.Code != row.status {
					t.Fatalf("Accept %q: %d %s, want %d", accept, response.Code, response.Body.String(), row.status)
				}
				if got := response.Header().Values("Vary"); !strings.Contains(strings.Join(got, ","), "Accept") {
					t.Errorf("Accept %q: Vary is %q, want it to name Accept", accept, got)
				}
				lines := routeLines(logged, row.route)
				if len(lines) != 1 || accesslogtest.Field(lines[0], "code") != row.code {
					t.Errorf("Accept %q: access-log lines %q, want one with code=%s", accept, lines, row.code)
				}
				if accept != browserAccept {
					if got := errorCodeOf(t, response); got != row.code {
						t.Errorf("Accept %q: code %q, want %q", accept, got, row.code)
					}
					continue
				}
				requireRefusalPage(t, row.host, response, row.code, row.says, row.again)
			}
		})
	}
}

func TestALinkStartRefusedOutsideItsHandlerIsAPageForABrowser(t *testing.T) {
	t.Parallel()
	rig := newLinkCompletionRig(t, &linkGitHub{})
	conflictFirst(t, rig.database, "github_pending_links", 6)
	for _, row := range []struct {
		name, origin string
		status       int
		code, says   string
	}{
		{"from another site", "https://elsewhere.example", http.StatusForbidden, "ORIGIN_REFUSED", "starts from Settings in Dispatch"},
		{"whose every attempt conflicts", linkOrigin, http.StatusServiceUnavailable, "WRITE_CONFLICT", "stored nothing"},
	} {
		for _, accept := range []string{browserAccept, "*/*"} {
			request := linkStartRequest(linkOrigin, rig.cookies)
			request.Header.Set("Origin", row.origin)
			request.Header.Set("Accept", accept)
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, request)
			if response.Code != row.status {
				t.Fatalf("a start %s, Accept %q: %d %s, want %d", row.name, accept, response.Code, response.Body.String(), row.status)
			}
			if got := response.Header().Values("Vary"); !strings.Contains(strings.Join(got, ","), "Accept") {
				t.Errorf("a start %s, Accept %q: Vary is %q, want it to name Accept", row.name, accept, got)
			}
			if accept == browserAccept {
				requireRefusalPage(t, "dispatch.example", response, row.code, row.says, githubLinkSettingsPage)
			} else if got := errorCodeOf(t, response); got != row.code {
				t.Errorf("a start %s, Accept %q: code %q, want %q", row.name, accept, got, row.code)
			}
		}
	}
}

func TestARefusalWithNoSentenceOfItsOwnGetsTheGeneralOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		pages             refusalPages
		refusal           apicode.Code
		code, says, again string
	}{
		{signInRefusalPages(signInToAskedPage), apicode.SigninRecordFailed, "SIGNIN_RECORD_FAILED", "could not complete the sign-in", signInAddress("/")},
		{githubLinkRefusalPages(), apicode.GitHubLinkStartFailed, "GITHUB_LINK_START_FAILED", "could not link your GitHub account", githubLinkSettingsPage},
	} {
		request := httptest.NewRequest(http.MethodGet, "http://dispatch.test/", nil)
		request.Header.Set("Accept", browserAccept)
		response := httptest.NewRecorder()
		row.pages.answering(func(w http.ResponseWriter, req *http.Request) {
			apirefusal.Write(w, req, refusalform.V1, row.refusal, "refused")
		})(response, request)
		requireRefusalPage(t, "dispatch.test", response, row.code, row.says, row.again)
	}
}

func requireRefusalPage(t *testing.T, host string, response *httptest.ResponseRecorder, code, says, again string) {
	t.Helper()
	requirePageHeaders(t, "the refusal page", host, response, framedByNoSite)
	header, page := response.Header(), response.Body.String()
	if got := header.Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Errorf("Content-Type %q, want an HTML page:\n%s", got, page)
	}
	if header.Get("Cache-Control") != "no-store" || header.Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("the page is stored or sends its address on: %v", header)
	}
	if !strings.Contains(page, says) || !strings.Contains(page, "Code: "+code+"<") || strings.Contains(page, `{"`) {
		t.Errorf("the page does not say %q with the code %s alone:\n%s", says, code, page)
	}
	links := onwardLink.FindAllStringSubmatch(page, -1)
	if len(links) != 1 || html.UnescapeString(links[0][1]) != again {
		t.Errorf("the page links %q, want %q alone", links, again)
	}
}
