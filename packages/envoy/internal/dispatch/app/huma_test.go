//go:build testhooks

package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
	var served []string
	for _, form := range scratchhandlers.Forms(scratchHooks) {
		if ref := form.Binding.Facts().Ref; form.Row != nil {
			served = append(served, ref.Method+" "+ref.Path)
		}
	}
	return app.Module{Name: "scratch", Served: served, Build: func(core.Deps) app.Built {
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
				unfit(prefix, apicode.InvalidBody) + `"error":"a paint has a name"}` + "\n"},
			{"a generated write that its handler refuses", http.MethodPost, varnish, "alice", `{"name":""}`, http.StatusBadRequest,
				unfit(prefix, apicode.InvalidBody) + `"error":"a paint has a name"}` + "\n"},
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

// TestHumaReadsTheSecondVersionWhileTheDecoderReadsTheFirst names two operations of both versions by
// their /api/v1 addresses: each request there is refused as it was, and the same one at /api/v2 with the
// codes of a new address, where the input's own bounds hold too.
func TestHumaReadsTheSecondVersionWhileTheDecoderReadsTheFirst(t *testing.T) {
	t.Parallel()
	const paints = "/projects/{key}/scratch-paints"
	module := scratchModule()
	for index, name := range module.Served {
		if method, path, _ := strings.Cut(name, " "); path == paints {
			module.Served[index] = method + " /api/v1" + path
		}
	}
	server := apptest.New(t, apptest.WithModule(module))
	for _, sent := range []struct {
		why, method, query, body string
		first, second            int
		firstSays, secondSays    string
	}{
		{"a list", http.MethodGet, "?limit=1&issue=", "", http.StatusOK, http.StatusOK, `{"items":[`, `{"items":[`},
		{"a write", http.MethodPost, "", `{"name":"red","finish":{"gloss":true}}`, http.StatusCreated, http.StatusCreated, `{"name":"red",`, `{"name":"red",`},
		{"a limit that is no number", http.MethodGet, "?limit=few", "", http.StatusBadRequest, http.StatusBadRequest, `{"code":"INVALID_LIMIT",`, `{"code":"INVALID_INPUT",`},
		{"a name of another type", http.MethodPost, "", `{"name":7}`, http.StatusBadRequest, http.StatusBadRequest, `{"code":"INVALID_JSON",`, `{"code":"INVALID_INPUT",`},
		{"an unknown query key", http.MethodGet, "?colour=red", "", http.StatusBadRequest, http.StatusBadRequest, `{"code":"QUERY_KEY_UNKNOWN",`, `{"code":"QUERY_KEY_UNKNOWN",`},
	} {
		for version, want := range map[string]struct {
			status int
			says   string
		}{"/api/v1": {sent.first, sent.firstSays}, "/api/v2": {sent.second, sent.secondSays}} {
			request := httptest.NewRequestWithContext(t.Context(), sent.method, version+strings.Replace(paints, "{key}", "ACME", 1)+sent.query, strings.NewReader(sent.body))
			request.Header.Set(identity.UserHeader, "alice")
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			server.Mux.ServeHTTP(response, request)
			if response.Code != want.status || !startsAs(version+"/", want.status, response.Body.String(), want.says) {
				t.Errorf("%s at %s answered %d %s, want %d starting %s", sent.why, version, response.Code, response.Body, want.status, want.says)
			}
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
		forms.answers(t, prefix+", a body with more after its JSON", write("application/json", newPaint+"}"), http.StatusBadRequest, unfit(prefix, apicode.InvalidJSON))
		forms.answers(t, prefix+", a body past its bound", write("application/json", `{"name":"`+strings.Repeat("a", 32<<20)+`"}`), http.StatusRequestEntityTooLarge, `{"code":"`)
	}
	t.Run("the request of a new address", func(t *testing.T) { holdsTheRulesOfANewAddress(t, forms) })
	t.Run("the upload of a new address", func(t *testing.T) { readsAFormAsItReadsJSON(t, forms) })
	documents := []string{"GET /openapi.json", "GET /openapi.yaml", "GET /openapi-3.0.json", "GET /openapi-3.0.yaml", "GET /docs", "GET /schemas/{schema}"}
	for _, mount := range forms.operations.(*routing.RecordingMux).Mounts {
		if slices.Contains(documents, mount.Pattern) {
			t.Errorf("the server mounts %q, a document of Huma's own", mount.Pattern)
		}
	}
}

// deadlineRecorder keeps each read deadline that the server sets on the connection.
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	set []time.Time
}

func (recorder *deadlineRecorder) SetReadDeadline(deadline time.Time) error {
	recorder.set = append(recorder.set, deadline)
	return nil
}

// holdsTheRulesOfANewAddress sends requests to the scratch module's write at an address that nothing served
// before it, which Huma reads behind every layer: the policy refuses first, each fault of the input has one
// of the three codes, and a request that Huma refused leaves its key free.
func holdsTheRulesOfANewAddress(t *testing.T, forms scratchForms) {
	const (
		prefix  = "/api/v2"
		tints   = "/projects/ACME/scratch-tints"
		others  = "/projects/HIDDEN/scratch-tints"
		newTint = `{"name":"red","finish":{"gloss":true}}`
		created = `{"name":"red","shade":"","finish":{"gloss":true},`
		long    = `{"name":"a red that is far too long"}`
	)
	send := func(sent scratchRequest) *deadlineRecorder {
		answer := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		forms.operations.ServeHTTP(answer, forms.build(t, sent))
		return answer
	}
	write := func(path, body string, headers ...string) scratchRequest {
		return scratchRequest{method: http.MethodPost, path: prefix + path, person: "alice", body: body, headers: headers}
	}
	for _, sent := range []struct {
		why, path, token string
		status           int
		starting         string
	}{
		{"another project's credential", others, ofACME, http.StatusForbidden, `{"code":"PROJECT_SCOPE",`},
		{"another project's credential with an unknown query key", others + "?colour=red", ofACME, http.StatusForbidden, `{"code":"PROJECT_SCOPE",`},
		{"no caller", tints, "", http.StatusUnauthorized, `{"code":"NO_IDENTITY",`},
	} {
		answer := send(scratchRequest{method: http.MethodPost, path: prefix + sent.path, token: sent.token, body: long})
		if answer.Code != sent.status || !startsAs(prefix+"/", sent.status, answer.Body.String(), sent.starting) {
			t.Errorf("%s: answered %d %s, want %d %s", sent.why, answer.Code, answer.Body, sent.status, sent.starting)
		}
	}
	for index, sent := range []struct {
		why      string
		request  scratchRequest
		status   int
		starting string
		names    string
	}{
		{"a name over its type's limit", write(tints, long), http.StatusBadRequest, `{"code":"CAP_EXCEEDED",`, "body.name"},
		{"no name", write(tints, `{"finish":{"gloss":true}}`), http.StatusBadRequest, `{"code":"INVALID_INPUT",`, "name"},
		{"a name given twice", write(tints, `{"name":"red","name":"blue"}`), http.StatusBadRequest, `{"code":"INVALID_INPUT",`, "name"},
		{"a name of another type", write(tints, `{"name":7}`), http.StatusBadRequest, `{"code":"INVALID_INPUT",`, "body.name"},
		{"a body that is no JSON", write(tints, `{"name"`), http.StatusBadRequest, `{"code":"INVALID_INPUT",`, "body"},
		{"an unknown query key", write(tints+"?colour=red", newTint), http.StatusBadRequest, `{"code":"QUERY_KEY_UNKNOWN",`, `"session"`},
		{"a session given twice", write(tints+"?session=a&session=b", newTint), http.StatusBadRequest, `{"code":"INVALID_INPUT",`, "session"},
		{"a query that Dispatch cannot store", write(tints+"?session=a%00b", newTint), http.StatusBadRequest, `{"code":"INVALID_INPUT",`, "session"},
		{"a path that Dispatch cannot store", write("/projects/AC%00ME/scratch-tints", newTint), http.StatusBadRequest, `{"code":"INVALID_INPUT",`, "key"},
		{"a body of no JSON type", write(tints, newTint, "Content-Type", "text/plain"), http.StatusUnsupportedMediaType, `{"code":"JSON_CONTENT_TYPE",`, ""},
		{"a body past its policy's bound", write(tints, `{"name":"`+strings.Repeat("a", 32<<20)+`"}`), http.StatusRequestEntityTooLarge, `{"code":"`, ""},
	} {
		key := fmt.Sprintf("a-tint-%d", index)
		sent.request.headers = append(sent.request.headers, "Idempotency-Key", key)
		answer := send(sent.request)
		if answer.Code != sent.status || !startsAs(prefix+"/", sent.status, answer.Body.String(), sent.starting) || !strings.Contains(answer.Body.String(), sent.names) {
			t.Errorf("%s: answered %d %s, want %d %s naming %s", sent.why, answer.Code, answer.Body, sent.status, sent.starting, sent.names)
		}
		if corrected := send(write(tints, newTint, "Idempotency-Key", key)); corrected.Code != http.StatusCreated ||
			!strings.HasPrefix(corrected.Body.String(), created) || corrected.Header().Get("Idempotency-Replayed") != "" {
			t.Errorf("%s: the corrected request under the same key answered %d %v %s, want a new 201",
				sent.why, corrected.Code, corrected.Header(), corrected.Body)
		}
	}
	for why, sent := range map[string]scratchRequest{
		"a good body":                       write(tints, newTint),
		"a good body with a session":        write(tints+"?session=a-session", newTint),
		"a good body with an empty session": write(tints+"?session=", newTint),
		"a good body of another JSON type":  write(tints, newTint, "Content-Type", "application/vnd.a+b+json"),
		"a good body with a member unknown": write(tints, strings.Replace(newTint, "{", `{"sheen":2,`, 1)),
	} {
		answer := send(sent)
		if answer.Code != http.StatusCreated || !strings.HasPrefix(answer.Body.String(), created) {
			t.Errorf("%s: answered %d %s, want 201 %s", why, answer.Code, answer.Body, created)
		}
		if len(answer.set) != 0 {
			t.Errorf("%s: the read of the body set the read deadlines %v, want none", why, answer.set)
		}
	}
	key := []string{"Idempotency-Key", "a-kept-tint"}
	first, again := send(write(tints, newTint, key...)), send(write(tints, newTint, key...))
	if again.Code != http.StatusCreated || again.Body.String() != first.Body.String() || again.Header().Get("Idempotency-Replayed") != "?1" {
		t.Errorf("%s: under one key the write answered %d %s and then %d %v %s, want the first answer replayed",
			prefix, first.Code, first.Body, again.Code, again.Header(), again.Body)
	}
}

// readsAFormAsItReadsJSON sends uploads to the scratch module's write at an address that nothing served before.
// Huma holds a form's fields to the type that it holds a JSON body to, each fault has the code of a
// fault of the input, a refused upload leaves its key free, and the handler sees every field that was sent
// but the one that says how the page chose the file.
func readsAFormAsItReadsJSON(t *testing.T, forms scratchForms) {
	type field struct{ name, file, value string }
	form := func(fields ...field) (contentType, body string) {
		var written bytes.Buffer
		parts := multipart.NewWriter(&written)
		for _, field := range fields {
			create := parts.CreateFormField
			if field.file != "" {
				create = func(name string) (io.Writer, error) { return parts.CreateFormFile(name, field.file) }
			}
			part, err := create(field.name)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = part.Write([]byte(field.value))
		}
		if err := parts.Close(); err != nil {
			t.Fatal(err)
		}
		return parts.FormDataContentType(), written.String()
	}
	send := func(contentType, body, key string) *httptest.ResponseRecorder {
		answer := httptest.NewRecorder()
		forms.operations.ServeHTTP(answer, forms.build(t, scratchRequest{
			method: http.MethodPost, path: "/api/v2/projects/ACME/scratch-decals", person: "alice", body: body,
			headers: []string{"Content-Type", contentType, "Idempotency-Key", key},
		}))
		return answer
	}
	name, gloss, file := field{"name", "", "dusk"}, field{"finish", "", `{"gloss":true}`}, field{"file", "dusk.bin", "red"}
	const (
		madeAt  = "2027-01-02T03:04:05Z"
		batch   = "5f0c8a52-7d0e-4b55-9f0b-6a3c1d2e4f60"
		digest  = "ZHVzaw=="
		answers = `"by":"alice","gloss":true,"made_at":"` + madeAt + `","batch":"` + batch + `","digest":"` + digest + `","members":["batch",`
		asForm  = `{"name":"dusk","file_name":"dusk.bin","content_type":"application/octet-stream","content":"cmVk",` + answers + `"digest","finish","issue","made_at","name"]`
		asJSON  = `{"name":"dusk","file_name":"","content_type":"","content":"cmVk",` + answers + `"content","digest","finish","issue","made_at","name"]`
	)
	goodType, good := form(name, gloss, field{"made_at", "", madeAt}, field{"batch", "", batch}, field{"digest", "", digest},
		field{"issue", "", "7"}, field{contracts.DispatchUploadSourceField, "", contracts.DispatchFilePickerUploadSource}, file)
	for index, sent := range []struct {
		why    string
		fields []field
		code   string
		names  string
	}{
		{"no name", []field{gloss, file}, "INVALID_INPUT", "name"},
		{"a name over its type's limit", []field{{"name", "", "a dusk that is far too long"}, file}, "CAP_EXCEEDED", "name"},
		{"a name given twice", []field{name, name, file}, "INVALID_INPUT", "name"},
		{"a field that it does not declare, given twice", []field{name, {"issue", "", "7"}, {"issue", "", "8"}, file}, "INVALID_INPUT", "issue"},
		{"a name that Dispatch cannot store", []field{{"name", "", "du\x00sk"}, file}, "INVALID_INPUT", "name"},
		{"a name that is not UTF-8", []field{{"name", "", "du\xffsk"}, file}, "INVALID_INPUT", "name"},
		{"an object that is no JSON", []field{name, {"finish", "", "glossy"}, file}, "INVALID_INPUT", "finish"},
		{"an object of another type", []field{name, {"finish", "", `{"gloss":"very"}`}, file}, "INVALID_INPUT", "finish"},
		{"a time that is none", []field{name, {"made_at", "", "at dusk"}, file}, "INVALID_INPUT", "made_at"},
		{"an id that is none", []field{name, {"batch", "", "seven"}, file}, "INVALID_INPUT", "batch"},
		{"a field whose own name is not UTF-8", []field{name, {"fin\xffish", "", "{}"}, file}, "INVALID_INPUT", "a field's name"},
		{"two files", []field{name, file, file}, "INVALID_INPUT", "one file part"},
		{"a second file under a name of its own", []field{name, file, {"attachment", "dawn.bin", "tan"}}, "INVALID_INPUT", "attachment"},
		{"an object with a file name", []field{name, {"finish", "blob", `{"gloss":true}`}, file}, "INVALID_INPUT", "finish"},
		{"an end inside the file", nil, "INVALID_INPUT", ""},
	} {
		contentType, body := form(sent.fields...)
		if sent.fields == nil {
			contentType, body = goodType, good[:strings.LastIndex(good, file.value)+1]
		}
		key := fmt.Sprintf("a-decal-%d", index)
		refused := send(contentType, body, key)
		var refusal struct{ Code, Error string }
		if err := json.Unmarshal(refused.Body.Bytes(), &refusal); err != nil || refused.Code != http.StatusBadRequest || refusal.Code != sent.code || !strings.Contains(refusal.Error, sent.names) {
			t.Errorf("%s: answered %d %s, want 400 %s that names %q", sent.why, refused.Code, refused.Body, sent.code, sent.names)
		}
		if corrected := send(goodType, good, key); corrected.Code != http.StatusCreated || corrected.Header().Get("Idempotency-Replayed") != "" {
			t.Errorf("%s: the corrected upload under the same key answered %d %v %s, want a new 201", sent.why, corrected.Code, corrected.Header(), corrected.Body)
		}
	}
	if answer := send("text/plain", good, "a-decal-of-text"); answer.Code != http.StatusUnsupportedMediaType || !strings.Contains(answer.Body.String(), `"JSON_CONTENT_TYPE"`) {
		t.Errorf("an upload of no JSON type and no form answered %d %s, want 415 JSON_CONTENT_TYPE", answer.Code, answer.Body)
	}
	for why, sent := range map[string]struct{ contentType, body, want string }{
		"a form": {goodType, good, asForm},
		"JSON":   {"application/json", `{"name":"dusk","content":"red","finish":{"gloss":true},"issue":7,"made_at":"` + madeAt + `","batch":"` + batch + `","digest":"` + digest + `"}`, asJSON},
	} {
		key := "a-kept-decal-" + strings.ReplaceAll(why, " ", "-")
		first, again := send(sent.contentType, sent.body, key), send(sent.contentType, sent.body, key)
		if first.Code != http.StatusCreated || !strings.HasPrefix(first.Body.String(), sent.want) {
			t.Errorf("%s answered %d %s, want 201 %s", why, first.Code, first.Body, sent.want)
		}
		if again.Code != http.StatusCreated || again.Body.String() != first.Body.String() || again.Header().Get("Idempotency-Replayed") != "?1" {
			t.Errorf("%s again under its key answered %d %v %s, want the first answer replayed", why, again.Code, again.Header(), again.Body)
		}
	}
	at := strings.LastIndex(good, file.value)
	if reused := send(goodType, good[:at]+"tan"+good[at+len(file.value):], "a-kept-decal-a-form"); reused.Code != http.StatusUnprocessableEntity || !strings.Contains(reused.Body.String(), `"`+contracts.IdempotencyKeyReused+`"`) {
		t.Errorf("another file under a used key answered %d %s, want 422 %s", reused.Code, reused.Body, contracts.IdempotencyKeyReused)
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
