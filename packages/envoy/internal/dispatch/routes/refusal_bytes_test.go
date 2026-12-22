package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/oidc"
)

var updateRefusalGoldens = flag.Bool("update", false, "rewrite testdata/refusal-bytes.json")

type routerRefusalBytes struct {
	Status        int           `json:"status"`
	ContentType   string        `json:"content_type"`
	Headers       http.Header   `json:"headers"`
	Body          string        `json:"body"`
	RenderingOnly bool          `json:"rendering_only,omitempty"`
	MessageChange messageChange `json:"message_change,omitzero"`
}

// messageChange is why a refusal that keeps its code and status answers another message than the
// base did: the kind of change, and the pull request that made it.
type messageChange struct {
	Kind        string `json:"kind"`
	PullRequest int    `json:"pull_request"`
}

// upstreamTextReplaced is a fixed message for the code in place of the text of an upstream error,
// which can carry a credential: the one change a refusal the router answers makes to its message.
var upstreamTextReplaced = messageChange{Kind: "fixed message in place of upstream error text", PullRequest: 11667}

type routerRefusalRows map[string]routerRefusalBytes

func (rows routerRefusalRows) record(t *testing.T, name, code string, status int, response *httptest.ResponseRecorder, renderingOnly bool, change *messageChange) {
	t.Helper()
	if _, exists := rows[name]; exists {
		t.Fatalf("duplicate refusal row %q", name)
	}
	if change != nil && *change != upstreamTextReplaced {
		t.Errorf("%s: its message change %+v is not the known change %+v", name, *change, upstreamTextReplaced)
	}
	if got := errorCodeOf(t, response); response.Code != status || got != code {
		t.Fatalf("%s: got %d %s, want %d %s", name, response.Code, response.Body.String(), status, code)
	}
	header := response.Result().Header
	kept := make(http.Header)
	for _, key := range []string{"Retry-After", "Allow", "Deprecation", "Link", "Sunset", "Idempotency-Replayed"} {
		if values, ok := header[http.CanonicalHeaderKey(key)]; ok {
			kept[key] = values
		}
	}
	row := routerRefusalBytes{response.Code, header.Get("Content-Type"), kept, response.Body.String(), renderingOnly, messageChange{}}
	if change != nil {
		row.MessageChange = *change
	}
	rows[name] = row
}

