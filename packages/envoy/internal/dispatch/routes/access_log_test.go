package routes

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// logBuffer is a log sink the router's goroutines may write while the test reads it.
type logBuffer = logtest.Buffer

// routeLines are the access-log lines logged holds for route, in order.
func routeLines(logged *logBuffer, route string) []string {
	var lines []string
	for _, line := range strings.Split(logged.String(), "\n") {
		if strings.Contains(line, `msg="`+accesslog.Message+`"`) && strings.Contains(line, " route="+route+" ") {
			lines = append(lines, line)
		}
	}
	return lines
}

func captureAccessLog(t *testing.T) *logBuffer {
	t.Helper()
	logged := &logBuffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
	return logged
}

// A request for an API path no route answers writes its line too, so a client calling a route
// that does not exist, or a route with a method it does not serve, shows among the callers, with
// the Host it was sent to as it wrote it.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through captureAccessLog).
func TestAnUnknownAPIPathWritesOneAccessLogLine(t *testing.T) {
	for _, request := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/does-not-exist"},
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
			for _, want := range []string{`method=` + request.method, `path=` + request.path, `host=A.Example.Test:8443 `, `status=404`, `caller_kind=anonymous`} {
				if !strings.Contains(lines[0], want) {
					t.Errorf("access-log line %q does not carry %q", lines[0], want)
				}
			}
		})
	}
}

// A route's line names the Host the request was sent to, its case and its port as the client
// wrote them, beside the caller.
//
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
	for _, want := range []string{`host=B.Example.Test:8443 `, `caller_kind=user`, `caller=sami@d.example`, `status=200`} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("access-log line %q does not carry %q", lines[0], want)
		}
	}
}

// A sign-in that succeeds names the person it signed in on its callback's line, the Host of the
// address the sign-in came back to and the browser's user agent; no other line of the sign-in
// names the person.
//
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
	for _, want := range []string{`caller_kind=user`, `caller=` + rigEmail, `host=dispatch.test `, `user_agent=sign-in-browser/1.0`, `status=302`} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("access-log line %q does not carry %q", lines[0], want)
		}
	}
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

// A request from a trusted proxy (DISPATCH_TRUSTED_PROXY_RANGES) whose X-Forwarded-For that proxy
// could not have written, a line of one entry here, is answered 400 FORWARDED_FOR_INVALID before
// any route reads it, and writes one line: the refused route, its Host, and the connection's own
// address, never the entry the header names.
//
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
	for _, want := range []string{`path=/auth/whoami `, `host=B.Example.Test:8443 `, `address=127.0.0.1 `, `caller_kind=anonymous`, `status=400`} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("access-log line %q does not carry %q", lines[0], want)
		}
	}
	if strings.Contains(lines[0], "198.51.100.8") {
		t.Errorf("the refused request's line %q names the entry its X-Forwarded-For wrote", lines[0])
	}
}

