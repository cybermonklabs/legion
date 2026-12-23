// seen_target_test.go holds the hidden-target layer's answer to a path {id} its mark cannot read
// (seenTargetOf, markedByID): the check fails closed.
package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestAHiddenAskWhoseIDPostgresDoesNotReadAnswersAsAMissingOne: on each route the hidden-target
// layer holds by the ask its path's {id} names (seenTargetOf), a request it hands to the hidden
// ask's answer with an {id} Postgres reads as no uuid (postgresUUID) does not reach the handler and
// is answered as the route answers an ask that does not exist (missingAskAnswer): 204 for the
// un-snooze and a thread's read mark, which answer no 404 for an id they do not hold, and a 404 on
// every other route. The check fails closed rather than hand the handler a mark that names no id
// (markedByID), whose reads by id would then find the ask.
// If this test fails because it is brittle, delete it.
func TestAHiddenAskWhoseIDPostgresDoesNotReadAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	s := &server{}
	walked := 0
	for _, route := range s.routes() {
		ran := 0
		resolve, hidden := s.seenTargetOf(route, func(w http.ResponseWriter, _ *http.Request) {
			ran++
			w.WriteHeader(http.StatusTeapot)
		})
		if resolve == nil || !strings.Contains(route.Pattern, "{id}") {
			continue
		}
		want := http.StatusNotFound
		if route.IDs != nil && route.IDs.NoNotFound || holdsSegments(route.Pattern, "/me/threads/{id}") {
			want = http.StatusNoContent
		}
		kinds := []string{""}
		if holdsSegments(route.Pattern, "/marks/{kind}/{id}") {
			kinds = []string{"ask", "thread"}
		}
		for _, kind := range kinds {
			walked++
			ran = 0
			request := httptest.NewRequest(route.Method, "/", nil)
			request.SetPathValue("id", "no-ask-id")
			request.SetPathValue("kind", kind)
			response := httptest.NewRecorder()
			withMountedRoute(route, loneCRWarner{}, hidden)(response, request)
			if ran != 0 || response.Code != want {
				t.Errorf("%s %s (kind %q): an {id} Postgres reads as no uuid ran the handler %d times and answered %d %s, want no run and %d",
					route.Method, route.Pattern, kind, ran, response.Code, strings.TrimSpace(response.Body.String()), want)
			}
		}
	}
	if walked == 0 {
		t.Fatal("walked no route the hidden-target layer holds by an ask's id")
	}
	t.Logf("sent %d requests of routes the hidden-target layer holds by an ask's id an {id} Postgres reads as no uuid", walked)
}