func TestEachRouterRefusalKeepsItsBytes(t *testing.T) {
	t.Parallel()
	rows := make(routerRefusalRows)
	routerAdmissionRefusalRows(t, rows)
	routerSignInRefusalRows(t, rows)
	routerDashboardRefusalRows(t, rows)
	routerGitHubRefusalRows(t, rows)
	routerGitHubLinkRefusalRows(t, rows)
	routerCSPRefusalRows(t, rows)
	routerRUMRefusalRows(t, rows)
	for name, row := range rows {
		if strings.Contains(name, "/api/v2") {
			requireStrictProblem(t, name, row)
		}
	}
	const path = "testdata/refusal-bytes.json"
	if *updateRefusalGoldens {
		if t.Failed() {
			return
		}
		data, err := json.MarshalIndent(rows, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var want routerRefusalRows
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	for name, expected := range want {
		if got, ok := rows[name]; !ok {
			t.Errorf("missing refusal row %q", name)
		} else if !reflect.DeepEqual(got, expected) {
			t.Errorf("%s:\n got %+v\nwant %+v", name, got, expected)
		}
	}
	for name := range rows {
		if _, ok := want[name]; !ok {
			t.Errorf("extra refusal row %q", name)
		}
	}
}

func routerRefusalRequest(handler http.Handler, req *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	return response
}

const refusalOrigin = "http://dispatch.test"

func routerAdmissionRefusalRows(t *testing.T, rows routerRefusalRows) {
	t.Helper()
	handler, _ := newTestRouterWith(t, func(options *AppContextOptions) {
		options.ServerURL = refusalOrigin
		options.FormerOrigins = []string{"http://former.dispatch.test"}
		options.TrustedProxyRanges = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}
	})
	get := func(h http.Handler, target string) *httptest.ResponseRecorder {
		return routerRefusalRequest(h, httptest.NewRequest(http.MethodGet, target, nil))
	}
	for _, path := range []string{"/api/x", "/v1/x", "/ws/x", "/healthz/x"} {
		rows.record(t, "no-route"+path, "NOT_FOUND", 404, get(handler, refusalOrigin+path), false, nil)
	}
	rows.record(t, "no-route/api/v2/x", "NO_ROUTE", 404, get(handler, refusalOrigin+"/api/v2/x"), false, nil)
	before, after := testAPIV1End.Add(-time.Hour), testAPIV1End.Add(time.Hour)
	rows.record(t, "no-route/api/v1/x", "NOT_FOUND", 404, get(apiV1EndRouter(t, nil, testAPIV1End, &before), refusalOrigin+"/api/v1/x"), false, nil)
	rows.record(t, "api-v1-ended", "API_V1_ENDED", 410, get(apiV1EndRouter(t, nil, testAPIV1End, &after), refusalOrigin+"/api/v1/x"), false, nil)
	rows.record(t, "no-route/auth/start-former-host", "NOT_FOUND", 404, get(handler, "http://former.dispatch.test/auth/start"), false, nil)

	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie("alice@d.example", 0, testSigningKey, false))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/issues", "/auth/logout", "/api/github/rest/repos/a/b/pulls/1", "/", "/api/v2/issues",
		"/api/v2/delivery/measures", "/api/v2/_test/live/disconnect"} {
		request := httptest.NewRequest(http.MethodPost, refusalOrigin+path, nil)
		request.Header.Set("Origin", "http://other.example.test")
		request.AddCookie(cookie)
		rows.record(t, "origin-refused"+path, "ORIGIN_REFUSED", 403, routerRefusalRequest(handler, request), false, nil)
	}
	formerWrite := httptest.NewRequest(http.MethodPost, "http://former.dispatch.test/auth/logout", nil)
	formerWrite.Header.Set("Origin", "http://former.dispatch.test")
	formerWrite.AddCookie(cookie)
	rows.record(t, "origin-refused-former-host", "ORIGIN_REFUSED", 403, routerRefusalRequest(handler, formerWrite), false, nil)

	for _, path := range []string{"/auth/whoami", "/api/v2/issues"} {
		forwarded := httptest.NewRequest(http.MethodGet, refusalOrigin+path, nil)
		forwarded.RemoteAddr = "127.0.0.1:40000"
		forwarded.Header.Set("X-Forwarded-For", "not-an-address")
		name := "forwarded-for-invalid"
		if path != "/auth/whoami" {
			name += path
		}
		rows.record(t, name, "FORWARDED_FOR_INVALID", 400, routerRefusalRequest(handler, forwarded), false, nil)
	}

	dev := newDevSignInRouter(t, devSignInOrigin, &memorySessionStore{generations: map[string]int64{}})
	wrongHost := devSignInRequest(t, devSignInOrigin+"/auth/_dev/signin?login=alice")
	wrongHost.Host = "other.example.test"
	rows.record(t, "host-mismatch", "HOST_MISMATCH", 421, routerRefusalRequest(dev, wrongHost), false, nil)
	wrongPeer := devSignInRequest(t, devSignInOrigin+"/auth/_dev/signin?login=alice")
	wrongPeer.RemoteAddr = "192.0.2.1:40000"
	rows.record(t, "dev-signin-forbidden", "DEV_SIGNIN_FORBIDDEN", 403, routerRefusalRequest(dev, wrongPeer), false, nil)
	rows.record(t, "dev-signin-input", "DEV_SIGNIN_INPUT", 400, routerRefusalRequest(dev, devSignInRequest(t, devSignInOrigin+"/auth/_dev/signin")), false, nil)
}

// unavailableRefusalIdentity makes socket admission take its JSON sign-in refusal path.
type unavailableRefusalIdentity struct{}

func (unavailableRefusalIdentity) Login(*http.Request) (string, error) {
	return "", identity.ErrSignInUnavailable
}

