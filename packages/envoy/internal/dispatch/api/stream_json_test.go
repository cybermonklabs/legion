package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func streamingPlanFixture(n int, tree json.RawMessage) projectPlansRead {
	plan := &planRecordRead{Tasks: make([]planTaskRead, n)}
	for i := range plan.Tasks {
		plan.Tasks[i] = planTaskRead{PlanTask: model.PlanTask{Text: "<>&\u2028\u2029"}, planTaskTrees: planTaskTrees{TextTree: displaymodel.DisplayTree(tree)}}
	}
	return projectPlansRead{Project: "STREAM", Issues: []finishedIssueRead{{Plan: plan}, {Plan: nil}}}
}

func retainedRoleTree(t testing.TB) json.RawMessage {
	t.Helper()
	var body strings.Builder
	body.WriteString("[")
	for i := range 128 {
		if i%2 == 0 {
			body.WriteString("**a**")
		} else {
			body.WriteString("b")
		}
	}
	body.WriteString("](https://example.com/" + strings.Repeat("x", 8192) + ")")
	restore := pmdoc.CreateStagedForTest()
	defer restore()
	input := ":::plan_role{#review type=\"review\" model=\"fixture\"}\n" + body.String() + "\n:::\n"
	doc, _, err := pmdoc.ParseWritten(input, nil)
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := pmdoc.Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	start, end := strings.IndexByte(rendered, '\n'), strings.LastIndex(rendered, "\n:::")
	if start < 0 || end < start {
		t.Fatal("stored role has no body")
	}
	tree := pmdoc.DisplayJSON(rendered[start+1:end], pmdoc.DisplayLatest)
	if len(tree) != 1063163 {
		t.Fatalf("retained role tree has %d bytes, want 1063163", len(tree))
	}
	return tree
}

func TestStreamingJSONPreservesResponseBytesAndCodingValidators(t *testing.T) {
	t.Parallel()
	tree := json.RawMessage(`{"type":"doc","content":[{"type":"text","text":"<>&\u2028\u2029"}]}`)
	event := model.Event{ID: 7, CreatedAt: time.Date(2026, 12, 29, 1, 2, 3, 0, time.UTC), Payload: json.RawMessage(`{"z":null,"a":[],"html":"<>&"}`), Trees: map[string]json.RawMessage{"payload.z": tree, "payload.a": tree}}
	for name, value := range map[string]any{
		"plans": streamingPlanFixture(16, tree),
		"workflow": issueWorkflowRead{
			issueWorkflowSnapshot: issueWorkflowSnapshot{TaskWorkflow: &workflowstore.TaskWorkflow{}},
			Plan:                  &planRecordRead{Tasks: []planTaskRead{{planTaskTrees: planTaskTrees{TextTree: displaymodel.DisplayTree(tree)}}}},
			Attempts: []workflowAttemptRead{{Definition: attemptPlanTaskRead{
				AttemptPlanTask: report.AttemptPlanTask{Text: "attempt", RolePrompt: new("role")},
				planTaskTrees:   planTaskTrees{TextTree: displaymodel.DisplayTree(tree), RolePromptTree: displaymodel.DisplayTree(tree)},
			}}},
		},
		"events": []model.Event{event},
		"scoped": scopedEvents([]model.Event{event}),
		"page":   page[scopedEvent]{Items: scopedEvents([]model.Event{event}), Total: 1, Limit: 2},
		"log":    logPage[model.Event]{Items: []model.Event{event}, Limit: 2},
	} {
		t.Run(name, func(t *testing.T) {
			for _, coding := range []string{"", "gzip"} {
				serve := func(stream bool, tag string) *httptest.ResponseRecorder {
					request := httptest.NewRequest(http.MethodGet, "/", nil)
					request.Header.Set("Accept-Encoding", coding)
					request.Header.Set("If-None-Match", tag)
					response := httptest.NewRecorder()
					tagAnswers(compressAnswers(func(w http.ResponseWriter, r *http.Request) {
						if stream {
							writeStreamingJSON(w, r, http.StatusOK, value)
						} else {
							WriteJSON(w, http.StatusOK, value)
						}
					}))(response, request)
					return response
				}
				old, streamed := serve(false, ""), serve(true, "")
				if !bytes.Equal(old.Body.Bytes(), streamed.Body.Bytes()) || old.Header().Get("ETag") != streamed.Header().Get("ETag") {
					t.Fatalf("%s bytes or ETag changed: old=%d streamed=%d", coding, old.Body.Len(), streamed.Body.Len())
				}
				if streamed.Header().Get("ETag") != bodyETag(streamed.Body.Bytes()) {
					t.Fatal("validator does not include the complete coded body")
				}
				matched := serve(true, "W/"+streamed.Header().Get("ETag"))
				if matched.Code != http.StatusNotModified || matched.Body.Len() != 0 {
					t.Fatalf("conditional read = %d, %d bytes", matched.Code, matched.Body.Len())
				}
				for _, header := range []string{"Content-Type", "Content-Encoding", "Content-Length"} {
					if matched.Header().Get(header) != "" {
						t.Fatalf("304 carries %s", header)
					}
				}
				if missed := serve(true, `"different"`); missed.Code != http.StatusOK || !bytes.Equal(missed.Body.Bytes(), old.Body.Bytes()) {
					t.Fatal("nonmatching validator changed the response")
				}
			}
		})
	}
}

