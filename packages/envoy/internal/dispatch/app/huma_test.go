//go:build testhooks

package app_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchhandlers"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var scratchHooks = routing.Hooks{
	Project: func(_ context.Context, path routing.PathValues) (string, bool, error) {
		return path.PathValue("key"), path.PathValue("key") == "HIDDEN", nil
	},
}

func scratchModule() app.Module {
	return app.Module{Name: "scratch", Build: func(core.Deps) app.Built {
		return app.Built{Operations: scratchhandlers.Bindings(scratchHooks)}
	}}
}

// TestTheScratchModuleIsServedOnHuma sends a typed read, a typed write and a generated write of the
// scratch module to a composed server, at both versions of the API: each answers through the layers
// that a row of package api has, so a caller with no identity and an unknown query key are refused
// before the handler, and a handler's own refusal is written as the server's writer writes it.
func TestTheScratchModuleIsServedOnHuma(t *testing.T) {
	t.Parallel()
	server := apptest.New(t, apptest.WithModule(scratchModule()))
	const (
		read     = "/scratch/paints/red%20&%20blue"
		paints   = "/projects/ACME/scratch-paints"
		varnish  = "/projects/ACME/scratch-varnishes"
		newPaint = `{"name":"red","finish":{"gloss":true}}`
	)
	for _, version := range []int{1, 2} {
		prefix := fmt.Sprintf("/api/v%d", version)
		send := func(method, path, person, body string) *httptest.ResponseRecorder {
			request := httptest.NewRequestWithContext(t.Context(), method, prefix+path, strings.NewReader(body))
			if person != "" {
				request.Header.Set(identity.UserHeader, person)
			}
			if body != "" {
				request.Header.Set("Content-Type", "application/json")
			}
			response := httptest.NewRecorder()
			server.Mux.ServeHTTP(response, request)
			return response
		}
		created := fmt.Sprintf(`{"name":"red","shade":"","finish":{"gloss":true},"version":%d,"by":"alice","write_recipients":{`, version)
		for _, sent := range []struct {
			why, method, path, person, body string
			status                          int
			answer                          string
		}{
			{"a typed write", http.MethodPost, paints, "alice", newPaint, http.StatusCreated, created},
			{"a generated write", http.MethodPost, varnish, "alice", newPaint, http.StatusCreated, created},
			{"a typed read with no caller", http.MethodGet, read, "", "", http.StatusUnauthorized, `{"code":"NO_IDENTITY",`},
			{"a typed write with no caller", http.MethodPost, paints, "", newPaint, http.StatusUnauthorized, `{"code":"NO_IDENTITY",`},
			{"a generated write with no caller", http.MethodPost, varnish, "", newPaint, http.StatusUnauthorized, `{"code":"NO_IDENTITY",`},
			{"a typed read with an unknown query key", http.MethodGet, read + "?colour=red", "alice", "", http.StatusBadRequest, `{"code":"QUERY_KEY_UNKNOWN",`},
			{"a typed write with an unknown query key", http.MethodPost, paints + "?colour=red", "alice", newPaint, http.StatusBadRequest, `{"code":"QUERY_KEY_UNKNOWN",`},
			{"a generated write with an unknown query key", http.MethodPost, varnish + "?colour=red", "alice", newPaint, http.StatusBadRequest, `{"code":"QUERY_KEY_UNKNOWN",`},
			{"a typed write that its handler refuses", http.MethodPost, paints, "alice", `{"name":""}`, http.StatusBadRequest,
				`{"code":"INVALID_BODY","error":"a paint has a name"}` + "\n"},
			{"a generated write that its handler refuses", http.MethodPost, varnish, "alice", `{"name":""}`, http.StatusBadRequest,
				`{"code":"INVALID_BODY","error":"a paint has a name"}` + "\n"},
		} {
			response, media := send(sent.method, sent.path, sent.person, sent.body), "application/json"
			if version == 2 && sent.status >= http.StatusBadRequest {
				media = "application/problem+json"
			}
			if response.Code != sent.status || !startsAs(prefix+"/", sent.status, response.Body.String(), sent.answer) || response.Header().Get("Content-Type") != media {
				t.Errorf("%s at %s answered %d %q %s, want %d %s starting %s",
					sent.why, prefix, response.Code, response.Header().Get("Content-Type"), response.Body.String(), sent.status, media, sent.answer)
			}
		}
		typed, generated := send(http.MethodPost, paints, "alice", newPaint), send(http.MethodPost, varnish, "alice", newPaint)
		if typed.Body.String() != generated.Body.String() {
			t.Errorf("at %s the typed write answered %s and the generated one %s, want the same bytes", prefix, typed.Body.String(), generated.Body.String())
		}
		if link, want := typed.Header().Get("Link"), "</api/v2"+paints+`>; rel="successor-version"`; version == 1 && link != want {
			t.Errorf("the write at %s links %q, want its /api/v2 path %q", prefix, link, want)
		}
		if refused := send(http.MethodPost, paints, "alice", `{"name":""}`); refused.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("at %s the handler's refusal has the headers %v, want the Cache-Control it gave", prefix, refused.Header())
		}
	}
}

