//go:build testhooks

package zzproto_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func TestAnEntryNamedAsItsRouteIsJudged(t *testing.T) {
	for _, pattern := range []string{"/artifacts", "/artifacts-by-ids"} {
		route := core.ApiRoute{RouteRow: core.RouteRow{Method: http.MethodGet, Pattern: "/artifacts", Cases: core.Cases{
			"ids": {Entry: core.RouteRow{Method: http.MethodGet, Pattern: pattern}},
		}}, Version: core.ApiV2}
		route.MountCases()
		route.Pattern = "/api/v2/artifacts"
		ref := route.Ref
		route.SetRef(ref)
		fmt.Printf("PROTO judged entry %s: %d\n", pattern, len(core.RoutesAndEntries([]core.ApiRoute{route})))
	}
}

func TestTheRowsOfDocuments(t *testing.T) {
	defer func() {
		if broken := recover(); broken != nil {
			fmt.Printf("PROTO start: %v\n", broken)
			t.Fail()
		}
	}()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	for _, sent := range []struct{ method, target, body string }{
		{"GET", "/api/v2/artifacts", ""},
		{"GET", "/api/v2/artifacts?issue=ABC-1", ""},
		{"GET", "/api/v2/artifacts?issue=none", ""},
		{"GET", "/api/v2/artifacts?project=ABC&issue=none&reference=x", ""},
		{"GET", "/api/v2/artifacts?project=ABC&issue=ABC-1", ""},
		{"GET", "/api/v2/artifacts?issue=ABC-1&issue_specs=false", ""},
		{"GET", "/api/v2/artifacts?ids=", ""},
		{"GET", "/api/v2/artifacts?ids=6f0d1a7e-3f5e-4c33-9a55-0d8f3bb1a001,6f0d1a7e-3f5e-4c33-9a55-0d8f3bb1a002&limit=2", ""},
		{"GET", "/api/v2/artifacts?ids=6f0d1a7e-3f5e-4c33-9a55-0d8f3bb1a001&as_of=2026-12-31T00:00:00Z", ""},
		{"GET", "/api/v2/artifacts?agent=01a2c9fc-1808-78a6-8d60-595db0e297bc&include=text", ""},
		{"GET", "/api/v2/artifacts?nonsense=1&ids=a", ""},
		{"POST", "/api/v2/artifacts", `{"name":"a.md","content":"x"}`},
		{"POST", "/api/v2/artifacts?dry_run=true&new_document=true", `{"name":"a.md","content":"x"}`},
		{"POST", "/api/v2/artifacts?issue=ABC-1", `{"name":"a.md","content":"x"}`},
		{"POST", "/api/v2/artifacts?issue=ABC-1&dry_run=true", `{"name":"a.md","content":"x"}`},
		{"POST", "/api/v2/artifacts?issue=ABC-1&new_document=true", `{"name":"a.md","content":"x"}`},
		{"POST", "/api/v2/artifacts?issue=ABC-1&project=ABC", `{"name":"a.md","content":"x"}`},
		{"POST", "/api/v2/artifacts?dry_run=1", `{"name":"a.md","content":"x"}`},
	} {
		var body any
		if sent.body != "" {
			body = json.RawMessage(sent.body)
		}
		answer := apitest.DispatchRequest(t, handler, sent.method, sent.target, body, "alice")
		fmt.Printf("PROTO %s %s %s -> %d %s\n", sent.method, sent.target, sent.body, answer.Code, strings.TrimSpace(answer.Body.String()))
	}
}
