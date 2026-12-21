package api

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// testHookNames is every route the table mounts only with Deps.TestHooksEnabled, by its name at
// its /api/v1 path.
var testHookNames = []string{
	"POST /api/v1/live/_test/disconnect",
	"POST /api/v1/live/_test/rotate",
	"POST /api/v1/artifacts/_test/quiesce",
	"POST /api/v1/artifacts/{id}/_test/outside-schema",
	"POST /api/v1/artifacts/{id}/_test/newer-content",
	"POST /api/v1/artifacts/{id}/_test/emptied-task",
	"POST /api/v1/artifacts/{id}/_test/stored-version",
	"POST /api/v1/artifacts/{id}/_test/block-cut",
	"POST /api/v1/agents/{session_id}/stream/_test/publish",
	"GET /api/v1/artifacts/_test/rooms",
	"GET /api/v1/artifacts/_test/schema-rechecks",
	"POST /api/v1/_test/schema-recheck/hold",
	"POST /api/v1/_test/schema-recheck/release",
	"POST /api/v1/_test/creation-hold/fail",
	"POST /api/v1/_test/creation-hold/age",
	"GET /api/v1/artifacts/{id}/_test/ask-attributes",
	"GET /api/v1/artifacts/{id}/_test/room-counters",
	"GET /api/v1/artifacts/{id}/_test/yjs-state",
	"POST /api/v1/artifacts/{id}/_test/hold-persistence",
	"PUT /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
	"GET /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
	"DELETE /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
	"POST /api/v1/writes/_test/slow",
	"POST /api/v1/settings/new-issue/_test",
	"GET /api/v1/messages/_test/queued",
	"POST /api/v1/github/_test/age",
	"GET /api/v1/github/_test/authority",
	"POST /api/v1/issues/{key}/_test/ask-repair",
	"GET /api/v1/issues/_test/task-progress-worker",
	"PUT /api/v1/issues/_test/task-progress-worker/pause",
	"DELETE /api/v1/issues/_test/task-progress-worker/pause",
}

// testHookNamesAt is each hook of testHookNames by its name where version mounts it: at its
// /api/v1 path, or at its /api/v2/_test path (testHookV2Pattern).
func testHookNamesAt(version apiVersion) []string {
	names := slices.Clone(testHookNames)
	if version == apiV1 {
		return names
	}
	for index, name := range names {
		method, pattern, _ := strings.Cut(name, " ")
		names[index] = method + " " + testHookV2Pattern(pattern)
	}
	return names
}

// heldPersistence is one call the hold route made of the document service's persistence hold: a
// hold of room for duration, or its release (release true).
type heldPersistence struct {
	room     string
	duration time.Duration
	release  bool
}

// recordedHolds is the document service with each call of its persistence hold recorded before
// the service's own runs.
type recordedHolds struct {
	*docs.Service
	mu    sync.Mutex
	calls []heldPersistence
}

func (r *recordedHolds) HoldRoomPersistence(artifactID string, duration time.Duration) error {
	r.record(heldPersistence{room: artifactID, duration: duration})
	return r.Service.HoldRoomPersistence(artifactID, duration)
}

func (r *recordedHolds) ReleaseRoomPersistence(artifactID string) error {
	r.record(heldPersistence{room: artifactID, release: true})
	return r.Service.ReleaseRoomPersistence(artifactID)
}

func (r *recordedHolds) record(call heldPersistence) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call)
}

// taken answers the calls recorded since the last answer.
func (r *recordedHolds) taken() []heldPersistence {
	r.mu.Lock()
	defer r.mu.Unlock()
	calls := r.calls
	r.calls = nil
	return calls
}

// POST .../_test/hold-persistence with {"duration": "0s"} releases the document's hold and sets
// none, answering 204, at its /api/v1 path and at its /api/v2/_test path, so a test lets a held
// append go by an event rather than by the hold's bound; a positive duration still sets a hold,
// and a negative one is still refused 400 DURATION_INPUT, neither setting nor releasing one.
func TestTheHoldRouteReleasesOnAZeroDuration(t *testing.T) {
	t.Parallel()
	var recorded *recordedHolds
	handler, _ := newInteractionHandler(t, func(database *store.Store) docs.API {
		service := docs.New(docs.Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour, TestHooks: true})
		shutDownAtEnd(t, service)
		recorded = &recordedHolds{Service: service}
		return recorded
	}, func(input *DepsInput) { input.TestHooksEnabled = true })
	const room = "4f6b2c1a-8d3e-4a5b-9c7d-0e1f2a3b4c5d"
	hook := "/api/v1/artifacts/" + room + "/_test/hold-persistence"
	for _, path := range []string{hook, testHookV2Pattern(hook)} {
		for _, step := range []struct {
			duration string
			status   int
			code     string
			calls    []heldPersistence
		}{
			{duration: "10m", status: http.StatusNoContent, calls: []heldPersistence{{room: room, duration: 10 * time.Minute}}},
			{duration: "0s", status: http.StatusNoContent, calls: []heldPersistence{{room: room, release: true}}},
			{duration: "-1s", status: http.StatusBadRequest, code: "DURATION_INPUT"},
		} {
			answer := dispatchRequest(t, handler, http.MethodPost, path, map[string]string{"duration": step.duration}, "alice")
			if answer.Code != step.status || step.code != "" && responseCode(t, answer) != step.code {
				t.Fatalf("POST %s {\"duration\": %q} answered %d %s, want %d %s", path, step.duration, answer.Code, answer.Body.String(), step.status, step.code)
			}
			if calls := recorded.taken(); !slices.Equal(calls, step.calls) {
				t.Fatalf("POST %s {\"duration\": %q} called the service's hold as %+v, want %+v", path, step.duration, calls, step.calls)
			}
		}
	}
}
