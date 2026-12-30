//go:build testhooks

package routes_test

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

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
	"POST /api/v1/artifacts/{id}/_test/compactions":      noObject,
	"POST /api/v1/artifacts/{id}/_test/delete-mark":      noObject,
	"POST /api/v1/definitions":                           noObject,
	"POST /api/v1/artifacts/_test/quiesce":               noObject,
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]v2CreateCall{
	"POST /api/v2/issues/{key}/artifacts":        {postCall: v1PostCall("POST /api/v1/issues/{key}/artifacts")},
	"POST /api/v2/projects/{key}/artifacts":      {postCall: v1PostCall("POST /api/v1/projects/{key}/artifacts")},
	"POST /api/v2/agents/{session_id}/artifacts": {postCall: v1PostCall("POST /api/v1/agents/{session_id}/artifacts")},
	"POST /api/v2/artifacts/{id}/edits":          {postCall: v1PostCall("POST /api/v1/artifacts/{id}/edits")},
	"POST /api/v2/artifacts/{id}/versions":       {postCall: v1PostCall("POST /api/v1/artifacts/{id}/versions")},
	"POST /api/v2/artifacts/{id}/rebuilds": {
		postCall: v1PostCall("POST /api/v1/artifacts/{id}/rebuild"),
		id:       func(f everyKindFixture) string { return f.unloadable },
	},
	"POST /api/v2/artifacts/{id}/restores": {postCall: noObject},
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]tourRefusal{
	"GET /api/v2/agents/{session_id}/artifacts": {
		{Name: "the list, on a person's broker token, naming another session", Change: refusalAnotherSession, Code: apicode.ActorSessionMismatch},
	},
	"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}": {
		{Name: "a page that names its build and not the capability", Change: refusalHeader(contracts.DispatchWebBuildHeader, apitest.EarlierPageBuild), Code: apicode.EarlierPageRefused},
		{Name: "the shared token naming the session", Change: refusalUnprovenSession, Code: apicode.OAuthScopeRequired},
	},
	"GET /api/v2/artifacts/{id}/versions/{number}": {
		{Name: "the blocks of a version holding an element a newer build wrote", Change: refusalStoredVersion(apitest.TourNewerContentVersion), Code: apicode.DocNewerContent},
		{Name: "the blocks of a version outside the schema", Change: refusalStoredVersion(tourMarkdownRefused), Code: apicode.DocSchema},
	},
	"POST /api/v2/artifacts/{id}/edits": {
		{Name: "a precondition behind the document", Change: refusalBody("precondition", map[string]any{"document": tourStaleDocumentToken}), Code: apicode.PreconditionFailed},
		{Name: "a precondition naming neither document nor blocks", Change: refusalBody("precondition", map[string]any{}), Code: apicode.InvalidPrecondition},
		{Name: "a quote the spec does not hold", Change: refusalBody("ops", []map[string]any{{"op": "replace", "find": "words the tour never wrote", "with": "new words"}}), Code: apicode.TargetNotFound},
		{Name: "a quote the spec holds in several places", Change: refusalBody("ops", []map[string]any{{"op": "replace", "find": "a", "with": "the"}}), Code: apicode.TargetAmbiguous},
		{Name: "a check block that breaks a rule of a check CI proves", Change: refusalBody("ops", []map[string]any{{"op": "insert", "after": "end", "markdown": tourCICheckBroken}}), Code: apicode.InvalidCICheck},
	},
	"POST /api/v2/issues/{key}/artifacts": {
		{Name: "content that is no Proof document", Change: refusalBody("content", tourMarkdownRefused), Code: apicode.InvalidMarkdown},
		{Name: "an ask that breaks its content rule", Change: refusalBody("content", tourAskBlockBroken), Code: apicode.InvalidAskBlock},
		{Name: "a check that breaks a rule of a check CI proves", Change: refusalBody("content", tourCICheckBroken), Code: apicode.InvalidCICheck},
		{Name: "a precondition behind the document it replaces", Change: refusalStaleIssueUpload, Code: apicode.PreconditionFailed},
		{Name: "a precondition behind the file it replaces", Change: refusalStaleFileUpload("/api/v2/issues/{key}/artifacts"), Code: apicode.PreconditionFailed},
	},
	"POST /api/v2/projects/{key}/artifacts": {
		{Name: "content that is no Proof document", Change: refusalBody("content", tourMarkdownRefused), Code: apicode.InvalidMarkdown},
		{Name: "a precondition behind the document it replaces", Change: refusalStaleProjectUpload, Code: apicode.PreconditionFailed},
		{Name: "a precondition behind the file it replaces", Change: refusalStaleFileUpload("/api/v2/projects/{key}/artifacts"), Code: apicode.PreconditionFailed},
	},
	"POST /api/v2/agents/{session_id}/artifacts": {
		{Name: "a precondition behind the file it replaces", Change: refusalStaleFileUpload("/api/v2/agents/{session_id}/artifacts"), Code: apicode.PreconditionFailed},
	},
})

var _ = routeProbeQueriesByModule.Add("routeProbeQueriesByModule", map[string]func(owned crossProject) map[string]string{
	"documents": func(owned crossProject) map[string]string {
		return map[string]string{
			"GET /api/v1/words": url.Values{"reader": {"alice"}}.Encode(),
			"GET /api/v2/words": url.Values{"reader": {"alice"}}.Encode(),
		}
	},
})

var _ = callerWriteRows.Add("callerWriteRows",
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
	callerPauseHook("PUT /api/v1/artifacts/{id}/_test/compaction-pauses/{point}", "after-fold", false),
	callerPauseHook("DELETE /api/v1/artifacts/{id}/_test/compaction-pauses/{point}", "after-fold", true),
	callerDocumentHook("POST /api/v1/artifacts/{id}/_test/compactions", map[string]any{}),
	callerDocumentHook("POST /api/v1/artifacts/{id}/_test/delete-mark", map[string]any{"action": "clear"}),
	callerPlainHook("PUT /api/v1/artifacts/_test/safe-delete", map[string]any{}),
	callerPlainHook("PUT /api/v1/artifacts/_test/room-faults", map[string]any{}),
	callerPlainHook("PUT /api/v1/artifacts/_test/version-pass", nil),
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

var _ = callerRequestRows.Add("callerRequestRows", map[string]callerRequest{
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

func refusalStoredVersion(markdown string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		apitest.SeedExec(t, tour.Database, "the version's stored markdown", `
			update artifact_versions set markdown = $3 where artifact_id = $1::uuid and number = $2::int
		`, request.Path["id"], request.Path["number"], markdown)
		request.Query = apitest.WithQueryValue(request.Query, "include", "blocks")
		return request
	}
}

func callerDocumentSend(t *testing.T, tour *testserver.RouteTour, pattern string, body any) callerSend {
	target := strings.ReplaceAll(pattern, "{id}", tour.Document(t))
	return callerSend{target: strings.ReplaceAll(target, "{point}", "after-commit"), body: body}
}
