package routes

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/contracts"
)

func TestAnEndedRoutesFileIsReadUnderItsEscapedNameAlone(t *testing.T) {
	t.Parallel()
	readme := &fstest.MapFile{Data: []byte("# The routes\n")}
	for _, tc := range []struct {
		what, file string
		ended      map[string]string
		refused    string
	}{
		{"the escaped name of a route", "GET%20%2Fapi%2Fv2%2Fpaints%2F%7Bid%7D", map[string]string{"GET /api/v2/paints/{id}": "GET /api/v2/paints"}, ""},
		{"a name whose placeholder is not escaped", "GET%20%2Fapi%2Fv2%2Fpaints%2F{id}", nil, "v2/ended/GET%20%2Fapi%2Fv2%2Fpaints%2F{id} is not the escaped name of a route"},
		{"a name that does not unescape", "GET%2", nil, "v2/ended/GET%2 is not the escaped name of a route"},
		{"a name that is not escaped, which makes directories", "GET /api/v2/paints", nil, "v2/ended/GET  is not the escaped name of a route"},
		{"a file in a directory", "paints/colour", nil, "v2/ended/paints"},
	} {
		ended, err := loadEndedV2(fstest.MapFS{
			endedV2Dir + "/" + endedV2Readme: readme,
			endedV2Dir + "/" + tc.file:       {Data: []byte("GET /api/v2/paints\n")},
		})
		if !maps.Equal(ended, tc.ended) || (err == nil) != (tc.refused == "") || err != nil && !strings.Contains(err.Error(), tc.refused) {
			t.Errorf("%s: read %q with the error %v, want %q and an error that says %q", tc.what, ended, err, tc.ended, tc.refused)
		}
	}
}

func TestAnEndedAPIV2RouteNamesWhatTookItsPlace(t *testing.T) {
	t.Parallel()
	handler, ctx := newTestRouter(t)
	ctx.endedV2 = newEndedRoutes(map[string]string{
		"GET /api/v2":                       NoSuccessor,
		"GET /api/v2/widgets/{id}/paints":   "GET /api/v2/paints?widget={id}",
		"POST /api/v2/widgets/{id}/answers": "POST /api/v2/paints" + SuccessorJoin + "PATCH /api/v2/widgets/{id}",
		"GET /api/v2/widget-words":          NoSuccessor,
		"GET /api/v2/widgets/{id}/actions":  ForPrograms + "GET /api/internal/widget-actions",
	})
	for _, tc := range []struct {
		what, method, path, says, hint string
		command                        bool
	}{
		{"a route with one successor", http.MethodGet, "/api/v2/widgets/7/paints",
			". Use GET /api/v2/paints?widget={id} in its place. ", "GET /api/v2/paints?widget={id}", true},
		{"a route with several successors", http.MethodPost, "/api/v2/widgets/7/answers",
			". Use POST /api/v2/paints and PATCH /api/v2/widgets/{id} in its place. ", "POST /api/v2/paints and PATCH /api/v2/widgets/{id}", true},
		{"a route that only programs call now", http.MethodGet, "/api/v2/widgets/7/actions",
			". Only Dispatch's own programs need it now, at GET /api/internal/widget-actions. ", "GET /api/internal/widget-actions", true},
		{"a route with no successor", http.MethodGet, "/api/v2/widget-words", ", and no route takes its place. ", "GET /api/v2", false},
	} {
		response := serveAt(handler, tc.method, tc.path)
		program := requireCodedRefusal(t, tc.what, response, http.StatusGone, "API_ROUTE_ENDED")
		if want := "Dispatch no longer serves " + tc.method + " " + tc.path + tc.says; !strings.HasPrefix(program.Error, want) || program.Hint != tc.hint {
			t.Errorf("%s answered %s, want an error that starts with %q and the hint %q", tc.what, response.Body.String(), want, tc.hint)
		}
		if strings.Contains(program.Error, getTheNewestCommand) != tc.command || !strings.Contains(program.Error, storedNothing) {
			t.Errorf("%s answered %q, want that it stored nothing, and how to get the newest command: %t", tc.what, program.Error, tc.command)
		}
		var problem struct{ Type, Detail string }
		if err := json.Unmarshal(response.Body.Bytes(), &problem); err != nil || problem.Type != dispatchwire.ProblemType("API_ROUTE_ENDED") ||
			problem.Detail != program.Error || response.Header().Get("Content-Type") != "application/problem+json" {
			t.Errorf("%s answered %s as %s (%v), want a problem", tc.what, response.Body.String(), response.Header().Get("Content-Type"), err)
		}
		if kept := response.Header().Get("Cache-Control"); kept != "no-store" {
			t.Errorf("%s answered with Cache-Control %q, want no-store: a browser would go on reading it from a server that has the route", tc.what, kept)
		}
		page := requireCodedRefusal(t, tc.what+", asked by a page", serveAPage(handler, tc.method, tc.path), http.StatusGone, "API_ROUTE_ENDED")
		if page.Error != endedPageMessage || page.Hint != program.Error {
			t.Errorf("%s told a page %q with the hint %q, want the words for its person, and the program's words as the hint", tc.what, page.Error, page.Hint)
		}
	}
	if head := serveAt(handler, http.MethodHead, "/api/v2/widget-words"); head.Code != http.StatusGone {
		t.Errorf("HEAD of an ended GET answered %d, want 410", head.Code)
	}
	for _, unknown := range []struct{ what, method, path string }{
		{"a path that no route ever had", http.MethodGet, "/api/v2/widgets/7/paintz"},
		{"a path below an ended one", http.MethodGet, "/api/v2/widget-words/7"},
		{"a method that an ended path never took", http.MethodPost, "/api/v2/widget-words"},
		{"an internal address whose tail is an ended route's", http.MethodGet, "/api/internal/widget-words"},
	} {
		body := requireCodedRefusal(t, unknown.what, serveAt(handler, unknown.method, unknown.path), http.StatusNotFound, "NO_ROUTE")
		if want := "no route for " + unknown.method + " " + unknown.path; body.Error != want {
			t.Errorf("%s answered %q, want %q", unknown.what, body.Error, want)
		}
	}
	if served := serveAt(handler, http.MethodGet, "/api/v2"); served.Code != http.StatusOK {
		t.Errorf("a route that is listed as ended and still served answered %d, want its own 200", served.Code)
	}
}

