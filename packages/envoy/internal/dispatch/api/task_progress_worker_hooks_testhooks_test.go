//go:build testhooks

package api

import (
	"net/http"
	"testing"
)

// The task progress worker's hooks are routes of the test hooks alone: without
// Deps.TestHooks.Enabled none of the three is mounted, at its /api/v1 path or at its /api/v2/_test path, and each answers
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
<<<<<<< ours

// With the test hooks on the router and on the document service, the hooks steer that service's
// task progress worker: the read answers what its loop has done, a pause holds it at rest once its
// round has ended and answers it held, a second pause is refused 409 PAUSE_ARMED, and the resume
// lets it go with no round run, after which a resume is refused 404 PAUSE_NOT_ARMED. The
// /api/v2/_test path reads the same state. The loop runs as the server runs it, on the wakes of a
// listener hub of the test's own, whose signal after each LISTEN can run a round beside the boot
// round, so the pause is held after the boot round and any such round, which the read before it
// may not yet count.
func TestTheTaskProgressWorkerHooksSteerTheServicesWorker(t *testing.T) {
	t.Parallel()
	var service *docs.Service
	var database *store.Store
	handler, _ := newInteractionHandler(t, func(opened *store.Store) docs.API {
		database = opened
		service = docs.New(docs.Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour, TestHooks: docs.TestHooks{Enabled: true}})
		shutDownAtEnd(t, service)
		return service
	}, func(input *DepsInput) { input.TestHooks.Enabled = true })
	wakes := hubtest.Wakes(t, database, docs.TaskProgressOwedChannel, processes.MembershipChannel)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		service.RunTaskProgressReconciliation(ctx, wakes[0], wakes[1])
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-stopped
	})
	read := func(path string) docs.TaskProgressWorkerState {
		t.Helper()
		answer := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if answer.Code != http.StatusOK {
			t.Fatalf("GET %s answered %d %s, want 200", path, answer.Code, answer.Body.String())
		}
		return decodeBody[docs.TaskProgressWorkerState](t, answer)
	}
	booted := testwait.Until(t, "the worker's boot round to end", func() (docs.TaskProgressWorkerState, bool) {
		state := read(taskProgressWorkerHook)
		return state, state.BootDone
	})
	if booted.Pause != docs.TaskProgressRunning {
		t.Fatalf("the booted worker reads %+v, want it running", booted)
	}

	paused := dispatchRequest(t, handler, http.MethodPut, taskProgressPauseHook, nil, "alice")
	if paused.Code != http.StatusOK {
		t.Fatalf("PUT %s answered %d %s, want 200", taskProgressPauseHook, paused.Code, paused.Body.String())
	}
	held := decodeBody[docs.TaskProgressWorkerState](t, paused)
	if held.Pause != docs.TaskProgressPaused || !held.BootDone || held.LastRound == nil {
		t.Fatalf("the pause answered %+v, want the worker paused after its boot round", held)
	}
	if again := dispatchRequest(t, handler, http.MethodPut, taskProgressPauseHook, nil, "alice"); again.Code != http.StatusConflict || responseCode(t, again) != "PAUSE_ARMED" {
		t.Fatalf("a second PUT %s answered %d %s, want 409 PAUSE_ARMED", taskProgressPauseHook, again.Code, again.Body.String())
	}
	if v2 := read(testHookV2Pattern(taskProgressWorkerHook)); v2.Pause != docs.TaskProgressPaused || v2.Rounds != held.Rounds {
		t.Fatalf("GET %s reads %+v, want the held worker's %+v", testHookV2Pattern(taskProgressWorkerHook), v2, held)
	}

	resumed := dispatchRequest(t, handler, http.MethodDelete, taskProgressPauseHook, nil, "alice")
	if resumed.Code != http.StatusOK {
		t.Fatalf("DELETE %s answered %d %s, want 200", taskProgressPauseHook, resumed.Code, resumed.Body.String())
	}
	if running := decodeBody[docs.TaskProgressWorkerState](t, resumed); running.Pause != docs.TaskProgressRunning || running.Rounds != held.Rounds {
		t.Fatalf("the resume answered %+v, want the worker running with the %d round(s) it held at", running, held.Rounds)
	}
	if again := dispatchRequest(t, handler, http.MethodDelete, taskProgressPauseHook, nil, "alice"); again.Code != http.StatusNotFound || responseCode(t, again) != "PAUSE_NOT_ARMED" {
		t.Fatalf("a second DELETE %s answered %d %s, want 404 PAUSE_NOT_ARMED", taskProgressPauseHook, again.Code, again.Body.String())
	}
}