func routerSignInRefusalRows(t *testing.T, rows routerRefusalRows) {
	t.Helper()
	get := func(h http.Handler, path string) *httptest.ResponseRecorder {
		return routerRefusalRequest(h, httptest.NewRequest(http.MethodGet, refusalOrigin+path, nil))
	}
	handler, ctx := newTestRouter(t)
	rows.record(t, "auth-start-unconfigured", "SIGNIN_UNCONFIGURED", 503, get(handler, "/auth/start"), false, nil)
	rows.record(t, "auth-callback-unconfigured", "SIGNIN_UNCONFIGURED", 503, get(handler, "/auth/callback?code=c&state=s"), false, nil)
	rows.record(t, "whoami-no-identity", "NO_IDENTITY", 401, get(handler, "/auth/whoami"), false, nil)

	for _, row := range []struct {
		name, code string
		err        error
	}{
		{"whoami-event-head-unavailable", "EVENT_HEAD_UNAVAILABLE", api.ErrEventHeadUnproven},
		{"whoami-event-head-read-failed", "EVENT_HEAD_READ_FAILED", errors.New("event head read failed")},
	} {
		// New reads eventHead by value. Mount a router with this reader before sending the request.
		copy := *ctx
		copy.eventHead = func(context.Context) (int64, error) { return 0, row.err }
		whoami, background := New(&copy)
		cleanupRouterBackground(t, background)
		request := httptest.NewRequest(http.MethodGet, refusalOrigin+"/auth/whoami", nil)
		request.Header.Set("X-Dispatch-User", "alice@d.example")
		rows.record(t, row.name, row.code, 503, routerRefusalRequest(whoami, request), false, nil)
	}

	rig := newSignInRig(t, "")
	rows.record(t, "auth-params-missing-code", "AUTH_PARAMS_INVALID", 400, get(rig.handler, "/auth/callback?state=s"), false, nil)
	rows.record(t, "auth-params-issuer-error", "AUTH_PARAMS_INVALID", 400, get(rig.handler, "/auth/callback?error=access_denied&error_description=fixed+issuer+refusal"), false, &upstreamTextReplaced)
	rows.record(t, "auth-state-no-cookie", "AUTH_STATE_INVALID", 400, callbackOn(rig.handler, "fixed-code", "fixed-state", nil), false, nil)
	badCookie := &http.Cookie{Name: oauthStateCookie, Value: "invalid-cookie"}
	rows.record(t, "auth-state-bad-cookie", "AUTH_STATE_INVALID", 400, callbackOn(rig.handler, "fixed-code", "fixed-state", badCookie), false, nil)

	// Only the final answer is recorded; the issuer's one-use codes and OAuth nonce are setup.
	rig.issuer.SignInAs(personClaims(rigGroup))
	authURL, stateCookie := rig.start(t, refusalOrigin+"/auth/start")
	rows.record(t, "auth-signin-exchange-failed", "SIGNIN_FAILED", 502, callbackOn(rig.handler, "fixed-unissued-code", authURL.Query().Get("state"), stateCookie), false, &upstreamTextReplaced)
	for _, row := range []struct {
		name, code string
		change     func(*AppContextOptions)
	}{
		{"auth-signin-record-failed", "SIGNIN_RECORD_FAILED", func(options *AppContextOptions) { options.People = failingSignIns{rig.people} }},
		{"auth-session-failed", "SESSION_FAILED", func(options *AppContextOptions) { options.Sessions = failingSessions{rig.sessions} }},
	} {
		rig.issuer.SignInAs(personClaims(rigGroup))
		authURL, stateCookie := rig.start(t, refusalOrigin+"/auth/start")
		code, state := rig.issuer.Authorize(t, authURL.String())
		rows.record(t, row.name, row.code, 500, callbackOn(rig.rebuilt(t, row.change), code, state, stateCookie), false, nil)
	}

	domain := newDomainSignInRig(t)
	domain.people.afterSignIn = func() {
		if err := domain.people.SignInSubject(t.Context(), rigGoogleEmail, "other-subject", "other-refresh", ""); err != nil {
			t.Errorf("record superseding sign-in: %v", err)
		}
	}
	rows.record(t, "auth-signin-superseded", "SIGNIN_SUPERSEDED", 409, domain.signIn(t, googleClaims("original-subject")), false, nil)

	rig.issuer.FailDiscovery(http.StatusServiceUnavailable)
	undiscovered, _ := newTestRouterWith(t, func(options *AppContextOptions) {
		options.SignIn = oidc.NewCodeFlow(rig.issuer.URL(), rigClientID, "dispatch-secret", "")
		options.SignInRule = identity.GroupRule{Group: rigGroup}
	})
	rows.record(t, "auth-signin-unavailable", "SIGNIN_UNAVAILABLE", 503, get(undiscovered, "/auth/start"), false, nil)
	socket, _ := newTestRouterWith(t, func(options *AppContextOptions) { options.Identity = unavailableRefusalIdentity{} })
	rows.record(t, "document-socket-signin-unavailable", "SIGNIN_UNAVAILABLE", 503, get(socket, "/ws/doc/11111111-1111-4111-8111-111111111111"), false, nil)

	response := httptest.NewRecorder()
	apirefusal.Write(response, httptest.NewRequest(http.MethodGet, refusalOrigin+"/auth/start", nil), apirefusal.V1, apicode.SigninStartFailed, "state")
	rows.record(t, "auth-signin-start-failed", "SIGNIN_START_FAILED", 500, response, true, nil)
}

