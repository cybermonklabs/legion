package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestARouteWhoseIDsNameAnAskIsHeldToWhatItsCallerSees: a made-up row whose IDs name an ask is held
// by the hidden-target layer as an ask's route, and its hidden answer for an id that names no stored
// ask is the missing ask its IDs answer.
func TestARouteWhoseIDsNameAnAskIsHeldToWhatItsCallerSees(t *testing.T) {
	t.Parallel()
	route := mountRow(routeRow{Method: http.MethodGet, Pattern: "/widgets/{id}", Caller: callerRule{Kind: callerSignedIn},
		IDs: v2AskIDs(), Versions: onlyV2})[0]
	ran := false
	seen, hidden := (&server{}).seenTargetOf(route, func(http.ResponseWriter, *http.Request) { ran = true })
	if seen == nil {
		t.Fatalf("%s %s, whose IDs name an ask, is not held to what its caller sees", route.Method, route.Pattern)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v2/widgets/not-a-uuid", nil)
	request.SetPathValue("id", "not-a-uuid")
	response := httptest.NewRecorder()
	withMountedRoute(route, loneCRWarner{}, hidden)(response, request)
	if ran || response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "ASK_NOT_FOUND") {
		t.Errorf("the hidden answer ran the handler (%t) and answered %d %s, want 404 ASK_NOT_FOUND", ran, response.Code, response.Body.String())
	}
}

// TestARouteWhosePathHoldsAMarkIsHeldToWhatItsCallerSees: a made-up row whose path holds
// /marks/{kind}/{id} is held by the hidden-target layer as a mark's route, and its hidden answer for
// an ask's id that names no stored ask is 404 ASK_NOT_FOUND.
func TestARouteWhosePathHoldsAMarkIsHeldToWhatItsCallerSees(t *testing.T) {
	t.Parallel()
	route := mountRow(routeRow{Method: http.MethodGet, Pattern: "/me/marks/{kind}/{id}/widget", Caller: callerRule{Kind: callerSignedIn},
		Versions: onlyV2})[0]
	ran := false
	seen, hidden := (&server{}).seenTargetOf(route, func(http.ResponseWriter, *http.Request) { ran = true })
	if seen == nil {
		t.Fatalf("%s %s, whose path holds a mark, is not held to what its caller sees", route.Method, route.Pattern)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v2/me/marks/ask/not-a-uuid/widget", nil)
	request.SetPathValue("kind", "ask")
	request.SetPathValue("id", "not-a-uuid")
	response := httptest.NewRecorder()
	withMountedRoute(route, loneCRWarner{}, hidden)(response, request)
	if ran || response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "ASK_NOT_FOUND") {
		t.Errorf("the hidden answer ran the handler (%t) and answered %d %s, want 404 ASK_NOT_FOUND", ran, response.Code, response.Body.String())
	}
}

// TestARouteWhosePathHoldsAThreadIsHeldToWhatItsCallerSees: a made-up row whose path holds
// /me/threads/{id} is held by the hidden-target layer as a thread's route, and its hidden answer for
// an id that names no stored thread is 204, which writes nothing.
func TestARouteWhosePathHoldsAThreadIsHeldToWhatItsCallerSees(t *testing.T) {
	t.Parallel()
	route := mountRow(routeRow{Method: http.MethodPut, Pattern: "/me/threads/{id}/widget", Caller: callerRule{Kind: callerSignedIn},
		Versions: onlyV2})[0]
	ran := false
	seen, hidden := (&server{}).seenTargetOf(route, func(http.ResponseWriter, *http.Request) { ran = true })
	if seen == nil {
		t.Fatalf("%s %s, whose path holds a thread, is not held to what its caller sees", route.Method, route.Pattern)
	}
	request := httptest.NewRequest(http.MethodPut, "/api/v2/me/threads/not-a-uuid/widget", nil)
	request.SetPathValue("id", "not-a-uuid")
	response := httptest.NewRecorder()
	withMountedRoute(route, loneCRWarner{}, hidden)(response, request)
	if ran || response.Code != http.StatusNoContent {
		t.Errorf("the hidden answer ran the handler (%t) and answered %d %s, want 204", ran, response.Code, response.Body.String())
	}
}

// TestAStatedIssueTargetLeavesADerivedOneHeld: a made-up row that states TargetsPathIssue and whose
// path or IDs name an ask, a thread or a mark is refused at start, and is still held to that one: the
// hidden answer for an id that names nothing stored does not run the handler, as the answer for a
// hidden issue does.
func TestAStatedIssueTargetLeavesADerivedOneHeld(t *testing.T) {
	t.Parallel()
	for _, row := range []routeRow{
		{Method: http.MethodGet, Pattern: "/widgets/{id}", IDs: v2AskIDs()},
		{Method: http.MethodPut, Pattern: "/me/threads/{id}/widget"},
		{Method: http.MethodGet, Pattern: "/me/marks/{kind}/{id}/widget"},
		{Method: http.MethodPost, Pattern: "/issues/{key}/asks/{id}/widget", IDs: v2AskIDs()},
	} {
		row.Caller, row.Versions, row.TargetsPathIssue = callerRule{Kind: callerSignedIn}, onlyV2, true
		route := mountRow(row)[0]
		ran := false
		_, hidden := (&server{}).seenTargetOf(route, func(http.ResponseWriter, *http.Request) { ran = true })
		request := httptest.NewRequest(route.Method, "/", nil)
		request.SetPathValue("kind", "ask")
		request.SetPathValue("id", "not-a-uuid")
		withMountedRoute(route, loneCRWarner{}, hidden)(httptest.NewRecorder(), request)
		if ran {
			t.Errorf("%s %s, which states TargetsPathIssue, is held to an issue and not to what its path or IDs name", route.Method, route.Pattern)
		}
		if refused := misplacedIssueTargets([]apiRoute{route}); len(refused) != 1 {
			t.Errorf("%s %s, which states TargetsPathIssue beside a target its path or IDs name, is refused at start as %q, want one refusal", route.Method, route.Pattern, refused)
		}
	}
}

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
