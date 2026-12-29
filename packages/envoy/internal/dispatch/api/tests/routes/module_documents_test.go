//go:build testhooks

package routes_test

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var _ = apitest.AddRows(routesNoSeedAnswers, "routesNoSeedAnswers", map[string]string{
	"GET /api/v2/artifacts/{id}/subscribers": "an Envoy listener (ENVOY_URL)",
	"GET /api/v2/artifacts/{id}/changes":     "two stored versions of one document",
	"GET /api/v1/definitions/{id}":           "a definition of alice's, which only a Define on a model group writes",
	"GET /api/v2/definitions/{id}":           "a definition of alice's, which only a Define on a model group writes",
	"GET /api/v1/definitions/{id}/stream":    "a definition of alice's, which only a Define on a model group writes",
	"GET /api/v2/definitions/{id}/stream":    "a definition of alice's, which only a Define on a model group writes",
})

var _ = apitest.AddRows(callerUnadmitted, "callerUnadmitted", map[string]string{
	"POST /api/v1/artifacts/{id}/restores": callerNoRestore,
	"POST /api/v2/artifacts/{id}/restores": callerNoRestore,
})

var _ = apitest.AddRows(postCalls, "postCalls", map[string]postCall{
	"POST /api/v1/artifacts/{id}/_test/outside-schema":   noObject,
	"POST /api/v1/artifacts/{id}/_test/newer-content":    noObject,
	"POST /api/v1/artifacts/{id}/_test/emptied-task":     noObject,
	"POST /api/v1/artifacts/{id}/_test/stored-version":   noObject,
	"POST /api/v1/artifacts/{id}/_test/block-cut":        noObject,
	"POST /api/v1/artifacts/{id}/_test/hold-persistence": noObject,
	"POST /api/v1/artifacts/{id}/_test/delete-mark":      noObject,
	"POST /api/v1/definitions":                           noObject,
	"POST /api/v1/artifacts/_test/quiesce":               noObject,
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]v2CreateCall{
	"POST /api/v2/issues/{key}/artifacts":        {postCall: postCalls["POST /api/v1/issues/{key}/artifacts"]},
	"POST /api/v2/projects/{key}/artifacts":      {postCall: postCalls["POST /api/v1/projects/{key}/artifacts"]},
	"POST /api/v2/agents/{session_id}/artifacts": {postCall: postCalls["POST /api/v1/agents/{session_id}/artifacts"]},
	"POST /api/v2/artifacts/{id}/edits":          {postCall: postCalls["POST /api/v1/artifacts/{id}/edits"]},
	"POST /api/v2/artifacts/{id}/versions":       {postCall: postCalls["POST /api/v1/artifacts/{id}/versions"]},
	"POST /api/v2/artifacts/{id}/rebuilds": {
		postCall: postCalls["POST /api/v1/artifacts/{id}/rebuild"],
		id:       func(f everyKindFixture) string { return f.unloadable },
	},
	"POST /api/v2/artifacts/{id}/restores": {postCall: noObject},
})

var _ = apitest.AddRows(routeProbeQueriesByModule, "routeProbeQueriesByModule", map[string]func(owned crossProject) map[string]string{
	"documents": func(owned crossProject) map[string]string {
		return map[string]string{
			"GET /api/v1/words": url.Values{"reader": {"alice"}}.Encode(),
			"GET /api/v2/words": url.Values{"reader": {"alice"}}.Encode(),
		}
	},
})