type streamProofWriter struct {
	header http.Header
	bytes  int64
	writes int
	cancel context.CancelFunc
	fail   error
}

func (w *streamProofWriter) Header() http.Header { return w.header }
func (*streamProofWriter) WriteHeader(int)       {}
func (w *streamProofWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.cancel != nil {
		w.cancel()
	}
	if w.fail != nil {
		return 0, w.fail
	}
	w.bytes += int64(len(p))
	return len(p), nil
}

//nolint:paralleltest // TotalAlloc measures this process, so concurrent cases would change the result.
func TestStreamingRESTAllocationsDoNotFollowRepeatedWireTrees(t *testing.T) {
	tree := retainedRoleTree(t)
	for _, coding := range []string{"", "gzip"} {
		allocated := func(n int) uint64 {
			value := streamingPlanFixture(n, tree)
			request := httptest.NewRequest(http.MethodGet, "/", nil)
			request.Header.Set("Accept-Encoding", coding)
			handler := tagAnswers(compressAnswers(func(w http.ResponseWriter, r *http.Request) { writeStreamingJSON(w, r, http.StatusOK, value) }))
			handler(&streamProofWriter{header: make(http.Header)}, request)
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			writer := &streamProofWriter{header: make(http.Header)}
			handler(writer, request)
			runtime.ReadMemStats(&after)
			if writer.bytes == 0 {
				t.Fatal("response wrote nothing")
			}
			t.Logf("coding=%q occurrences=%d wire_bytes=%d allocated=%d", coding, n, writer.bytes, after.TotalAlloc-before.TotalAlloc)
			return after.TotalAlloc - before.TotalAlloc
		}
		small, large := allocated(8), allocated(32)
		if large > small+(4<<20) {
			t.Fatalf("%s serialization grew from %d to %d allocated bytes for the same unique tree", coding, small, large)
		}
	}
}

func TestStreamingJSONStopsOnCancellationAndFailedWrites(t *testing.T) {
	t.Parallel()
	value := streamingPlanFixture(64, json.RawMessage(`{"type":"doc","text":"`+strings.Repeat("x", 8192)+`"}`))
	for _, tagged := range []bool{false, true} {
		for _, fail := range []bool{false, true} {
			ctx, cancel := context.WithCancel(t.Context())
			writer := &streamProofWriter{header: make(http.Header), cancel: cancel}
			if fail {
				writer.cancel, writer.fail = nil, io.ErrClosedPipe
			}
			request := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
			handler := compressAnswers(func(w http.ResponseWriter, r *http.Request) { writeStreamingJSON(w, r, http.StatusOK, value) })
			if tagged {
				handler = tagAnswers(handler)
			}
			func() {
				defer func() {
					if got := recover(); got != nil && got != http.ErrAbortHandler {
						t.Fatalf("unexpected panic: %v", got)
					}
				}()
				handler(writer, request)
			}()
			cancel()
			if writer.writes != 1 || writer.bytes >= 64*8192 {
				t.Fatalf("tagged=%t fail=%t wrote %d chunks, %d bytes after output stopped", tagged, fail, writer.writes, writer.bytes)
			}
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	writer := &streamProofWriter{header: make(http.Header)}
	if err := streamJSONLine(ctx, writer, value); !errors.Is(err, context.Canceled) || writer.writes != 0 {
		t.Fatalf("cancelled before traversal: err=%v writes=%d", err, writer.writes)
	}
}

func TestStreamingPastEventsKeepOmissionBytesWithoutHoldingTrees(t *testing.T) {
	t.Parallel()
	cut := asof.CutAt(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC))
	value := []model.Event{{ID: 1, Payload: json.RawMessage(`{"revision":3,"body":"keep","options":[{"id":"omit","label":"keep"}]}`), Trees: map[string]json.RawMessage{"payload.body": json.RawMessage(`{"type":"doc"}`)}}}
	serve := func(stream bool) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		serveAtCut(response, httptest.NewRequest(http.MethodGet, "/", nil), "GET /api/v1/events/log", asof.EventLogFields(), cut, accesslog.CutFromAsOf, func(w http.ResponseWriter, r *http.Request) {
			leaveOut(r.Context(), "/0/payload/revision", "/0/payload/options/0/id")
			if stream {
				writeStreamingJSON(w, r, http.StatusOK, value)
			} else {
				WriteJSON(w, http.StatusOK, value)
			}
		})
		return response
	}
	old, streamed := serve(false), serve(true)
	if old.Code != streamed.Code || !bytes.Equal(old.Body.Bytes(), streamed.Body.Bytes()) || old.Header().Get("Dispatch-As-Of-Absent") != streamed.Header().Get("Dispatch-As-Of-Absent") {
		t.Fatalf("historical response differs:\nold %s\nnew %s", old.Body.Bytes(), streamed.Body.Bytes())
	}
}