func TestAnOperationOfBothVersionsIsServedAtBoth(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(apptest.New(t, apptest.WithModule(scratchModule())).Mux)
	testcleanup.Add(t, server.Close)
	declared := scratchops.ReadPaint.Huma
	for _, version := range []int{1, 2} {
		path := fmt.Sprintf("/api/v%d%s?shade=dark", version, strings.Replace(declared.Path, "{name}", "red%20&%20blue", 1))
		request, err := http.NewRequestWithContext(t.Context(), declared.Method, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set(identity.UserHeader, "alice")
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			t.Fatalf("GET %s: read its answer: %v", path, err)
		}
		want := fmt.Sprintf(`{"name":"red \u0026 blue","shade":"dark","finish":{"gloss":false},"version":%d,"by":"alice"}`+"\n", version)
		if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "application/json" || string(body) != want {
			t.Errorf("GET %s answered %d %q %s, want 200 application/json %s", path, response.StatusCode, response.Header.Get("Content-Type"), body, want)
		}
	}
}

// TestTheHumaAPIKeepsTheRules sends the scratch module what Huma would decide by rules of its own:
// the media type a request accepts, the type and the size of its body, and what follows the body's
// JSON. An operation answers each as its row does, and the server serves no document of Huma's.
func TestTheHumaAPIKeepsTheRules(t *testing.T) {
	t.Parallel()
	forms := newScratchForms(t)
	const (
		problem  = "application/problem+json"
		newPaint = `{"name":"red","finish":{"gloss":true}}`
		created  = `{"name":"red","shade":"","finish":{"gloss":true},`
	)
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		read := prefix + "/scratch/paints/red%20&%20blue"
		forms.answers(t, prefix+", a read that accepts a problem", scratchRead(read, "alice", "Accept", problem), http.StatusOK, `{"name":"red \u0026 blue",`)
		forms.answers(t, prefix+", a refused read that accepts one", scratchRead(read+"?colour=red", "alice", "Accept", problem), http.StatusBadRequest, `{"code":"QUERY_KEY_UNKNOWN",`)
		write := func(media, body string) scratchRequest {
			return scratchRequest{method: http.MethodPost, path: prefix + "/projects/ACME/scratch-paints", person: "alice", body: body, headers: []string{"Content-Type", media}}
		}
		for _, media := range []string{"application/json ; charset=utf-8", "application/vnd.a+b+json", "application/json; profile=a+b"} {
			forms.answers(t, prefix+", a body of "+media, write(media, newPaint), http.StatusCreated, created)
		}
		forms.answers(t, prefix+", a body of no JSON type", write("text/plain", newPaint), http.StatusUnsupportedMediaType, `{"code":"JSON_CONTENT_TYPE",`)
		forms.answers(t, prefix+", a body with more after its JSON", write("application/json", newPaint+"}"), http.StatusBadRequest, `{"code":"INVALID_JSON",`)
		forms.answers(t, prefix+", a body past its bound", write("application/json", `{"name":"`+strings.Repeat("a", 32<<20)+`"}`), http.StatusRequestEntityTooLarge, `{"code":"`)
	}
	documents := []string{"GET /openapi.json", "GET /openapi.yaml", "GET /openapi-3.0.json", "GET /openapi-3.0.yaml", "GET /docs", "GET /schemas/{schema}"}
	for _, mount := range forms.operations.(*routing.RecordingMux).Mounts {
		if slices.Contains(documents, mount.Pattern) {
			t.Errorf("the server mounts %q, a document of Huma's own", mount.Pattern)
		}
	}
}

// TestAModulesTestHookIsServedOnlyWithTheFlag: a server with the test-hooks flag composes and
// answers a module's test hook at its /api/v1 path and at its twin under /api/v2/_test, which the
// first links as its successor, and a server without the flag holds neither. The production build
// has no flag, so there neither server holds one.
func TestAModulesTestHookIsServedOnlyWithTheFlag(t *testing.T) {
	t.Parallel()
	hook := []string{"POST /api/v1/scratch/_test/strip", "POST /api/v2/_test/scratch/strip"}
	var flagged []string
	if everyRouteDeps.TestHooks.On() {
		flagged = hook
	}
	for _, serving := range []struct {
		why     string
		options []apptest.Option
		held    []string
	}{
		{"with the flag", []apptest.Option{apptest.WithModule(scratchModule())}, flagged},
		{"without the flag", []apptest.Option{apptest.WithModule(scratchModule()), apptest.WithoutTestHooks()}, nil},
	} {
		server := apptest.New(t, serving.options...)
		var held []string
		for _, route := range server.Composed {
			if route.Module == "scratch" && strings.Contains(route.Pattern(), "/_test") {
				held = append(held, route.Key())
			}
		}
		if !slices.Equal(held, serving.held) {
			t.Errorf("a server %s composes the hooks %q, want %q", serving.why, held, serving.held)
		}
		for _, key := range hook {
			method, path, _ := strings.Cut(key, " ")
			request := httptest.NewRequestWithContext(t.Context(), method, path, nil)
			request.Header.Set(identity.UserHeader, "alice")
			if _, pattern := server.Mux.Handler(request); (pattern == key) != slices.Contains(serving.held, key) {
				t.Errorf("a server %s mounts %s at %q", serving.why, key, pattern)
			}
			if serving.held == nil {
				continue
			}
			response := httptest.NewRecorder()
			server.Mux.ServeHTTP(response, request)
			if response.Code != http.StatusOK || !strings.HasPrefix(response.Body.String(), `{"name":"bare",`) {
				t.Errorf("%s answered %d %s, want 200 from its handler", key, response.Code, response.Body.String())
			}
			if link, want := response.Header().Get("Link"), `</api/v2/_test/scratch/strip>; rel="successor-version"`; path == "/api/v1/scratch/_test/strip" && link != want {
				t.Errorf("%s links %q, want its twin %q", key, link, want)
			}
		}
	}
}
