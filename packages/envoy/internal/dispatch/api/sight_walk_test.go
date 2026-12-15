package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
)

// hiddenMarkers is what of HIDDEN's fixture an answer can name: HIDDEN's key, which every key of
// its issues starts with, the ids of its rows, its session and that session's file.
func (f *sightFixture) hiddenMarkers() []string {
	return []string{sightHidden, f.hidden.document, f.hidden.ask, f.hidden.comment, f.hidden.message, f.hidden.result,
		f.hiddenSession, f.hiddenFile}
}

// sightCall is one request of the mounted walk: its target, the values it sent, which an answer
// may repeat, and whether its {id} is written as a prefix.
type sightCall struct {
	target string
	sent   []string
	short  bool
}

// sightQueryValue is the value of of's fixture that a query key of a /api/v2 row takes, and false
// for a key that names no project, issue, session or row.
func (f *sightFixture) sightQueryValue(key string, of projectFixture) (string, bool) {
	switch key {
	case "project":
		return of.key, true
	case "issue", "key", "parent":
		return of.issue, true
	case "session":
		if of.key == sightHidden {
			return f.hiddenSession, true
		}
	case "q", "query", "words":
		return of.key, true
	case "artifact", "document":
		return of.document, true
	case "ask":
		return of.ask, true
	case "comment":
		return of.comment, true
	case "message":
		return of.message, true
	}
	return "", false
}

// calls is every request the walk sends route at of's values: its path filled (path), with the
// path's row written as a prefix too where the prefix layer resolves one, and once more for each
// query key the route declares that takes a value of the fixture, filled from the route's own
// declaration, which the OpenAPI document is emitted from (declaredQueryKeys).
func (f *sightFixture) calls(route apiRoute, of projectFixture) []sightCall {
	sent := func(path string) []string {
		var values []string
		for _, name := range patternWildcards(route.Pattern) {
			values = append(values, f.value(route, name, of))
		}
		return values
	}
	path := f.path(route, of, false)
	calls := []sightCall{{target: path, sent: sent(path)}}
	if row, held := sightStatements[route.ProjectOf]; held && row.kind != "" && route.IDs != nil && route.IDs.Kind == row.kind {
		short := f.path(route, of, true)
		calls = append(calls, sightCall{target: short, sent: append(sent(short), f.value(route, "id", of)[:8]), short: true})
	}
	if route.columns && route.Query != nil {
		for _, key := range declaredQueryKeys(route.Query) {
			if value, takes := f.sightQueryValue(key, of); takes {
				calls = append(calls, sightCall{target: path + "?" + url.Values{key: {value}}.Encode(), sent: append(sent(path), value)})
			}
		}
	}
	return calls
}

// serve is call sent as login at a browser: a read with no body, and a write with its route's probe
// body and a key of its own.
func (f *sightFixture) serve(route apiRoute, call sightCall, login string) *httptest.ResponseRecorder {
	var request *http.Request
	if route.Method == http.MethodGet {
		request = httptest.NewRequest(route.Method, call.target, nil)
	} else {
		request = httptest.NewRequest(route.Method, call.target, strings.NewReader(routeProbeBody(route)))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	}
	request.Header.Set("X-Dispatch-User", login)
	response := httptest.NewRecorder()
	f.rig.handler.ServeHTTP(response, request)
	return response
}

// heldMarkers is the markers body holds once each value call sent is taken out of it, but a
// project's key, which a value of HIDDEN's names only by holding it.
func heldMarkers(markers []string, call sightCall, body string) []string {
	for _, sent := range call.sent {
		if sent != sightHidden && sent != sightSeen && sent != "x" {
			body = strings.ReplaceAll(body, sent, "")
		}
	}
	var held []string
	for _, marker := range markers {
		if strings.Contains(body, marker) {
			held = append(held, marker)
		}
	}
	return held
}

