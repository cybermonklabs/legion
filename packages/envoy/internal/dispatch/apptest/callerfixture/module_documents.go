//go:build testhooks

package callerfixture

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var _ = callerWriteRows.Add("callerWriteRows",
	callerDocumentHook("POST /api/v1/artifacts/{id}/_test/hold-persistence", map[string]any{"duration": "10ms"}),
	callerDocumentHook("PUT /api/v1/artifacts/{id}/_test/live-write-pauses/{point}", nil),
	callerHook("DELETE /api/v1/artifacts/{id}/_test/live-write-pauses/{point}", func(t *testing.T, tour *testserver.RouteTour, pattern string) CallerSend {
		armed := callerDocumentSend(t, tour, pattern, nil)
		if put := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, armed.Target, nil, "alice"); put.Code != http.StatusNoContent {
			t.Fatalf("arm the pause %s: status=%d body=%s", armed.Target, put.Code, apitest.CutBody(put.Body.String()))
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
	callerPlainHook("PUT /api/v1/artifacts/_test/create-staged", map[string]any{"on": false}),
	callerPlainHook("PUT /api/v1/artifacts/_test/room-limit", map[string]any{"full": false}),
	callerPlainHook("PUT /api/v1/artifacts/_test/safe-delete", map[string]any{}),
	callerPlainHook("PUT /api/v1/artifacts/_test/room-faults", map[string]any{}),
	callerPlainHook("PUT /api/v1/artifacts/_test/version-pass", nil),
	callerPlainHook("POST /api/v1/artifacts/_test/recovery-holds", map[string]any{"artifact_id": "00000000-0000-4000-8000-000000000000", "delay_ms": 0}),
	callerDocumentHook("POST /api/v1/artifacts/{id}/_test/newer-content", nil),
	callerDocumentHook("POST /api/v1/artifacts/{id}/_test/outside-schema", nil),
	callerHook("POST /api/v1/artifacts/{id}/_test/block-cut", func(t *testing.T, tour *testserver.RouteTour, pattern string) CallerSend {
		document := tour.IssueDocument(t, tour.Issue(t).Key, "tasks.md", "- [x] A task the tour cuts\n")
		return CallerSend{Target: strings.ReplaceAll(pattern, "{id}", document.ID), Body: map[string]any{
			"block_id": tour.FirstBlock(t, document.ID), "excerpt": "- [x] <!-- -->", "text_gone": true,
		}}
	}),
	callerDocumentHook("POST /api/v1/artifacts/{id}/_test/emptied-task", nil),
	callerDocumentHook("POST /api/v1/artifacts/{id}/_test/stored-version", map[string]any{"markdown": "- [x] one\n"}),
	callerPlainHook("POST /api/v1/artifacts/_test/quiesce", nil),
	callerWorkerPauseHook("PUT /api/v1/issues/_test/task-progress-worker/pause", http.MethodDelete, http.StatusNotFound),
	callerWorkerPauseHook("DELETE /api/v1/issues/_test/task-progress-worker/pause", http.MethodPut, http.StatusConflict),
	map[string]CallerWrite{"POST /api/v1/agents/{session_id}/artifacts": func(t *testing.T, _ *testserver.RouteTour) CallerSend {
		send := CallerSend{Target: "/api/v1/agents/session-tour-files-" + uuid.NewString()[:8] + "/artifacts"}
		callerBody(t, &send, apitest.TourUpload{
			Fields: map[string]string{"name": "tour-report.txt"}, Filename: "tour-report.txt", ContentType: "text/plain", Content: []byte("A file the tour uploads.\n"),
		})
		return send
	}},
	map[string]CallerWrite{http.MethodPost + " " + apitest.MarkdownRoundTripPattern: func(*testing.T, *testserver.RouteTour) CallerSend {
		return CallerSend{Target: apitest.MarkdownRoundTripPattern, Body: map[string]any{"markdown": "1. one\n1. two\n"}}
	}},
)

var _ = callerRequestRows.Add("callerRequestRows", map[string]CallerRequest{
	http.MethodGet + " " + api.DocumentSocketPathForTest.Pattern(): func(_ *testing.T, w *CallerWorld, m CallerMount) func(t *testing.T) CallerBuilt {
		return w.ReadsBuild(m, func(*testing.T) CallerSend {
			return CallerSend{Method: http.MethodGet, Target: strings.Replace(api.DocumentSocketPathForTest.Pattern(), "{room}", w.Drive.Values["notes"], 1) +
				"?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())}
		})
	},
})

func callerDocumentHook(mount string, body any) map[string]CallerWrite {
	return callerHook(mount, func(t *testing.T, tour *testserver.RouteTour, pattern string) CallerSend {
		return callerDocumentSend(t, tour, pattern, body)
	})
}

func callerDocumentSend(t *testing.T, tour *testserver.RouteTour, pattern string, body any) CallerSend {
	target := strings.ReplaceAll(pattern, "{id}", tour.Document(t))
	return CallerSend{Target: strings.ReplaceAll(target, "{point}", "after-commit"), Body: body}
}

func callerPauseHook(mount, point string, armed bool) map[string]CallerWrite {
	return callerHook(mount, func(t *testing.T, tour *testserver.RouteTour, pattern string) CallerSend {
		fresh := tour.IssueDocument(t, tour.Issue(t).Key, "pause-"+uuid.NewString()+".md", "A document the tour pauses.\n").ID
		target := strings.ReplaceAll(strings.ReplaceAll(pattern, "{id}", fresh), "{point}", point)
		if armed {
			if put := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, target, nil, "alice"); put.Code != http.StatusNoContent {
				t.Fatalf("arm the pause %s: status=%d body=%s", target, put.Code, apitest.CutBody(put.Body.String()))
			}
		}
		return CallerSend{Target: target}
	})
}

func callerWorkerPauseHook(mount, first string, settled int) map[string]CallerWrite {
	return callerHook(mount, func(t *testing.T, tour *testserver.RouteTour, pattern string) CallerSend {
		if answer := apitest.DispatchRequest(t, tour.Handler, first, pattern, nil, "alice"); answer.Code != http.StatusOK && answer.Code != settled {
			t.Fatalf("%s %s first: status=%d body=%s", first, pattern, answer.Code, apitest.CutBody(answer.Body.String()))
		}
		return CallerSend{Target: pattern}
	})
}
