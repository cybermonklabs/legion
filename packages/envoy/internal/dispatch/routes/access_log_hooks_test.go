//go:build testhooks

package routes

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/metrics"
)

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
		name             string
		configure        func(*AppContextOptions)
		request          func(*testing.T) *http.Request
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