// TestTheMountedServerHoldsAHiddenViewerOnEveryRow walks every row the registered server mounts but
// its test hooks, at HIDDEN's values and at SEEN's, through the server whole:
//
//   - sightRestricted and sightOutsider are sent every read, and every write the row's class refuses
//     them, at HIDDEN's values, and every read at SEEN's: no answer holds anything of HIDDEN
//     (hiddenMarkers) beyond the values the request sent, and where the class refuses them the
//     answer is the gate's refusal, the prefix layer's 404 for a prefix;
//   - sightControl, who sees HIDDEN, is sent every read at HIDDEN's values: a sightUntilPrivate row
//     refuses it, a sightOwn or sightDeployment row answers nothing of HIDDEN, and every other row
//     answers something of HIDDEN in at least one of its calls, else the row is blind and fails,
//     since a walk that read nothing of HIDDEN could not have seen a leak of it.
//
// The rows walked and the test hooks left out are held to the rows the server mounts.
func TestTheMountedServerHoldsAHiddenViewerOnEveryRow(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	markers := f.hiddenMarkers()
	mounted := len(f.rig.served.routeIndex) + len(f.rig.served.routeIndexV2)
	walked, hooks, blind := 0, 0, 0
	for _, route := range f.rig.served.routes() {
		name := route.Method + " " + route.Pattern
		if strings.Contains(route.Pattern, "~test") || strings.Contains(route.Pattern, "/_test") {
			hooks++
			continue
		}
		walked++
		read := route.Method == http.MethodGet
		for _, call := range f.calls(route, f.hidden) {
			for _, login := range []string{sightRestricted, sightOutsider} {
				refused := sightWalkWant(route, login, true)
				if !read && !refused {
					continue
				}
				response := f.serve(route, call, login)
				if held := heldMarkers(markers, call, response.Body.String()); len(held) > 0 {
					t.Errorf("%s (%s) at %s as %s answered %v of HIDDEN: %d %s", name, route.Sight, call.target, login, held,
						response.Code, response.Body.String())
				}
				if refused && !call.short && !refusedByTheGate(route, response) {
					t.Errorf("%s (%s) at %s as %s answered %d %s, want the gate's refusal", name, route.Sight, call.target, login,
						response.Code, response.Body.String())
				}
			}
		}
		if !read {
			continue
		}
		seen := false
		for _, call := range f.calls(route, f.hidden) {
			response := f.serve(route, call, sightControl)
			held := heldMarkers(markers, call, response.Body.String())
			switch route.Sight {
			case sightUntilPrivate:
				if !refusedByTheGate(route, response) {
					t.Errorf("%s (%s) at %s as %s answered %d %s, want the gate's refusal while HIDDEN is private", name, route.Sight,
						call.target, sightControl, response.Code, response.Body.String())
				}
			case sightOwn, sightDeployment:
				if len(held) > 0 {
					t.Errorf("%s (%s) at %s as %s answered %v of HIDDEN, which no %s row reads", name, route.Sight, call.target,
						sightControl, held, route.Sight)
				}
			default:
				seen = seen || len(held) > 0
			}
		}
		if !seen && slices.Contains([]sightClass{sightPath, sightFiltered, sightOpenOnly}, route.Sight) {
			blind++
			t.Errorf("%s (%s) is blind: no answer to %s at HIDDEN's values holds anything of HIDDEN", name, route.Sight, sightControl)
		}
		waiting := f.seen
		waiting.issue = f.seenWaiting
		for _, of := range []projectFixture{f.seen, waiting} {
			for _, call := range f.calls(route, of) {
				for _, login := range []string{sightRestricted, sightOutsider} {
					response := f.serve(route, call, login)
					if held := heldMarkers(markers, call, response.Body.String()); len(held) > 0 {
						t.Errorf("%s (%s) at SEEN's %s as %s answered %v of HIDDEN: %d %s", name, route.Sight, call.target, login, held,
							response.Code, response.Body.String())
					}
				}
			}
		}
	}
	if walked == 0 || walked+hooks != mounted {
		t.Fatalf("walked %d rows and left out %d test hooks, want every one of the %d the server mounts", walked, hooks, mounted)
	}
	t.Logf("walked %d rows, left out %d test hooks; %d blind", walked, hooks, blind)
}