func routerDashboardRefusalRows(t *testing.T, rows routerRefusalRows) {
	t.Helper()
	handler, ctx := newTestRouter(t)
	get := func(path string) *httptest.ResponseRecorder {
		return routerRefusalRequest(handler, httptest.NewRequest(http.MethodGet, refusalOrigin+path, nil))
	}
	rows.record(t, "dashboard-not-built", "DASHBOARD_NOT_BUILT", 404, get("/"), false, nil)
	ctx.WebDistDir = t.TempDir()
	rows.record(t, "dashboard-static-not-found", "STATIC_NOT_FOUND", 404, get("/assets/missing.js"), false, nil)
	// A symlink to itself makes stat fail independently of the test user's permissions.
	if err := os.Symlink("loop.js", filepath.Join(ctx.WebDistDir, "loop.js")); err != nil {
		t.Fatal(err)
	}
	rows.record(t, "dashboard-static-read-failed", "STATIC_READ_FAILED", 500, get("/loop.js"), false, nil)
	ctx.AssetStore = &fakeAssetStore{err: errors.New("object store unavailable")}
	rows.record(t, "dashboard-asset-store-unavailable", "ASSET_STORE_UNAVAILABLE", 502, get("/assets/unavailable.js"), false, nil)
	ctx.AssetStore = &fakeAssetStore{err: context.DeadlineExceeded}
	rows.record(t, "dashboard-asset-store-busy", "ASSET_STORE_BUSY", 503, get("/assets/busy.js"), false, nil)
}

func routerGitHubRefusalRows(t *testing.T, rows routerRefusalRows) {
	t.Helper()
	const prefix = "/api/github/rest/repos/a/"
	const pull = prefix + "b/pulls/1"
	request := func(h http.Handler, method, path, login string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, refusalOrigin+path, nil)
		if login != "" {
			req.Header.Set("X-Dispatch-User", login)
		}
		return routerRefusalRequest(h, req)
	}
	const person = "alice@d.example"
	handler, _ := newTestRouter(t)
	rows.record(t, "github-no-identity", "NO_IDENTITY", 401, request(handler, http.MethodGet, pull, ""), false, nil)
	rows.record(t, "github-method-not-allowed", "METHOD_NOT_ALLOWED", 405, request(handler, http.MethodPost, pull, person), false, nil)
	rows.record(t, "github-path-refused", "GITHUB_PATH_REFUSED", 404, request(handler, http.MethodGet, prefix+"b/commits", person), false, nil)
	rows.record(t, "github-token-unavailable", "GITHUB_TOKEN_UNAVAILABLE", 503, request(handler, http.MethodGet, pull, person), false, nil)

	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /repos/a/b/installation":
			_, _ = w.Write([]byte(`{"id":11,"permissions":{"pull_requests":"read","checks":"read"}}`))
		case "GET /repos/a/mint/installation":
			_, _ = w.Write([]byte(`{"id":12,"permissions":{"pull_requests":"read"}}`))
		case "POST /app/installations/11/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"fixed-installation-token","expires_at":"2099-01-01T00:00:00Z"}`))
		case "POST /app/installations/12/access_tokens":
			http.Error(w, `{"message":"fixed mint refusal"}`, http.StatusBadGateway)
		case "GET /repos/a/b/pulls/1":
			_, _ = w.Write([]byte(strings.Repeat("x", 1<<20+1)))
		case "GET /repos/a/b/commits/0123456789abcdef0123456789abcdef01234567/check-runs":
			_, _ = w.Write([]byte("not JSON"))
		case "GET /repos/a/b/pulls/2":
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.refusal", PEM: pem}, github)
	if err != nil {
		t.Fatal(err)
	}
	handler, ctx := newTestRouter(t)
	ctx.apiDeps.GitHub = client
	rows.record(t, "github-upstream-token-mint", "GITHUB_UPSTREAM", 502, request(handler, http.MethodGet, prefix+"mint/pulls/1", person), false, &upstreamTextReplaced)
	rows.record(t, "github-upstream-too-large", "GITHUB_UPSTREAM", 502, request(handler, http.MethodGet, pull, person), false, nil)
	rows.record(t, "github-upstream-undecodable", "GITHUB_UPSTREAM", 502, request(handler, http.MethodGet, prefix+"b/commits/0123456789abcdef0123456789abcdef01234567/check-runs", person), false, nil)
	rows.record(t, "github-rate-limited", "GITHUB_RATE_LIMITED", 503, request(handler, http.MethodGet, prefix+"b/pulls/2", person), false, nil)
}

