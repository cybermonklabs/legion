package routes

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapi"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const authSeriesMetric = "envoy_dispatch_auth_duration_seconds"

func authSeriesCounts(t *testing.T, registry *metrics.Registry) map[string]int64 {
	t.Helper()
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /metrics: status %d body=%s", response.Code, response.Body.String())
	}
	counts := map[string]int64{}
	prefix := authSeriesMetric + `_count{credential="`
	for line := range strings.Lines(response.Body.String()) {
		rest, ok := strings.CutPrefix(line, prefix)
		if !ok {
			continue
		}
		label, count, ok := strings.Cut(strings.TrimSpace(rest), `"} `)
		if !ok {
			t.Fatalf("read count line %q: missing label delimiter", line)
		}
		value, err := strconv.ParseInt(count, 10, 64)
		if err != nil {
			t.Fatalf("parse count line %q: %v", line, err)
		}
		counts[label] = value
	}
	return counts
}

func authSeriesSum(t *testing.T, registry *metrics.Registry, label string) float64 {
	t.Helper()
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /metrics: status %d body=%s", response.Code, response.Body.String())
	}
	prefix := authSeriesMetric + `_sum{credential="` + label + `"} `
	for line := range strings.Lines(response.Body.String()) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok {
			sum, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("parse sum line %q: %v", line, err)
			}
			return sum
		}
	}
	return 0
}

func requireAuthSeriesMoved(t *testing.T, registry *metrics.Registry, what string, want map[string]int64, act func()) {
	t.Helper()
	before := authSeriesCounts(t, registry)
	act()
	after := authSeriesCounts(t, registry)
	moved := map[string]int64{}
	for label, count := range after {
		if by := count - before[label]; by != 0 {
			moved[label] = by
		}
	}
	if !maps.Equal(moved, want) {
		t.Errorf("%s moved %s's counts by %v, want %v", what, authSeriesMetric, moved, want)
	}
}

type noServiceToken struct{}

func (noServiceToken) VerifyClaims(context.Context, string, ...any) (string, oidc.Claims, error) {
	return "", oidc.Claims{}, errors.New("no service account's token is good here")
}

func startAuthSeriesGitHub(t *testing.T) (*auth.AppConfig, string) {
	t.Helper()
	const token = "ghs_auth_series_proxy_token"
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":77,"app_slug":"test-app","permissions":{"pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":%q,"expires_at":%q}`, token, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"state":"open","title":"Timed proxy read"}`)
	})
	server := githubtest.Serve(t, githubtest.Spec{Handle: mux.ServeHTTP})

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate test GitHub App key: %v", err)
	}
	encoded := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	return &auth.AppConfig{
		ID:       4242,
		Slug:     "test-app",
		ClientID: "Iv1.test",
		PEM:      string(encoded),
	}, server.URL
}