func TestTheServerReadsItsFilesOfEndedAPIV2Routes(t *testing.T) {
	t.Parallel()
	handler, _ := newTestRouter(t)
	response := serveAt(handler, http.MethodPost, "/api/v2/me/capability-checks")
	refusal := requireCodedRefusal(t, "an ended route of this build", response, http.StatusGone, "API_ROUTE_ENDED")
	if want := "Dispatch no longer serves POST /api/v2/me/capability-checks, and no route takes its place. "; !strings.HasPrefix(refusal.Error, want) {
		t.Errorf("an ended route of this build answered %q, want an answer that starts with %q", refusal.Error, want)
	}
}

// TestTheMergeBotTargetReportsAnswerThatTheyMovedToTheInternalAddress: this build ends
// GET /api/v2/merge-bot/target-reports, which merge-bot-check read, and its answer names where
// Dispatch's own programs read the target reports now.
func TestTheMergeBotTargetReportsAnswerThatTheyMovedToTheInternalAddress(t *testing.T) {
	t.Parallel()
	handler, _ := newTestRouter(t)
	const path = "/api/v2/merge-bot/target-reports"
	response := serveAt(handler, http.MethodGet, path+"?repo=acme/widgets&commit=0123456789abcdef0123456789abcdef01234567")
	refusal := requireCodedRefusal(t, "the ended target reports route", response, http.StatusGone, "API_ROUTE_ENDED")
	const successor = "GET /api/internal/merge-bot/target-reports"
	if want := "Dispatch no longer serves GET " + path + ". Only Dispatch's own programs need it now, at " + successor + ". "; !strings.HasPrefix(refusal.Error, want) ||
		refusal.Hint != successor {
		t.Errorf("GET %s answered %q with the hint %q, want an answer that starts with %q and the hint %s", path, refusal.Error, refusal.Hint, want, successor)
	}
}

func TestTheAnswerOfAnAddressWithNoRouteNamesNoWritesKeyBack(t *testing.T) {
	t.Parallel()
	handler, ctx := newTestRouter(t)
	ctx.endedV2 = newEndedRoutes(map[string]string{"POST /api/v2/widgets": NoSuccessor})
	for path, status := range map[string]int{
		"/api/v2/widgets":                 http.StatusGone,
		"/api/v1/no-such-route":           http.StatusGone,
		"/api/v1/agents/s-alpha/comments": http.StatusNotFound,
		"/api/v2/no-such-route":           http.StatusNotFound,
	} {
		request := httptest.NewRequest(http.MethodPost, "http://dispatch.test"+path, strings.NewReader("{}"))
		request.Header.Set(contracts.IdempotencyKeyHeader, "write-1")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if back := response.Header().Values(contracts.IdempotencyKeyHeader); response.Code != status || len(back) != 0 {
			t.Errorf("POST %s answered %d and names the keys %q, want %d and none: a client takes an answer that names its key as proof that no earlier attempt stored the write, and an older build may have stored it", path, response.Code, back, status)
		}
	}
}
