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
	handler, database := testserver.NewArchitectureSourceServer(t, apitest.SpecSourceFake("acme/app", "acme/lib", "acme/web"))
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	token := testserver.PersonalTokenOwnedBy(t, database, "alice", model.ScopePerson, model.ScopeSettings)
	pairs := map[string]map[string]sourceAnswer{}
	send := func(name, version, method, path string, body map[string]any) {
		t.Helper()
		if method != http.MethodGet {
			if body == nil {
				body = map[string]any{}
			}
			body["actor"] = map[string]any{"kind": "session", "id": "session-1", "origin": map[string]any{"host": "omp"}}
		}
		target := "/api/" + version + "/projects/" + path
		request := apitest.NewAgentRequest(t, method, target, body, token)
		if method != http.MethodGet {
			request.Header.Set("Prefer", `return=representation; include="dispatch-recipients"`)
			request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if pairs[name] == nil {
			pairs[name] = map[string]sourceAnswer{}
		}
		answer := sourceAnswer{Method: method, Path: target, Status: response.Code, Headers: response.Header()}
		if response.Body.Len() > 0 {
			answer.Body = response.Body.Bytes()
		}
		pairs[name][version] = answer
	}
	both := func(name, method, path string, branch ...string) {
		t.Helper()
		for _, version := range specSourceVersions {
			var body map[string]any
			for _, each := range branch {
				body = map[string]any{"branch": each}
			}
			send(name, version, method, path, body)
		}
	}
	const session = "?session=session-1"
	both("list of none", http.MethodGet, "CORE/spec-sources")
	both("put", http.MethodPut, "CORE/spec-sources/acme/app", "main")
	send("put, new branch", "v1", http.MethodPut, "CORE/spec-sources/acme/app", map[string]any{"branch": "release"})
	send("put, new branch", "v2", http.MethodPut, "CORE/spec-sources/acme/app", map[string]any{"branch": "main"})
	both("put, same branch", http.MethodPut, "CORE/spec-sources/acme/app", "main")
	both("list of one", http.MethodGet, "CORE/spec-sources")
	send("add acme/lib", "v1", http.MethodPut, "CORE/spec-sources/acme/lib", map[string]any{"branch": "main"})
	both("list of two", http.MethodGet, "CORE/spec-sources")
	both("put, blank branch", http.MethodPut, "CORE/spec-sources/acme/app", " ")
	both("put, a repository the app does not read", http.MethodPut, "CORE/spec-sources/acme/other", "main")
	both("put, no such project", http.MethodPut, "NOPE/spec-sources/acme/app", "main")
	both("list, no such project", http.MethodGet, "NOPE/spec-sources")
	both("delete, no such project", http.MethodDelete, "NOPE/spec-sources/acme/app"+session)
	both("delete, no source", http.MethodDelete, "CORE/spec-sources/acme/web"+session)
	send("delete", "v1", http.MethodDelete, "CORE/spec-sources/acme/app"+session, nil)
	send("delete", "v2", http.MethodDelete, "CORE/spec-sources/acme/lib"+session, nil)
	encoded, err := json.MarshalIndent(pairs, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	printPairs(t, "sources", encoded)
	t.Error("the pairs are printed above")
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
