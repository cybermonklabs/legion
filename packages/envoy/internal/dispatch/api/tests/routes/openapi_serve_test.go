//go:build testhooks

package routes_test

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestV1OpenAPIDocumentDeclaresNoInvocationHandling(t *testing.T) {
	t.Parallel()
	var document map[string]any
	if err := json.Unmarshal(testserver.RenderOpenAPI(t, apptest.RenderedOpenAPI, core.ApiV1ForTest), &document); err != nil {
		t.Fatal(err)
	}
	if declaration, present := document["x-dispatch-invocations"]; present {
		t.Errorf("v1 document declares x-dispatch-invocations = %v, want no member", declaration)
	}
}

func TestInvocationDeclarationChangesOnlyTheServedDocument(t *testing.T) {
	t.Parallel()
	rendered, err := apptest.RenderedOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	static := map[string][]byte{}
	for _, file := range rendered {
		static[file.Path] = file.Bytes
	}
	encodings := []string{"", "gzip"}
	var answers [2][2]*httptest.ResponseRecorder
	var documents [2]map[string]any
	for index, declared := range []bool{false, true} {
		mux := http.NewServeMux()
		api.Register(mux, t.Context(), core.Deps{TestHooks: core.TestHooks{Enabled: true}, InvocationsDeclared: declared})
		for coding, encoding := range encodings {
			response := testserver.ReadServedOpenAPI(t, mux, "", encoding)
			answers[index][coding] = response
			apitest.RequireServedOpenAPIHeaders(t, response, encoding)
			body := response.Body.Bytes()
			if encoding == "gzip" {
				reader, err := gzip.NewReader(bytes.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				body, err = io.ReadAll(reader)
				if closeErr := reader.Close(); closeErr != nil {
					t.Fatal(closeErr)
				}
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(body, answers[index][0].Body.Bytes()) {
					t.Errorf("declaration %t: gzip does not decode to the plain document", declared)
				}
			}
			var document map[string]any
			if err := json.Unmarshal(body, &document); err != nil {
				t.Fatal(err)
			}
			if value, ok := document["x-dispatch-invocations"].(bool); !ok || value != declared {
				t.Errorf("declaration %t, Accept-Encoding %q: x-dispatch-invocations = %v", declared, encoding, document["x-dispatch-invocations"])
			}
			if coding == 0 {
				documents[index] = document
			}
		}
		for coding, encoding := range encodings {
			response := answers[index][coding]
			for _, row := range []struct {
				name   string
				tag    string
				status int
			}{
				{"current", response.Header().Get("ETag"), http.StatusNotModified},
				{"weak-current", "W/" + response.Header().Get("ETag"), http.StatusNotModified},
				{"other-coding", answers[index][1-coding].Header().Get("ETag"), http.StatusOK},
			} {
				conditional := testserver.RequestServedOpenAPI(t, mux, "", encoding, []string{row.tag})
				want := response.Body.Bytes()
				if row.status == http.StatusNotModified {
					want = nil
					if conditional.Header().Get("Content-Type") != "" || conditional.Header().Get("Content-Encoding") != "" {
						t.Errorf("declaration %t, Accept-Encoding %q, %s: 304 carries a media type or coding", declared, encoding, row.name)
					}
				}
				if conditional.Code != row.status || !bytes.Equal(conditional.Body.Bytes(), want) || conditional.Header().Get("ETag") != response.Header().Get("ETag") {
					t.Errorf("declaration %t, Accept-Encoding %q, %s: got %d and %d bytes, want %d and %d matching bytes", declared, encoding, row.name, conditional.Code, conditional.Body.Len(), row.status, len(want))
				}
			}
			if index == 0 {
				continue
			}
			for _, previous := range answers[0] {
				stale := testserver.RequestServedOpenAPI(t, mux, "", encoding, []string{previous.Header().Get("ETag")})
				if stale.Code != http.StatusOK || !bytes.Equal(stale.Body.Bytes(), response.Body.Bytes()) || stale.Header().Get("ETag") != response.Header().Get("ETag") {
					t.Errorf("declaration true, Accept-Encoding %q: false declaration's validator returned %d and %d bytes, want 200 and the true document", encoding, stale.Code, stale.Body.Len())
				}
			}
		}
	}
	if !bytes.Equal(answers[0][0].Body.Bytes(), static[api.OpenAPIV2DocumentPath]) {
		t.Error("declaration false changed the static document's bytes")
	}
	for _, document := range documents {
		delete(document, "x-dispatch-invocations")
	}
	if !reflect.DeepEqual(documents[0], documents[1]) {
		t.Error("the declaration changed a document member other than x-dispatch-invocations")
	}
	files, err := api.RenderOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if !bytes.Equal(file.Bytes, static[file.Path]) {
			t.Errorf("serving a declaration changed the static %s", file.Path)
		}
	}
}

