package routes

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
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
	for _, request := range []struct{ method, path string }{
		{http.MethodGet, "/api/v2/does-not-exist"},
		{http.MethodPost, "/auth/whoami"},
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
			carries(t, lines[0], `method=`+request.method, `path=`+request.path, `host=A.Example.Test:8443`, `status=404`, `caller_kind=anonymous`)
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
		carries(t, lines[0], "route=/assets/{chunk}.js.map", "path=/assets/"+tc.file, "status="+tc.status, "caller_kind="+tc.kind)
	}
}