func TestAuthRoutesAndGitHubProxyAreTimedOnceUnderTheirCredential(t *testing.T) {
	t.Parallel()
	app, githubURL := startAuthSeriesGitHub(t)

	t.Run("on a cookie router", func(t *testing.T) {
		t.Parallel()
		registry := metrics.New()
		rig := newSignInRig(t, "http://dispatch.test")
		options := rig.options
		options.Metrics = registry
		options.App = app
		options.AgentTokens = sharedAgentTokens(t, "the-shared-token")
		options.OIDC = noServiceToken{}
		options.GitHubAPIBase = githubURL
		ctx, err := BuildAppContext(withDocuments(t, options))
		if err != nil {
			t.Fatalf("build cookie router context: %v", err)
		}
		standInEventLog(ctx, 0)
		handler, background := New(ctx, api.Register, roles.All)
		cleanupRouterBackground(t, background)
		rig.handler = handler

		var cookie *http.Cookie
		requireAuthSeriesMoved(t, registry, "the sign-in flow (/auth/start and /auth/callback)", map[string]int64{}, func() {
			callback := rig.signIn(t, personClaims(rigGroup))
			if callback.Code != http.StatusFound {
				t.Fatalf("sign-in callback: status %d body=%s", callback.Code, callback.Body.String())
			}
			cookie = sessionCookieOf(callback)
			if cookie == nil {
				t.Fatal("sign-in callback set no session cookie")
			}
		})

		send := func(method, target string, withCookie, sameOrigin bool, wantStatus int) {
			t.Helper()
			req := httptest.NewRequest(method, "http://dispatch.test"+target, nil)
			if withCookie {
				req.AddCookie(cookie)
			}
			if sameOrigin {
				req.Header.Set("Origin", "http://dispatch.test")
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			if response.Code != wantStatus {
				t.Errorf("%s %s: status %d body=%s, want %d", method, target, response.Code, response.Body.String(), wantStatus)
			}
		}

		requireAuthSeriesMoved(t, registry, "GET /auth/whoami with a sign-in cookie", map[string]int64{"cookie": 1}, func() {
			send(http.MethodGet, "/auth/whoami", true, false, http.StatusOK)
		})
		requireAuthSeriesMoved(t, registry, "GET /auth/whoami with no cookie", map[string]int64{"none": 1}, func() {
			send(http.MethodGet, "/auth/whoami", false, false, http.StatusUnauthorized)
		})
		requireAuthSeriesMoved(t, registry, "GET "+githubapi.Prefix+" with a sign-in cookie", map[string]int64{"cookie": 1}, func() {
			send(http.MethodGet, githubapi.Prefix+"repos/acme/web/pulls/1", true, false, http.StatusOK)
		})
		requireAuthSeriesMoved(t, registry, "GET "+githubapi.Prefix+" with no cookie", map[string]int64{"none": 1}, func() {
			send(http.MethodGet, githubapi.Prefix+"repos/acme/web/pulls/1", false, false, http.StatusUnauthorized)
		})
		requireAuthSeriesMoved(t, registry, "GET /api/v1 with and without a cookie", map[string]int64{}, func() {
			send(http.MethodGet, "/api/v1", true, false, http.StatusOK)
			send(http.MethodGet, "/api/v1", false, false, http.StatusOK)
		})
		requireAuthSeriesMoved(t, registry, "POST "+rumForwardPath+" with a sign-in cookie", map[string]int64{"cookie": 1}, func() {
			send(http.MethodPost, rumForwardPath, true, true, http.StatusServiceUnavailable)
		})
		requireAuthSeriesMoved(t, registry, "POST "+rumForwardPath+" with no cookie", map[string]int64{"none": 1}, func() {
			send(http.MethodPost, rumForwardPath, false, true, http.StatusUnauthorized)
		})
		for _, target := range []string{githubLinkStartPath, githubLinkCompletePath} {
			for credential, bearer := range map[string]string{"personal_token": "not-a-token", "shared_token": "the-shared-token", "service_token": "header.payload.signature"} {
				requireAuthSeriesMoved(t, registry, "POST "+target+" with a "+credential+", which it refuses", map[string]int64{credential: 1}, func() {
					req := httptest.NewRequest(http.MethodPost, "http://dispatch.test"+target, nil)
					req.Header.Set("Authorization", "Bearer "+bearer)
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, req)
					if response.Code != apicode.BrowserSignInRequired.Status() {
						t.Errorf("POST %s with a %s: status %d body=%s, want %d", target, credential, response.Code, response.Body.String(), apicode.BrowserSignInRequired.Status())
					}
				})
			}
			requireAuthSeriesMoved(t, registry, "POST "+target+" with a sign-in cookie, where linking is not configured", map[string]int64{"cookie": 1}, func() {
				send(http.MethodPost, target, true, true, http.StatusServiceUnavailable)
			})
		}
		requireAuthSeriesMoved(t, registry, "POST /auth/logout with a sign-in cookie", map[string]int64{"cookie": 1}, func() {
			send(http.MethodPost, "/auth/logout", true, true, http.StatusOK)
		})
		requireAuthSeriesMoved(t, registry, "POST /auth/logout with the revoked cookie", map[string]int64{"cookie": 1}, func() {
			send(http.MethodPost, "/auth/logout", true, true, http.StatusUnauthorized)
		})
		requireAuthSeriesMoved(t, registry, "POST /auth/logout with no cookie", map[string]int64{"none": 1}, func() {
			send(http.MethodPost, "/auth/logout", false, true, http.StatusUnauthorized)
		})
	})

	t.Run("on a header router", func(t *testing.T) {
		t.Parallel()
		registry := metrics.New()
		people := newMemoryPeople()
		ctx, err := BuildAppContext(withDocuments(t, AppContextOptions{
			SigningKey:    testSigningKey,
			People:        people,
			Identity:      identity.HeaderIdentity{People: people},
			App:           app,
			GitHubAPIBase: githubURL,
			Metrics:       registry,
			Lifetime:      t.Context(),
		}))
		if err != nil {
			t.Fatalf("build header router context: %v", err)
		}
		standInEventLog(ctx, 0)
		handler, background := New(ctx, api.Register, roles.All)
		cleanupRouterBackground(t, background)

		send := func(method, target, login string, wantStatus int) {
			t.Helper()
			req := httptest.NewRequest(method, "http://dispatch.test"+target, nil)
			if login != "" {
				req.Header.Set(identity.UserHeader, login)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			if response.Code != wantStatus {
				t.Errorf("%s %s: status %d body=%s, want %d", method, target, response.Code, response.Body.String(), wantStatus)
			}
		}

		requireAuthSeriesMoved(t, registry, "GET /auth/whoami with header identity", map[string]int64{"header": 1}, func() {
			send(http.MethodGet, "/auth/whoami", "alice@d.example", http.StatusOK)
		})
		requireAuthSeriesMoved(t, registry, "GET "+githubapi.Prefix+" with header identity", map[string]int64{"header": 1}, func() {
			send(http.MethodGet, githubapi.Prefix+"repos/acme/web/pulls/1", "alice@d.example", http.StatusOK)
		})
		requireAuthSeriesMoved(t, registry, "POST "+rumForwardPath+" with header identity", map[string]int64{"header": 1}, func() {
			send(http.MethodPost, rumForwardPath, "alice@d.example", http.StatusServiceUnavailable)
		})
		requireAuthSeriesMoved(t, registry, "GET /api/v1 with header identity", map[string]int64{}, func() {
			send(http.MethodGet, "/api/v1", "alice@d.example", http.StatusOK)
		})
	})

	t.Run("on a dev sign-in router", func(t *testing.T) {
		t.Parallel()
		registry := metrics.New()
		sessions := &memorySessionStore{generations: map[string]int64{}}
		people := newMemoryPeople()
		ctx, err := BuildAppContext(withDocuments(t, AppContextOptions{
			SigningKey: testSigningKey,
			People:     people,
			Sessions:   sessions,
			Identity:   identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
			ServerURL:  devSignInOrigin,
			DevSignIn:  true,
			Metrics:    registry,
			Lifetime:   t.Context(),
		}))
		if err != nil {
			t.Fatalf("build dev sign-in router context: %v", err)
		}
		standInEventLog(ctx, 0)
		handler, background := New(ctx, api.Register, roles.All)
		cleanupRouterBackground(t, background)

		requireAuthSeriesMoved(t, registry, "GET /auth/_dev/signin", map[string]int64{}, func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, devSignInRequest(t, devSignInOrigin+"/auth/_dev/signin?login=alice@d.example"))
			if response.Code != http.StatusFound {
				t.Fatalf("GET /auth/_dev/signin: status %d body=%s, want 302", response.Code, response.Body.String())
			}
		})
	})
}

