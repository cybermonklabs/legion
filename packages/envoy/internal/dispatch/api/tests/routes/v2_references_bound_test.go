//go:build testhooks

package routes_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
)

//nolint:paralleltest // it holds the read to a wall-clock budget, the route's 2 s (referencesClosureBound), which the package's parallel tests would share the machine with.
func TestV2IssueReferencesRefuseAtTheClosureBound(t *testing.T) {
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{GraphTestOptions: testserver.GraphTestOptions{ReferencesBound: issues.ReferencesClosureBoundForTest}})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	targets := []string{"/api/v2/issues/" + issue.Key + "/references", "/api/v2/issues/" + issue.Key + "/references?relation=members,links,linked_from"}
	for _, target := range targets {
		if response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); response.Code != http.StatusOK {
			t.Fatalf("GET %s before the lock: status=%d body=%s, want 200", target, response.Code, response.Body.String())
		}
	}
	apitest.HoldLock(t, database, "lock table refs in access exclusive mode")
	for _, target := range targets {
		started := time.Now()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		took := time.Since(started)
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "REFERENCES_TIMEOUT" {
			t.Fatalf("GET %s past the bound = %d %s, want 503 REFERENCES_TIMEOUT", target, response.Code, code)
		}
		if took < issues.ReferencesClosureBoundForTest-time.Millisecond || took > issues.ReferencesClosureBoundForTest+3*time.Second {
			t.Errorf("GET %s past the bound answered after %s, want about its %s bound", target, took, issues.ReferencesClosureBoundForTest)
		}
	}
}