// routerGitHubLinkRefusalRows are the GitHub account link's refusals at its start, its one
// callback and its completion, one row for each body a request can reach; GitHub refuses the
// completion's code.
func routerGitHubLinkRefusalRows(t *testing.T, rows routerRefusalRows) {
	t.Helper()
	unconfigured := linkSettings
	unconfigured.ClientSecret = ""
	handler, cookies := linkRouter(t, unconfigured)
	rows.record(t, "github-link-start-unconfigured", "GITHUB_LINK_UNCONFIGURED", 503, startLink(handler, http.MethodPost, linkOrigin, cookies, nil), false, nil)
	rig := newLinkCompletionRig(t, &linkGitHub{refusal: "fixed GitHub refusal"})
	rows.record(t, "github-link-start-machine-credential", "BROWSER_SIGN_IN_REQUIRED", 403,
		startLink(rig.handler, http.MethodPost, linkOrigin, rig.cookies, map[string]string{"Authorization": "Bearer fixed-token"}), false, nil)
	flow := rig.startAt(t, linkOrigin, rig.cookies)
	withFlow := append([]*http.Cookie{flow.cookie}, rig.cookies...)
	rows.record(t, "github-link-callback-missing-code", "GITHUB_LINK_PARAMS_INVALID", 400, rig.callback(url.Values{"state": {flow.state}}), false, nil)
	rows.record(t, "github-link-callback-github-error", "GITHUB_LINK_PARAMS_INVALID", 400, rig.callback(url.Values{"error": {"access_denied"}, "state": {flow.state}}), false, nil)
	rows.record(t, "github-link-callback-state-invalid", "GITHUB_LINK_STATE_INVALID", 400,
		rig.callback(url.Values{"code": {"fixed-code"}, "state": {"gs1.e30." + strings.Repeat("A", 43)}}), false, nil)
	rows.record(t, "github-link-complete-no-flow", "GITHUB_LINK_STATE_INVALID", 400, rig.complete(linkOrigin, rig.cookies, "fixed-code", flow.state), false, nil)
	rows.record(t, "github-link-complete-no-code", "GITHUB_LINK_PARAMS_INVALID", 400, rig.complete(linkOrigin, withFlow, "", flow.state), false, nil)
	rows.record(t, "github-link-complete-refused", "GITHUB_LINK_REFUSED", 400, rig.complete(linkOrigin, withFlow, "fixed-code", flow.state), false, nil)
}

