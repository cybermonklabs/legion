//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

const (
	taskProgressWorkerHook = "/api/v1/issues/_test/task-progress-worker"
	taskProgressPauseHook  = taskProgressWorkerHook + "/pause"
)

// The task progress worker's hooks are routes of the test hooks alone: on a test server built
// without them (testHooks) none of the three is mounted, at its /api/v1 path or at its /api/v2/_test
// path, and each answers 404. With them, a caller with no identity is refused 401, and a document
// service built without its own test hooks refuses each call 404 TEST_HOOKS_OFF.
func TestTheTaskProgressWorkerHooksAreMountedOnlyUnderTestHooks(t *testing.T) {
	t.Parallel()
	unmounted, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	mounted, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true})
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, taskProgressWorkerHook},
		{http.MethodPut, taskProgressPauseHook},
		{http.MethodDelete, taskProgressPauseHook},
		{http.MethodGet, core.TestHookV2PatternForTest(taskProgressWorkerHook)},
		{http.MethodPut, core.TestHookV2PatternForTest(taskProgressPauseHook)},
		{http.MethodDelete, core.TestHookV2PatternForTest(taskProgressPauseHook)},
	} {
		if answer := apitest.DispatchRequest(t, unmounted, route.method, route.path, nil, "alice"); answer.Code != http.StatusNotFound {
			t.Errorf("without the test hooks, %s %s answered %d %s, want 404", route.method, route.path, answer.Code, answer.Body.String())
		}
		if answer := apitest.DispatchRequest(t, mounted, route.method, route.path, nil, ""); answer.Code != http.StatusUnauthorized {
			t.Errorf("with the test hooks, %s %s from a caller with no identity answered %d %s, want 401",
				route.method, route.path, answer.Code, answer.Body.String())
		}
		if answer := apitest.DispatchRequest(t, mounted, route.method, route.path, nil, "alice"); answer.Code != http.StatusNotFound || apitest.ResponseCode(t, answer) != "TEST_HOOKS_OFF" {
			t.Errorf("with the test hooks on a document service built without them, %s %s answered %d %s, want 404 TEST_HOOKS_OFF",
				route.method, route.path, answer.Code, answer.Body.String())
		}
	}
}
