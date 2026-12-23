package api

import (
	"net/http"
	"testing"
)

// taskProgressWorkerHook is the path of the task progress worker's state hook, and
// taskProgressPauseHook that of its pause, at /api/v1; each answers at /api/v2/_test too.
const (
	taskProgressWorkerHook = "/api/v1/issues/_test/task-progress-worker"
	taskProgressPauseHook  = taskProgressWorkerHook + "/pause"
)

// The task progress worker's hooks are routes of the test hooks alone: without DISPATCH_TEST_HOOKS
// none of the three is mounted, at its /api/v1 path or at its /api/v2/_test path, and each answers
// 404. With them, a caller with no identity is refused 401, and a document service built without
// its own test hooks refuses each call 404 TEST_HOOKS_OFF.
func TestTheTaskProgressWorkerHooksAreMountedOnlyUnderTestHooks(t *testing.T) {
	t.Parallel()
	unmounted, _, _ := newTestServer(t, testServerOptions{})
	mounted, _, _ := newTestServer(t, testServerOptions{testHooks: true})
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, taskProgressWorkerHook},
		{http.MethodPut, taskProgressPauseHook},
		{http.MethodDelete, taskProgressPauseHook},
		{http.MethodGet, testHookV2Pattern(taskProgressWorkerHook)},
		{http.MethodPut, testHookV2Pattern(taskProgressPauseHook)},
		{http.MethodDelete, testHookV2Pattern(taskProgressPauseHook)},
	} {
		if answer := dispatchRequest(t, unmounted, route.method, route.path, nil, "alice"); answer.Code != http.StatusNotFound {
			t.Errorf("without the test hooks, %s %s answered %d %s, want 404", route.method, route.path, answer.Code, answer.Body.String())
		}
		if answer := dispatchRequest(t, mounted, route.method, route.path, nil, ""); answer.Code != http.StatusUnauthorized {
			t.Errorf("with the test hooks, %s %s from a caller with no identity answered %d %s, want 401",
				route.method, route.path, answer.Code, answer.Body.String())
		}
		if answer := dispatchRequest(t, mounted, route.method, route.path, nil, "alice"); answer.Code != http.StatusNotFound || responseCode(t, answer) != "TEST_HOOKS_OFF" {
			t.Errorf("with the test hooks on a document service built without them, %s %s answered %d %s, want 404 TEST_HOOKS_OFF",
				route.method, route.path, answer.Code, answer.Body.String())
		}
	}
}