// TestEveryLineTheRouterWritesIsCharged is the inventory of the places that write an access-log
// line behind routes.New: an API route of the table, the document socket's upgrade, the live
// socket, each /auth route, CSP reports, the RUM forward, the GitHub proxy, the dev sign-in, an
// unmatched path, a path under an ended /api/v1 and a request refused for its X-Forwarded-For. Each
// writes one line and charges it
// once, on the ledger the router was built with (AppContextOptions.Shares), to its caller, keyed
// as the line names it: a signed-in person by the login, and a request whose
// credential names no caller by the line's address, which behind a trusted proxy is the client its
// X-Forwarded-For names. The charge is the line's own db_ms.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through captureAccessLog).
func TestEveryLineTheRouterWritesIsCharged(t *testing.T) {
	const person = "sami@d.example"
	trustLoopback := func(options *AppContextOptions) {
		options.TrustedProxyRanges = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}
	}
	asPerson := func(method, target string) func(*testing.T) *http.Request {
		return func(*testing.T) *http.Request {
			request := httptest.NewRequest(method, target, nil)
			request.Header.Set("X-Dispatch-User", person)
			return request
		}
	}
	anonymous := func(method, target string) func(*testing.T) *http.Request {
		return func(*testing.T) *http.Request { return httptest.NewRequest(method, target, nil) }
	}
	for _, row := range []struct {
		name string
		// configure changes the router's options from newTestRouterWith's, nil for none.
		configure func(*AppContextOptions)
		request   func(*testing.T) *http.Request
		// route is the route the one line names, and kind and key the charge's.
		route, kind, key string
	}{
		{"an API route", nil, asPerson(http.MethodGet, "http://dispatch.test/api/v1/whoami"), "/api/v1/whoami", "person", person},
		{"the document socket's upgrade", nil, anonymous(http.MethodGet, "http://dispatch.test/ws/doc/room-1"), "/ws/doc/{room}", "address", "192.0.2.1"},
		{"the live socket", nil, asPerson(http.MethodGet, "http://dispatch.test/ws/live"), accesslog.LiveSocketRoute, "person", person},
		{"/auth/start", nil, anonymous(http.MethodGet, "http://dispatch.test/auth/start"), "/auth/start", "address", "192.0.2.1"},
		{"/auth/callback", nil, anonymous(http.MethodGet, "http://dispatch.test/auth/callback?code=c&state=s"), "/auth/callback", "address", "192.0.2.1"},
		{"/auth/logout", nil, anonymous(http.MethodPost, "http://dispatch.test/auth/logout"), "/auth/logout", "address", "192.0.2.1"},
		{"/auth/whoami", nil, asPerson(http.MethodGet, "http://dispatch.test/auth/whoami"), "/auth/whoami", "person", person},
		{"CSP reports", nil, anonymous(http.MethodPost, "http://dispatch.test"+cspReportsRoute), cspReportsRoute, "address", "192.0.2.1"},
		{"the RUM forward", nil, anonymous(http.MethodPost, "http://dispatch.test"+rumForwardPath), rumForwardPath, "address", "192.0.2.1"},
		{"the GitHub proxy", nil, asPerson(http.MethodGet, "http://dispatch.test/api/github/rest/repos/acme/web/pulls/1"), "/api/github/rest/", "person", person},
		{"the dev sign-in", func(options *AppContextOptions) {
			sessions := &memorySessionStore{generations: map[string]int64{}}
			options.Sessions = sessions
			options.Identity = identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions}
			options.ServerURL = devSignInOrigin
			options.DevSignIn = true
		}, func(t *testing.T) *http.Request {
			return devSignInRequest(t, devSignInOrigin+"/auth/_dev/signin?login="+url.QueryEscape(person))
		}, "/auth/_dev/signin", "address", "127.0.0.1"},
		{"an unmatched path", nil, asPerson(http.MethodGet, "http://dispatch.test/api/v1/does-not-exist"), unmatchedRoute, "address", "192.0.2.1"},
		{"a path under an ended /api/v1", func(options *AppContextOptions) {
			options.APIV1End = time.Now().Add(-time.Hour)
		}, asPerson(http.MethodGet, "http://dispatch.test/api/v1/schema/blocks"), "/api/v1/schema/blocks", "address", "192.0.2.1"},
		{"a request refused for its X-Forwarded-For", trustLoopback, func(*testing.T) *http.Request {
			request := httptest.NewRequest(http.MethodGet, "http://dispatch.test/auth/whoami", nil)
			request.RemoteAddr = "127.0.0.1:40000"
			request.Header.Set("X-Forwarded-For", "198.51.100.8")
			return request
		}, accesslog.RefusedRoute, "address", "127.0.0.1"},
		{"a request through a trusted proxy, by the client it names", trustLoopback, func(*testing.T) *http.Request {
			request := httptest.NewRequest(http.MethodGet, "http://dispatch.test/auth/whoami", nil)
			request.RemoteAddr = "127.0.0.1:40000"
			request.Header.Set("X-Forwarded-For", "198.51.100.8, 10.0.0.1")
			return request
		}, "/auth/whoami", "address", "198.51.100.8"},
	} {
		t.Run(row.name, func(t *testing.T) {
			shares := accesslog.NewShares(metrics.New(), clock.Real())
			var mu sync.Mutex
			var charges []accesslogtest.Charge
			shares.OnChargeForTest(func(kind, key string, milliseconds int64) {
				mu.Lock()
				defer mu.Unlock()
				charges = append(charges, accesslogtest.Charge{Kind: kind, Key: key, Milliseconds: milliseconds})
			})
			handler, _ := newTestRouterWith(t, func(options *AppContextOptions) {
				if row.configure != nil {
					row.configure(options)
				}
				options.Shares = shares
			})
			logged := captureAccessLog(t)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, row.request(t))
			lines := accesslogtest.Lines(logged.String())
			if len(lines) != 1 || !strings.Contains(lines[0], " route="+row.route+" ") {
				t.Fatalf("the request (answered %d) wrote the access-log lines\n%s\nwant one with route=%s", response.Code, strings.Join(lines, "\n"), row.route)
			}
			caller := " address=" + row.key + " "
			if row.kind == "person" {
				caller = " caller_kind=user caller=" + row.key + " "
			}
			if !strings.Contains(lines[0], caller) {
				t.Fatalf("the line %q does not name %q, the key the row charges", lines[0], strings.TrimSpace(caller))
			}
			mu.Lock()
			defer mu.Unlock()
			want := []accesslogtest.Charge{{Kind: row.kind, Key: row.key, Milliseconds: accesslogtest.Timings(t, lines[0])[0]}}
			if !slices.Equal(charges, want) {
				t.Fatalf("the request (answered %d) charged %+v, want %+v; its line: %s", response.Code, charges, want, lines[0])
			}
		})
	}
}
