//go:build testhooks

package routes

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

func TestEachRoleMountsExactlyItsRoutes(t *testing.T) {
	t.Parallel()
	apiPatterns := append(apiTablePatterns(t),
		"GET /auth/start", "GET /auth/callback", "POST /auth/logout", "GET /auth/whoami", "POST "+rumForwardPath, api.RUMForward.Method+" "+api.RUMForward.Pattern,
		"POST "+githubLinkStartPath, "GET "+githubLinkCallbackPath, "GET "+githubLinkCompletePath, "POST "+githubLinkCompletePath,
		"POST "+cspReportsRoute, "/api/github/rest/", "GET /ws/live", "/", "GET /auth/_dev/signin",
		"POST /auth/passkey/register/begin", "POST /auth/passkey/register/finish",
		"POST /auth/passkey/login/begin", "POST /auth/passkey/login/finish",
	)
	hookPatterns := extraPatterns(mountedPatterns(t, roleTestContext(t, true), roles.All), mountedPatterns(t, roleTestContext(t, false), roles.All))
	if (len(hookPatterns) > 0) != hookRoutesBuilt {
		t.Fatalf("turning the test hooks on mounts %d routes; this build holds hook routes: %t", len(hookPatterns), hookRoutesBuilt)
	}
	for _, pattern := range hookPatterns {
		if !strings.Contains(pattern, "/_test") {
			t.Errorf("turning the test hooks on mounts %q, which is no test hook's route", pattern)
		}
	}
	for set := roles.Set(1); set <= roles.All; set++ {
		for _, hooks := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/hooks=%t", set, hooks), func(t *testing.T) {
				ctx := roleTestContext(t, hooks)
				var want []string
				if set.Has(roles.API) {
					want = append(want, apiPatterns...)
					if hooks {
						want = append(want, hookPatterns...)
					}
				}
				if set.Has(roles.Rooms) {
					want = append(want, "GET /ws/doc/{room}")
				}
				patterns := mountedPatterns(t, ctx, set)
				slices.Sort(want)
				if !slices.Equal(patterns, want) {
					t.Errorf("unexpected patterns: %q; missing patterns: %q", extraPatterns(patterns, want), extraPatterns(want, patterns))
				}
				handler, background := New(ctx, api.Register, set)
				cleanupRouterBackground(t, background)
				if !set.Has(roles.API) {
					for _, path := range []string{"/issues/X", "/api/v1/issues/X", "/ws/live", "/auth/_dev/signin"} {
						response := serveAt(handler, http.MethodGet, path)
						if response.Code != http.StatusNotFound {
							t.Errorf("GET %s answered %d %s, want 404", path, response.Code, response.Body.String())
						}
					}
				}
				if set.Has(roles.Rooms) {
					for _, method := range []string{http.MethodGet, http.MethodHead} {
						response := httptest.NewRecorder()
						handler.ServeHTTP(response, httptest.NewRequest(method, "http://other.example/ws/doc/X", nil))
						if response.Code != http.StatusMisdirectedRequest {
							t.Errorf("%s /ws/doc/X for another host answered %d %s, want 421", method, response.Code, response.Body.String())
						}
						if process := response.Header().Get("X-Dispatch-Process"); process != "" {
							t.Errorf("%s /ws/doc/X for another host named process %q, so it reached the document socket", method, process)
						}
					}
				}
				if !set.Has(roles.Rooms) {
					request := devSignInRequest(t, devSignInOrigin+"/ws/doc/X")
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					if response.Code != http.StatusNotFound {
						t.Errorf("GET /ws/doc/X answered %d %s, want 404", response.Code, response.Body.String())
					}
				}
			})
		}
	}
}

func roleTestContext(t *testing.T, hooks bool) *AppContext {
	t.Helper()
	people := newMemoryPeople()
	sessions := &memorySessionStore{}
	webDist := t.TempDir()
	if err := os.WriteFile(filepath.Join(webDist, "index.html"), []byte("the SPA shell"), 0o600); err != nil {
		t.Fatal(err)
	}
	var testHooks core.TestHooks
	if hooks {
		testHooks = everyRouteHooks()
	}
	ctx, err := BuildAppContext(withDocuments(t, AppContextOptions{
		SigningKey: testSigningKey, People: people, Sessions: sessions,
		Identity:  identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
		ServerURL: devSignInOrigin, WebDistDir: webDist, DevSignIn: true,
		Lifetime: t.Context(), TestHooks: testHooks,
	}))
	if err != nil {
		t.Fatal(err)
	}
	return ctx
}

func mountedPatterns(t *testing.T, ctx *AppContext, set roles.Set) []string {
	t.Helper()
	mux := &routing.RecordingMux{}
	_, background := mountOn(ctx, mux, api.Register, set)
	cleanupRouterBackground(t, background)
	var patterns []string
	for _, mounted := range mux.Mounts {
		patterns = append(patterns, mounted.Pattern)
	}
	slices.Sort(patterns)
	return patterns
}

func apiTablePatterns(t *testing.T) []string {
	t.Helper()
	type entry struct{ Method, Path string }
	var patterns []string
	for _, version := range []int{1, 2} {
		var body bytes.Buffer
		if err := api.WriteRouteIndexOf(&body, version, slices.Concat(api.Bindings(core.Deps{}), api.V1LegacyBindings(core.Deps{}))); err != nil {
			t.Fatal(err)
		}
		var index struct{ Routes, Items []entry }
		if err := json.Unmarshal(body.Bytes(), &index); err != nil {
			t.Fatal(err)
		}
		for _, row := range slices.Concat(index.Routes, index.Items) {
			patterns = append(patterns, row.Method+" "+row.Path)
		}
	}
	mux := http.NewServeMux()
	api.Register(mux, t.Context(), core.Deps{})
	for call := range internalRows(t, mux) {
		patterns = append(patterns, call)
	}
	return patterns
}

func extraPatterns(got, want []string) []string {
	var extra []string
	for _, pattern := range got {
		if _, found := slices.BinarySearch(want, pattern); !found {
			extra = append(extra, pattern)
		}
	}
	return extra
}
