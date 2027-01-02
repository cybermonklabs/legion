//go:build testhooks

package routes_test

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/contracts/keyshape"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/callerheadertest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func TestV1OpenAPIDocumentDeclaresNoInvocationHandling(t *testing.T) {
	t.Parallel()
	var document map[string]any
	if err := json.Unmarshal(testserver.RenderOpenAPI(t, core.ApiV1ForTest), &document); err != nil {
		t.Fatal(err)
	}
	if declaration, present := document["x-dispatch-invocations"]; present {
		t.Errorf("v1 document declares x-dispatch-invocations = %v, want no member", declaration)
	}
}

func TestInvocationDeclarationChangesOnlyTheServedDocument(t *testing.T) {
	t.Parallel()
	rendered, err := testserver.RenderedOpenAPI()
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
		mounted.rows = api.ServerServedOpenAPIRoutesForTest(server, requestkit.ServedAtForTest(core.ApiV2ForTest, api.ServerRoutesForTest(server)))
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
				// two-servers compares the mount with hooks with a second render of its rows.
				if !mounted.hooks {
					want, err := api.RenderV2OpenAPIDocumentForTest(mounted.rows, false)
					if err != nil {
						t.Fatal(err)
					}
					if !bytes.Equal(response.Body.Bytes(), want) {
						t.Fatal("served bytes differ from the render of the mounted routes")
					}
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
					t.Errorf("GET %s%s with If-None-Match %q answered %d %s, want 400 QUERY_KEY_UNKNOWN", requestkit.OpenAPIV2Path, query, tags, response.Code, refusal.Code)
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

type privateHTTPAnswer struct {
	path    string
	request http.Header
	header  http.Header
	body    []byte
}

func readThroughPrivateCache(handler http.Handler, held *[]privateHTTPAnswer, request *http.Request) (*httptest.ResponseRecorder, int) {
	var previous *privateHTTPAnswer
	for index := range *held {
		answer := &(*held)[index]
		if answer.path != request.URL.String() {
			continue
		}
		matches := true
		for _, line := range answer.header.Values("Vary") {
			for field := range strings.SplitSeq(line, ",") {
				field = strings.TrimSpace(field)
				if field == "*" || !slices.Equal(answer.request.Values(field), request.Header.Values(field)) {
					matches = false
				}
			}
		}
		if matches {
			previous = answer
			break
		}
	}
	response := httptest.NewRecorder()
	if previous != nil {
		fresh, revalidate := false, false
		for _, line := range previous.header.Values("Cache-Control") {
			for directive := range strings.SplitSeq(line, ",") {
				name, value, _ := strings.Cut(directive, "=")
				switch strings.ToLower(strings.TrimSpace(name)) {
				case "max-age":
					seconds, err := strconv.ParseUint(strings.Trim(strings.TrimSpace(value), `"`), 10, 64)
					fresh = err == nil && seconds > 0
				case "no-cache", "no-store":
					revalidate = true
				}
			}
		}
		if fresh && !revalidate {
			maps.Copy(response.Header(), previous.header.Clone())
			response.WriteHeader(http.StatusOK)
			_, _ = response.Write(previous.body)
			return response, 0
		}
		if tag := previous.header.Get("ETag"); tag != "" {
			request.Header.Set("If-None-Match", tag)
		}
	}
	handler.ServeHTTP(response, request)
	status := response.Code
	if status == http.StatusNotModified && previous != nil {
		header := previous.header.Clone()
		maps.Copy(header, response.Header())
		response = httptest.NewRecorder()
		maps.Copy(response.Header(), header)
		response.WriteHeader(http.StatusOK)
		_, _ = response.Write(previous.body)
	}
	if response.Code == http.StatusOK && !strings.Contains(response.Header().Get("Cache-Control"), "no-store") {
		answer := privateHTTPAnswer{
			path: request.URL.String(), request: request.Header.Clone(), header: response.Header().Clone(),
			body: bytes.Clone(response.Body.Bytes()),
		}
		if previous == nil {
			*held = append(*held, answer)
		} else {
			*previous = answer
		}
	}
	return response, status
}

func TestPrivateHTTPCachesKeepEachRequestsCallerOnFilesAndOpenAPI(t *testing.T) {
	t.Parallel()
	for _, signIn := range []string{"forwarded header", "cookie"} {
		t.Run(signIn, func(t *testing.T) {
			database := storetest.Open(t)
			sessions := peoplestore.NewPgSessionStore(database.Pool)
			cookies := map[string]*http.Cookie{}
			for _, login := range []string{"alice", "bob"} {
				generation, err := sessions.EnsureSession(t.Context(), login)
				if err != nil {
					t.Fatal(err)
				}
				cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, apitest.TestSigningKey, false))
				if err != nil {
					t.Fatal(err)
				}
				cookies[login] = cookie
			}
			options := testserver.TestServerOptions{Store: database, Files: filestest.NewMemory(), IdentityCacheOff: true}
			if signIn == "cookie" {
				options.Identity = identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: sessions}
			}
			handler, _, _, _ := testserver.NewRegisteredTestServer(t, options)
			fixture := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if signIn == "cookie" {
					r.AddCookie(cookies["alice"])
				}
				handler.ServeHTTP(w, r)
			})
			issue := testserver.FileIssue(t, fixture)
			content := []byte("the same private-cache file bytes")
			artifact := testserver.UploadVersions(t, fixture, "/api/v1/issues/"+issue, "cache.txt", "text/plain", content)
			token := testserver.PersonalTokenOwnedBy(t, database, "alice", model.ScopePerson, model.ScopeApprove)
			other := testserver.PersonalTokenOwnedBy(t, database, "bob", model.ScopePerson)
			credentials := []struct {
				name   string
				header http.Header
				want   map[string]any
			}{
				{name: "anonymous", header: http.Header{}},
				{name: "alice", header: http.Header{}, want: map[string]any{
					"kind": "user", "person": "alice", "scopes": []any{"person", "approve", "p0", "settings", "issue-create"}, "sign_in_required": false,
				}},
				{name: "bob", header: http.Header{}, want: map[string]any{
					"kind": "user", "person": "bob", "scopes": []any{"person", "approve", "p0", "settings", "issue-create"}, "sign_in_required": false,
				}},
				{name: "alice's bearer", header: apitest.WithBearer(token), want: map[string]any{
					"kind": "agent", "person": "alice", "scopes": []any{"person", "approve"}, "sign_in_required": false,
				}},
				{name: "bob's bearer", header: apitest.WithBearer(other), want: map[string]any{
					"kind": "agent", "person": "bob", "scopes": []any{"person"}, "sign_in_required": false,
				}},
			}
			for index, login := range []string{"alice", "bob"} {
				if signIn == "cookie" {
					credentials[index+1].header.Set("Cookie", cookies[login].String())
				} else {
					credentials[index+1].header.Set(identity.UserHeader, login)
				}
			}
			for _, path := range []string{
				"/api/v1/artifacts/" + artifact.ID + "/versions/1",
				"/api/v2/artifacts/" + artifact.ID + "/versions/1", requestkit.OpenAPIV2Path,
			} {
				t.Run(path, func(t *testing.T) {
					var held []privateHTTPAnswer
					var body []byte
					var tag string
					for _, index := range []int{0, 3, 4, 1, 2, 0, 3, 4, 1, 2} {
						credential := credentials[index]
						request := httptest.NewRequest(http.MethodGet, path, nil)
						request.Header = credential.header.Clone()
						response, _ := readThroughPrivateCache(handler, &held, request)
						wantStatus := http.StatusOK
						if index == 0 && path != requestkit.OpenAPIV2Path {
							wantStatus = http.StatusUnauthorized
						}
						if response.Code != wantStatus {
							t.Fatalf("%s answered %d %s, want %d", credential.name, response.Code, response.Body.String(), wantStatus)
						}
						want := credential.want
						if path == requestkit.OpenAPIV2Path && index < 3 {
							want = nil
						}
						if want == nil {
							if values := response.Header().Values(callerheadertest.Header); len(values) != 0 {
								t.Errorf("%s replayed a caller to an unresolved request: %q", credential.name, values)
							}
						} else if problem := callerheadertest.Difference(response.Header().Values(callerheadertest.Header), want); problem != "" {
							t.Errorf("%s: %s", credential.name, problem)
						}
						if want != nil && !slices.Contains(strings.Split(response.Header().Get("Cache-Control"), ", "), "private") {
							t.Errorf("%s: a caller-bearing answer is not private: %q", credential.name, response.Header().Get("Cache-Control"))
						}
						if response.Code != http.StatusOK {
							continue
						}
						if body == nil {
							body, tag = bytes.Clone(response.Body.Bytes()), response.Header().Get("ETag")
						}
						if !bytes.Equal(body, response.Body.Bytes()) || response.Header().Get("ETag") != tag || tag == "" {
							t.Errorf("%s changed the file or OpenAPI bytes or their validator", credential.name)
						}
						if path != requestkit.OpenAPIV2Path && !bytes.Equal(response.Body.Bytes(), content) {
							t.Errorf("%s did not receive the uploaded bytes", credential.name)
						}
						for _, field := range []string{"Authorization", "Cookie", "Accept-Encoding", texttrees.Header} {
							if !strings.Contains(strings.ToLower(strings.Join(response.Header().Values("Vary"), ",")), strings.ToLower(field)) {
								t.Errorf("%s: Vary %q omits %s", credential.name, response.Header().Values("Vary"), field)
							}
						}
						if signIn == "forwarded header" && !strings.Contains(strings.Join(response.Header().Values("Vary"), ","), identity.UserHeader) {
							t.Errorf("%s: Vary %q omits the forwarded identity", credential.name, response.Header().Values("Vary"))
						}
					}
					tokenHash := sha256.Sum256([]byte(token))
					if _, err := database.Pool.Exec(t.Context(), `update agent_tokens set scopes = array['person'] where token_hash = $1`, tokenHash[:]); err != nil {
						t.Fatal(err)
					}
					request := httptest.NewRequest(http.MethodGet, path, nil)
					request.Header = apitest.WithBearer(token)
					response, originStatus := readThroughPrivateCache(handler, &held, request)
					wantOriginStatus := http.StatusNotModified
					if path == "/api/v1/artifacts/"+artifact.ID+"/versions/1" {
						wantOriginStatus = http.StatusOK
					}
					if originStatus != wantOriginStatus {
						t.Errorf("the same bearer after its scopes changed reached status %d, want %d from revalidation", originStatus, wantOriginStatus)
					}
					if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), body) || response.Header().Get("ETag") != tag {
						t.Errorf("the same bearer after its scopes changed answered %d with %d bytes and ETag %q, want 200 with the unchanged bytes and ETag %q",
							response.Code, response.Body.Len(), response.Header().Get("ETag"), tag)
					}
					want := map[string]any{"kind": "agent", "person": "alice", "scopes": []any{"person"}, "sign_in_required": false}
					if problem := callerheadertest.Difference(response.Header().Values(callerheadertest.Header), want); problem != "" {
						t.Errorf("the same bearer after its scopes changed: %s", problem)
					}
				})
				tokenHash := sha256.Sum256([]byte(token))
				if _, err := database.Pool.Exec(t.Context(), `update agent_tokens set scopes = array['person','approve'] where token_hash = $1`, tokenHash[:]); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestNoAnswerThatNeedsNoLoginSpellsAnIssueKey(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	spelling := regexp.MustCompile(`\b` + keyshape.IssueKeyShape + `\b`)
	table, read := testserver.ServedRoutes(served), 0
	for _, route := range core.RoutesAndEntries(table) {
		if route.Method != http.MethodGet || route.Caller.Kind != routing.CallerNone {
			continue
		}
		read++
		path := testserver.AtPublicAddress(t, table, route, route.Pattern, nil).Target
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "")
		apitest.WantStatus(t, "GET "+path, answer, http.StatusOK)
		spelled := spelling.FindAllString(answer.Body.String(), -1)
		slices.Sort(spelled)
		for _, key := range slices.Compact(spelled) {
			if !slices.Contains([]string{"SHA-256", "UTF-8", "UTF-16"}, key) {
				t.Errorf("GET %s answers everybody with %s, which is spelled like an issue key", path, key)
			}
		}
	}
	if read < 4 {
		t.Errorf("%d routes need no login, want the indexes, the block schema and the documents", read)
	}
}

