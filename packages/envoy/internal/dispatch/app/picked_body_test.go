//go:build testhooks

package app_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

// TestHumaReadsABodyWhoseSchemaTheRequestPicks sends the write whose body is one of two types to an
// address that Huma reads and to the one that the decoder reads: each answers a good request alike. A
// request that Huma refuses leaves its key free.
func TestHumaReadsABodyWhoseSchemaTheRequestPicks(t *testing.T) {
	t.Parallel()
	module := scratchModule()
	for index, name := range module.Served {
		if method, path, _ := strings.Cut(name, " "); strings.HasSuffix(path, "/scratch-coats") {
			module.Served[index] = method + " /api/v1" + path
		}
	}
	server := apptest.New(t, apptest.WithModule(module))
	send := func(address, body, key string) *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, address, strings.NewReader(body))
		request.Header.Set(identity.UserHeader, "alice")
		request.Header.Set("Content-Type", "application/json")
		if key != "" {
			request.Header.Set("Idempotency-Key", key)
		}
		response := httptest.NewRecorder()
		server.Mux.ServeHTTP(response, request)
		return response
	}
	const coats = "/projects/ACME/scratch-coats"
	for _, sent := range []struct{ why, body, says string }{
		{"one arm", `{"state":"wet","name":"red","finish":{"gloss":true}}`, `{"state":"wet","name":"red","finish":{"gloss":true},"hours":0,`},
		{"the other arm", `{"state":"dry","hours":3}`, `{"state":"dry","name":"","finish":{"gloss":false},"hours":3,`},
	} {
		for _, version := range []string{"/api/v1", "/api/v2"} {
			if answer := send(version+coats, sent.body, ""); answer.Code != http.StatusCreated || !strings.HasPrefix(answer.Body.String(), sent.says) {
				t.Errorf("%s at %s answered %d %s, want 201 starting %s", sent.why, version, answer.Code, answer.Body, sent.says)
			}
		}
	}
	for index, refused := range []struct{ why, body string }{
		{"a state of no arm", `{"state":"damp"}`},
		{"a member of the wrong type", `{"state":"dry","hours":"three"}`},
		{"a body with no state", `{"hours":3}`},
	} {
		key := "a-picked-body-" + string(rune('a'+index))
		if answer := send("/api/v2"+coats, refused.body, key); answer.Code != http.StatusBadRequest || !startsAs("/api/v2/", answer.Code, answer.Body.String(), `{"code":"INVALID_INPUT",`) {
			t.Errorf("%s answered %d %s, want 400 INVALID_INPUT", refused.why, answer.Code, answer.Body)
		}
		if answer := send("/api/v2"+coats, `{"state":"dry","hours":3}`, key); answer.Code != http.StatusCreated || answer.Header().Get("Idempotency-Replayed") != "" {
			t.Errorf("%s: the corrected request under the same key answered %d %v %s, want 201 from its own run", refused.why, answer.Code, answer.Header(), answer.Body)
		}
	}
}