var _ = apitest.AddRows(callerWriteRows, "callerWriteRows",
	callerDocumentHook("POST /api/v1/artifacts/{id}/_test/hold-persistence", map[string]any{"duration": "10ms"}),
	callerDocumentHook("PUT /api/v1/artifacts/{id}/_test/live-write-pauses/{point}", nil),
	callerHook("DELETE /api/v1/artifacts/{id}/_test/live-write-pauses/{point}", func(t *testing.T, tour *testserver.RouteTour, pattern string) callerSend {
		armed := callerDocumentSend(t, tour, pattern, nil)
		if put := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, armed.target, nil, "alice"); put.Code != http.StatusNoContent {
			t.Fatalf("arm the pause %s: status=%d body=%s", armed.target, put.Code, apitest.CutBody(put.Body.String()))
		}
		return armed
	}),
	callerPauseHook("PUT /api/v1/artifacts/{id}/_test/socket-pauses/{point}", "before-token", false),
	callerPauseHook("DELETE /api/v1/artifacts/{id}/_test/socket-pauses/{point}", "before-token", true),
	callerPauseHook("PUT /api/v1/artifacts/{id}/_test/write-pauses/{point}", "after-read", false),
	callerPauseHook("DELETE /api/v1/artifacts/{id}/_test/write-pauses/{point}", "after-read", true),
	callerDocumentHook("POST /api/v1/artifacts/{id}/_test/delete-mark", map[string]any{"action": "clear"}),
	callerPlainHook("PUT /api/v1/artifacts/_test/safe-delete", map[string]any{}),
	callerDocumentHook("POST /api/v1/artifacts/{id}/_test/newer-content", nil),
	callerDocumentHook("POST /api/v1/artifacts/{id}/_test/outside-schema", nil),
	callerHook("POST /api/v1/artifacts/{id}/_test/block-cut", func(t *testing.T, tour *testserver.RouteTour, pattern string) callerSend {
		document := tour.IssueDocument(t, tour.Issue(t).Key, "tasks.md", "- [x] A task the tour cuts\n")
		return callerSend{target: strings.ReplaceAll(pattern, "{id}", document.ID), body: map[string]any{
			"block_id": tour.FirstBlock(t, document.ID), "excerpt": "- [x] <!-- -->", "text_gone": true,
		}}
	}),
	callerDocumentHook("POST /api/v1/artifacts/{id}/_test/emptied-task", nil),
	callerDocumentHook("POST /api/v1/artifacts/{id}/_test/stored-version", map[string]any{"markdown": "- [x] one\n"}),
	callerPlainHook("POST /api/v1/artifacts/_test/quiesce", nil),
	callerWorkerPauseHook("PUT /api/v1/issues/_test/task-progress-worker/pause", http.MethodDelete, http.StatusNotFound),
	callerWorkerPauseHook("DELETE /api/v1/issues/_test/task-progress-worker/pause", http.MethodPut, http.StatusConflict),
)

var _ = apitest.AddRows(callerRequestRows, "callerRequestRows", map[string]callerRequest{
	http.MethodGet + " " + api.DocumentSocketPathForTest.Pattern(): func(_ *testing.T, w *callerWorld, m callerMount) func(t *testing.T) callerBuilt {
		return w.readsBuild(m, func(*testing.T) callerSend {
			return callerSend{method: http.MethodGet, target: strings.Replace(api.DocumentSocketPathForTest.Pattern(), "{room}", w.drive.Values["notes"], 1) +
				"?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())}
		})
	},
})

const callerNoRestore = "no build of Dispatch restores a document yet: restoreArtifact answers 409 RESTORE_NOT_AVAILABLE once it has read the document"

func callerDocumentHook(mount string, body any) map[string]callerWrite {
	return callerHook(mount, func(t *testing.T, tour *testserver.RouteTour, pattern string) callerSend {
		return callerDocumentSend(t, tour, pattern, body)
	})
}

func callerPauseHook(mount, point string, armed bool) map[string]callerWrite {
	return callerHook(mount, func(t *testing.T, tour *testserver.RouteTour, pattern string) callerSend {
		fresh := tour.IssueDocument(t, tour.Issue(t).Key, "pause-"+uuid.NewString()+".md", "A document the tour pauses.\n").ID
		target := strings.ReplaceAll(strings.ReplaceAll(pattern, "{id}", fresh), "{point}", point)
		if armed {
			if put := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, target, nil, "alice"); put.Code != http.StatusNoContent {
				t.Fatalf("arm the pause %s: status=%d body=%s", target, put.Code, apitest.CutBody(put.Body.String()))
			}
		}
		return callerSend{target: target}
	})
}

func callerWorkerPauseHook(mount, first string, settled int) map[string]callerWrite {
	return callerHook(mount, func(t *testing.T, tour *testserver.RouteTour, pattern string) callerSend {
		if answer := apitest.DispatchRequest(t, tour.Handler, first, pattern, nil, "alice"); answer.Code != http.StatusOK && answer.Code != settled {
			t.Fatalf("%s %s first: status=%d body=%s", first, pattern, answer.Code, apitest.CutBody(answer.Body.String()))
		}
		return callerSend{target: pattern}
	})
}

func callerDocumentSend(t *testing.T, tour *testserver.RouteTour, pattern string, body any) callerSend {
	target := strings.ReplaceAll(pattern, "{id}", tour.Document(t))
	return callerSend{target: strings.ReplaceAll(target, "{point}", "after-commit"), body: body}
}
