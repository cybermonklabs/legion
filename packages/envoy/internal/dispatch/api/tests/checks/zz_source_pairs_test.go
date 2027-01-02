//go:build testhooks

package checks_test

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type sourceAnswer struct {
	Method  string          `json:"method"`
	Path    string          `json:"path"`
	Status  int             `json:"status"`
	Headers http.Header     `json:"headers"`
	Body    json.RawMessage `json:"body,omitempty"`
}

func TestScratchSpecSourcePairs(t *testing.T) {
	pairs := map[string]map[string]sourceAnswer{}
	for _, version := range specSourceVersions {
		handler, database := testserver.NewArchitectureSourceServer(t, apitest.SpecSourceFake("acme/app", "acme/lib", "acme/web"))
		apitest.CreateReferenceAPIProject(t, handler, "CORE")
		token := testserver.PersonalTokenOwnedBy(t, database, "alice", model.ScopePerson, model.ScopeSettings)
		send := func(name, method, path string, branch ...string) {
			t.Helper()
			var body map[string]any
			if method != http.MethodGet {
				body = map[string]any{"actor": map[string]any{"kind": "session", "id": "session-1", "origin": map[string]any{"host": "omp"}}}
				for _, each := range branch {
					body["branch"] = each
				}
			}
			target := "/api/" + version + "/projects/" + path
			request := apitest.NewAgentRequest(t, method, target, body, token)
			if method != http.MethodGet {
				request.Header.Set("Prefer", `return=representation; include="dispatch-recipients"`)
				request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			answer := sourceAnswer{Method: method, Path: target, Status: response.Code, Headers: response.Header()}
			if response.Body.Len() > 0 {
				answer.Body = response.Body.Bytes()
			}
			if pairs[name] == nil {
				pairs[name] = map[string]sourceAnswer{}
			}
			pairs[name][version] = answer
		}
		const session = "?session=session-1"
		send("list of none", http.MethodGet, "CORE/spec-sources")
		send("put, a new source", http.MethodPut, "CORE/spec-sources/acme/app", "main")
		send("list of one", http.MethodGet, "CORE/spec-sources")
		send("put, another branch", http.MethodPut, "CORE/spec-sources/acme/app", "release")
		send("put, a second source", http.MethodPut, "CORE/spec-sources/acme/lib", "main")
		send("list of two", http.MethodGet, "CORE/spec-sources")
		send("put, blank branch", http.MethodPut, "CORE/spec-sources/acme/app", " ")
		send("put, a repository the app does not read", http.MethodPut, "CORE/spec-sources/acme/other", "main")
		send("put, no such project", http.MethodPut, "NOPE/spec-sources/acme/app", "main")
		send("list, no such project", http.MethodGet, "NOPE/spec-sources")
		send("delete, no such project", http.MethodDelete, "NOPE/spec-sources/acme/app"+session)
		send("delete, no source", http.MethodDelete, "CORE/spec-sources/acme/web"+session)
		send("delete", http.MethodDelete, "CORE/spec-sources/acme/lib"+session)
		send("put, same branch", http.MethodPut, "CORE/spec-sources/acme/app", "release")
	}
	encoded, err := json.MarshalIndent(pairs, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	printPairs(t, "sources", encoded)
	t.Fatal("red on purpose: the log is kept")
}

func printPairs(t *testing.T, name string, encoded []byte) {
	t.Helper()
	var packed bytes.Buffer
	writer := gzip.NewWriter(&packed)
	if _, err := writer.Write(encoded); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	lines := slices.Collect(slices.Chunk([]byte(base64.StdEncoding.EncodeToString(packed.Bytes())), 160))
	for index, line := range lines {
		fmt.Printf("\nPAIRS %s %d/%d %s\n", name, index+1, len(lines), line)
	}
}
