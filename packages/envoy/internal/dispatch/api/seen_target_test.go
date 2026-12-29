package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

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

func TestEveryRouteThatCreatesACommentOnAnIssueChecksWhoSeesIt(t *testing.T) {
	t.Parallel()
	s := &server{}
	walked := 0
	for _, route := range s.routes() {
		if route.Method != http.MethodPost || !strings.Contains(route.Pattern, "/issues/{key}/") {
			continue
		}
		if _, comment := route.Shape.Response.(commentWriteResponse); !comment {
			continue
		}
		walked++
		if !s.heldByTheHiddenTargetCheck(route) {
			t.Errorf("%s %s creates an issue comment without the hidden-target check", route.Method, route.Pattern)
		}
	}
	if walked < 3 {
		t.Fatalf("walked %d issue comment create routes, want at least the three existing routes", walked)
	}
	t.Logf("checked the hidden-target gate of %d issue comment create routes", walked)
}