func TestServedOpenAPIDocument(t *testing.T) {
	t.Parallel()
	mounts := []struct {
		name  string
		hooks bool
		mux   *http.ServeMux
		rows  []core.ApiRouteForTest
	}{{name: "without-hooks"}, {name: "with-hooks", hooks: true}}
	for i := range mounts {
		mounted := &mounts[i]
		mounted.mux = http.NewServeMux()
		server := api.RegisterForTest(mounted.mux, t.Context(), core.Deps{TestHooks: core.TestHooks{Enabled: mounted.hooks}})
		mounted.rows = api.ServerServedOpenAPIRoutesForTest(server, api.ServedAtForTest(core.ApiV2ForTest, api.ServerRoutesForTest(server)))
	}
	hooked := mounts[1].mux

	t.Run("durable report submission", func(t *testing.T) {
		operations := servedOpenAPIOperations(t, testserver.ReadServedOpenAPI(t, mounts[0].mux, "", "").Body.Bytes())
		put, mounted := operations["/api/v2"+apitest.RunReportSubmissionPattern]["put"]
		requiredKey := slices.ContainsFunc(put.Parameters, func(parameter servedOpenAPIParameter) bool {
			return parameter.In == "header" && parameter.Name == contracts.IdempotencyKeyHeader && parameter.Required
		})
		if !mounted || !requiredKey {
			t.Fatalf("%s must be mounted with a required Idempotency-Key header", callerfixture.ReportWriteRow)
		}
		oldPath := strings.TrimPrefix(apitest.LatestReportReadRow, "GET ")
		if _, mounted := operations[oldPath]["put"]; mounted {
			t.Fatalf("the catalogue advertises PUT %s", oldPath)
		}
		if _, mounted := operations[oldPath]["get"]; !mounted {
			t.Fatalf("the catalogue lost %s", apitest.LatestReportReadRow)
		}
	})

	t.Run("bytes", func(t *testing.T) {
		for _, mounted := range mounts {
			t.Run(mounted.name, func(t *testing.T) {
				response := testserver.ReadServedOpenAPI(t, mounted.mux, "", "")
				want, err := api.RenderV2OpenAPIDocumentForTest(mounted.rows, false)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(response.Body.Bytes(), want) {
					t.Fatal("served bytes differ from the render of the mounted routes")
				}
				marked := map[string]bool{}
				for path, item := range servedOpenAPIOperations(t, response.Body.Bytes()) {
					for method, operation := range item {
						if operation.TestHook != nil {
							name := strings.ToUpper(method) + " " + path
							if !*operation.TestHook {
								t.Errorf("%s carries x-test-hook: false, want true or absent", name)
							}
							marked[name] = true
						}
					}
				}
				requireRouteNames(t, "the operations carrying x-test-hook", marked, nil)
			})
		}
	})

	t.Run("query", func(t *testing.T) {
		plain := testserver.ReadServedOpenAPI(t, hooked, "", "")
		session := testserver.ReadServedOpenAPI(t, hooked, "?session=one", "")
		if !bytes.Equal(session.Body.Bytes(), plain.Body.Bytes()) {
			t.Error("session=one changed the document bytes")
		}
		for _, query := range []string{"?as_of=2026-01-01T00:00:00Z", "?zz_undeclared=1"} {
			for _, tags := range [][]string{nil, {plain.Header().Get("ETag")}} {
				response := testserver.RequestServedOpenAPI(t, hooked, query, "", tags)
				if refusal := apitest.GateRefusalOf(response); response.Code != http.StatusBadRequest || refusal.Code != "QUERY_KEY_UNKNOWN" {
					t.Errorf("GET %s%s with If-None-Match %q answered %d %s, want 400 QUERY_KEY_UNKNOWN", api.OpenAPIV2Path, query, tags, response.Code, refusal.Code)
				}
			}
		}
	})

	t.Run("plain", func(t *testing.T) {
		response := testserver.ReadServedOpenAPI(t, hooked, "", "")
		apitest.RequireServedOpenAPIHeaders(t, response, "")
	})

	t.Run("gzip", func(t *testing.T) {
		plain := testserver.ReadServedOpenAPI(t, hooked, "", "")
		for _, encoding := range []string{"gzip", "*"} {
			t.Run(encoding, func(t *testing.T) {
				response := testserver.ReadServedOpenAPI(t, hooked, "", encoding)
				apitest.RequireServedOpenAPIHeaders(t, response, "gzip")
				if response.Header().Get("ETag") == plain.Header().Get("ETag") {
					t.Error("gzip and plain bytes have the same ETag")
				}
				zipped, err := gzip.NewReader(bytes.NewReader(response.Body.Bytes()))
				if err != nil {
					t.Fatal(err)
				}
				defer zipped.Close()
				if zipped.Name != "" || zipped.Comment != "" || len(zipped.Extra) != 0 || !zipped.ModTime.IsZero() {
					t.Errorf("gzip has a nonempty header: %+v", zipped.Header)
				}
				body, err := io.ReadAll(zipped)
				if err != nil || !bytes.Equal(body, plain.Body.Bytes()) {
					t.Errorf("decompressing once does not give the plain bytes (read: %v)", err)
				}
			})
		}
		refusedGzip := testserver.ReadServedOpenAPI(t, hooked, "", "gzip;q=0")
		apitest.RequireServedOpenAPIHeaders(t, refusedGzip, "")
		if !bytes.Equal(refusedGzip.Body.Bytes(), plain.Body.Bytes()) {
			t.Error("gzip;q=0 did not return the plain bytes")
		}
	})

	t.Run("two-servers", func(t *testing.T) {
		second := http.NewServeMux()
		api.Register(second, t.Context(), core.Deps{TestHooks: core.TestHooks{Enabled: true}})
		for _, encoding := range []string{"", "gzip"} {
			first := testserver.ReadServedOpenAPI(t, hooked, "", encoding)
			other := testserver.ReadServedOpenAPI(t, second, "", encoding)
			if !bytes.Equal(first.Body.Bytes(), other.Body.Bytes()) || first.Header().Get("ETag") != other.Header().Get("ETag") {
				t.Errorf("servers with equal mounts served different bytes or tags for Accept-Encoding %q", encoding)
			}
		}
	})

	t.Run("if-none-match", func(t *testing.T) {
		encodings := [2]string{"", "gzip"}
		answers := [2]*httptest.ResponseRecorder{
			testserver.ReadServedOpenAPI(t, hooked, "", encodings[0]),
			testserver.ReadServedOpenAPI(t, hooked, "", encodings[1]),
		}
		for i, name := range [2]string{"plain", "gzip"} {
			ok := answers[i]
			tag, otherTag := ok.Header().Get("ETag"), answers[1-i].Header().Get("ETag")
			for _, row := range apitest.OpenAPIConditionalReads(tag, otherTag) {
				t.Run(name+"/"+row.Name, func(t *testing.T) {
					response := testserver.RequestServedOpenAPI(t, hooked, "", encodings[i], row.Lines)
					wantStatus, wantBody := http.StatusOK, ok.Body.Bytes()
					if row.Match {
						wantStatus, wantBody = http.StatusNotModified, nil
						if response.Header().Get("Content-Type") != "" || response.Header().Get("Content-Encoding") != "" {
							t.Errorf("304 gives a media type or coding: %v", response.Header())
						}
					}
					if response.Code != wantStatus || !bytes.Equal(response.Body.Bytes(), wantBody) {
						t.Errorf("If-None-Match %q got status %d and %d bytes, want status %d and %d identical bytes", row.Lines, response.Code, response.Body.Len(), wantStatus, len(wantBody))
					}
					if response.Header().Get("ETag") != tag || response.Header().Get("Cache-Control") != ok.Header().Get("Cache-Control") || !slices.Equal(response.Header().Values("Vary"), ok.Header().Values("Vary")) {
						t.Errorf("conditional answer changed ETag, Cache-Control or Vary: %v, originally %v", response.Header(), ok.Header())
					}
				})
			}
		}
	})
}

type servedOpenAPIOperation struct {
	TestHook   *bool                    `json:"x-test-hook"`
	Parameters []servedOpenAPIParameter `json:"parameters"`
}

type servedOpenAPIParameter struct {
	Name     string `json:"name"`
	In       string `json:"in"`
	Required bool   `json:"required"`
}

func servedOpenAPIOperations(t *testing.T, body []byte) map[string]map[string]servedOpenAPIOperation {
	t.Helper()
	var document struct {
		Paths map[string]map[string]servedOpenAPIOperation `json:"paths"`
	}
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatal(err)
	}
	return document.Paths
}
