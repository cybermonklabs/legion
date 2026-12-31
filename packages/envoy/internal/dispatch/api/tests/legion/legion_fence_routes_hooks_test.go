//go:build testhooks

package legion_test

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

func TestARaiseOfAMissingProjectsFenceNeverReachesItsHandler(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	const missing = "NOPE"
	route := tour.RequireMounted(t, http.MethodPut, "/projects/{key}/legion/fence")
	person := testserver.TourRequest{Path: map[string]string{"key": missing}, Body: map[string]any{"epoch": 1}, As: testserver.TourPerson("alice")}
	for _, raise := range []struct {
		caller  string
		request testserver.TourRequest
		code    apicode.Code
	}{
		{"the daemon of " + missing, tour.LegionFenceRaise(t, missing, 1), apicode.ProjectScope},
		{"a person", person, apicode.FenceWriter},
	} {
		response := tour.Send(t, route, raise.request, "")
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusForbidden || code != raise.code.Name() {
			t.Errorf("%s raising the fence of %s, a project Dispatch does not hold: answered %d %s, want 403 %s",
				raise.caller, missing, response.Code, response.Body.String(), raise.code.Name())
		}
	}
}
