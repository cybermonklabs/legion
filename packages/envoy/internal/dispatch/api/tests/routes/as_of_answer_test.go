//go:build testhooks

package routes_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAMisnamedPastTimeAnswerRefusesWithoutPanickingInServerMode(t *testing.T) {
	logs := &logtest.Recorder{}
	logtest.SetDefault(t, logs)

	const (
		route    = "GET /api/v1/issues/{key}"
		present  = "the route as it stands now"
		internal = `{"code":"INTERNAL","error":"internal server error"}` + "\n"
	)
	cut := asof.CutAt(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC))
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/ASOA-1", nil)
	func() {
		defer func() {
			if panicked := recover(); panicked != nil {
				t.Fatalf("server mode panicked: %v", panicked)
			}
		}()
		answer := core.NewPastAnswerForTest(core.PastAnswerFieldsForTest{
			ResponseWriter: response, Route: route, Absent: testserver.DeclaredAbsent(route), Cut: cut,
			Misnamed: func(route, problem string) { requestkit.ReportMisnamedAbsentForTest(route, problem) },
		})
		core.PastAnswerServeForTest(answer, request, func(w http.ResponseWriter, r *http.Request) {
			asof.LeaveOut(r.Context(), "/route_status", "/title")
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", `"the present answer"`)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"route_status":"` + present + `","title":"Name the cut"}`))
		})
	}()
	body := response.Body.String()
	if response.Code != http.StatusInternalServerError || body != internal {
		t.Errorf("the answer is %d %q, want 500 %q with none of the handler's body", response.Code, body, internal)
	}
	for _, header := range []string{contracts.DispatchAsOfHeader, contracts.DispatchAsOfAbsentHeader, "ETag"} {
		if value := response.Header().Get(header); value != "" {
			t.Errorf("the 500 carries %s %q, which describes the refused answer", header, value)
		}
	}

	var logged []slog.Record
	for _, record := range logs.Records() {
		if strings.Contains(record.Message, "a past-time answer names what it may not leave out") {
			logged = append(logged, record)
		}
	}
	if len(logged) != 1 || logged[0].Level != slog.LevelError {
		t.Fatalf("logged %d records of the misnamed member (%+v), want one at ERROR", len(logged), logged)
	}
	attributes := map[string]string{}
	logged[0].Attrs(func(attribute slog.Attr) bool {
		attributes[attribute.Key] = attribute.Value.String()
		return true
	})
	if attributes["route"] != route || !strings.Contains(attributes["problem"], "/title") {
		t.Errorf("the record names route %q and problem %q, want %q and a problem naming /title",
			attributes["route"], attributes["problem"], route)
	}
}