func TestAPrivateCacheDropsTheCallerOnceTheSameCredentialStopsResolving(t *testing.T) {
	t.Parallel()
	for _, transition := range []struct {
		name   string
		change string
		fault  int
	}{
		{"revoked", `update agent_tokens set revoked_at = now() where token_hash = $1`, http.StatusUnauthorized},
		{"expired", `update agent_tokens set expires_at = now() - interval '1 second' where token_hash = $1`, http.StatusUnauthorized},
		{"lookup failure", `alter table agent_tokens rename column token_hash to unavailable_token_hash`, http.StatusInternalServerError},
	} {
		t.Run(transition.name, func(t *testing.T) {
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{IdentityCacheOff: true, Register: apptest.RegisterModules})
			token := testserver.PersonalTokenHolding(t, database, model.ScopePerson)
			hash := sha256.Sum256([]byte(token))
			type cachedPublicRead struct {
				route core.ApiRouteForTest
				path  string
				held  []privateHTTPAnswer
				body  []byte
				tag   string
			}
			publicRead := func(route core.ApiRouteForTest) bool {
				return route.Method == http.MethodGet && route.Caller.Kind == routing.CallerNone
			}
			visits := apptest.VisitsOfEntries(t, api.ServerDepsForTest(served).TestHooks.Enabled, publicRead)
			var reads []cachedPublicRead
			table := testserver.ServedRoutes(served)
			for _, route := range core.RoutesAndEntries(table) {
				if !publicRead(route) {
					continue
				}
				path := testserver.AtPublicAddress(t, table, route, route.Pattern, nil).Target
				t.Run(route.Pattern+" anonymous", func(t *testing.T) {
					first := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "")
					if first.Code != http.StatusOK || first.Header().Get(callerheadertest.Header) != "" {
						t.Fatalf("anonymous read answered %d with caller %q", first.Code, first.Header().Get(callerheadertest.Header))
					}
					if tag := first.Header().Get("ETag"); tag != "" {
						request := httptest.NewRequest(http.MethodGet, path, nil)
						request.Header.Set("If-None-Match", tag)
						again := httptest.NewRecorder()
						handler.ServeHTTP(again, request)
						if again.Code != http.StatusNotModified || again.Header().Get(callerheadertest.Header) != "" || again.Body.Len() != 0 || again.Header().Get("ETag") != tag {
							t.Errorf("anonymous revalidation answered %d with caller %q, ETag %q and %d bytes, want 304 without caller/body under %s",
								again.Code, again.Header().Get(callerheadertest.Header), again.Header().Get("ETag"), again.Body.Len(), tag)
						}
					}
				})
				read := cachedPublicRead{route: route, path: path}
				request := httptest.NewRequest(http.MethodGet, read.path, nil)
				request.Header = apitest.WithBearer(token)
				first, origin := readThroughPrivateCache(handler, &read.held, request)
				want := map[string]any{"kind": "agent", "person": "alice", "scopes": []any{"person"}, "sign_in_required": false}
				if origin != http.StatusOK || first.Code != http.StatusOK {
					t.Fatalf("%s initial read answered %d from origin %d: %s", route.Pattern, first.Code, origin, first.Body.String())
				}
				if problem := callerheadertest.Difference(first.Header().Values(callerheadertest.Header), want); problem != "" {
					t.Fatalf("%s initial read: %s", route.Pattern, problem)
				}
				read.body, read.tag = bytes.Clone(first.Body.Bytes()), first.Header().Get("ETag")
				if route.TagsItsAnswers() && read.tag == "" {
					t.Fatalf("%s is conditional but supplied no ETag", route.Pattern)
				}
				reads = append(reads, read)
			}
			if transition.fault == http.StatusInternalServerError {
				if _, err := database.Pool.Exec(t.Context(), transition.change); err != nil {
					t.Fatal(err)
				}
			} else if _, err := database.Pool.Exec(t.Context(), transition.change, hash[:]); err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodGet, "/api/v2/me", nil)
			request.Header = apitest.WithBearer(token)
			refused := httptest.NewRecorder()
			handler.ServeHTTP(refused, request)
			if refused.Code != transition.fault || refused.Header().Get(callerheadertest.Header) != "" {
				t.Fatalf("the same credential's private read answered %d with caller %q, want %d without a caller",
					refused.Code, refused.Header().Get(callerheadertest.Header), transition.fault)
			}
			for index := range reads {
				read := &reads[index]
				t.Run(read.route.Pattern+" after "+transition.name, func(t *testing.T) {
					for attempt := range 2 {
						request := httptest.NewRequest(http.MethodGet, read.path, nil)
						request.Header = apitest.WithBearer(token)
						response, origin := readThroughPrivateCache(handler, &read.held, request)
						if attempt == 0 && origin != http.StatusOK {
							t.Errorf("first unresolved revalidation reached origin status %d, want 200 replacing caller-bearing metadata", origin)
						}
						if got := response.Header().Values(callerheadertest.Header); len(got) != 0 {
							t.Errorf("read %d retained the former caller %q", attempt+1, got)
						}
						if got := response.Header().Values(core.TokenExpiresHeaderForTest); len(got) != 0 {
							t.Errorf("read %d retained the former token expiry %q", attempt+1, got)
						}
						if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), read.body) || response.Header().Get("ETag") != read.tag {
							t.Errorf("read %d answered %d with %d bytes and ETag %q, want the unchanged public 200 body and validator %q",
								attempt+1, response.Code, response.Body.Len(), response.Header().Get("ETag"), read.tag)
						}
					}
					visits.Add(read.route)
				})
			}
		})
	}
}
