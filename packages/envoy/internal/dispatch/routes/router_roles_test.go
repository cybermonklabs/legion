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
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

func TestEachRoleMountsExactlyItsRoutes(t *testing.T) {
	t.Parallel()
	apiPatterns := append(apiTablePatterns(t),
		"GET /auth/start", "GET /auth/callback", "POST /auth/logout", "GET /auth/whoami", "POST "+rumForwardPath,
		"POST "+githubLinkStartPath, "GET "+githubLinkCallbackPath, "GET "+githubLinkCompletePath, "POST "+githubLinkCompletePath,
		"POST "+cspReportsRoute, "/api/github/rest/", "GET /ws/live", "/", "GET /auth/_dev/signin",
	)
	for set := roles.Set(1); set <= roles.All; set++ {
		for _, hooks := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/hooks=%t", set, hooks), func(t *testing.T) {
				people := newMemoryPeople()
				sessions := &memorySessionStore{}
				webDist := t.TempDir()
				if err := os.WriteFile(filepath.Join(webDist, "index.html"), []byte("the SPA shell"), 0o600); err != nil {
					t.Fatal(err)
				}
				ctx, err := BuildAppContext(withDocuments(t, AppContextOptions{
					SigningKey: testSigningKey, People: people, Sessions: sessions,
					Identity:  identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
					ServerURL: devSignInOrigin, WebDistDir: webDist, DevSignIn: true,
					Lifetime: t.Context(), TestHooksEnabled: hooks,
				}))
				if err != nil {
					t.Fatal(err)
				}
				mux := &routing.RecordingMux{}
				_, background := mount(ctx, mux, set)
				cleanupRouterBackground(t, background)
				var want []string
				if set.Has(roles.API) {
					want = append(want, apiPatterns...)
					if hooks {
						want = append(want, testHookPatterns()...)
					}
				}
				if set.Has(roles.Rooms) {
					want = append(want, "GET /ws/doc/{room}")
				}
				var patterns []string
				for _, mounted := range mux.Mounts {
					patterns = append(patterns, mounted.Pattern)
				}
				slices.Sort(want)
				slices.Sort(patterns)
				if !slices.Equal(patterns, want) {
					t.Errorf("unexpected patterns: %q; missing patterns: %q", extraPatterns(patterns, want), extraPatterns(want, patterns))
				}
				handler, background := New(ctx, set)
				cleanupRouterBackground(t, background)
				if !set.Has(roles.API) {
					for _, path := range []string{"/issues/X", "/api/v1/issues/X", "/ws/live", "/auth/_dev/signin"} {
						response := serveAt(handler, http.MethodGet, path)
						if response.Code != http.StatusNotFound {
							t.Errorf("GET %s answered %d %s, want 404", path, response.Code, response.Body.String())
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

func apiTablePatterns(t *testing.T) []string {
	t.Helper()
	type entry struct{ Method, Path string }
	var patterns []string
	for _, version := range []int{1, 2} {
		var body bytes.Buffer
		if err := api.WriteRouteIndex(&body, version); err != nil {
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
	return patterns
}

func testHookPatterns() []string {
	v1 := []string{
		"POST /api/v1/agents/{session_id}/stream/_test/publish",
		"GET /api/v1/artifacts/{id}/_test/ask-attributes",
		"POST /api/v1/artifacts/{id}/_test/block-cut",
		"POST /api/v1/artifacts/{id}/_test/emptied-task",
		"POST /api/v1/artifacts/{id}/_test/hold-persistence",
		"DELETE /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
		"GET /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
		"PUT /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
		"POST /api/v1/artifacts/{id}/_test/newer-content",
		"POST /api/v1/artifacts/{id}/_test/outside-schema",
		"GET /api/v1/artifacts/{id}/_test/room-counters",
		"POST /api/v1/artifacts/{id}/_test/stored-version",
		"GET /api/v1/artifacts/{id}/_test/yjs-state",
		"POST /api/v1/artifacts/_test/quiesce",
		"GET /api/v1/artifacts/_test/rooms",
		"POST /api/v1/artifacts/_test/schema-recheck",
		"POST /api/v1/github/_test/age",
		"GET /api/v1/github/_test/authority",
		"POST /api/v1/issues/{key}/_test/ask-repair",
		"GET /api/v1/issues/_test/task-progress-worker",
		"DELETE /api/v1/issues/_test/task-progress-worker/pause",
		"PUT /api/v1/issues/_test/task-progress-worker/pause",
		"POST /api/v1/live/_test/disconnect",
		"POST /api/v1/live/_test/rotate",
		"GET /api/v1/messages/_test/queued",
		"POST /api/v1/settings/new-issue/_test",
		"POST /api/v1/writes/_test/slow",
	}
	patterns := slices.Clone(v1)
	for _, row := range v1 {
		v2 := strings.Replace(row, "/_test", "", 1)
		patterns = append(patterns, strings.Replace(v2, "/api/v1", "/api/v2/_test", 1))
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