const (
	taskProgressWorkerHook = "/api/v1/issues/_test/task-progress-worker"
	taskProgressPauseHook  = taskProgressWorkerHook + "/pause"
)
||||||| base

// With the test hooks on the router and on the document service, the hooks steer that service's
// task progress worker: the read answers what its loop has done, a pause holds it at rest once its
// round has ended and answers it held, a second pause is refused 409 PAUSE_ARMED, and the resume
// lets it go with no round run, after which a resume is refused 404 PAUSE_NOT_ARMED. The
// /api/v2/_test path reads the same state. The loop runs as the server runs it, on the wakes of a
// listener hub of the test's own, whose signal after each LISTEN can run a round beside the boot
// round, so the pause is held after the boot round and any such round, which the read before it
// may not yet count.
func TestTheTaskProgressWorkerHooksSteerTheServicesWorker(t *testing.T) {
	t.Parallel()
	var service *docs.Service
	var database *store.Store
	handler, _ := newInteractionHandler(t, func(opened *store.Store) docs.API {
		database = opened
		service = docs.New(docs.Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour, TestHooks: true})
		shutDownAtEnd(t, service)
		return service
	}, func(input *DepsInput) { input.TestHooksEnabled = true })
	wakes := hubtest.Wakes(t, database, docs.TaskProgressOwedChannel, processes.MembershipChannel)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		service.RunTaskProgressReconciliation(ctx, wakes[0], wakes[1])
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-stopped
	})
	read := func(path string) docs.TaskProgressWorkerState {
		t.Helper()
		answer := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if answer.Code != http.StatusOK {
			t.Fatalf("GET %s answered %d %s, want 200", path, answer.Code, answer.Body.String())
		}
		return decodeBody[docs.TaskProgressWorkerState](t, answer)
	}
	booted := testwait.Until(t, "the worker's boot round to end", func() (docs.TaskProgressWorkerState, bool) {
		state := read(taskProgressWorkerHook)
		return state, state.BootDone
	})
	if booted.Pause != docs.TaskProgressRunning {
		t.Fatalf("the booted worker reads %+v, want it running", booted)
	}

	paused := dispatchRequest(t, handler, http.MethodPut, taskProgressPauseHook, nil, "alice")
	if paused.Code != http.StatusOK {
		t.Fatalf("PUT %s answered %d %s, want 200", taskProgressPauseHook, paused.Code, paused.Body.String())
	}
	held := decodeBody[docs.TaskProgressWorkerState](t, paused)
	if held.Pause != docs.TaskProgressPaused || !held.BootDone || held.LastRound == nil {
		t.Fatalf("the pause answered %+v, want the worker paused after its boot round", held)
	}
	if again := dispatchRequest(t, handler, http.MethodPut, taskProgressPauseHook, nil, "alice"); again.Code != http.StatusConflict || responseCode(t, again) != "PAUSE_ARMED" {
		t.Fatalf("a second PUT %s answered %d %s, want 409 PAUSE_ARMED", taskProgressPauseHook, again.Code, again.Body.String())
	}
	if v2 := read(testHookV2Pattern(taskProgressWorkerHook)); v2.Pause != docs.TaskProgressPaused || v2.Rounds != held.Rounds {
		t.Fatalf("GET %s reads %+v, want the held worker's %+v", testHookV2Pattern(taskProgressWorkerHook), v2, held)
	}

	resumed := dispatchRequest(t, handler, http.MethodDelete, taskProgressPauseHook, nil, "alice")
	if resumed.Code != http.StatusOK {
		t.Fatalf("DELETE %s answered %d %s, want 200", taskProgressPauseHook, resumed.Code, resumed.Body.String())
	}
	if running := decodeBody[docs.TaskProgressWorkerState](t, resumed); running.Pause != docs.TaskProgressRunning || running.Rounds != held.Rounds {
		t.Fatalf("the resume answered %+v, want the worker running with the %d round(s) it held at", running, held.Rounds)
	}
	if again := dispatchRequest(t, handler, http.MethodDelete, taskProgressPauseHook, nil, "alice"); again.Code != http.StatusNotFound || responseCode(t, again) != "PAUSE_NOT_ARMED" {
		t.Fatalf("a second DELETE %s answered %d %s, want 404 PAUSE_NOT_ARMED", taskProgressPauseHook, again.Code, again.Body.String())
	}
}
=======
>>>>>>> theirs
