//go:build testhooks

package documents_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// If this test fails because it is brittle, delete it.
func TestAVersionNumberAboveTheColumnsRangeIsRefusedNotAFault(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	artifactID := uploadDocumentVersions(t, handler, "plan.md", "# Plan\n\nOne.\n", "# Plan\n\nTwo.\n")

	for _, path := range []string{
		fmt.Sprintf("/api/v1/artifacts/%s/changes?from=1&to=2147483648", artifactID),
		fmt.Sprintf("/api/v1/artifacts/%s/changes?from=2147483648&to=2147483649", artifactID),
		fmt.Sprintf("/api/v1/artifacts/%s/versions/2147483648", artifactID),
		fmt.Sprintf("/api/v1/artifacts/%s/changes?from=1&to=2147483647", artifactID),
		fmt.Sprintf("/api/v1/artifacts/%s/versions/2147483647", artifactID),
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
		switch {
		case response.Code == http.StatusBadRequest && refusal.Code == "INVALID_VERSION":
		case response.Code == http.StatusNotFound && refusal.Code == "NOT_FOUND":
		default:
			t.Errorf("GET %s: status=%d body=%s, want 400 INVALID_VERSION or 404 NOT_FOUND", path, response.Code, response.Body.String())
		}
	}
}

func TestAVersionNumberAboveTheColumnsRangeIsRefusedNotAFaultUnderV2(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	artifactID := uploadDocumentVersions(t, handler, "plan.md", "# Plan\n\nOne.\n", "# Plan\n\nTwo.\n")

	for _, read := range []struct {
		path   string
		status int
		code   string
	}{
		{fmt.Sprintf("/api/v2/artifacts/%s/changes?version_from=1&version_to=2147483648", artifactID), http.StatusBadRequest, "INVALID_QUERY"},
		{fmt.Sprintf("/api/v2/artifacts/%s/changes?version_from=2147483648&version_to=2147483649", artifactID), http.StatusBadRequest, "INVALID_QUERY"},
		{fmt.Sprintf("/api/v2/artifacts/%s/versions/2147483648", artifactID), http.StatusNotFound, "VERSION_NOT_FOUND"},
		{fmt.Sprintf("/api/v2/artifacts/%s/changes?version_from=1&version_to=2147483647", artifactID), http.StatusNotFound, "NOT_FOUND"},
		{fmt.Sprintf("/api/v2/artifacts/%s/versions/2147483647", artifactID), http.StatusNotFound, "VERSION_NOT_FOUND"},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, read.path, nil, "alice")
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); response.Code != read.status || refusal.Code != read.code {
			t.Errorf("GET %s: status=%d body=%s, want %d %s", read.path, response.Code, response.Body.String(), read.status, read.code)
		}
	}
}
