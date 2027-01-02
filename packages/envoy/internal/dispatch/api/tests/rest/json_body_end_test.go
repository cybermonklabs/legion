//go:build testhooks

package rest_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func TestAJSONBodyEndsAfterItsFirstValue(t *testing.T) {
	t.Parallel()
	const limit = 64
	read := func(body string) error {
		var value struct{ Title string }
		_, err := core.ReadJSONBodyForTest(apitest.RawJSONRequest(http.MethodPost, "/api/v1/widgets", body), &value, limit, core.ErrJSONTooLargeForTest)
		return err
	}
	for _, tail := range []string{"", " ", "\r\n\t "} {
		if err := read(`{"title":"One."}` + tail); err != nil {
			t.Errorf("a value and the blank tail %q: %v, want it read", tail, err)
		}
	}
	for _, tail := range append(apitest.JSONBodyTails(), apitest.JSONBodyTail{Name: "blanks and bracket", Text: " \n]"}, apitest.JSONBodyTail{Name: "second object", Text: "{}"}, apitest.JSONBodyTail{Name: "word", Text: "x"}) {
		if err := read(`{"title":"One."}` + tail.Text); refusalCodeOf(err) != "INVALID_JSON" {
			t.Errorf("a value and a %s: %v, want INVALID_JSON", tail.Name, err)
		}
	}
	if err := read(`{"title":"One."}` + strings.Repeat(" ", limit)); !errors.Is(err, core.ErrJSONTooLargeForTest) {
		t.Errorf("a value and blanks past the limit: %v, want %v", err, core.ErrJSONTooLargeForTest)
	}
}

func TestEachV2RouteWithAJSONBodyTakesOneJSONValue(t *testing.T) {
	t.Parallel()
	takesAJSONBody := func(route core.ApiRouteForTest) bool {
		return route.Version == core.ApiV2ForTest && core.ApiRouteDecodedForTest(route) && !route.Body.Sensitive &&
			slices.Contains([]requestkit.BodyKindForTest{core.BodyJSONForTest, core.BodyStateUnionForTest, core.BodyKindUnionForTest}, route.Body.Kind)
	}
	visits := apptest.VisitsOf(t, true, takesAJSONBody)
	walked := 0
	for _, route := range apptest.ReadOnlyTable() {
		if !takesAJSONBody(route) {
			continue
		}
		walked++
		body := testserver.RouteProbeBody(route)
		_, selector, arm, _ := testserver.UnionProbe(route, nil)
		read := func(body string) error {
			request := apitest.RawJSONRequest(route.Method, "/walked", body)
			if selector == "kind" {
				request.SetPathValue("kind", arm)
			}
			_, err := usecases.V2DecoderReadBodyForTest(usecases.MustV2DecoderForTest(route), request)
			return err
		}
		name := route.Method + " " + route.Pattern
		if err := read(body + "\n"); err != nil {
			t.Errorf("%s with the body %s: %v, want it read", name, body, err)
		}
		// Huma reads the body of an operation at a new address, behind every layer, and refuses each fault of
		// it, a value after the first among them, with its own code (app/huma_test.go, holdsTheRulesOfANewAddress).
		want := "INVALID_JSON"
		if route.HumaReads {
			want = "INVALID_INPUT"
		}
		for _, tail := range apitest.JSONBodyTails() {
			if err := read(body + tail.Text); refusalCodeOf(err) != want {
				t.Errorf("%s with a %s after its body: %v, want %s", name, tail.Name, err, want)
			}
		}
		visits.Add(route)
	}
	if walked == 0 {
		t.Fatal("the route table holds no v2 route with a JSON body")
	}
	t.Logf("%d routes", walked)
}

func TestAWriteTakesOneJSONValueAtEachVersion(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "CORE", "One JSON value")
	comments := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from comments`).Scan(&count); err != nil {
			t.Fatalf("count the comments: %v", err)
		}
		return count
	}
	for _, version := range []core.ApiVersionForTest{core.ApiV1ForTest, core.ApiV2ForTest} {
		send := func(tail string) *httptest.ResponseRecorder {
			request := apitest.RawJSONRequest(http.MethodPost, core.VersionPrefixForTest(version)+"/issues/"+issue+"/comments", `{"body":"One comment."}`+tail)
			request.Header.Set("X-Dispatch-User", "alice")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			return response
		}
		before := comments()
		for _, tail := range apitest.JSONBodyTails() {
			if response := send(tail.Text); response.Code != http.StatusBadRequest || apitest.GateRefusalOf(response).Code != "INVALID_JSON" {
				t.Errorf("%s, a %s after the comment = %d %s; want 400 INVALID_JSON", core.VersionPrefixForTest(version), tail.Name, response.Code, response.Body.String())
			}
		}
		if after := comments(); after != before {
			t.Errorf("%s stored %d comments of the refused bodies, want none", core.VersionPrefixForTest(version), after-before)
		}
		if response := send("\n"); response.Code != http.StatusCreated {
			t.Errorf("%s, the comment alone = %d %s; want 201", core.VersionPrefixForTest(version), response.Code, response.Body.String())
		}
	}
}
