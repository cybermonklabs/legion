//go:build testhooks

package routes_test

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/testcheckout"
)

// The route index app.WriteRouteIndex prints is what `envoy-dispatch routes` prints and the docs
// site's API reference is generated from: every route of one version that the composed server
// registers, as GET /api/v1 or GET /api/v2 serves it, and no test hook. The server is composed with
// no database and no test hook, mounted on a recording mux, and each index lists exactly the
// patterns of its own version that the mux holds from the API's table, each once and with the
// auth and the description of its composed route, and none of a route that has ended, byte for byte as the server's own GET answers
// it; GET /api/v2 answers them all on one page.
func TestWriteRouteIndexCarriesEveryRouteTheTableHas(t *testing.T) {
	t.Parallel()
	server := apptest.New(t, apptest.WithoutTestHooks())
	composed, ended := make(map[string]app.ComposedRoute, len(server.Composed)), endedNames(server.Composed)
	for _, route := range server.Composed {
		composed[route.Key()] = route
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix, func(t *testing.T) {
			version := 1
			if prefix == "/api/v2" {
				version = 2
			}
			var output bytes.Buffer
			if err := app.WriteRouteIndex(&output, version); err != nil {
				t.Fatal(err)
			}
			type printedEntry struct {
				Method      string `json:"method"`
				Path        string `json:"path"`
				Auth        string `json:"auth"`
				Description string `json:"description"`
			}
			var printed struct {
				Docs   string         `json:"docs"`
				Routes []printedEntry `json:"routes"`
				Items  []printedEntry `json:"items"`
				Total  int            `json:"total"`
				Limit  int            `json:"limit"`
				Offset int            `json:"offset"`
			}
			if err := json.Unmarshal(output.Bytes(), &printed); err != nil {
				t.Fatalf("decode %q: %v", output.String(), err)
			}
			guide := printed.Docs
			if skill, named := strings.CutPrefix(guide, "skill://"); named {
				guide = "skills/" + skill + "/SKILL.md"
			}
			if _, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), filepath.FromSlash(guide))); err != nil {
				t.Errorf("GET %s names the guide %q, and the repository holds no such document: %v", prefix, printed.Docs, err)
			}
			entries := printed.Routes
			if version == 2 {
				entries = printed.Items
				if printed.Routes != nil || printed.Total != len(entries) || printed.Limit != len(entries) || printed.Offset != 0 {
					t.Errorf("GET /api/v2 answers routes %v, total %d, limit %d, offset %d over %d items; want every route on one page",
						printed.Routes, printed.Total, printed.Limit, printed.Offset, len(entries))
				}
			}
			listed := map[string]bool{}
			for _, entry := range entries {
				key := entry.Method + " " + entry.Path
				if listed[key] {
					t.Errorf("the printed index lists %s twice", key)
				}
				listed[key] = true
				if strings.Contains(entry.Path, "/_test") {
					t.Errorf("the printed index carries the test hook %s %s", entry.Method, entry.Path)
				}
				if route, held := composed[key]; held {
					var auths []string
					for _, answering := range route.Answering() {
						if auth := CallerAuth(answering.Policy().Caller); !slices.Contains(auths, auth) {
							auths = append(auths, auth)
						}
					}
					if auth, description := strings.Join(auths, " or "), RouteDescription(route.Route); entry.Auth != auth || entry.Description != description {
						t.Errorf("%s is printed with auth %q and description %q; its composed route states %q and %q", key, entry.Auth, entry.Description, auth, description)
					}
				}
			}
			registered := map[string]bool{}
			for _, mount := range server.Mux.Mounts {
				method, path, _ := strings.Cut(mount.Pattern, " ")
				if mount.Row.Package == "" && !ended[mount.Pattern] && (path == prefix || strings.HasPrefix(path, prefix+"/")) {
					registered[method+" "+path] = true
				}
			}
			if len(registered) == 0 {
				t.Fatalf("the recording mux holds no %s route, so the comparison read nothing", prefix)
			}
			for _, route := range slices.Sorted(maps.Keys(registered)) {
				if !listed[route] {
					t.Errorf("%s is registered and missing from the printed index", route)
				}
			}
			for _, route := range slices.Sorted(maps.Keys(listed)) {
				if !registered[route] {
					t.Errorf("the printed index lists %s, which the server does not register", route)
				}
			}

			response := httptest.NewRecorder()
			server.Mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, prefix, nil))
			if served := response.Body.String(); served != output.String() {
				t.Fatalf("the printed index differs from GET %s:\nprinted %s\nserved  %s", prefix, output.String(), served)
			}
		})
	}
	if err := app.WriteRouteIndex(io.Discard, 3); err == nil {
		t.Error("app.WriteRouteIndex printed an index of version 3, which the API does not have")
	}
}