// routerCSPRefusalRows are POST /api/csp-reports' refusals, its rate limit's under a held clock
// that refills no room.
func routerCSPRefusalRows(t *testing.T, rows routerRefusalRows) {
	t.Helper()
	handler, ctx := newTestRouterWith(t, func(*AppContextOptions) {})
	held := time.Now()
	ctx.now = func() time.Time { return held }
	post := func(contentType, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, refusalOrigin+"/api/csp-reports", strings.NewReader(body))
		if contentType != "" {
			request.Header.Set("Content-Type", contentType)
		}
		return routerRefusalRequest(handler, request)
	}
	report := `{"csp-report":{"document-uri":"https://dispatch.test/","effective-directive":"img-src","blocked-uri":"https://images.example.com/x.png","disposition":"report"}}`
	violation := `{"type":"csp-violation","url":"https://dispatch.test/","body":{"documentURL":"https://dispatch.test/","effectiveDirective":"img-src","blockedURL":"https://images.example.com/x.png","disposition":"report"}}`
	violations := func(n int) string { return "[" + strings.Repeat(violation+",", n-1) + violation + "]" }
	rows.record(t, "csp-report-type-unsupported", "CSP_REPORT_TYPE_UNSUPPORTED", 415, post("text/plain", report), false, nil)
	rows.record(t, "csp-report-too-large", "CSP_REPORT_TOO_LARGE", 413,
		post("application/csp-report", `{"csp-report":{"blocked-uri":"https://images.example.com/`+strings.Repeat("a", 65<<10)+`"}}`), false, nil)
	rows.record(t, "csp-report-too-many", "CSP_REPORT_TOO_LARGE", 413, post("application/reports+json", violations(cspReportBurst+1)), false, nil)
	rows.record(t, "csp-report-invalid", "CSP_REPORT_INVALID", 400, post("application/csp-report", `{"x":1}`), false, nil)
	if taken := post("application/reports+json", violations(cspReportBurst)); taken.Code != http.StatusNoContent {
		t.Fatalf("a list of the limit's whole burst: %d %s, want 204", taken.Code, taken.Body.String())
	}
	rows.record(t, "csp-reports-rate-limited", "CSP_REPORTS_RATE_LIMITED", 429, post("application/csp-report", report), false, nil)
}

// routerRUMRefusalRows are the refusals of the route the router serves under /api/v2 itself,
// POST /api/v2/rum/forward: its sign-in's, which identity.WriteError writes in the router's form,
// and its own.
func routerRUMRefusalRows(t *testing.T, rows routerRefusalRows) {
	t.Helper()
	handler, _ := newTestRouter(t)
	send := func(user string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, refusalOrigin+rumForwardPath+"?ddforward=%2Fapi%2Fv2%2Frum", strings.NewReader("{}"))
		if user != "" {
			request.Header.Set("X-Dispatch-User", user)
		}
		return routerRefusalRequest(handler, request)
	}
	rows.record(t, "rum-no-identity"+rumForwardPath, "NO_IDENTITY", 401, send(""), false, nil)
	rows.record(t, "rum-disabled"+rumForwardPath, "RUM_DISABLED", 503, send("alice@d.example"), false, nil)
}

// requireStrictProblem fails t unless row, a refusal the router answers at a /api/v2 path, is an
// RFC 9457 problem a client decodes into dispatchwire.Problem with no member left over, and that
// encodes back to the same bytes.
func requireStrictProblem(t *testing.T, name string, row routerRefusalBytes) {
	t.Helper()
	if row.ContentType != apirefusal.ProblemContentType {
		t.Errorf("%s: answered under %q, want %s", name, row.ContentType, apirefusal.ProblemContentType)
		return
	}
	decoder := json.NewDecoder(strings.NewReader(row.Body))
	decoder.DisallowUnknownFields()
	var problem dispatchwire.Problem
	if err := decoder.Decode(&problem); err != nil {
		t.Errorf("%s: %s decodes into no dispatchwire.Problem: %v", name, row.Body, err)
		return
	}
	encoded, err := json.Marshal(problem)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(encoded, '\n'), []byte(row.Body)) {
		t.Errorf("%s: %q encodes back as %q", name, row.Body, encoded)
	}
	if problem.Type != dispatchwire.ProblemType(problem.Code) || problem.Status != row.Status || problem.Detail != problem.Error {
		t.Errorf("%s: %+v, want the type of %s, the status %d and the detail its error", name, problem, problem.Code, row.Status)
	}
}
