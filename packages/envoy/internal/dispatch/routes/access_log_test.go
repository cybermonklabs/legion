package routes

import (
	"cmp"
	"context"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/logtest"
)

type logBuffer = logtest.Buffer

func routeLines(logged *logBuffer, route string) []string {
	return routeLinesIn(logged.String(), route)
}

func routeLinesIn(written, route string) []string {
	var lines []string
	for _, line := range accesslogtest.Lines(written) {
		if accesslogtest.Field(line, "route") == route {
			lines = append(lines, line)
		}
	}
	return lines
}

func captureAccessLog(t *testing.T) *logBuffer {
	t.Helper()
	logged := &logBuffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
	t.Cleanup(accesslog.SetOutput(logged))
	return logged
}

func carries(t *testing.T, line string, want ...string) {
	t.Helper()
	for _, w := range want {
		key, value, _ := strings.Cut(w, "=")
		if got := accesslogtest.Field(line, key); got != value {
			t.Errorf("access-log line %q has %s = %q, want %q", line, key, got, value)
		}
	}
}

//nolint:paralleltest // captureAccessLog replaces the default logger and accesslog output.
func TestAnUnknownAPIPathWritesOneAccessLogLine(t *testing.T) {
	for _, request := range []struct{ method, path, logged string }{
		{http.MethodGet, "/api/v2/does-not-exist", "/api/v2/{name}"},
		{http.MethodPost, "/auth/whoami", "/auth/whoami"},
	} {
		t.Run(request.method+" "+request.path, func(t *testing.T) {
			handler, _ := newTestRouter(t)
			logged := captureAccessLog(t)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(request.method, "http://A.Example.Test:8443"+request.path, nil))
			if response.Code != http.StatusNotFound {
				t.Fatalf("%s %s = %d", request.method, request.path, response.Code)
			}
			lines := routeLines(logged, unmatchedRoute)
			if len(lines) != 1 {
				t.Fatalf("an unknown API path wrote %d access-log lines", len(lines))
			}
			carries(t, lines[0], `method=`+request.method, `path=`+request.logged, `host=A.Example.Test:8443`, `status=404`, `caller_kind=anonymous`)
		})
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through captureAccessLog).
func TestARoutesLineNamesTheHostItWasSentTo(t *testing.T) {
	handler, _ := newTestRouter(t)
	logged := captureAccessLog(t)
	request := httptest.NewRequest(http.MethodGet, "http://B.Example.Test:8443/auth/whoami", nil)
	request.Header.Set("X-Dispatch-User", "sami@d.example")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /auth/whoami = %d %s", response.Code, response.Body.String())
	}
	lines := routeLines(logged, "/auth/whoami")
	if len(lines) != 1 {
		t.Fatalf("one whoami wrote %d access-log lines", len(lines))
	}
	carries(t, lines[0], `host=B.Example.Test:8443`, `caller_kind=user`, `caller=sami@d.example`, `status=200`)
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through captureAccessLog).
func TestASignInCallbackNamesThePersonItSignedIn(t *testing.T) {
	rig := newSignInRig(t, "")
	logged := captureAccessLog(t)
	rig.issuer.SignInAs(personClaims("other-group", rigGroup))
	authURL, stateCookie := rig.start(t, "http://dispatch.test/auth/start?next=/issues/CORE-1")
	code, state := rig.issuer.Authorize(t, authURL.String())
	callback := httptest.NewRequest(http.MethodGet, "http://dispatch.test/auth/callback?code="+url.QueryEscape(code)+"&state="+url.QueryEscape(state), nil)
	callback.AddCookie(stateCookie)
	callback.Header.Set("User-Agent", "sign-in-browser/1.0")
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, callback)
	if response.Code != http.StatusFound {
		t.Fatalf("callback: status %d body=%s", response.Code, response.Body.String())
	}
	lines := routeLines(logged, "/auth/callback")
	if len(lines) != 1 {
		t.Fatalf("one callback wrote %d access-log lines", len(lines))
	}
	carries(t, lines[0], `caller_kind=user`, `caller=`+rigEmail, `host=dispatch.test`, `user_agent=sign-in-browser/1.0`, `status=302`)
	named := 0
	for _, line := range strings.Split(logged.String(), "\n") {
		if strings.Contains(line, rigEmail) {
			named++
		}
	}
	if named != 1 {
		t.Errorf("the sign-in wrote %d log lines naming %s, want its callback's access-log line alone:\n%s", named, rigEmail, logged.String())
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through captureAccessLog).
func TestARequestTheRouterRefusesForItsForwardedForWritesOneLine(t *testing.T) {
	handler, _ := newTestRouterWith(t, func(options *AppContextOptions) {
		options.TrustedProxyRanges = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}
	})
	logged := captureAccessLog(t)

	request := httptest.NewRequest(http.MethodGet, "http://B.Example.Test:8443/auth/whoami", nil)
	request.RemoteAddr = "127.0.0.1:40000"
	request.Header.Set("X-Forwarded-For", "198.51.100.8")
	request.Header.Set("X-Dispatch-User", "sami@d.example")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"FORWARDED_FOR_INVALID"`) {
		t.Fatalf("GET /auth/whoami from the trusted proxy with one X-Forwarded-For entry = %d %s, want 400 FORWARDED_FOR_INVALID", response.Code, response.Body.String())
	}
	if lines := routeLines(logged, "/auth/whoami"); len(lines) != 0 {
		t.Fatalf("the refused request reached its route, which wrote %q", lines)
	}
	lines := routeLines(logged, accesslog.RefusedRoute)
	if len(lines) != 1 {
		t.Fatalf("the refused request wrote %d refused lines:\n%s", len(lines), logged.String())
	}
	carries(t, lines[0], `path=/auth/whoami`, `host=B.Example.Test:8443`, `address=127.0.0.1`, `caller_kind=anonymous`, `status=400`)
	if strings.Contains(lines[0], "198.51.100.8") {
		t.Errorf("the refused request's line %q names the entry its X-Forwarded-For wrote", lines[0])
	}
}

//nolint:paralleltest // captureAccessLog replaces the default logger and accesslog output.
func TestASourceMapsLineNamesItsRouteAndNoFile(t *testing.T) {
	handler, _ := newTestRouterWith(t, func(options *AppContextOptions) {
		options.AssetStore = &fakeAssetStore{assets: map[string]string{"source-maps/index-a1b2c3.js.map": "{}"}}
	})
	logged := captureAccessLog(t)
	for _, tc := range []struct{ login, file, status, kind string }{
		{"sami@d.example", "index-a1b2c3.js.map", "200", "user"},
		{"sami@d.example", "index-ffffff.js.map", "404", "user"},
		{"", "index-a1b2c3.js.map", "401", "anonymous"},
	} {
		before := len(accesslogtest.Lines(logged.String()))
		serveAs(handler, tc.login, http.MethodGet, "/assets/"+tc.file)
		lines := accesslogtest.Lines(logged.String())[before:]
		if len(lines) != 1 {
			t.Fatalf("GET /assets/%s as %q wrote %d access-log lines, want one", tc.file, tc.login, len(lines))
		}
		carries(t, lines[0], "route=/assets/{chunk}.js.map", "path=/assets/{chunk}.js.map", "status="+tc.status, "caller_kind="+tc.kind)
	}
}

//nolint:paralleltest // captureAccessLog replaces the default logger and accesslog output.
func TestNoLineHoldsANameThatAnAddressHolds(t *testing.T) {
	const planted, id = "quillwort-plan", "5d1c1f1e-7c55-4c31-9d1c-0c1a2b3c4d5e"
	values := map[string]string{
		"key": "ACME-1", "session_id": "session-1", "id": id, "room": id, "receipt": id, "run": id,
		"number": "7", "generation": "7", "place": "7", "attempt": "7", "event_id": "7",
	}
	var declared []api.MountedRoute
	handler, _ := newTestRouterOn(t, func(mux api.RouteMux, lifetime context.Context, deps core.Deps) api.Background {
		background := api.Register(mux, lifetime, deps)
		declared = background.DeclaredRoutes
		return background
	}, func(options *AppContextOptions) {
		options.TrustedProxyRanges = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}
	})
	logged := captureAccessLog(t)
	ctx := t.Context()
	send := func(method, address, body string, proxied bool) {
		request := httptest.NewRequestWithContext(ctx, method, "http://dispatch.test"+address, strings.NewReader(body))
		if proxied {
			request.RemoteAddr = "127.0.0.1:40000"
			request.Header.Set("X-Forwarded-For", "198.51.100.8")
		}
		if body != "" {
			request.Header.Set("Content-Type", "application/csp-report")
		}
		handler.ServeHTTP(httptest.NewRecorder(), request)
	}
	placeholder := regexp.MustCompile(`\{([a-z_]+)\}`)
	fill := func(pattern string) (address string, held bool) {
		return placeholder.ReplaceAllStringFunc(pattern, func(name string) string {
			value, known := values[strings.Trim(name, "{}")]
			held = held || !known
			return cmp.Or(value, planted)
		}), held
	}
	slugs := 0
	for _, route := range declared {
		served := strings.HasPrefix(route.Pattern, "/api/") || strings.HasPrefix(route.Pattern, "/ws/")
		_, ended := EndedV2Routes[route.Method+" "+route.Pattern]
		if testHook := strings.Contains(route.Pattern, "/_test/"); !served || testHook || ended {
			continue
		}
		address, held := fill(route.Pattern)
		if !held {
			continue
		}
		before := len(routeLines(logged, route.Pattern))
		send(route.Method, address, "", false)
		lines := routeLines(logged, route.Pattern)[before:]
		if len(lines) != 1 {
			t.Errorf("%s %s wrote %d lines, want 1", route.Method, address, len(lines))
			continue
		}
		if strings.Contains(route.Pattern, "{slug}") {
			slugs++
			carries(t, lines[0], "path="+strings.NewReplacer("{key}", "ACME-1", "{session_id}", "session-1", "{id}", id, "{number}", "7").Replace(route.Pattern))
		}
	}
	if slugs == 0 {
		t.Error("no declared route holds a {slug}")
	}
	const page = "/issues/ACME-1/artifact/" + planted
	send(http.MethodGet, "/api/v1/projects/ACME/artifacts/"+planted+"/nothing", "", false)
	send(http.MethodGet, "/api/v2/"+planted, "", false)
	send(http.MethodGet, page, "", false)
	send(http.MethodGet, page, "", true)
	send(http.MethodPost, cspReportsRoute, `{"csp-report":{"document-uri":"http://dispatch.test`+page+`","violated-directive":"img-src"}}`, false)
	for _, want := range []struct {
		where string
		lines []string
		path  string
	}{
		{"an address no route serves", routeLines(logged, unmatchedRoute), "path=/api/v1/projects/ACME/artifacts/{name}/{name}"},
		{"a refused page", routeLines(logged, accesslog.RefusedRoute), "path=/issues/ACME-1/artifact/{name}"},
	} {
		if len(want.lines) == 0 {
			t.Errorf("%s wrote no line", want.where)
			continue
		}
		carries(t, want.lines[0], want.path)
	}
	named := 0
	ctx = context.WithValue(ctx, http.ServerContextKey, &http.Server{})
	for _, route := range slices.Sorted(maps.Keys(EndedV2Routes)) {
		method, pattern, _ := strings.Cut(route, " ")
		address, held := fill(pattern)
		if held {
			named++
		}
		before := len(routeLines(logged, unmatchedRoute))
		send(method, address, "", false)
		if lines := routeLines(logged, unmatchedRoute)[before:]; len(lines) != 1 {
			t.Errorf("%s %s, which ended, wrote %d lines, want 1", method, address, len(lines))
		} else {
			path := strings.ReplaceAll(address, planted, "{name}")
			if shown, beyond, hidden := strings.Cut(path, "/{name}/{name}"); hidden {
				path = shown + "/{name}/{name}" + strings.Repeat("/{name}", strings.Count(beyond, "/"))
			}
			carries(t, lines[0], "path="+path)
		}
	}
	if named == 0 {
		t.Error("no address that ended holds a name")
	}
	if !strings.Contains(logged.String(), "page=/issues/ACME-1/artifact/{name}") {
		t.Error("the CSP report of the page wrote no line with the page's form")
	}
	for line := range strings.Lines(logged.String()) {
		if strings.Contains(line, planted) {
			t.Errorf("a line holds the planted word: %s", line)
		}
	}
}
