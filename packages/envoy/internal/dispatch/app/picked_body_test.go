//go:build testhooks

package app_test

import (
	"bytes"
	"encoding/base64"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

// TestHumaReadsABodyWhoseSchemaTheRequestPicks sends the write whose body is one of two types, and the
// upload as JSON and as a form, to an address that Huma reads and to the one that the decoder reads: each
// answers a good request alike. A request that Huma refuses leaves its key free.
func TestHumaReadsABodyWhoseSchemaTheRequestPicks(t *testing.T) {
	t.Parallel()
	module := scratchModule()
	for index, name := range module.Served {
		if method, path, _ := strings.Cut(name, " "); strings.HasSuffix(path, "/scratch-coats") || strings.HasSuffix(path, "/scratch-swatches") {
			module.Served[index] = method + " /api/v1" + path
		}
	}
	server := apptest.New(t, apptest.WithModule(module))
	send := func(address, media, body, key string) *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, address, strings.NewReader(body))
		request.Header.Set(identity.UserHeader, "alice")
		request.Header.Set("Content-Type", media)
		if key != "" {
			request.Header.Set("Idempotency-Key", key)
		}
		response := httptest.NewRecorder()
		server.Mux.ServeHTTP(response, request)
		return response
	}
	form := func(fields map[string]string, file string) (media, body string) {
		t.Helper()
		var written bytes.Buffer
		parts := multipart.NewWriter(&written)
		for name, value := range fields {
			if err := parts.WriteField(name, value); err != nil {
				t.Fatal(err)
			}
		}
		if file != "" {
			part, err := parts.CreateFormFile("file", "dusk.png")
			if err != nil {
				t.Fatal(err)
			}
			_, _ = part.Write([]byte(file))
		}
		if err := parts.Close(); err != nil {
			t.Fatal(err)
		}
		return parts.FormDataContentType(), written.String()
	}
	const coats, swatches, asJSON = "/projects/ACME/scratch-coats", "/projects/ACME/scratch-swatches", "application/json"
	fileMedia, fileBody := form(map[string]string{"name": "dusk"}, "\x00\xffred")
	textMedia, textBody := form(map[string]string{"name": "dusk", "content": "red"}, "")
	for _, sent := range []struct{ why, path, media, body, says string }{
		{"one arm", coats, asJSON, `{"state":"wet","name":"red","finish":{"gloss":true}}`, `{"state":"wet","name":"red","finish":{"gloss":true},"hours":0,`},
		{"the other arm", coats, asJSON, `{"state":"dry","hours":3}`, `{"state":"dry","name":"","finish":{"gloss":false},"hours":3,`},
		{"an upload as JSON", swatches, asJSON, `{"name":"dusk","content":"red"}`, `{"name":"dusk","file_name":"","content_type":"","content":"cmVk","by":"alice"`},
		{"an upload of a file", swatches, fileMedia, fileBody, `{"name":"dusk","file_name":"dusk.png","content_type":"application/octet-stream","content":"` + base64.StdEncoding.EncodeToString([]byte("\x00\xffred")) + `"`},
		{"an upload of text in a form", swatches, textMedia, textBody, `{"name":"dusk","file_name":"","content_type":"","content":"cmVk"`},
	} {
		for _, version := range []string{"/api/v1", "/api/v2"} {
			if answer := send(version+sent.path, sent.media, sent.body, ""); answer.Code != http.StatusCreated || !strings.HasPrefix(answer.Body.String(), sent.says) {
				t.Errorf("%s at %s answered %d %s, want 201 starting %s", sent.why, version, answer.Code, answer.Body, sent.says)
			}
		}
	}
	for index, refused := range []struct{ why, path, body, good string }{
		{"a state of no arm", coats, `{"state":"damp"}`, `{"state":"dry","hours":3}`},
		{"a member of the wrong type", coats, `{"state":"dry","hours":"three"}`, `{"state":"dry","hours":3}`},
		{"an upload whose JSON has no content", swatches, `{"name":"dusk"}`, `{"name":"dusk","content":"red"}`},
	} {
		key := "a-picked-body-" + string(rune('a'+index))
		if answer := send("/api/v2"+refused.path, asJSON, refused.body, key); answer.Code != http.StatusBadRequest || !startsAs("/api/v2/", answer.Code, answer.Body.String(), `{"code":"INVALID_INPUT",`) {
			t.Errorf("%s answered %d %s, want 400 INVALID_INPUT", refused.why, answer.Code, answer.Body)
		}
		if answer := send("/api/v2"+refused.path, asJSON, refused.good, key); answer.Code != http.StatusCreated || answer.Header().Get("Idempotency-Replayed") != "" {
			t.Errorf("%s: the corrected request under the same key answered %d %v %s, want 201 from its own run", refused.why, answer.Code, answer.Header(), answer.Body)
		}
	}
}
