//go:build testhooks

package access_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func seedHiddenLabel(t *testing.T, tour *testserver.RouteTour, f *testserver.SightFixture) {
	t.Helper()
	labeled := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v1/issues/"+f.Hidden.Issue,
		map[string]any{"labels": []string{apitest.SightHidden + "-label"}}, "alice")
	apitest.WantStatus(t, "label HIDDEN's issue", labeled, http.StatusOK)
}
