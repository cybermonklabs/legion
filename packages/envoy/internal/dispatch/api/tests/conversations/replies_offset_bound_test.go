//go:build testhooks

package conversations_test

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// If this test fails because it is brittle, delete it.
func TestAnOffsetNearTheLargestIntIsNoFaultOfTheRepliesRoute(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for _, route := range []string{"/api/v1/me/replies", "/api/v2/me/threads"} {
		for _, offset := range []string{strconv.Itoa(int(^uint(0) >> 1)), "9223372036854775800"} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, route+"?limit=10&offset="+offset, nil, "alice")
			if response.Code >= 500 {
				t.Errorf("GET %s?limit=10&offset=%s: status=%d body=%s, want an empty page or a 4xx refusal", route, offset, response.Code, response.Body.String())
			}
		}
		for _, offset := range []string{"0", "3000000000"} {
			if response := apitest.DispatchRequest(t, handler, http.MethodGet, route+"?limit=10&offset="+offset, nil, "alice"); response.Code != http.StatusOK {
				t.Errorf("GET %s?limit=10&offset=%s (the control): status=%d body=%s, want 200", route, offset, response.Code, response.Body.String())
			}
		}
	}
}