func TestAPastTimeAnswerThatNamesWhatItMayNotLeaveOutFailsClosed(t *testing.T) {
	t.Parallel()
	const (
		route    = "GET /api/v1/issues/{key}"
		present  = "the route as it stands now"
		internal = `{"code":"INTERNAL","error":"internal server error"}` + "\n"
	)
	cut := asof.CutAt(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC))
	presentBody := `{"route_status":"` + present + `","title":"Name the cut","design_gates":[]}`
	serve := func(handler http.HandlerFunc) (response *httptest.ResponseRecorder, problems []string, aborted any) {
		response = httptest.NewRecorder()
		answer := core.NewPastAnswerForTest(core.PastAnswerFieldsForTest{ResponseWriter: response, Route: route, Absent: testserver.DeclaredAbsent(route), Cut: cut, Misnamed: func(_, problem string) {
			problems = append(problems, problem)
		}})
		defer func() { aborted = recover() }()
		core.PastAnswerServeForTest(answer, httptest.NewRequest(http.MethodGet, "/api/v1/issues/ASOA-1", nil), handler)
		return response, problems, nil
	}
	writeHeaders := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"the present answer"`)
		w.Header().Set(contracts.DispatchDocumentRetiredHeader, contracts.DispatchDocumentRetiredValue)
		w.WriteHeader(http.StatusOK)
	}
	for _, row := range []struct {
		name    string
		handler http.HandlerFunc
		problem string
	}{
		{
			name: "a member the route's list does not hold",
			handler: func(w http.ResponseWriter, r *http.Request) {
				asof.LeaveOut(r.Context(), "/route_status", "/title")
				writeHeaders(w)
				_, _ = w.Write([]byte(presentBody))
			},
			problem: "/title",
		},
		{
			name: "a body the members cannot be taken out of",
			handler: func(w http.ResponseWriter, r *http.Request) {
				asof.LeaveOut(r.Context(), "/route_status")
				writeHeaders(w)
				_, _ = w.Write([]byte(strings.TrimSuffix(presentBody, "}")))
			},
			problem: "asof: ",
		},
		{
			name: "a member named after the status was decided, with the status held",
			handler: func(w http.ResponseWriter, r *http.Request) {
				asof.LeaveOut(r.Context(), "/route_status")
				writeHeaders(w)
				asof.LeaveOut(r.Context(), "/design_gates")
				_, _ = w.Write([]byte(presentBody))
			},
			problem: "/design_gates",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			response, problems, aborted := serve(row.handler)
			if aborted != nil {
				t.Fatalf("the answer panicked with %v, want a 500", aborted)
			}
			if len(problems) != 1 || !strings.Contains(problems[0], row.problem) {
				t.Errorf("the writer reported %q, want one problem naming %q", problems, row.problem)
			}
			if response.Code != http.StatusInternalServerError || response.Body.String() != internal {
				t.Errorf("the answer is %d %q, want 500 %q with none of the handler's body", response.Code, response.Body.String(), internal)
			}
			for _, header := range []string{contracts.DispatchAsOfHeader, contracts.DispatchAsOfAbsentHeader, "ETag", contracts.DispatchDocumentRetiredHeader} {
				if value := response.Header().Get(header); value != "" {
					t.Errorf("the 500 carries %s %q, which describes the refused answer", header, value)
				}
			}
		})
	}

	t.Run("a member named after the status went out", func(t *testing.T) {
		response, problems, aborted := serve(func(w http.ResponseWriter, r *http.Request) {
			writeHeaders(w)
			asof.LeaveOut(r.Context(), "/route_status")
			_, _ = w.Write([]byte(presentBody))
		})
		if aborted != http.ErrAbortHandler {
			t.Errorf("the end of the response panicked with %v, want http.ErrAbortHandler, which drops the connection", aborted)
		}
		if len(problems) != 1 || !strings.Contains(problems[0], "/route_status") {
			t.Errorf("the writer reported %q, want one problem naming /route_status", problems)
		}
		if response.Body.Len() != 0 {
			t.Errorf("the writer sent %q after the refusal, want none of the handler's body", response.Body.String())
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestAPastTimeReadStoresNoDisplayTrees(t *testing.T) {
	t.Parallel()
	logs, logger := apitest.ServerLog()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Logger: logger})
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": "ASTR", "name": "Trees at a cut"}, "alice")
	issue := apitest.AsOfIssue(t, handler, map[string]any{"project": "ASTR", "title": "A thread read with its trees"})
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "A comment whose **tree** no read stored."}, "alice")
	testserver.SettleServed(t, served)
	cut := apitest.DatabaseCut(t, database)
	if _, err := database.Pool.Exec(t.Context(), `delete from text_trees`); err != nil {
		t.Fatalf("forget the stored trees: %v", err)
	}

	mark := logs.Len()
	target := "/api/v1/issues/" + issue.Key + "/comments"
	answer := apitest.TreesRequest(t, handler, testserver.WithAsOf(t, target, cut), true)
	if _, drawn := apitest.ValueAt(t, answer, "0.body_tree"); !drawn {
		t.Fatalf("GET %s as of the cut with Dispatch-Trees draws no tree: %s", target, answer.Body.String())
	}
	api.ServerDetachedForTest(served).Wait()
	if logged := logs.String()[mark:]; strings.Contains(logged, "store display trees failed") {
		t.Errorf("the read at the cut tried to store its display trees:\n%s", logged)
	}
}