// A read beside the API route table that decides about its request's caller is in that request's one
// observation: the GitHub proxy's read of what its caller sees (api.ReadGitHubReader),
// and whoami's read of whether the browser's sign-in still stands (core.TimePrincipal). Each read
// waits for as long as the test holds the table it reads. The sign-in is a stub that reads nothing:
// production's reads people too, so its own wait there would be observed whether or not the read is.
//
// Control: either read without its span is observed under the hold, and still once.
func TestAReadBesideTheRouteTableIsInItsRequestsObservedAuthTime(t *testing.T) {
	t.Parallel()
	const hold = 500 * time.Millisecond
	for _, row := range []struct {
		name, table, label string
		status             int
		request            func(*testing.T, *peoplestore.PgPeopleStore) *http.Request
	}{
		{"the GitHub proxy's member read", "people", "none", http.StatusServiceUnavailable, func(*testing.T, *peoplestore.PgPeopleStore) *http.Request {
			return httptest.NewRequest(http.MethodGet, gitHubProxyRead, nil)
		}},
		{"whoami's read of the browser's sign-in", "browser_principals", "cookie", http.StatusOK, func(t *testing.T, people *peoplestore.PgPeopleStore) *http.Request {
			run, err := people.SignInPrincipal(t.Context(), signedInLogin, "fixture-refresh-token", "Inside", linkPrincipal)
			if err != nil {
				t.Fatalf("sign in: %v", err)
			}
			request := httptest.NewRequest(http.MethodGet, "http://dispatch.test/auth/whoami", nil)
			session, binding := auth.IssuePrincipalSession(signedInLogin, 1, run, testSigningKey, false)
			for _, header := range []string{session, binding} {
				cookie, err := http.ParseSetCookie(header)
				if err != nil {
					t.Fatalf("read a sign-in cookie: %v", err)
				}
				request.AddCookie(cookie)
			}
			return request
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			registry := metrics.New()
			database := storetest.Open(t)
			handler := storeRouterWith(t, database, func(people *peoplestore.PgPeopleStore) identity.Identity {
				return principalStub{
					signInStub:     func(*http.Request) (string, error) { return signedInLogin, nil },
					CookieIdentity: identity.CookieIdentity{SigningKey: testSigningKey, Principals: people},
				}
			}, func(options *AppContextOptions) { options.Metrics = registry })
			request := row.request(t, peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil))
			holder, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin the holding transaction: %v", err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if _, err := holder.Exec(t.Context(), `lock table `+row.table+` in access exclusive mode`); err != nil {
				t.Fatalf("lock %s: %v", row.table, err)
			}
			requireAuthSeriesMoved(t, registry, row.name, map[string]int64{row.label: 1}, func() {
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					answered <- response
				}()
				storetest.WaitForLockWaiters(t, holder, 1)
				testwait.Span(t, hold, "the series reads the real clock, which no fake clock moves, so the test holds the read that long on it for the observation to show the read")
				if err := holder.Rollback(t.Context()); err != nil {
					t.Fatalf("release %s: %v", row.table, err)
				}
				if response := testwait.Receive(t, "the answer once "+row.table+" was released", answered); response.Code != row.status {
					t.Fatalf("%s: %d %s, want %d", row.name, response.Code, response.Body.String(), row.status)
				}
			})
			if observed := authSeriesSum(t, registry, row.label); observed < hold.Seconds() {
				t.Errorf("%s: the request was observed with %.3f s, want at least the %s the test held the read", row.name, observed, hold)
			}
		})
	}
}

type principalStub struct {
	signInStub
	identity.CookieIdentity
}

func (s principalStub) Login(r *http.Request) (string, error) { return s.signInStub.Login(r) }
