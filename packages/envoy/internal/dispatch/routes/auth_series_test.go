package routes

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestDatabaseGitHubHeadNoticeInvalidatesProxyAnswersAndAnOlderRead(t *testing.T) {
	t.Parallel()
	const repo = "acme/web"
	head := strings.Repeat("c", 40)
	pull := "/repos/" + repo + "/pulls/7"
	otherPull := "/repos/" + repo + "/pulls/8"
	checks := "/repos/" + repo + "/commits/" + head + "/check-runs"
	runs := "/repos/" + repo + "/actions/runs?head_sha=" + head
	var mu sync.Mutex
	revision := 1
	reads := map[string]int{}
	started, release := make(chan struct{}), make(chan struct{})
	releaseOld := sync.OnceFunc(func() { close(release) })
	upstream := http.NewServeMux()
	upstream.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":77,"app_slug":"test-app","permissions":{"pull_requests":"read","checks":"read","actions":"read"}}`)
	})
	upstream.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_proxy_notice_test","expires_at":%q,"permissions":{"pull_requests":"read","checks":"read","actions":"read"}}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	upstream.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.RequestURI()
		mu.Lock()
		reads[path]++
		read, version := reads[path], revision
		mu.Unlock()
		if path == pull && read == 2 {
			close(started)
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", fmt.Sprintf(`"%d"`, version))
		switch path {
		case checks:
			_, _ = fmt.Fprintf(w, `{"check_runs":[{"id":%d}]}`, version)
		case runs:
			_, _ = fmt.Fprintf(w, `{"total_count":1,"workflow_runs":[{"check_suite_id":%d}]}`, version)
		default:
			_, _ = fmt.Fprintf(w, `{"title":"revision %d"}`, version)
		}
	})
	server := githubtest.Serve(t, githubtest.Spec{Handle: upstream.ServeHTTP})
	defer releaseOld()
	_, key := githubtest.Key(t)
	database := storetest.Open(t)
	type replica struct {
		handler   http.Handler
		connected chan struct{}
		received  chan string
		lost      chan struct{}
		pid       atomic.Uint32
	}
	start := func(block *atomic.Bool, redial <-chan struct{}) *replica {
		copy := &replica{connected: make(chan struct{}, 1), received: make(chan string, 1), lost: make(chan struct{}, 1)}
		hub := &pglisten.Hub{
			Dial: func(ctx context.Context) (*pgx.Conn, error) {
				if block != nil && block.Load() {
					select {
					case <-redial:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
				if err == nil {
					copy.pid.Store(conn.PgConn().PID())
				}
				return conn, err
			},
			Owner: "the proxy notice regression",
		}
		copy.handler, _ = newTestRouterWith(t, func(options *AppContextOptions) {
			options.Store = database
			options.Notices = hub
			options.App = &auth.AppConfig{ID: 4242, Slug: "test-app", ClientID: "Iv1.test", PEM: key}
			options.GitHubAPIBase = server.URL
		})
		hub.OnConnected(func() {
			select {
			case copy.connected <- struct{}{}:
			default:
			}
		})
		hub.OnDisconnected(func() {
			select {
			case copy.lost <- struct{}{}:
			default:
			}
		})
		hub.Handle("dispatch_github_head_changed", func(payload string) { copy.received <- payload })
		ctx, stop := context.WithCancel(t.Context())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			hub.Run(ctx)
		}()
		t.Cleanup(func() {
			stop()
			testwait.Receive(t, "the notification listener to stop", stopped)
		})
		testwait.Receive(t, "the proxy's database listener to connect", copy.connected)
		return copy
	}
	first := start(nil, nil)
	readFrom := func(instance *replica, path string, force bool) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "http://dispatch.test"+githubapi.Prefix+strings.TrimPrefix(path, "/"), nil)
		request.Header.Set("X-Dispatch-User", "alice@example.com")
		if force {
			request.Header.Set("Cache-Control", "no-cache")
		}
		response := httptest.NewRecorder()
		instance.handler.ServeHTTP(response, request)
		return response
	}
	read := func(path string, force bool) *httptest.ResponseRecorder { return readFrom(first, path, force) }
	want := func(path string, answer *httptest.ResponseRecorder, body string) {
		t.Helper()
		if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), body) {
			t.Errorf("%s: got %d %s, want 200 containing %s", path, answer.Code, answer.Body.String(), body)
		}
	}
	want(pull, read(pull, false), `"title":"revision 1"`)
	want(otherPull, read(otherPull, false), `"title":"revision 1"`)
	want(checks, read(checks, false), `"id":1`)
	want(runs, read(runs, false), `"check_suite_id":1`)
	old := make(chan *httptest.ResponseRecorder, 1)
	go func() { old <- read(pull, true) }()
	testwait.Receive(t, "the older upstream pull read to start", started)
	advance := func(next int) {
		t.Helper()
		mu.Lock()
		revision = next
		mu.Unlock()
		if _, err := database.Pool.Exec(t.Context(), `select pg_notify('dispatch_github_head_changed',
			json_build_object('repo', $1::text, 'head', $2::text, 'number', 7)::text)`, repo, head); err != nil {
			t.Fatal(err)
		}
	}
	observed := func(instance *replica) {
		t.Helper()
		if payload := testwait.Receive(t, "the head notice to finish its handlers", instance.received); !strings.Contains(payload, head) {
			t.Fatalf("received %q, want the named head", payload)
		}
	}
	advance(2)
	observed(first)
	releaseOld()
	want(pull+" (already in flight)", testwait.Receive(t, "the older read to finish", old), `"title":"revision 1"`)
	want(pull+" (after that read finished)", read(pull, false), `"title":"revision 2"`)
	want(otherPull, read(otherPull, false), `"title":"revision 1"`)
	want(runs, read(runs, false), `"check_suite_id":2`)
	want(checks, read(checks, false), `"id":2`)

	var blockSecond atomic.Bool
	redial := make(chan struct{})
	second := start(&blockSecond, redial)
	want("second replica before notification", readFrom(second, pull, false), `"title":"revision 2"`)
	advance(3)
	observed(first)
	observed(second)
	want("second replica after notification", readFrom(second, pull, false), `"title":"revision 3"`)

	blockSecond.Store(true)
	var terminated bool
	if err := database.Pool.QueryRow(t.Context(), "select pg_terminate_backend($1::int)", int64(second.pid.Load())).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("disconnect only the second replica's listener: %t, %v", terminated, err)
	}
	testwait.Receive(t, "the second listener to detect the gap", second.lost)
	advance(4)
	observed(first)
	want("first replica through the second replica's gap", read(pull, false), `"title":"revision 4"`)
	want("second replica before its listener reconnects", readFrom(second, pull, false), `"title":"revision 3"`)
	close(redial)
	testwait.Receive(t, "the second listener to reconnect and drop cached responses", second.connected)
	want("second replica after its listener reconnects", readFrom(second, pull, false), `"title":"revision 4"`)
}
