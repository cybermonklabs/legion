package api

import (
	"slices"
	"strings"
)

// testHookNames is every route the table mounts only with Deps.TestHooksEnabled, by its name at
// its /api/v1 path.
var testHookNames = []string{
	"POST /api/v1/live/_test/disconnect",
	"POST /api/v1/live/_test/rotate",
	"POST /api/v1/artifacts/_test/quiesce",
	"POST /api/v1/artifacts/{id}/_test/outside-schema",
	"POST /api/v1/artifacts/{id}/_test/newer-content",
	"POST /api/v1/artifacts/{id}/_test/suggestion-mark",
	"POST /api/v1/artifacts/{id}/_test/remove",
	"POST /api/v1/artifacts/{id}/_test/emptied-task",
	"POST /api/v1/artifacts/{id}/_test/stored-version",
	"POST /api/v1/artifacts/{id}/_test/block-cut",
	"POST /api/v1/agents/{session_id}/stream/_test/publish",
	"GET /api/v1/artifacts/_test/rooms",
	"GET /api/v1/artifacts/_test/schema-rechecks",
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
	"POST /api/v1/_test/backlink-claim-hold",
	"DELETE /api/v1/_test/backlink-claim-hold",
	"POST /api/v1/_test/node-visibility",
	"POST /api/v1/_test/reindex-owed",
	"POST /api/v1/_test/backlink-hold",
	"DELETE /api/v1/_test/backlink-hold",
	"POST /api/v1/_test/backlink-sweep",
	"GET /api/v1/_test/backlink-owed",
	"PUT /api/v1/_test/backlink-relay-pause",
	"POST /api/v1/_test/backlink-subscribe-hold",
	"GET /api/v1/_test/backlink-subscribe-hold",
	"DELETE /api/v1/_test/backlink-subscribe-hold",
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
