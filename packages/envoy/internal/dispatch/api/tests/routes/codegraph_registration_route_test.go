//go:build testhooks

package routes_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestCodegraphEngineRegistrationRequiresConfiguredBuckets(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Admins: []string{"alice"}, CodegraphOwnerProject: "CGB"})
	apitest.CreateTestProject(t, handler, "CGB")
	path := "/api/v1/codegraph-engine/registration?hash=" + strings.Repeat("a", 64) + "&test=false"
	answer := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if answer.Code != http.StatusServiceUnavailable {
		t.Fatalf("registration without configured production buckets = %d %s, want 503", answer.Code, answer.Body)
	}
}
